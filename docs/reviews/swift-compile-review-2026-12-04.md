# Swift compile/type review — 2026-12-04 (pre-Apple-CI hunt)

Scope: every Swift line changed by `git diff 3bbd619 HEAD -- '*.swift'`, plus the declarations each new
expression type-checks against. Motivation: Apple CI (`.github/workflows/apple-simulator.yml`) costs
60–120 min per run and CI 47408272844 failed to build because `args: ["message": "sync with \(access)"]`
put a *string interpolation* in a `[String: JSONValue]` position, and `JSONValue` is
`ExpressibleByStringLiteral` (Protocol.swift:162) but **not** `ExpressibleByStringInterpolation`.
Commit 3b0c019 fixed that one occurrence; this review looks for the next one.

**No Swift toolchain exists on this box** (`swift`, `swiftc`, `xcrun` all absent), so everything below is
declaration-level review against the sources in `clients/apple/Packages/SmushCore/Sources`, not a build.

## Range note (the brief said six files; the range now has eight)

HEAD advanced while this review ran (it was `d6c62f4`, now `0d06f63`), and `git diff --numstat 3bbd619 HEAD
-- '*.swift'` now reports eight files. Two were not named in the brief and are reviewed here as well:

```
23   6   Sources/SmushCore/AppInstance.swift
10   2   Sources/SmushCore/CapabilityBroker.swift
131  0   Sources/SmushCore/LogSanitizer.swift            (new)
38   15  Sources/SmushCore/SyncService.swift
5    12  Tests/SmushCoreTests/AckDetailBoundsTests.swift (not in the brief; 88eff78)
305  0   Tests/SmushCoreTests/LogSanitizerTests.swift     (new)
7    2   Tests/SmushCoreTests/RealServerReplayTests.swift (not in the brief; 88eff78)
69   1   Tests/SmushCoreTests/SyncAndMockServerTests.swift
```

## Toolchain facts that bound the check

- `Package.swift:1` is `swift-tools-version: 6.0` with no `swiftSettings`/`.enableExperimentalFeature`.
  Under tools-version 6.0 the language mode is **Swift 6**, so strict-concurrency problems are errors, not
  warnings, and `Sendable` conformance is enforced.
- Platforms (`Package.swift:5-9`): watchOS 10, iOS 17, macOS 14. Every new API used must exist there.
- CI builds with Xcode 26.6 on `macos-26` (`apple-simulator.yml:39-43`). `clients/apple/project.yml` sets no
  `SWIFT_TREAT_WARNINGS_AS_ERRORS`/`OTHER_SWIFT_FLAGS`, and the workflow passes no `-warnings-as-errors`,
  so **warnings cannot fail the build**; only errors can.
- The watchOS job skips `SyncAndMockServerTests`, `RealServerReplayTests`, `SecurityHardeningTests`,
  `OutboxTests`, `DebugSessionClientTests`, `OutboxReplayContractTests`, `DPoPRecoveryTests`,
  `OutboxLostResponseTests` (`apple-simulator.yml:284-291`); everything that compiles still compiles, and
  `LogSanitizerTests` (new) is **not** skipped, so it runs on watchOS.

## Verdict

**No compile-blocking error found in any changed Swift line.** The 3b0c019 `.string(...)` fix is correct and
complete: the interpolated guest message is now built as a `String` and wrapped in `JSONValue.string(_:)`
(`LogSanitizerTests.swift:160`), and no other changed line puts a literal in a `JSONValue` position. The
remaining entries are warnings (W), CI-failure risks that are *not* compile errors (R), and nits (N).

| File | Compile errors | Other findings |
| --- | --- | --- |
| Sources/SmushCore/AppInstance.swift | none | W1, R1 |
| Sources/SmushCore/CapabilityBroker.swift | none | W2, R2 |
| Sources/SmushCore/LogSanitizer.swift | none | W3, W4, R3, N1 |
| Sources/SmushCore/SyncService.swift | none | W5, R4, R5, N2 |
| Tests/SmushCoreTests/LogSanitizerTests.swift | none | W6, R6, N3 |
| Tests/SmushCoreTests/SyncAndMockServerTests.swift | none | R7, N4 |
| Tests/SmushCoreTests/AckDetailBoundsTests.swift | none | W7 |
| Tests/SmushCoreTests/RealServerReplayTests.swift | none | — no issues found |

## What each risky-looking construct was checked against (all clean)

