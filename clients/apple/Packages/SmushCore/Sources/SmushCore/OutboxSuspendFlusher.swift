import Foundation
#if os(iOS)
import UIKit
#endif

/// A granted background-execution window for the suspend-time outbox flush.
///
/// The provider (see `SuspendBackgroundTimeProvider`) acquires the window ("begin background
/// time") when a flush starts; the flusher must call `end` exactly once on every path —
/// success, flush failure, or bounded-wait expiry. `end` is `@MainActor` because the
/// platform window-release APIs (UIKit background tasks, ProcessInfo activities) are main-actor.
public struct SuspendBackgroundTime: Sendable {
    public let end: @MainActor @Sendable () -> Void
    /// Fired by the provider when the platform expires the window early (iOS expiration
    /// handler). The flusher subscribes to it so expiry cancels the flush and releases the
    /// window immediately (RR9-001).
    public let expiry: SuspendExpiry

    public init(end: @escaping @MainActor @Sendable () -> Void, expiry: SuspendExpiry = SuspendExpiry()) {
        self.end = end
        self.expiry = expiry
    }
}

/// One-shot expiry signal shared between a background-time provider and the flusher. A
/// handler registered after `fire()` runs immediately.
public final class SuspendExpiry: @unchecked Sendable {
    private let lock = NSLock()
    private var fired = false
    private var handlers: [@Sendable () -> Void] = []

    public init() {}

    public func fire() {
        lock.lock()
        guard !fired else { lock.unlock(); return }
        fired = true
        let handlers = self.handlers
        self.handlers.removeAll()
        lock.unlock()
        for handler in handlers { handler() }
    }

    public func onFire(_ handler: @escaping @Sendable () -> Void) {
        lock.lock()
        if fired {
            lock.unlock()
            handler()
            return
        }
        handlers.append(handler)
        lock.unlock()
    }
}

/// Why a bounded flush wait ended.
private enum FlushWaitOutcome: Sendable {
    case finished
    case timedOut
}

/// Resumes one continuation exactly once with the first outcome reported, whichever of the
/// flush, the timer or the platform expiry gets there first. Outcomes reported before the
/// continuation is installed are kept and delivered on install.
private final class FlushWaitGate: @unchecked Sendable {
    private let lock = NSLock()
    private var continuation: CheckedContinuation<FlushWaitOutcome, Never>?
    private var outcome: FlushWaitOutcome?
    private var delivered = false

    func install(_ continuation: CheckedContinuation<FlushWaitOutcome, Never>) {
        lock.lock()
        if let outcome, !delivered {
            delivered = true
            lock.unlock()
            continuation.resume(returning: outcome)
            return
        }
        self.continuation = continuation
        lock.unlock()
    }

    func report(_ value: FlushWaitOutcome) {
        lock.lock()
        guard outcome == nil else { lock.unlock(); return }
        outcome = value
        guard let continuation, !delivered else { lock.unlock(); return }
        delivered = true
        self.continuation = nil
        lock.unlock()
        continuation.resume(returning: value)
    }
}

/// Injectable "begin background time" seam. Returning `nil` means the platform granted no
/// window (or none exists on this platform); the flush is then skipped. The seam is
/// `@MainActor` because UIKit/WatchKit background-time APIs must be touched on the main actor.
public typealias SuspendBackgroundTimeProvider = @MainActor @Sendable () -> SuspendBackgroundTime?

/// One-shot box that hands a captured value to exactly one consumer. Used so the platform
/// "end background time" call happens exactly once even if the system expiry callback and
/// the flusher's own `end` race.
private final class OnceBox: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Any?
    private var consumed = false

    func set(_ value: Any) {
        lock.lock()
        defer { lock.unlock() }
        guard !consumed else { return }
        self.value = value
    }

    func consume() -> Any? {
        lock.lock()
        defer { lock.unlock() }
        guard !consumed else { return nil }
        consumed = true
        let value = self.value
        self.value = nil
        return value
    }
}

