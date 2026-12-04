# Bounded async FIFO lock with continuation waiters in Swift 6

Research notes for `SyncService.acquireAckQueue` / `releaseAckQueue`
(`clients/apple/Packages/SmushCore/Sources/SmushCore/SyncService.swift`).

Reviewed against: Swift 6 language mode (`swift-tools-version: 6.0`,
`clients/apple/Packages/SmushCore/Package.swift:1`), platform floors watchOS 10 /
iOS 17 / macOS 14 (`Package.swift:6-10`), CI toolchain Xcode 26.6
(`.github/workflows/apple-simulator.yml:41`). Current stdlib documentation is the
2026 Apple Developer Docs set; newest relevant language work is SE-0493 and SE-0504
(both *Implemented (Swift 6.4)*) and SE-0568 (*Active Review*, 19 Nov – 2 Dec 2026).

---

## 1. What "current best practice" actually is

There is no async mutex in the Swift standard library or in a first-party package
today. Every production-shaped implementation you will find is the same three
ingredients:

1. **A synchronous critical section that owns the state** — `NSLock` /
   `OSAllocatedUnfairLock` / `Synchronization.Mutex` guarding
   `holders` + `waiters`. It is *never* held across a suspension point.
2. **A waiter record, not a bare continuation** — one object per waiter holding
   `(ticket, continuation, cancelledFlag)`, resolved exactly once.
3. **Cooperative hand-off** — `release()` pops the next *live* waiter, clears the
   grant slot only when the queue is empty, and resumes the popped continuation
   **after** unlocking.

Apple's own documentation states the invariants that make this the shape:

* `withCheckedContinuation` — "You must invoke the continuation's `resume` method
  exactly once. Missing to invoke it (eventually) will cause the calling task to
  remain suspended indefinitely which will result in the task 'hanging' as well as
  being leaked with no possibility to destroy it. … Resuming a continuation twice is
  also diagnosed and will cause a crash."
  <https://developer.apple.com/documentation/swift/withcheckedcontinuation(function:_:)>
* `Continuation` protocol — "A mechanism to interface between synchronous and
  asynchronous code, which enforces that the continuation is resumed exactly once."
  <https://developer.apple.com/documentation/swift/continuation>
* Task cancellation is cooperative and purely Boolean; the runtime will not wake you
  from a continuation suspension — "it's the responsibility of the code running as
  part of the task to check for cancellation whenever stopping is appropriate."
  <https://developer.apple.com/documentation/swift/task>

That last point is the whole reason a hand-rolled async lock needs a cancellation
handler: suspension in `withCheckedContinuation` is *opaque* to cancellation.

### Recommended structure (sendable class + lock-guarded boxes, not an actor)

An actor is convenient but has two properties that hurt a lock: actors are
**reentrant** (a nested `await` of the same actor by the current holder enqueues a
waiter behind itself → self-deadlock), and every `defer` release needs an `await`,
which `defer` cannot spell until SE-0493 lands in the deployment toolchain. The
canonical implementation therefore puts the state behind a *synchronous* lock in a
`final class … : Sendable` and exposes `async` acquire/release:

```swift
import os

struct KeyedLockError: Error, Equatable {
  enum Kind { case saturated, cancelled, timedOut }
  let kind: Kind
}

/// FIFO, per-key, bounded, fail-fast, cancellation-aware.
final class KeyedAsyncLock: Sendable {
  private struct Waiter {
    let ticket: UInt64
    let box: WaiterBox          // resolved exactly once
  }
  private struct State {
    var holders: [String: UInt64] = [:]      // key -> owning ticket
    var waiters: [String: [Waiter]] = [:]    // key -> FIFO queue
    var nextTicket: UInt64 = 0
  }

  private let state = OSAllocatedUnfairLock(initialState: State())
  private let maxWaiters: Int

  init(maxWaiters: Int) { self.maxWaiters = maxWaiters }

  private func acquire(_ key: String, timeout: Duration?) async throws -> UInt64 {
    let ticket: UInt64
    let box = WaiterBox()
    do {
      ticket = try state.withLock { s in                 // (a) sync critical section
        if s.holders[key] == nil {
          let t = s.nextTicket &+ 1; s.nextTicket = t
          s.holders[key] = t
          return t
        }
        guard box.notCancelled else { throw KeyedLockError(kind: .cancelled) }
        guard (s.waiters[key]?.count ?? 0) < maxWaiters else {
          throw KeyedLockError(kind: .saturated)          // (b) fail-fast *before* suspending
        }
        s.waiters[key, default: []].append(Waiter(ticket: box.ticket, box: box))
        return 0                                          // 0 == "waiter", not an owner
      }
    } catch {
      throw error                                         // saturated/cancelled: never suspended, never registered
    }
    if ticket != 0 { return ticket }
    return try await box.waitForGrant { [weak self] in    // (c) cancel path
      self?.abandon(box: box, key: key)
    }
  }

  /// Synchronous: safe to call from `defer`.
  private func release(key: String, ticket: UInt64) {
    let granted = state.withLock { s -> Waiter? in
      guard s.holders[key] == ticket else { return nil }   // (d) ownership check
      var queue = s.waiters[key] ?? []
      while !queue.isEmpty {
        let next = queue.removeFirst()
        if next.box.isAbandoned { continue }               // (e) skip cancelled waiters
        s.waiters[key] = queue.isEmpty ? nil : queue
        return next                                       // grant is already recorded
      }
      s.waiters[key] = nil
      s.holders[key] = nil
      return nil
    }
    granted?.box.grant()                                  // (f) resume OUTSIDE the lock
  }
}
```