1. **`LogSanitizer.swift:46-53` — `guard let patterns = LogPatterns.shared else { return redacted }` +
   `bounded.redacting(patterns.token, withTemplate: "$1\(redacted)")`.**
   `LogPatterns` is `private final class … : @unchecked Sendable` (`:94`), so its
   `static let shared: LogPatterns? = LogPatterns()` (`:106`) satisfies the Swift 6 rule that a static
   stored property be `Sendable`; the class is `final`, required for `@unchecked Sendable`. The interpolation
   in `"$1\(redacted)"` targets the *`String`* parameter `withTemplate template:` of the file-private
   `String.redacting(_:withTemplate:)` (`:123`), **not** a `JSONValue` — this is the same trap as 8cfbc7a and
   it is avoided. `private extension String` members are visible to the rest of the same file (SE-0169).
   Proposed fix: none.
2. **`LogSanitizer.swift:108-117` — failable `private init?()` that `return nil`s from a `guard` before all
   three stored properties are set.** Legal for a class failable initialiser. `try? NSRegularExpression(pattern:options:)`
   yields `NSRegularExpression?` because the imported initialiser is `throws!`; `guard let` on it is fine.
   `NSRegularExpression.Options` `[.caseInsensitive]` / `[]` are valid members. Proposed fix: none.
3. **`LogSanitizer.swift:69` — `String(decoding: value.utf8.prefix(bytes), as: UTF8.self)`.**
   `String.UTF8View.SubSequence` is `Substring.UTF8View`, a `Collection` of `UInt8` == `UTF8.CodeUnit`, which is
   what `String(decoding:as:)` requires; no Substring/String confusion, and the returned type is `String`
   (the callers at `AppInstance.swift:275`, `CapabilityBroker.swift:152` assign to `String`). The cut is on a
   scalar boundary, so no U+FFFD substitution is possible. Proposed fix: none.
4. **`LogSanitizer.swift:64` — `for byte in value.utf8 where (byte & 0xC0) != 0x80`** and the
   `UInt8` range patterns `0x00...0x7F` / `0xC0...0xDF` / `0xE0...0xEF` (`:76-79`): `Element` is `UInt8`,
   literals fit, switch is exhaustive thanks to `default`. Widths (1/2/3/4) equal the UTF-8 code-unit count,
   so `prefix(bytes)` and the accumulated `bytes` measure the same thing. Proposed fix: none.
5. **`LogSanitizer.swift:124-129` — `stringByReplacingMatches(in:options:range:withTemplate:)`.** Still the
   current Swift name in Apple's 2026 documentation (used verbatim in the `NSRegularExpression` overview
   example; <https://developer.apple.com/documentation/foundation/nsregularexpression>), so no deprecation
   warning and no rename needed. `(self as NSString).length` is the correct UTF-16 length for an `NSRange`.
   Proposed fix: none.
6. **`LogSanitizer.swift:95-99` — ICU pattern syntax.** Lookbehind `(?<!…)`, alternation, and possessive
   quantifiers (`++`, `{4,}+`, `{16,}+`, `\s++`, `\S++`) are ICU-supported, and
   `docs/research/sanitizer-regex-portability.md` (commit 423378a) records that all three patterns were
   compiled against ICU 78 *and* `java.util.regex`. Note these
   are *runtime* `try?` failures, not compile-time: a rejected pattern would make `LogPatterns.shared` nil and
   every sanitized line becomes `[redacted]` (see R3). Proposed fix: none.
7. **`SyncService.swift:722-729` — `terminalConflict`.** `case .httpError(_, let problem)` matches
   `APIClientError.httpError(statusCode:problem:)` (APIClient.swift:503) positionally ✓; `problem?.details?["currentStatus"]`
   is `JSONValue?` because `SmushError.details` is `[String: JSONValue]?` (Protocol.swift:199), so
   `case .string(let status)?` is the right optional pattern for `case string(String)` (Protocol.swift:41);
   `logger` is `private static let` (SyncService.swift:40) used from a `static func`, which is the same
   pattern already at `:758`; `import os` is at `:3`; actor `static` members are nonisolated (SE-0327), so
   the no-`await` calls at `:991`/`:1063` are correct and match the existing `Self.isConflictAckError` calls.
   Proposed fix: none.
