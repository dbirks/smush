# Live TLS, SPKI pinning and redirect tests on the watchOS simulator

Research notes for `docs/reviews/rereview-4.md` **NATIVE-002** (Apple half). Written by the
`research-watchos-tls` worker; this file is the only artifact — no code was changed.

Everything below marked **(verified)** was read from an Apple doc / a project source in this repo.
Everything marked **(needs CI proof)** is a research conclusion that must be confirmed by running the
proposed job once on a macOS runner — I could not run Xcode here (this worker runs on Linux, no
`xcodebuild`, no simulator).

## 0. What we are trying to replace

* `clients/apple/Packages/SmushCore/Sources/SmushCore/APIClient.swift` enforces two things in
  `APIClientDelegate`: SPKI pinning via `urlSession(_:task:didReceive:completionHandler:)` →
  `APIClientState.evaluateServerTrust` (`CertificateSPKI` = SHA-256 over the DER
  `SubjectPublicKeyInfo`, pin format `sha256:<base64>`), and cross-origin / non-HTTPS redirect refusal
  via `urlSession(_:task:willPerformHTTPRedirection:newRequest:completionHandler:)`
  (`isSameOrigin` compares scheme (must be `https`), lowercased host and effective port).
* The seven test classes skipped on watchOS in
  `.github/workflows/apple-simulator.yml:120-140` (`DebugSessionClientTests`, `OutboxTests`,
  `OutboxReplayContractTests`, `SecurityHardeningTests`, `SyncAndMockServerTests`,
  `DPoPRecoveryTests`, `OutboxLostResponseTests`) all drive `URLSession` through a `URLProtocol`
  mock. watchOS does not route `URLSession` traffic through custom `URLProtocol` subclasses
  (<https://developer.apple.com/documentation/foundation/urlprotocol>), so those requests hit real
  DNS and die with "hostname could not be found".
* The consequence: **the two security-critical delegate paths are never executed against a real TLS
  handshake on watchOS**, and are only executed against a fake transport on iOS.

## 1. Can a watchOS simulator test reach a TLS server listening on the Mac host?

**Yes — with loopback caveats, and no special entitlements.**

* A Simulator device is native code running in the host's kernel with the host's network stack, not a
  VM with its own NAT (WWDC19 "Getting the Most Out of Simulator",
  <https://developer.apple.com/videos/play/wwdc2019/418/>; WWDC20 "Become a Simulator expert",
  <https://developer.apple.com/videos/play/wwdc2020/10647/>). For iOS this has been the documented
  behaviour for a decade (<https://stackoverflow.com/questions/6077888/how-do-i-access-the-host-machine-itself-from-the-iphone-simulator>).
  Real-world watchOS tooling relies on exactly this: the Metro/Expo watch template fetches its dev
  bundle from `http://127.0.0.1:8081` because "the watchOS Simulator … shares the Mac's loopback"
  (<https://appsent-co.github.io/react-native-watchos/expo-plugin>).
* In-repo corroboration: the workflow comment says the URLProtocol-mocked requests "go to real DNS and
  fail with 'hostname could not be found'" on watchOS — i.e. the watch sim really does perform live
  name resolution and live connections; it is not network-isolated.
* Apple's own Foundation CI tests URLSession against a loopback HTTP server
  (<https://github.com/swiftlang/swift-corelibs-foundation/pull/613>).
* **Use `127.0.0.1` (or a `127.0.0.x` alias), not `localhost`.** `localhost` may resolve to `::1`;
  an IPv4-only listener then fails intermittently. (iOS/Android localhost-IPv6 is a common
  postmortem; binding an explicit IPv4 literal removes the class of bug.) A dual-stack listener is
  fine, but the test URL should be the literal IP — Apple explicitly warns that an exception written
  for a DNS name does not apply to a connection made by IP address and vice versa
  (<https://developer.apple.com/documentation/bundleresources/information-property-list/nsapptransportsecurity/nsexceptiondomains>).
* **Entitlements:** none needed in our case. Simulator processes run unsandboxed (`CODE_SIGNING_ALLOWED=NO`
  already works for the whole suite) and an app-hosted XCTest bundle runs inside the app process, so no
  incoming-connection entitlement is involved — the server lives outside the sim, in the CI job.
  (An in-test server would need outbound/inbound listening; that works on the Simulator — TN3135 notes
  the Simulator does **not** enforce the watchOS low-level networking bans,
  <https://developer.apple.com/documentation/technotes/tn3135-low-level-networking-on-watchos>.)
* **ATS** — App Transport Security applies in the Simulator exactly as on device
  (<https://developer.apple.com/documentation/foundation/performing-manual-server-trust-authentication>):
  * We connect with **HTTPS**, so `NSAllowsArbitraryLoads` stays `false` (both
    `clients/apple/Watch/Info.plist:38-42` and `Phone/Info.plist:37-41` already say so).
  * ATS's TLS/cipher requirements are satisfied by a TLS 1.2/1.3 server offering ECDHE cipher suites;
    use an **ECDSA P-256 leaf** so forward secrecy is unconditional.
  * Since iOS 17 / macOS 14 ATS restricts connections to raw IP addresses by default; set
    `NSAllowsLocalNetworking = YES` in the host app's `NSAppTransportSecurity` dict as a "declaration of
    intent" (Apple's own wording), and/or add `127.0.0.1` / `127.0.0.2` keys under `NSExceptionDomains`
    with `NSExceptionAllowsInsecureHTTPLoads = NO` + `NSExceptionMinimumTLSVersion = TLSv1.2` to make
    the intent explicit and future-proof. Note the exception-domain key must not include a port
    (<https://developer.apple.com/documentation/bundleresources/information-property-list/nsapptransportsecurity/nsallowslocalnetworking>).
    **(needs CI proof)** whether anything is needed at all, since a delegate-accepted server trust on an
    HTTPS connection is normally enough — verify by running the first draft with no plist change.
  * A self-signed leaf will always fail *platform* trust (`SecTrustEvaluateWithError`). That is fine for
    the **pinned** path, because `evaluateServerTrust` returns `.allow` → `.useCredential` before the
    system is consulted. It is **not** fine for the **TOFU bootstrap** path, which deliberately requires
    platform trust (`APIClient.swift:809-818` → `defaultPlatformTrustEvaluator`,
    `APIClient.swift:1060-1066`). For bootstrap tests, issue the leaf from a throwaway CA and add the CA
    root to the booted sim's trust store: `xcrun simctl keychain "$UDID" add-root-cert ca.pem`
    (WWDC20 10647 shows the command; QA1948 describes the watchOS-simulator root-store story,
    <https://developer.apple.com/library/archive/qa/qa1948/_index.html> — note that QA1948 is from 2017
    and still claims the watch sim routes via the paired iPhone sim, so treat the watch half of it as
    **(needs CI proof)**). A negative bootstrap test (untrusted leaf must be refused) needs no install
    at all and is the higher-value test.
* **Real Apple Watch is a different world and must stay out of scope.** On device, URLSession works
  (proxied via the paired iPhone or Wi-Fi/cellular), but localhost is meaningless, BSD sockets never
  work, and low-level networking (Network.framework, `URLSessionStreamTask`,
  `URLSessionWebSocketTask`) is blocked outside audio/VoIP/DeviceDiscoveryUI exemptions (TN3135; watchOS
  6–8 allowed it by bug, fixed in watchOS 9,
  <https://stackoverflow.com/questions/73701835/socket-connection-doesnt-work-on-watchos-9>). So: the
  live tests are **simulator-only**, and the docs must keep saying that (TN3135 explicitly tells you to
  still test networking on a real watch).
* **Structural note about how our watch tests run** **(verified in repo)**: there is no watchOS test
  bundle. `clients/apple/project.yml` declares `SmushCoreTests` as `platform: iOS`, and the watch step
  runs `xcodebuild test -scheme SmushCore -only-testing:SmushCoreTests` against
  `platform=watchOS Simulator`, i.e. Xcode injects the iOS-shaped bundle into the running `SmushWatch`
  app process. Whatever we add inherits the *watch app's* ATS Info.plist and runs with the app's
  permissions — no new target is required.

## 2. Local TLS server inside the GitHub Actions macOS job

Requirements our tests impose: HTTPS only; at least **two distinct origins** (for the cross-origin
redirect refusal) and ideally **two different keys** (for pin mismatch); deterministic 301/302/307/308
responses; a "was this path ever requested?" endpoint so a test can prove the client never followed a
refused redirect; no external network.

| Option | Verdict |
| --- | --- |
| **Small Go program in this repo, `go run` / built by the job** (recommended) | Repo is already Go (`go.mod`, `go 1.27`); `net/http` gives `http.Server` with TLS, `OnVerifyCertificate`/`GetCertificate` for per-listener certs, and `http.Redirect*`. Same binary could later serve Android emulator tests and `smush ui` evidence. Zero new runner deps. Keep it under `cmd/smush-tls-test-server/` (or `clients/apple/testdata/tlsserver/`) so it is obviously test-only. |
| Python 3 `http.server` + `ssl.wrap_socket` one-file server | macOS runners ship a CommandLineTools `python3` (the workflow already uses it to pick simulators). Works, but CPython on macOS is linked against LibreSSL, keep-alive/handshake behaviour is slower and flakier, and every extra behaviour (per-origin certs, request journal) is hand-rolled. Acceptable fallback. |
| Node/`tls` module | Doable, but the Apple workflow deliberately has no pnpm step; adds cold-start cost. |
| In-test `NWListener` + `SecItemAdd`-imported identity, cert generated inside the test | Attractive (self-contained, no orchestration) and works on the Simulator (TN3135: sim never blocks low-level networking) — but it would be *blocked on a real watch*, which is exactly the asymmetry TN3135 warns about, and it puts test-only TLS plumbing next to production code. Keep as plan B if the out-of-process server hits runner friction. |
| Prebuilt MITM proxy (mitmproxy, Charles, Proxyman) | Overkill: they change the cert chain per connection, which muddies an SPKI test, and add CI dependencies. |

**Certificate + pin generation in the job** (throwaway, job-scoped; private keys never committed):

```sh
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
  -keyout leaf-$ORIGIN.key -out leaf-$ORIGIN.crt -days 1 -subj "/CN=smush-test" \
  -addext "subjectAltName=IP:127.0.0.1,IP:127.0.0.2"
pin="sha256:$(openssl x509 -in leaf-$ORIGIN.crt -pubkey -noout \
        | openssl pkey -pubin -outform der \
        | openssl dgst -sha256 -binary | openssl base64)"
```

That is the RFC 7469 / HPKP computation and it matches `CertificateSPKI.digest(for:)` byte-for-byte
because Smush extracts the DER `SubjectPublicKeyInfo` itself from `SecCertificateCopyData` rather than
going through `SecKeyCopyExternalRepresentation` (which is key-type dependent) — **(verified)** by
reading `extractSPKIDER` at `APIClient.swift:590-620`. **Pin the leaf SPKI, not the CA SPKI**, since
`evaluateServerTrust` compares `chain.first`.

### How the test learns the port and the pin

| Mechanism | Works on our watch step? | Notes |
| --- | --- | --- |
| **`TEST_RUNNER_*` build-env prefix** (recommended) | Yes | Since Xcode 13, `xcodebuild test` forwards any `TEST_RUNNER_FOO=bar` from its own environment to the XCTest runner process with the prefix stripped (Xcode 13 release notes, quoted in <https://stackoverflow.com/questions/40722756/passing-arguments-to-ios-tests-with-xcodebuild>; used in CI by maestro <https://github.com/mobile-dev-inc/maestro/pull/1150> and the AutoMobile watch spike; WWDC22 10647/110361 describes the same for Xcode Cloud). Our bundle is app-hosted and in-process, so the app process *is* the runner process and `ProcessInfo.processInfo.environment` sees it. Caveat: in an **XCUITest** target the variable reaches the runner but not the app-under-test (that needs `XCUIApplication.launchEnvironment`) — irrelevant for `SmushCoreTests`, relevant if we ever move this into `SmushWatchUITests`. |
| File written into the built test bundle / app resources | Yes | A simulator process reads `Bundle(for: …)`/`Bundle.main` paths, and those resolve to directories on the Mac host, so a file baked into the bundle is readable. Requires the server to be started **before** the build step and the generated file to be inside a folder Xcode copies (a `.xcassets`-free plain folder, like the existing `Resources/hello.js` handling in `project.yml:104-107`). Stale-build risk if the job reuses DerivedData. |
| Arbitrary build setting on the `xcodebuild` line, e.g. `SMUSH_TEST_PORT=$PORT` | Fragile | Build settings only reach the app if they are interpolated into a generated Info.plist (`INFOPLIST_KEY_*` / `GENERATE_INFOPLIST_FILE=YES`); `SmushWatch` deliberately sets `GENERATE_INFOPLIST_FILE: NO`, so this needs a plist change and is less direct than `TEST_RUNNER_`. |
| `ProcessInfo.processInfo.arguments` | No | `-test-arg`-style injection isn't available for the app-hosted runner via `xcodebuild`. |
| `.xctestrun` / test-plan environment variables | Yes but heavy | Works (`xcodebuild test-without-building -test-run-file …`), yet we'd have to hand-maintain an xctestrun or regenerate a `.xctestplan` per run. |
| **Descriptor file on the host, path passed via `TEST_RUNNER_SMUSH_TLS_DESCRIPTOR`** (recommended payload) | Yes | One env var, stable shape: JSON `{baseURL, originBURL, pin, pinB, caFingerprint}`. Avoids cramming a 34-char pin + port into build settings and lets the test skip cleanly when absent. Safe because the runner is unsandboxed; no repo content or secret is read from an untrusted path. |

**Ordering constraint:** start the server before `xcodebuild test`, stop it in an `if: always()` step
(`kill $pid`); bind to `127.0.0.1` only, or at least treat the listener as untrusted; pick the port in
9000–9999 from the job, not from a fixed value, to avoid colliding with another runner process; fail
the job if the server is not accepting connections before xcodebuild starts (curl `--cacert`).

## 3. `URLSessionDelegate` server-trust APIs on watchOS: any differences from iOS?

* **No availability gap.** `urlSession(_:didReceive:completionHandler:)` (session level),
  `urlSession(_:task:didReceive:completionHandler:)` (task level), and
  `urlSession(_:task:willPerformHTTPRedirection:newRequest:completionHandler:)` are all documented
  `watchOS 2.0+` (iOS 7+), i.e. far below our `watchOS 10.0` deployment target
  (<https://developer.apple.com/documentation/foundation/urlsessiondelegate/urlsession(_:didreceive:completionhandler:)>,
  <https://developer.apple.com/documentation/foundation/urlsessiontaskdelegate/urlsession(_:task:willperformhttpredirection:newrequest:completionhandler:>)
  **(verified)**). The Security APIs Smush uses (`SecTrustCopyCertificateChain` watchOS 9+,
  `SecTrustEvaluateWithError` watchOS 5+, `SecCertificateCopyData` watchOS 2+) are also fine;
  `SecTrustCopyCertificateChain` is the modern replacement for the deprecated
  `SecTrustGetCertificateCount`/`SecTrustGetCertificateAtIndex`
  (<https://developer.apple.com/documentation/security/certificate-key-and-trust-services>).
* **Same challenge order and semantics** as iOS for default/ephemeral sessions: TLS challenge first,
  then redirect callback for each hop; the redirect callback is *not* called for background sessions
  (documented in the link above) — our client uses a plain configuration
  (`APIClient.swift:1057`), so both hooks fire.
* **Two watchOS-specific gotchas that matter for the test design:**
  1. `URLProtocol` registration is not honoured (the reason the current classes are skipped); so a live
     server is the *only* way to exercise these paths on watch.
  2. watchOS URLSession has its own history of behaviour changes that iOS did not share (watchOS 6
     silently dropped requests that worked on watchOS 5,
     <https://stackoverflow.com/questions/56843668/urlsession-stopped-working-on-watchos-6-did-something-change-from-os-5>;
     watchOS 2 failed mutual TLS where iOS succeeded,
     <https://stackoverflow.com/questions/35568750/two-way-ssl-failed-on-watchos-2-1-but-same-code-works-on-ios-9-1>).
     Both were *device* reports, but they are why a "same code, both platforms" live test has real value.
* **`performDefaultHandling` on an untrusted self-signed leaf** yields `NSURLErrorDomain -1200`
  (bad certificate) rather than a redirect refusal, so the two failure modes must be asserted by error
  code, not just by "it failed".

## 4. Recommended design for Smush

### 4.1 Workflow (`.github/workflows/apple-simulator.yml`, new steps after simulator discovery)

```
- name: Preboot watch simulator            # xcrun simctl boot "$WATCH_SIM_UDID" || true; bootstatus -b
- name: Build TLS test server              # go build -o build/smush-tls-test-server ./cmd/smush-tls-test-server
- name: Generate throwaway certs           # openssl: leaf A (127.0.0.1), leaf B (127.0.0.2), rotated leaf A2
                                           # compute pins, write $RUNNER_TEMP/smush-tls.json
- name: Start TLS test server              # build/smush-tls-test-server -descriptor "$RUNNER_TEMP/smush-tls.json" &
                                           # echo $! > /tmp/tlsserver.pid; curl --cacert leafA.crt …/ready
- name: Run SmushCoreTLSTests on watchOS   # TEST_RUNNER_SMUSH_TLS_DESCRIPTOR="$RUNNER_TEMP/smush-tls.json" \
                                           #   xcodebuild test -scheme SmushCore -only-testing:SmushCoreTests/LiveTLSTests …
- name: Stop TLS test server               # if: always(); kill "$(cat /tmp/tlsserver.pid)"
```

Then run the same `-only-testing:SmushCoreTests/LiveTLSTests` selection for iOS with
`TEST_RUNNER_SMUSH_TLS_DESCRIPTOR`, and **remove `SecurityHardeningTests` from the watch skip list only
if** the live suite replaces its guarantees (otherwise keep it and note the gap). The descriptor path
means one env var and no rebuild-time coupling; the server must be started before xcodebuild and killed
in an `always()` step so the runner does not leak a listener.

### 4.2 Test class sketch (`clients/apple/Packages/SmushCore/Tests/SmushCoreTests/LiveTLSTests.swift`)

```swift
private struct TLSDcriptor: Decodable { let baseURL: URL; let foreignURL: URL
                                       let pin: String; let rotatedPin: String }
// read ProcessInfo.processInfo.environment["SMUSH_TLS_DESCRIPTOR"]; throw XCTSkip("…") when absent,
// so local `xcodebuild test -only-testing:SmushCoreTests` runs and Linux/other jobs stay green.

func testTLSHandshakeSucceedsWithMatchingLeafSPKIPin()          // GET /ping → 200, body echoed
func testPinMismatchFailsWithUntrustedServerCertificate()       // pin = rotatedPin →
                                                                // APIClientError.untrustedServerCertificate,
                                                                // never -1200 (proves our delegate decided)
func testSameOriginRedirectIsFollowed()                         // /same-origin-302 → /ping, method+query kept
func testCrossOriginIPRedirectIsRefusedAndNeverContacted()      // Location: https://127.0.0.2:PORT/evil
                                                                // assert /evil was never requested (server journal)
func testCrossOriginPortRedirectIsRefused()                     // same IP, other port
func testHTTPDowngradeRedirectIsRefused()                       // Location: http://127.0.0.1:PORT/ping
func testBootstrapRejectsPlatformUntrustedLeaf()                // no pin, TOFU mode, self-signed leaf → reject
func testBootstrapAcceptsPlatformTrustedLeafAndRecordsPin()      // needs CA root in sim keychain; gate on env flag
```

Reuse the existing fixtures style (`t`-free XCTest, synthetic tokens). Give each test a unique
nonce path so the server journal assertion is race-free with the class's other tests running in
parallel (`Swift Testing`-style parallelization is not enabled in this suite; XCTest runs methods of a
class serially by default).

### 4.3 Risks and open questions

1. **Nothing here is CI-proven yet** — this worker had no macOS/Xcode. Land it as a draft PR that only
   touches the workflow + a new test file, and read the first run's xcresult before deleting skips.
2. **ATS on IP literals post-iOS 17** may refuse before the delegate is consulted. Mitigation:
   `NSAllowsLocalNetworking` and/or explicit `NSExceptionDomains` entries for `127.0.0.1`/`127.0.0.2` in
   `Watch/Info.plist` + `Phone/Info.plist`. Worst case, fall back to a `/etc/hosts`-style unqualified
   name — but unqualified names need `NSAllowsLocalNetworking` too, so IP literals are the cleaner path.
3. **`simctl keychain add-root-cert` on a watchOS runtime** is likely supported (WWDC20 shows the
   command for simulators generally) but unverified for watch; if it fails, drop the one
   positive-bootstrap test and keep the negative one (which needs no trust store change).
4. **Flake surface**: cold-sim boot inside xcodebuild already forced us to pre-boot for iPhone UI tests
   (workflow comment at `apple-simulator.yml:154-156`); do the same for the watch TLS step. Port
   collisions on shared runners → random port from the job, refuse to start if occupied. macOS
   application-firewall prompts are off by default on GH runners, but a shared/self-hosted runner
   would need it pre-approved.
5. **Second origin choice.** `127.0.0.2` is on the loopback netmask but is a *different ATS exception
   domain and a different `originKey`*, which is exactly the semantics `isSameOrigin` implements. If a
   runner ever refuses the alias, bind the same server on two ports instead and test the port case only.
6. **Scope honesty.** This closes the Apple half of NATIVE-002 (live TLS + redirect coverage on Phone
   and Watch). It does nothing for the Android half (pairing flow still saves no pin —
   `MainActivity.kt` `Pairing()` and `HostRepository.defaultDeps`), and it does not prove anything about
   a real watch's network path; keep the TN3135 device-test note in `docs/STATUS.md` evidence.
7. **Do not commit private keys.** Certs and keys are generated per job in `RUNNER_TEMP`. A static
   testdata key is tempting for reproducibility but a committed key + fixed pin invites copy-paste into
   production configuration; generating in the job also exercises the pin-extraction tooling our pairing
   flow depends on.

## Sources

1. TN3135: Low-level networking on watchOS — <https://developer.apple.com/documentation/technotes/tn3135-low-level-networking-on-watchos>
2. QA1948: HTTPS and Test Servers — <https://developer.apple.com/library/archive/qa/qa1948/_index.html>
3. Performing manual server trust authentication — <https://developer.apple.com/documentation/foundation/performing-manual-server-trust-authentication>
4. `URLSessionDelegate.urlSession(_:didReceive:completionHandler:)` (watchOS 2+) — <https://developer.apple.com/documentation/foundation/urlsessiondelegate/urlsession(_:didreceive:completionhandler:)>
5. `URLSessionTaskDelegate.urlSession(_:task:willPerformHTTPRedirection:…)` (watchOS 2+) — <https://developer.apple.com/documentation/foundation/urlsessiontaskdelegate/urlsession(_:task:willperformhttpredirection:newrequest:completionhandler:)>
6. `NSAppTransportSecurity` / `NSAllowsLocalNetworking` / `NSExceptionDomains` — <https://developer.apple.com/documentation/bundleresources/information-property-list/nsapptransportsecurity/nsallowslocalnetworking>, <https://developer.apple.com/documentation/bundleresources/information-property-list/nsapptransportsecurity/nsexceptiondomains>
7. `URLProtocol` (why the watch mock tests are skipped) — <https://developer.apple.com/documentation/foundation/urlprotocol>
8. WWDC19 418 "Getting the Most Out of Simulator" / WWDC20 10647 "Become a Simulator expert" (sim = host kernel + network; `simctl keychain add-root-cert`) — <https://developer.apple.com/videos/play/wwdc2019/418/>, <https://developer.apple.com/videos/play/wwdc2020/10647/>
9. WWDC22 110361 "Author fast and reliable tests for Xcode Cloud" (`TEST_RUNNER_` env prefix) — <https://developer.apple.com/videos/play/wwdc2022/110361/>
10. Xcode 13 `TEST_RUNNER_` behaviour, quoted + used in CI — <https://stackoverflow.com/questions/40722756/passing-arguments-to-ios-tests-with-xcodebuild>, <https://github.com/mobile-dev-inc/maestro/pull/1150>, <https://heyjaycodes.com/posts/2026-10-07-check-ai-ui-changes-without-running-the-app/>
11. AutoMobile watchOS XCUITest spike (watch-sim test process ↔ host loopback `NWListener`; `TEST_RUNNER_` delivery) — <https://kaeawc.github.io/auto-mobile/how-it-works/plat/watchos/xcuitest-spike/>
12. react-native-watchos / Expo plugin: watch Simulator shares the Mac's loopback, `http://127.0.0.1:8081` + `NSAllowsLocalNetworking` — <https://appsent-co.github.io/react-native-watchos/expo-plugin>
13. Host-machine networking from a simulator (iOS) — <https://stackoverflow.com/questions/6077888/how-do-i-access-the-host-machine-itself-from-the-iphone-simulator>
14. swift-corelibs-foundation PR 613 "Loopback tests for URLSession" — <https://github.com/swiftlang/swift-corelibs-foundation/pull/613/files>
15. db-in/LocalServer (in-process stub HTTPS server used on iOS **and watchOS** by third parties) — <https://github.com/db-in/LocalServer>
16. watchOS networking regressions: watchOS 6 URLSession — <https://stackoverflow.com/questions/56843668/urlsession-stopped-working-on-watchos-6-did-something-change-from-os-5>; watchOS 9 low-level ban — <https://stackoverflow.com/questions/73701835/socket-connection-doesnt-work-on-watchos-9>; watchOS 2 mutual TLS — <https://stackoverflow.com/questions/35568750/two-way-ssl-failed-on-watchos-2-1-but-same-code-works-on-ios-9-1>
17. simctl keychain add-root-cert usage — <https://fig.io/manual/simctl/keychain/add-root-cert>, <https://mikolajwilczek.dev/blog/add-root-cert-ios-simulator/>
18. In-repo: `clients/apple/Packages/SmushCore/Sources/SmushCore/APIClient.swift`, `clients/apple/project.yml`, `clients/apple/{Watch,Phone}/Info.plist`, `.github/workflows/apple-simulator.yml`, `docs/reviews/rereview-4.md`
