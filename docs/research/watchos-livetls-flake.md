# WatchOS LiveTLS flake: `testCrossOriginHostRedirectRefused` fails its first attempt (2026-12-05)

Fix: `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/LiveTLSTests.swift` (test-only).
Symptom first seen in `docs/research/apple-ci-audit-2026-12-04.md` §1.3; previously logged as
unfixed residual risk 3 in `docs/research/ci-flakes.md`.

## 1. Symptom

Watch lane of Apple Simulator CI run `47463980361` (`44da1fb14`), step *Run SmushCoreTests on
watchOS Simulator (minus URLProtocol-mock network classes)* — the run is green only because that
step carries `-retry-tests-on-failure -test-iterations 2`:

```
Test Case '-[SmushCoreTests.LiveTLSTests testCrossOriginHostRedirectRefused]' started (Iteration 1 of 2).
... xctest[7124:28185] [Default] PDTask <D01C3C09-...>.<1> finished with error [-1200]
    Error Domain=NSURLErrorDomain Code=-1200 "A TLS error caused the secure connection to fail."
    UserInfo={NSErrorFailingURLStringKey=https://127.0.0.1:49170/case/cross-origin-host/285314f0-.../api/v1/info,
              ..., _kCFStreamErrorDomainKey=3, _kCFStreamErrorCodeKey=-9816}
LiveTLSTests.swift:185: error: ... Expected APIClientError.httpError(statusCode: 302), got: Error Domain=NSURLErrorDomain Code=-1200 ...
Test Case '... testCrossOriginHostRedirectRefused]' failed (27.525 seconds).
Test Case '... testCrossOriginHostRedirectRefused]' started (Iteration 2 of 2).
Test Case '... testCrossOriginHostRedirectRefused]' passed (0.078 seconds).
```

Facts pulled from that log (`gh run view 47463980361 --log`) and the older occurrence
(`gh run view 47271029010 --log`, `docs/research/ci-flakes.md`):

| Observation | Value |
|---|---|
| Request start → URLSession error, first attempt (watch) | 01:56:23.089 → 01:56:49.532 = **26.4 s** |
| Same test, second occurrence (watch, run 47271029010) | **17.8 s**, same `-1200` / `_kCFStreamErrorCodeKey=-9816` |
| Retry of the same case, brand-new `APIClient` | **0.078 s**, passes |
| Same case in the iOS core step, same commit | 1.287 s, passes first attempt (no retry flags there) |
| Same case in the iOS core step, run 47271029010 | 6.350 s, passes first attempt |
| Same case in the macOS core step | 0.081 s, passes first attempt |
| Other 8 `LiveTLSTests` cases in the failing watch run | pass in 0.004–0.078 s |
| Sampled recent green simulator runs (`47472250541`, `47466288428`, `47461180656`, `47459991309`) | 0 recurrences |

So: the failure is confined to the **first TLS-using test of the test-host process**, it is
watchOS-lane-specific, and once the process has done one successful handshake the same client
class completes one in well under 100 ms.

## 2. What the test drives

`testCrossOriginHostRedirectRefused` pins listener A's SPKI, then calls
`APIClient.fetchServerInfo(baseURL: config.baseURL.appendingPathComponent("case/cross-origin-host/<nonce>"))`,
i.e. `GET https://127.0.0.1:<portA>/case/cross-origin-host/<nonce>/api/v1/info`.
`scripts/livetls` answers that with `302 Location: https://127.0.0.2:<portA>/evil-host/<nonce>`
(`handleCaseRedirect`, kind `cross-origin-host`); `APIClientDelegate.urlSession(_:task:willPerformHTTPRedirection:…)`
finds original and target origins different and calls `completionHandler(nil)`, so URLSession
completes with the 302 and `validateHTTP` raises `APIClientError.httpError(statusCode: 302)`.
The security property is "the client refuses a cross-host redirect"; nothing in it needs a
*second* connection, and `127.0.0.2` is deliberately not listening (a second line of defence).

## 3. Diagnosis

`_kCFStreamErrorDomainKey=3` is `kCFStreamErrorDomainSSL`, and `-9816` is `errSSLClosedNoNotify`
(peer closed the TLS session without a `close_notify` alert) — see Apple's *Secure Transport Result
Codes* / `Security/SecureTransport.h`. That is not a trust decision, not a timeout (`-1001`), and
not a hostname mismatch (`-9843`): the **connection to the pinned listener itself was torn down
underneath the handshake**.

The peer that does the tearing down is the local Go test server. `scripts/livetls/main.go` sets
`ReadHeaderTimeout: 5 * time.Second` on both `http.Server`s and no `tls.Config.HandshakeTimeout`.
Go derives its TLS handshake budget from that: `net/http`'s `Server.tlsHandshakeTimeout()` returns
"the minimum of any positive `ReadHeaderTimeout`, `ReadTimeout`, or `WriteTimeout`" (Go 1.27
`src/net/http/server.go`), sets read+write deadlines from it, and on expiry closes the connection
and logs `http: TLS handshake error from …: i/o timeout`. A client whose ClientHello has not been
fully read inside 5 s therefore gets a bare TCP close — exactly `errSSLClosedNoNotify` → `-1200`.