8. **`SyncService.swift:182-191, 921-1011, 1015-1081, 1084-1093` — the `[DeviceAckRequest]` return change.**
   `@discardableResult` covers the seven bare `try await` call sites in `syncAll`
   (`:395, 431, 462, 489, 507, 522, 538`); every path in both functions returns a value;
   `$0.sequence == app.deployment.sequence` is `Int == Int` (APIClient.swift:370 / :196);
   `$0.appUuid.caseInsensitiveCompare(app.appUuid) == .orderedSame` is `String.caseInsensitiveCompare` →
   `ComparisonResult` (APIClient.swift:369); `.failed`/`.rolledBack` exist on `DeviceAckStatus`
   (APIClient.swift:363-365, `rolledBack = "rolled_back"`).
   `if try await sendAckBestEffort(…) { continue }` (`:261`, `:318`) is inside `for app in sync.apps`
   (`:156`) — a `do` block is transparent to `continue`, and `sendAckBestEffort` now returns `Bool` with a
   `return false` in the catch, so all paths return. Proposed fix: none.
9. **`SyncAndMockServerTests.swift:535-581, 736-752, 758` — the new test and the mock state machine.**
   `MockServerState.withLock` is `(MockServerState) throws -> T) rethrows -> T` (`:69`), so
   `{ s -> String? in … }` (`:736`), `{ ($0.liveStatus, $0.objectRequests, $0.acks.map(\.status)) }` (`:568`)
   and `{ $0.objectRequests += 1 }` (`:758`, `T == Void`) all type-check. `jsonResponse(_:_:)` takes `Any`
   (`:590`), so `["details": ["currentStatus": conflict]]` with a `String` value is a `[String: Any]` literal —
   **not** the `JSONValue` trap (see W6 for the contrast). `DeviceSyncDeployment(sequence:desiredGeneration:isRollback:status:)`
   (APIClient.swift:201), `DeviceSyncObject(hash:bytes:kind:)` (:214), `ServerSession(serverURL:…trustKeys:)`
   (ServerStore.swift:31), `ReleaseCache`/`ServerStore` are actors so `try await setPendingAcks` / `save` are
   right (ReleaseCache.swift:454, ServerStore.swift:101), `SmushHostController.init(profile:broker:releaseCache:serverStore:apiClient:deviceKey:…bootTimeout:)`
   label order matches HostShellView.swift:244-252, `performSync(bootTimeout:)` defaults (`:1110`), and
   `report?.apps.first?.status` vs `.activated(generation: 1)` is the identical single-optional implicit-member
   pattern already at `:184`. Proposed fix: none.
10. **`LogSanitizerTests.swift` — XCTest API names, actor hops, availability.** `XCTAssertLessThan`,
    `XCTAssertLessThanOrEqual`, `XCTAssertEqual`, `XCTAssertTrue/False`, `XCTUnwrap` (in `async throws`
    methods ✓) are all real. Every actor hop is awaited: `broker.handle` (`CapabilityBroker.swift:220` is
    `async`), `recentLogs`/`appendHostLog` (`:142`, `:151` are sync actor methods → `await`, no `try`);
    actor inits are nonisolated, so `CapabilityBroker(baseDirectory:)` (`:95`) needs nothing; `AppInstance`
    is `@MainActor` (AppInstance.swift:4) and both tests that touch `instance.logs`/`.state`/`.load`/`.stop`
    are `@MainActor` (`:194`, `:245`). `load(bundleSource:filename:context:profile:)` matches
    AppInstance.swift:69-72 (remaining parameters defaulted), `profile: .watch` is a `TreeProfile` case,
    `BridgeRequest(requestId:method:args:)` matches Protocol.swift:340-346 with defaults for `v`/`methodVersion`.
    `log.info` needs no grant (`CapabilityBroker.swift:233` dispatches before any grant check; its
    `registryGrants` entry is `nil` at `:572`), so `AppContext(appId:)` with `grantedCapabilities: []`
    reaches the ring and `response.ok` is true. Availability: `Task.sleep(for:)` (watchOS 9+),
    `URL.appendingPathComponent(_:isDirectory:)` (watchOS 9+), `Duration.milliseconds` (stdlib) — all inside
    the declared floors. `.contains("aaaa")` on a `String` is the same call already shipped at
    `TreeValidator.swift:267`. `defer` inside the `for` body of `SyncAndMockServerTests:539` fires per
    iteration ✓. No duplicate `LogSanitizer`/`LogPatterns`/`String.redacting` symbols exist in the module
    (only `LogSanitizer.swift`), and no second `LogSanitizerTests` class exists. Proposed fix: none.