/// Bounded, at-most-one-concurrent outbox flush for the app-background (suspend) transition.
///
/// `handleBackground()` never blocks the caller: it only records that a cycle is active and
/// schedules `runCycle` on this actor's executor. The injected `flush` closure does the actual
/// delivery; the flush is raced against `maximumDuration` so it can never outlive the
/// platform's background window, and `SuspendBackgroundTime.end` is released exactly once per
/// acquired window on success, failure, and expiry alike.
public actor OutboxSuspendFlusher {
    /// Background windows are ~30 s on iOS and much shorter on watchOS; stay comfortably
    /// inside both so the flusher ends the window before the system suspends the process.
    public static let defaultMaximumDuration: Duration = .seconds(20)

    private let flush: @Sendable () async throws -> OutboxFlushReport
    private let acquireBackgroundTime: SuspendBackgroundTimeProvider
    private let maximumDuration: Duration
    private var activeCycle: Task<Void, Never>?
    /// A flush that outlived its window (cancelled but not yet returned). No new cycle starts
    /// while it is still running, so an abandoned flush never overlaps the next one.
    private var abandonedFlush: Task<Void, Never>?
    private var idleWaiters: [CheckedContinuation<Void, Never>] = []

    public init(
        flush: @escaping @Sendable () async throws -> OutboxFlushReport,
        acquireBackgroundTime: @escaping SuspendBackgroundTimeProvider = { nil },
        maximumDuration: Duration = OutboxSuspendFlusher.defaultMaximumDuration
    ) {
        self.flush = flush
        self.acquireBackgroundTime = acquireBackgroundTime
        self.maximumDuration = maximumDuration
    }

    /// Starts a bounded outbox flush for a background/suspend transition.
    /// A second call while a flush cycle is running is ignored (at most one concurrent flush),
    /// as is a call while a previous, already-abandoned flush has not returned yet.
    public func handleBackground() {
        guard activeCycle == nil, abandonedFlush == nil else { return }
        activeCycle = Task { [self] in
            await self.runCycle()
        }
    }

    /// Resumes when a running flush cycle finishes (no-op when idle). Test hook.
    public func waitUntilIdle() async {
        while activeCycle != nil {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                idleWaiters.append(continuation)
            }
        }
    }

    private func runCycle() async {
        guard let time = await acquireBackgroundTime() else {
            finishCycle()
            return
        }
        await boundedFlush(expiry: time.expiry)
        // The window is released on every path: success, flush failure, bounded-wait expiry
        // and platform expiry. The flush is cancelled on expiry but never awaited past the
        // window, even if it ignores cancellation (RR9-001).
        await time.end()
        finishCycle()
    }

    /// Races the flush against `maximumDuration` and the platform expiry signal without
    /// structured waiting: the flush runs in an unstructured task, so a flush that ignores
    /// cancellation cannot hold the window open. On expiry the flush task is cancelled and
    /// remembered as `abandonedFlush` until it actually returns.
    private func boundedFlush(expiry: SuspendExpiry) async {
        let flushOperation = self.flush
        let bound = self.maximumDuration
        let gate = FlushWaitGate()
        let flushTask = Task<Void, Never> {
            _ = try? await flushOperation()
            gate.report(.finished)
        }
        let timer = Task<Void, Never> {
            do {
                try await Task.sleep(for: bound)
                gate.report(.timedOut)
            } catch {
                // Cancelled because the flush finished first.
            }
        }
        expiry.onFire { gate.report(.timedOut) }
        let outcome = await withCheckedContinuation { (continuation: CheckedContinuation<FlushWaitOutcome, Never>) in
            gate.install(continuation)
        }
        timer.cancel()
        if outcome == .timedOut {
            flushTask.cancel()
            abandonedFlush = flushTask
            Task { [weak self] in
                await flushTask.value
                await self?.clearAbandoned(flushTask)
            }
        }
    }

    private func clearAbandoned(_ task: Task<Void, Never>) {
        if abandonedFlush == task {
            abandonedFlush = nil
        }
    }

    private func finishCycle() {
        activeCycle = nil
        let waiters = idleWaiters
        idleWaiters.removeAll()
        for waiter in waiters {
            waiter.resume()
        }
    }
}

// MARK: - Platform background-time providers

extension OutboxSuspendFlusher {
    /// Production seam. iOS: `UIApplication.shared.beginBackgroundTask`/`endBackgroundTask`
    /// (the system expiry callback also ends the task, idempotently via `OnceBox`). watchOS:
    /// `ProcessInfo.beginActivity(options:reason:)`/`endActivity(_:)` — Apple's begin/end
    /// activity pair (watchOS 2+). The recommended `performExpiringActivity(withReason:using:)`
    /// (https://developer.apple.com/documentation/foundation/processinfo/performexpiringactivity(withreason:using:))
    /// is block-shaped (the system ends the activity when the block returns) and cannot express
    /// a begin/end seam around an async flush, so the begin/end form with the same availability
    /// is used; the bounded `maximumDuration` keeps the flush inside the window. Other
    /// platforms grant no window, so the flush is skipped.
    public static let platformBackgroundTimeProvider: SuspendBackgroundTimeProvider = {
        OutboxSuspendFlusher.acquirePlatformBackgroundTime()
    }

    @MainActor private static func acquirePlatformBackgroundTime() -> SuspendBackgroundTime? {
        #if os(iOS)
        let box = OnceBox()
        let expiry = SuspendExpiry()
        let task = UIApplication.shared.beginBackgroundTask(withName: "SmushOutboxSuspendFlush") {
            // Cancel the flush first so the flusher stops work; the window is ended here too.
            expiry.fire()
            if let ended = box.consume() as? UIBackgroundTaskIdentifier {
                // UIKit delivers the expiration handler on the main thread.
                MainActor.assumeIsolated {
                    UIApplication.shared.endBackgroundTask(ended)
                }
            }
        }
        guard task != .invalid else { return nil }
        box.set(task)
        return SuspendBackgroundTime(end: {
            if let ended = box.consume() as? UIBackgroundTaskIdentifier {
                UIApplication.shared.endBackgroundTask(ended)
            }
        }, expiry: expiry)
        #elseif os(watchOS)
        let box = OnceBox()
        box.set(ProcessInfo.processInfo.beginActivity(options: [], reason: "Smush outbox suspend flush"))
        return SuspendBackgroundTime(end: {
            if let activity = box.consume() as? NSObjectProtocol {
                ProcessInfo.processInfo.endActivity(activity)
            }
        })
        #else
        return nil
        #endif
    }
}