**Verified locally (Linux, Go 1.27.4, same `scripts/livetls` binary and the same leaf-cert config
the workflow generates).** Connect, stall before starting the handshake, then handshake:

| Client stall before ClientHello | Result |
|---|---|
| 0 s | handshake OK (TLSv1.3) |
| 3 s | handshake OK |
| 6.5 s | `SSLEOFError: UNEXPECTED_EOF_WHILE_READING`, server log: `http: TLS handshake error from 127.0.0.1:…: read tcp4 …: i/o timeout` |

So the server half of the mechanism is reproduced: **a first TLS handshake that takes the client
more than 5 s gets severed without `close_notify`**, and a TLS client reports that as
`NSURLError -1200` with SSL code `-9816`.

The client half (why the *first* handshake from a cold `xctest` process on a watchOS simulator
stalls 18–27 s while the same call afterwards takes 78 ms) is inferred from the timings, not
instrumented — Swift cannot run on this machine. First-touch costs in a freshly launched simulator
process are the usual suspects: the process' first `nw_connection`/CFNetwork session setup, the
network-policy/reachability daemon handshake and the first Security-framework TLS context. What is
supported by the evidence is only that the stall is **first-connection-only, process-wide** —
a brand-new `URLSession`/`APIClient` on iteration 2 completed in 78 ms, and the same case on the
macOS lane pays 81 ms.

Ruled out, with the evidence:

* **Listener not ready.** The workflow gates the step on `curl --cacert … /ready` and `/ping`
  against both listeners over TLS immediately before the tests (`.github/workflows/apple-simulator.yml`
  §"Start live TLS test server"), and the same server answered eight sibling cases microseconds later.
* **DNS / hostname.** Every URL in the lane is a numeric literal (`127.0.0.1`), the failing URL in
  the log is already numeric, and no name is resolved.
* **The cross-origin target being contacted.** Had URLSession followed the redirect to
  `127.0.0.2:<portA>`, the failure would be `-1004`/`-1003` (nothing listens there), the reported
  failing URL would be the final one, and the code would be `-9843` if it had reached certificate
  hostname evaluation. It reported the *original* URL with `-9816`.
* **Request/resource timeout.** Defaults are 60 s / 7 d; the failures landed at 26.4 s and 17.8 s.
* **Certificate validity or pinning.** Certs are generated with `-days 1` minutes earlier, the
  sibling tests pin and pass on the same leaf, and a pin failure surfaces as
  `APIClientError.untrustedServerCertificate`, not `-1200`.

## 4. Fix (test-only)

In `LiveTLSTests.swift`:

1. New helper `warmedPinnedClient(baseURL:pin:)`. It builds an `APIClient` on an explicit ephemeral
   configuration (`timeoutIntervalForRequest = 45 s`, `timeoutIntervalForResource = 180 s`,
   `waitsForConnectivity = false` — bounded and deliberate instead of URLSession's 60 s / 7 d
   defaults), pins `pin` for `baseURL`, and returns the client **only after one successful pinned
   `GET /api/v1/info`** has been observed, checking `protocolVersion == 1` and
   `serverId == "smush-live-tls"`.
2. That proof-of-round-trip is retried while a monotonic (`ContinuousClock`) 150 s budget lasts,
   sleeping 2 s between attempts. **Only** `NSURLErrorDomain` codes `-1001, -1003, -1004, -1005,
   -1006, -1009, -1020, -1200` are treated as cold-start transients. Any other error is rethrown
   unchanged, and exhausting the budget throws `TLSWarmUpFailed` with the attempt count and the last
   error, so the test still fails loudly — the helper cannot turn a broken TLS path into a pass.
3. Every case that needs a live pinned connection now obtains its client through the helper
   (`testMatchingPin…`, `testSameOriginRedirectIsFollowed`, `testCrossOriginPortRedirect…`,
   `testCrossOriginHostRedirectRefused`, `testHTTPDowngradeRedirect…`), and the two negative cases
   that assert a *client-side TLS decision* (`testMismatchedPinRejectedWithPinMismatchError`,
   `testPairingBootstrapRejectsPlatformUntrustedSelfSignedCert`) warm the process first with a
   correctly pinned request, because their expected error only exists once the handshake reaches
   the challenge callback. `testPlainHTTPToNonLoopbackHostRefused` is untouched: it never opens a
   socket.

Why this keeps the asserted security property intact:

* The refusal assertion is unchanged, including the expected `httpError(302)`, the per-test unique
  nonce, and the never-contacted `/journal?expect=0` checks in the sibling cases.
* The cross-host target is still `127.0.0.2` (a different host from the pinned origin, and still
  unlistened); nothing was rewritten to `127.0.0.1`, which would have made the case vacuous.
* The warm-up performs an honest pinned request and *requires* it to succeed with the right
  payload, so a pin-validation regression, a dead server or a broken redirect guard all still fail.
  Tolerance for transients exists only inside the warm-up, never around the assertion.