with a box that mirrors the pattern already in this repo
(`ReleaseCache.BootResumeBox`, `clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift:68-102`):
lock → check "already resolved?" → take/attach continuation → **unlock** → `resume`.
Shape only, pseudocode (the `…` bodies are the same lock/guard/unlock/resume sequence as
`BootResumeBox`):

```swift
private final class WaiterBox: Sendable {
  let ticket: UInt64
  private let lock = NSLock()
  private var outcome: Result<Void, Error>?
  private var continuation: CheckedContinuation<Void, any Error>?
  private var onCancel: (@Sendable () -> Void)?
  var notCancelled: Bool { /* lock; return outcome?.isSuccess ?? true */ }

  func waitForGrant(onCancel: @escaping @Sendable () -> Void) async throws {
    try await withTaskCancellationHandler(operation: {
      try await withCheckedThrowingContinuation { (c: CheckedContinuation<Void, any Error>) in
        lock.lock()
        if let existing = outcome { lock.unlock(); c.resume(with: existing) }   // cancel/hand-off beat us to it
        else { continuation = c; self.onCancel = onCancel; lock.unlock() }
      }
    }, onCancel: { [weak self] in self?.cancel(using: onCancel) })              // at most once, immediately
  }
  func grant()          { /* lock; guard outcome == nil else { unlock; return }; outcome = .success(()); let c = continuation; continuation = nil; unlock; c?.resume(returning: ()) */ }
  func cancel(using onCancel: @escaping @Sendable () -> Void) {
    /* lock; if outcome == nil { outcome = .failure(CancellationError()); splice myself out of the lock's queue via onCancel }; unlock; then resume the parked continuation with .failure */
  }
  func fail(_ error: Error) { /* same shape as grant(), resume(with: .failure(error)) */ }
}
```

Points that are load-bearing, in order of how often they bite:

* **Check the cap at enqueue time, not at wake-up time** — otherwise every parked
  waiter is a memory commitment and the cap is advisory. Fail-fast must be a
  *throwing*, non-suspending return so a saturated key cannot add latency to the
  caller's path.
* **Waiter removal must be by identity (ticket), never by position.** Indexes shift
  when a cancelled waiter is spliced out.
* **The cancelled waiter has to fail, not succeed.** That requires
  `CheckedContinuation<Void, any Error>` (or `Result`-carrying `Void` payload). A
  `CheckedContinuation<Void, Never>` cannot express "you were cancelled while
  parked", so cancellation support and the `Never` flavour are mutually exclusive.
* **Timeout on the wait, not only on the critical section.** `withThrowingTaskGroup`
  racing `Task.sleep` + `Task.cancel()` is the standard way; the group's
  cancellation is exactly what drives the cancel handler above.

## 2. Cancellation handling without leaking a waiter

`withTaskCancellationHandler(operation:onCancel:)` semantics, from
<https://developer.apple.com/documentation/swift/withtaskcancellationhandler(operation:oncancel:)>:

* the handler is invoked **always and immediately** on cancellation, even if the
  operation never checks for cancellation;
* if the task is *already* cancelled, the handler runs **before** `operation`, so the
  operation must be able to observe a "cancelled" flag and bail — the docs suggest
  precisely "set some external 'canceled' flag that the operation may be *atomically*
  checking";