11. **`AckDetailBoundsTests.swift:437-439, 574-575`.** `XCTAssertEqual(report3?.apps.count, 0)` is
    `Int? == Int` → fine. The *removed* lines used `if case .rolledBack(…) = report3?.apps.first?.status`, an
    enum-case pattern against an optional; that form was already accepted by this toolchain, and the removal
    also removes its two bindings, so no new unused-variable warnings. Proposed fix: none.

## Warnings and CI-failure risks worth acting on

- **W1 `AppInstance.swift:287-293`** — `recordFailure` sanitizes, and the `catch` at `:259-266` calls
  `recordFailure(msg)` with a *host*-authored string that embeds `error.localizedDescription`. Expect no
  behaviour change, but `sanitize` is now on the failure path of every protocol/validation error. Not an error.
  (While this review ran, another worker edited that `catch` in the working tree to
  `LogSanitizer.sanitize("Protocol/validation error: …")`; `recordFailure` then sanitizes the same string a
  second time, which is idempotent per `LogSanitizerTests.swift:63-68` but costs three more regex passes. That
  edit is not in HEAD, so line numbers after `AppInstance.swift:258` shift by one once it lands.)
- **W2 `CapabilityBroker.swift:151-157`** — `appendHostLog` clamps but does not sanitize, so the redaction is a
  caller obligation. Any future caller that passes guest text verbatim leaks again. Suggested fix: sanitize in
  `appendHostLog` (idempotent, see `LogSanitizerTests.swift:63-68`) or mark the parameter
  `message sanitizedMessage:`-style in the doc comment (it already says so at `:146-150`).
- **W3 `LogSanitizer.swift:19-31`** — `maxDataBytes` is only read by tests. Internal, so no
  "never used" warning; harmless. Suggested fix: none, the doc comment explains it.
- **W4 `LogSanitizer.swift:46` vs `SyncAndMockServerTests.swift:561-564`** — if `NSRegularExpression` ever
  rejects a pattern, `sanitize` collapses *every* log line to `[redacted]` with no diagnostic. Suggested fix:
  one-time `Logger`/`assert` when `LogPatterns.shared == nil`.
- **W5 `SyncService.swift:991, 1063`** — the old line logged the dropped ack's sequence and status; the new
  warning carries only `appId`, so a conflict drop is now harder to attribute. It also fires for servers that
  simply do not implement ADR-0032 (`AckDetailBoundsTests.swift:1511-1513` returns 409 without `details`, so
  existing tests will log "Server is unsupported" repeatedly). Suggested fix:
  `logger.warning("Acknowledgement conflict without currentStatus detail (ADR-0032): app \(appId, …) sequence \(bounded.sequence) status \(bounded.status.rawValue, …)")`.
- **W6 `SyncAndMockServerTests.swift:752`** — `"details": ["currentStatus": conflict]` is fine only because
  `jsonResponse` takes `Any`. If that helper is ever typed `[String: JSONValue]` (Protocol.swift:170 makes it
  `ExpressibleByDictionaryLiteral`), a `String` variable is **not** convertible and the file stops compiling.
  Suggested fix (cheap insurance): `JSONValue.string(conflict)`.
- **W7 / cross-file inference change from SyncService item 8** —
  `SyncServicePendingAckReadErrorTests.swift:200` and `:290` now infer `Task<[DeviceAckRequest], Error>`
  (they are `let x = Task { <single expression> }` with no contextual type); the results are only consumed as
  `try await delivery.value` (`:219`) / `try await first.value` (`:309`), so this still compiles. The one
  place where the contextual type is fixed is `:296` — `waiters.append(Task { try await service.deliverOrQueueAcks(…) })`
  into `var waiters: [Task<Void, Error>]` (`:293`): a single-expression closure checked against a `Void`
  return type discards the value, so `Success` binds to `Void` and this compiles. I rate this the most
  plausible source of a *new* error in an untouched file if my reading of that inference rule is wrong.
  Suggested fix (makes the question moot): `{ _ = try await service.deliverOrQueueAcks(…) }`.
- **R1 `SyncService.swift:261, 318`** — `continue` after a closed ack means the app is absent from
  `SyncReport.apps`, so `HostShellView.performSync` (`:1164-1166`) reports "Synced N app(s)" with no trace of
  the skipped app. Intended per `AckDetailBoundsTests:437-439`, but it is a user-visible silence; consider an
  `outcomes.append(.skippedStale(sequence:))`-style entry.