* Cost when nothing is wrong: one extra `GET /api/v1/info` per test (~1 ms warm). The journal paths
  the cases count (`/evil/…`, `/evil-host/…`, `/downgraded/…`) are unaffected; `/api/v1/info` is
  not asserted anywhere as a count.
* Warm-up state is per test rather than cached in shared process state on purpose: it keeps the file
  free of cross-test mutable state, and the evidence (78 ms for a fresh client on iteration 2) shows
  that re-warming a new session is cheap once the process is warm.

Deliberately **not** changed: the product code, `scripts/livetls`, and the workflow's retry flags.
The watch step keeps `-retry-tests-on-failure -test-iterations 2` for now; the 150 s warm-up budget
sits inside the lane's 300 s per-test execution allowance
(`-default-test-execution-time-allowance 300`).

## 5. Follow-ups (outside this change's file list)

1. **Done (worker `livetls-server-budget`).** `scripts/livetls` now gives the TLS handshake its own
   explicit 60 s budget instead of inheriting the 5 s one that `http.Server` derives from
   `ReadHeaderTimeout`. New `scripts/livetls/handshake.go` wraps each TLS listener in a
   `handshakeListener` that performs the handshake under a dedicated absolute deadline and then
   restores the net/http deadline state, so `ReadHeaderTimeout` (5 s), the unset `ReadTimeout` /
   `WriteTimeout` and the keep-alive idle bound are unchanged. The budget is
   `-tls-handshake-timeout` (default 60 s, validated to `(0, 5m]`), and a handshake that exceeds it
   is still severed — with a `http: TLS handshake error from …: … (handshake budget 1m0s)` line on
   the server's stderr. Verified locally (Linux, Go 1.27.4, workflow-style self-signed leaf):
   ClientHello stalls of 0 s / 3 s / 6.5 s / 30 s all complete the handshake, a 65 s stall gets
   `EOF` plus that log line, and a *post*-handshake 7 s header stall is still severed by the
   unchanged 5 s `ReadHeaderTimeout`. Regression tests: `TestHandshakeStallWithinBudgetSucceeds`,
   `TestHandshakeStallBeyondBudgetSevered`, `TestReadHeaderTimeoutStillSeversStalledRequest`,
   `TestFlagSeversStalledHandshake`, `TestFlagRejectsOutOfRangeHandshakeTimeout`.
   Note for future readers: `tls.Config.HandshakeTimeout` (the shape proposed above) does **not**
   exist in Go 1.27's `crypto/tls`, and `net/http` only runs its own handshake when the accepted
   conn exposes `HandshakeContext` — so `handshakeConn` withholds that method (and `ConnectionState`)
   to stay in control of the deadline. A side effect is that `r.TLS` is nil in this test server's
   handler (nothing reads it) and the `http: TLS handshake error from` line is logged by
   `handshake.go` rather than by `net/http`. The servers advertise no ALPN protocols, so both before
   and after this change the lanes speak HTTP/1.1 over TLS.
2. **Done (workers `livetls-server-budget`, then `apple-core-tls-dump`).**
   `.github/workflows/apple-simulator.yml` now has an `if: failure()` step named *Dump live TLS
   server log on failure* in both the `ios` and the `watch` lane, placed after the core-test step
   and before the teardown step that deletes `$tls_dir`. `.github/workflows/apple-core-macos.yml`
   now has the equivalent step: it sits right after *Run SmushCoreTests on macOS host* and before
   *Stop live TLS test server and remove throwaway certs*, reads that workflow's own
   `${SMUSH_TLS_DIR:-$RUNNER_TEMP/livetls}` (the dir *Start live TLS test server* creates and
   exports), and `cat`s `server.log` plus the server pid's liveness inside an `::group::`. Both
   dumps add no permissions and leave the pinned actions untouched; `bash scripts/actionlint.sh`
   is clean.
3. `docs/research/ci-flakes.md` residual risk 3: superseded by this change; its
   "server-side keep-alive" suggestion is not needed — the client-side warm-up subsumes it.
4. Re-check the Apple Simulator CI warnings report (`Report retried (flaky) UI tests`) after a few
   main runs; if `LiveTLSTests/testCrossOriginHostRedirectRefused` stops appearing, consider whether
   the watch core step still needs its retry flags, so the next flake is not masked again.

## 6. Verification status

* Verified here: the server-side 5 s severing and its "no close_notify" signature (local
  `scripts/livetls` binary + a stalled-ClientHello socket test), the CI log facts in §1, and Go's
  handshake-budget rule in the local Go 1.27 sources.
* **Not verified: the Swift change itself.** There is no Swift toolchain, no macOS SDK and no
  simulator on this machine, so `LiveTLSTests.swift` has not been compiled or run — the next Apple
  Simulator lane is the first execution. It was written conservatively: no `try`/`await` inside
  XCTAssert autoclosures (results are bound to `let` first), Foundation error handling mirroring the
  existing `ServerCapabilityClient.mapURLError` pattern, and `Duration`/`ContinuousClock`/
  `Task.sleep(for:)`, all inside the package's watchOS 10 / iOS 17 / macOS 14 floors.