* if cancellation happens while `operation` runs, the handler executes **concurrently**
  with it, and
* the handler is synchronous: it may not `await`, so all actor/lock state edits it
  performs must be reachable from a synchronous, thread-safe path (hence the
  `OSAllocatedUnfairLock` box above, not `Task { await … }` hops).

The correct cancel path for a parked waiter is therefore:

1. `onCancel` sets `cancelled` on the box under the box's own lock;
2. if no grant has been recorded, ask the lock to splice the waiter out by ticket and
   `fail(CancellationError())` — all synchronously, resuming after unlocking;
3. if a grant *was* already recorded (`release` popped and handed the key to this
   waiter), the cancel is a no-op; the resuming caller now **holds the key** and must
   release it before throwing. Forgetting step 3 strands the key forever, which is the
   single most common bug in hand-rolled async locks;
4. after `withCheckedThrowingContinuation` throws, the public wrapper re-throws
   `CancellationError()` so callers see the ordinary cancellation contract.

Race coverage that is easy to miss: cancel can arrive (i) before the state mutation in
`acquire`, (ii) between the append and the suspension (handled by the `notCancelled`
check *inside* the same lock acquisition that appends), (iii) while parked, (iv) after
the grant. The design above handles all four because the cancelled flag, the grant
result and the continuation slot live in one lock-protected box, and every transition
is compare-and-set ("first writer wins", as in `BootResumeBox.resolve`,
`ReleaseCache.swift:84-95`).

Forward look: SE-0504 *Task Cancellation Shields*
(<https://github.com/swiftlang/swift-evolution/blob/main/proposals/0504-task-cancellation-shields.md>,
Implemented Swift 6.4, already visible as `Task.hasActiveCancellationShield` /
`withTaskCancellationShield(operation:)` in the stdlib docs) and SE-0568 *Task
cancellation scopes* (<https://github.com/swiftlang/swift-evolution/blob/main/proposals/0568-task-cancellation-scopes.md>,
under review) exist exactly for "cleanup must run even though the task is cancelled".
When the deployment toolchain is 6.4+, wrap the release in a shield so a callee's
`checkCancellation()` cannot skip it, and SE-0493 (`defer { await release() }`,
Implemented Swift 6.4) makes the actor-shaped variant natural again.

## 3. Pitfalls