- **R2 `CapabilityBroker.swift:636-646`** — sanitizing before the `utf8.count <= 4096` guard is *not* the
  order: the guard runs on the raw message, so a 5000-byte guest message is rejected as before ✓, but a
  message whose redaction *shrinks* it still passes. No issue; noted because the comment at `:643-644` reads
  as if redaction precedes validation.
- **R3 `LogSanitizer.swift:50-53` + `AppInstance.swift:245`** — parity nit with Android: Apple's scheme rule is
  `(Bearer|DPoP)\s++\S++` while Android enumerates the whitespace class explicitly
  (`HostBridge.kt:260`). ICU defines `\s` as `[\t\n\f\r\p{Z}]` (Apple docs, NSRegularExpression syntax table),
  so U+00A0/U+2028 are whitespace here and non-whitespace there: `Bearer\u00A0<tok>` is redacted on Apple and
  Android but *kept* by the Go server (`\s` in RE2 is ASCII-only). The file header's "same patterns" (`:12`)
  is therefore not exactly true. Suggested fix: state the `\s`/`\S` difference in the comment, or port
  Android's explicit class so all three hosts agree byte for byte.
- **R4 `LogSanitizerTests.swift:98` — `XCTAssertLessThan(Date().timeIntervalSince(start), 0.2)`** is a
  wall-clock assertion on a shared simulator VM (with `-retry-tests-on-failure`, so flakes are hidden). The
  work is bounded (input truncated to 5120 bytes at `LogSanitizer.swift:50` before any regex runs, and the
  research in `docs/research/sanitizer-regex-portability.md` measured 0.89 ms on 24k chars), so it should pass, but the *allocation* of three 1 MiB
  strings (`:88-92`) is inside the timed loop for the first two cases only via `sanitize(input)` —
  `input` is built outside the timer ✓. Suggested fix: raise to 1.0 s or compare against a byte-count bound.
- **R5 `LogSanitizer.swift:26-31` citation** — `protocol/capabilities/log.json` has no top-level `limits`
  object; the caps live per method (`methods[i].limits.maxMessageBytes = 4096`, `maxDataBytes = 8192`).
  Suggested fix: cite `methods[].limits.*` (values are correct).
- **R6 `LogSanitizerTests.swift:194-239, 245-304`** — both guest tests need the synced QuickJS shim
  (`scripts/fetch-quickjs.sh` + `clients/apple/scripts/sync-engine.sh`, workflow `:46-49`) and a 5 s poll; if
  the guest never starts, each test burns the full poll and then fails. `console.*` →
  `{"type":"log",…}` mirroring and the `__smushHost.post` shape both match the shipped fixtures
  (`engines/quickjs/shim/smush_engine.h:54`, `Tests/…/Resources/counter.js:8`), so this should pass; flagged
  only because these two tests are the new ones most dependent on the engine.
- **R7 `SyncAndMockServerTests.swift:537`** — the three cases run in one test method with one shared
  `MockServerRouter.shared` handler installed per iteration (`:553`) and cleared only in `tearDown`; a failure
  in iteration 1 leaves iteration 2's handler installed, which is fine, but `-retry-tests-on-failure` re-runs
  the whole method with fresh state ✓. The class is skipped on watchOS (`apple-simulator.yml:288`), so this
  test only runs in the iOS job.
- **N1 `LogSanitizer.swift:1` / `LogSanitizerTests.swift:1`** — both new files import only `Foundation`
  (+`XCTest`); `LogSanitizer` needs nothing else ✓, no missing import found anywhere in the diff.
- **N2 `SyncService.swift:189`** — 160 characters on one line; no Swift linter runs in CI, so cosmetic.
  The same one-liner form appears at `:261`/`:318`.
- **N3 `LogSanitizerTests.swift:94`** — the trailing comma in the array literal is fine: the same form is
  already CI-proven at `OutboxTests.swift:800` in the 3bbd619 tree.
- **N4 `SyncAndMockServerTests.swift:551-552`** — `liveStatus`/`didForceRefresh` are written outside
  `withLock`, matching the existing style of that file (`:543`, `:546`) and `@unchecked Sendable`;
  pre-existing pattern, not new debt.

## Not reviewed

Non-Swift files in the same commits (`internal/obs`, `clients/android`, workflows) — out of scope, and the
Go/Android tests were reported green by `bc72a1a`/`3b0c019`.