* **Resuming twice** is diagnosed and crashes the process
  ([withCheckedContinuation](https://developer.apple.com/documentation/swift/withcheckedcontinuation(function:_:))).
  In a lock this shows up when both the grant path and the cancel path resume. Fix is
  always the same: a resolve-once box, `guard outcome == nil` under the box lock, and
  *never* hand out the continuation twice (copying a continuation out of an array is
  fine — resuming two copies of it is not).
* **Never resuming** leaves the task hanging and leaks it, and the runtime warns when
  the last reference to a checked continuation drops unresolved. The concrete
  version: a lock whose waiter list is dropped (actor deinit, dictionary reset,
  server-switch recreating the service) without resuming its waiters hangs those
  tasks for the process lifetime.
* **Resuming while holding a lock.** Apple is explicit for the cancellation-handler
  case: "The cancellation handler may be invoked while holding internal locks
  associated with the task or other tasks. Other operations on the task, such as
  **resuming a continuation**, may acquire these same internal locks. Therefore, if a
  cancellation handler must acquire a lock, other code should not cancel tasks or
  resume continuations while holding that lock."
  <https://developer.apple.com/documentation/swift/withtaskcancellationhandler(operation:oncancel:)>
  Rule of thumb: *pop under the lock, resume outside it* — `BootResumeBox` does this
  correctly (`ReleaseCache.swift:73-95`); the naive `waiters[key]?.removeFirst()?.resume()`
  inside `state.withLock { … }` does not.
* **Blocking the executor.** `lock.lock()` must guard O(µs) bookkeeping only. Never
  do I/O, JSON, or `Task` creation while holding it; with an actor it's worse: an
  actor's suspension points are the only yield points, so a synchronous spin-wait
  (`while busy { }` / `Task.yield()` loop) livelocks the executor.
* **Non-reentrancy of the guard.** `Synchronization.Mutex.withLock` documents that
  recursive calls "have behavior that is platform dependent. Some platforms may
  choose to panic the process, deadlock, or leave this behavior unspecified. This
  will never reacquire the lock however."
  <https://developer.apple.com/documentation/synchronization/mutex/withlock(_:)>
  `OSAllocatedUnfairLock` likewise "isn't a recursive lock. Attempting to lock an
  object more than once from the same thread … triggers a runtime exception."
  <https://developer.apple.com/documentation/os/osallocatedunfairlock>
  So: no logging callback, no delegate hook, and no `resume()` from inside `withLock`.
* **Grant/queue accounting drift.** A release that clears `busy` while waiters remain
  (or that clears the *wrong* holder's flag) admits two holders at once. Pair the
  grant slot with the owner ticket and check it on release.
* **Cancellation-blind `defer`.** A synchronous `defer` release is right today
  (defer cannot await before SE-0493), but it must be registered *after* a
  cancellation-throwing acquire, and must be a no-op if the acquire failed.

## 4. Is there a better off-the-shelf primitive?

| Candidate | Verdict for SmushCore |
| --- | --- |
| `Synchronization.Mutex` / `ReadWriteLock` (SE-0435) | **Cannot use at today's floors.** Docs list iOS 18.0 / iPadOS 18.0 / macOS 15.0 / tvOS 18.0 / visionOS 2.0 / **watchOS 11.0** (<https://developer.apple.com/documentation/synchronization/mutex>), while `Package.swift` floors are watchOS 10 / iOS 17 / macOS 14. It is also a *synchronous* lock: correct for guarding the waiter deque (with `withLock` returning a popped waiter), useless for the async acquisition itself. Prefer `OSAllocatedUnfairLock` until the floors move. |
| `os.OSAllocatedUnfairLock` | **Best available guard**: iOS 16 / macOS 13 / watchOS 9 (<https://developer.apple.com/documentation/os/osallocatedunfairlock>), `Sendable`, generic over a `State` value, `withLock`/`withLockedPointer`. Non-reentrant (double lock from the same thread = runtime exception). Conforms to `Synchronization.Lock` in Swift 6, so swapping it for `Mutex` later is a one-line change. |
| `NSLock` (already used in `ReleaseCache.swift:69`) | Fine, no availability problem, no `Sendable`-state niceness; keep for boxes if you want zero new imports. |
| `swift-async-algorithms` | **No public async lock.** `main` exposes no `AsyncLock`/`AsyncMutex`: there is no such symbol in the sources
  (<https://github.com/apple/swift-async-algorithms/blob/main/Sources/AsyncAlgorithms/Locking.swift> is an *internal* `os_unfair_lock` wrapper used by `Channel`/`Share`/`Debounce`, and the README feature list has no lock
  <https://github.com/apple/swift-async-algorithms/blob/main/README.md>; a GitHub issue search for `repo:apple/swift-async-algorithms AsyncLock in:title` returns 0 results). Adopting it would also add the package's dependency edge to a currently dependency-free target (`Package.swift` lists only `CQuickJS`). Nothing else in the library (channels, `AsyncChannel`) gives mutual exclusion without the same continuation bookkeeping. |
| SwiftNIO `AsyncSemaphore` / `NIOLockedValueBox` | Real, bounded and cancellation-aware, but a heavy dependency for one watch/iOS library target. |
| Actor + `[Continuation]` in actor state (what `SyncService` does) | Correct *for the happy path only*: the grant, the cap and the removal all need the same synchronous lock semantics, and `defer`-release needs a hop. Fine to keep if the two fixes in §5 land. |
| Community "AsyncLock/AsyncUnfairLock" gists and forum threads (e.g. <https://forums.swift.org/t/review-requested-asynclock/69682>) | Useful as design precedent (ticket-in-atomic, stack-of-continuations) but they bit-cast continuations through atomics and are not safe to vendor; the thread's own conclusion is that the naive versions deadlock under `-O`. |

**Bottom line:** keep the hand-rolled per-key FIFO — there is no better first-party
primitive — but move the state into an `OSAllocatedUnfairLock`-guarded box, make the
waiter a resolve-once record with a ticket and an error channel, and honour the
"pop under lock / resume outside lock" rule. Do not add `swift-async-algorithms`.

## 5. Concrete risks in `SyncService`

Analyzed against HEAD `c7adae3` plus the **in-flight uncommitted** changes to
`SyncService.swift` visible while these notes were written (a concurrent worker
moved the fail-fast path from "throw retryable 503" to "return `false` + record the
batch in `overflowAcksByAppId`"). Line numbers below are that working-tree state and
**will drift**; re-derive them with `grep -n acquireAckQueue` before acting.

Shape: `busyAckAppIds: Set<String>` (54), `overflowAcksByAppId` (56), `ackWaitersByAppId:
[String: [CheckedContinuation<Void, Never>]]` (55), `maxAckWaiters = 256` (62),
`ackWaiterCount(forAppId:)` (872-874), `acquireAckQueue` (876-885),
`mergeOverflowAcks` (887-891), `releaseAckQueue` (893-902), held regions opened at
912-916 (`deliverOrQueueAcks`) and 1012-1013 (`flushPendingAcks`).

1. **High — the wait is cancellation-blind.** `acquireAckQueue` parks in a plain
   `withCheckedContinuation` (881-883); cancellation does not disturb that
   suspension. A cancelled waiter therefore keeps one of the 256 slots until the
   holder reaches line 898, and when resumed it *becomes the lock owner* and runs the
   whole send loop (916-1043) from a cancelled task instead of unwinding with
   `CancellationError` — while `sendAckBestEffort` (1070-1078) propagates
   `CancellationError` as if the contract held. The `Never` continuation type (55)
   cannot express "fail this waiter", so no fix is possible without changing it to
   `CheckedContinuation<Void, any Error>` plus a ticket, as in §2.
2. **High — cancelled waiters are never removed, so saturation can become permanent.
   ** The only code that shrinks `ackWaitersByAppId` is line 896-897. Combine with (1):
   a wedged holder (hung `sendAck`, stalled `releaseCache.setPendingAcks`) plus
   lifecycle-cancelled producers fills all 256 slots with zombies; from then on every
   ack takes the `false` branch at 878-879 for the life of the process.
3. **High — overflow is memory-only and only persisted opportunistically.** The busy
   path (912-914) records the batch in `overflowAcksByAppId`, which is durable only
   when a *later* successful acquire reaches `mergeOverflowAcks` (917) and then the
   write at 927-934. If no further ack for that app ever arrives (the common case for
   a terminal `failed`/`rolledBack` transition — that is precisely what a saturated
   queue is made of), the batch is neither persisted nor delivered, and a suspend-to-
   death or crash loses it: RR19-001's invariant ("record before anything that can
   lose it") holds for the throw/disk paths but not for the fail-fast path.
   `flushPendingAcks` cannot rescue it either — see (4). Fix: on the `false` branch,
   merge into the in-memory queue *and* mark dirty through the same code the holder
   uses (or persist synchronously before returning), and drain overflow from a timer.
4. **Medium — `flushPendingAcks` swallows saturation.** Line 1012 `guard await
   acquireAckQueue(…) else { return }` returns success-ish `Void` for "too busy": no
   log, no error, no count, and the overflow recorded by (3) stays where it is, since
   the drain lives in `releaseAckQueue` (894) which is not reached. A flush trigger
   that is edge-driven (connectivity regained, foreground) may never fire again that
   session. Return `Bool`/throw a dedicated retryable error and count it.
5. **Medium — `releaseAckQueue` has no ownership check.** Line 900 clears `busy`
   unconditionally and line 895-898 grants to `waiters.removeFirst()` without checking
   that the popped waiter is still live. Today the two `defer` sites are correctly
   registered after the acquire (912-916, 1012-1013), so the failure is latent; it
   becomes live the moment (a) someone reorders those lines, (b) `acquireAckQueue`
   starts throwing again, or (c) cancellation support is added and a granted waiter
   throws before its `defer` — then one call site releases another's lock and two
   senders run concurrently for the same app, which the queue ordering exists to
   prevent. Fix: `holders: [String: Ticket]` + ticket-checked release +
   `withAckLock(key) { … }` wrapper.
6. **Medium — reentrancy self-deadlock is latent, not guarded.** `sendAckBestEffort`
   (1070-1078) calls `deliverOrQueueAcks`, the same public method that takes the lock,
   and actors are reentrant: a future call from inside a held region (916-1043) for
   the same `appId` — an error path that re-queues, or a ReleaseCache callback landing
   back in SyncService — parks a waiter behind the current holder, which is the same
   task, so nothing can ever release. Fix: an `assert`/`precondition` on
   `busyAckAppIds` at the top of the private helpers a holder may call, and funnel all
   acquire/release through one wrapper.
7. **Medium — nothing drains parked waiters at teardown.** `ackWaitersByAppId` is only
   emptied by `releaseAckQueue`; the actor has no `deinit`/`shutdown` (grep `deinit`
   in this file: none) while `SyncService` is re-created per shell/server switch
   (`HostShellView.swift:280`). Parked waiters of a discarded instance hang for the
   process lifetime and their checked continuations are dropped unresolved — the
   documented "hanging … leaked with no possibility to destroy it" case (§1), plus a
   runtime warning. Fix: `shutdown()` that fails every parked waiter (needs (1)'s
   error channel).
8. **Low — the cap counts waiters, not callers, per key.** Line 878 compares the queue
   length, so a key admits `maxAckWaiters + 1` in-flight callers, and the bound is
   per-`appId`: N apps × 256 parked continuations, each pinning its caller's `acks`
   array and enclosing frames. On watchOS that is the number worth bounding globally
   too. `ackWaiterCount(forAppId:)` (872) is a good hook for the metric.
9. **Low — `mergeOverflowAcks` marks the queue dirty but does not persist (889-890),
   and re-adds already-delivered acks.** Because it concatenates `pendingAcksByAppId +
   overflow` and re-normalises, an ack delivered to the server *before* the overflow
   merge can be re-queued and re-sent; the server accepts by `(sequence, status)`
   (RR20-001, `deploy.go:489-493`) so this is a duplicate, not corruption — but keep it
   in mind if a status transition ever becomes non-idempotent.
10. **Low — O(n) `Array.removeFirst()` (896) and CoW churn (882, 897).** Fine at 256.
    Do not "optimise" by resuming a copy taken from the array while the array still
    holds it; that is a double resume, which crashes (§1).
11. **Low — readers bypass the lock.** `pendingAcks(forAppId:)` (867-870) awaits
    `loadPendingAcksIfNeeded` before reading, so it can interleave between a holder's
    mutations; and it does not see `overflowAcksByAppId`, so the UI can report an empty
    queue while fail-fast overflow exists. Do not treat it as health evidence.

Suggested order of work: (3) persist/mark-dirty on the fail-fast branch, (4) surface
saturation to flush callers, (1)+(2) ticket + `CheckedContinuation<Void, any Error>` +
cancel/timeout removal, (5)+(6) `withAckLock` wrapper with ticket ownership and a
reentrancy assert, (7) teardown drain.

## Sources

* <https://developer.apple.com/documentation/swift/withcheckedcontinuation(function:_:)> — resume exactly once; hang+leak if never; crash if twice.
* <https://developer.apple.com/documentation/swift/continuation> — protocol contract.
* <https://developer.apple.com/documentation/swift/withtaskcancellationhandler(operation:oncancel:)> — always/immediately invoked, runs concurrently with the operation, "Cancellation handlers and locks" warning.
* <https://developer.apple.com/documentation/swift/withtaskcancellationhandler(operation:oncancel:isolation:)> — `isolated (any Actor)?` variant, `@backDeployed(before: macOS 15.0, iOS 18.0, watchOS 11.0, …)`.
* <https://developer.apple.com/documentation/swift/task> — cooperative, Boolean-only cancellation; lists the new `Task.hasActiveCancellationShield` / `withTaskCancellationShield(operation:)`.
* <https://developer.apple.com/documentation/synchronization/mutex> and <https://developer.apple.com/documentation/synchronization/mutex/withlock(_:)> — availability (watchOS 11+) and non-reentrancy warning.
* <https://developer.apple.com/documentation/os/osallocatedunfairlock> — availability (watchOS 9+), non-recursive, `Sendable`.
* <https://github.com/apple/swift-async-algorithms> + <https://github.com/apple/swift-async-algorithms/blob/main/Sources/AsyncAlgorithms/Locking.swift> — no public async lock; internal `os_unfair_lock` only.
* <https://forums.swift.org/t/review-requested-asynclock/69682> — hand-rolled async unfair lock; documented deadlock pitfalls.
* <https://github.com/swiftlang/swift-evolution/blob/main/proposals/0493-defer-async.md>, <https://github.com/swiftlang/swift-evolution/blob/main/proposals/0504-task-cancellation-shields.md>, <https://github.com/swiftlang/swift-evolution/blob/main/proposals/0568-task-cancellation-scopes.md>.
* Repo precedent: `clients/apple/Packages/SmushCore/Sources/SmushCore/ReleaseCache.swift:68-102` (resolve-once continuation box: unlock then resume) and `:964-1008` (cancellation handler + watchdog race).

Not verified by compilation: the code sketches above are illustrative; no Swift
toolchain exists on this machine (`xcodebuild`/Swift CI runs on macOS runners only),
so nothing here is a claim that the sketches build.
