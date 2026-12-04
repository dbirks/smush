# Release checklist audit 2 — is `docs/RELEASE-CHECKLIST.md` still accurate at HEAD?

Audited: `docs/RELEASE-CHECKLIST.md` (911 lines) against HEAD `3bbd619` (the tree moved from
`af91683` to `3bbd619` during the audit; both are post-`543704d`). Read-only pass — this file is the
only thing written. All line numbers below are `file:line` at HEAD, and CI run IDs come from
`gh run view … --json name,headSha,status,conclusion,jobs` on `github.com/dbirks/smush`.

Note on method: `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift`,
`AppInstance.swift`, `SyncService.swift` and `docs/{STATUS,TEST-MATRIX,THREAT-MODEL}.md` are dirty in
this shared worktree (another worker's uncommitted edits). Every Swift/STATUS/THREAT-MODEL line check
in this audit was re-run against `git show HEAD:<path>`, not the working copy. For example
`CapabilityBroker.swift:1495` (`"source": .string("typed")`) and `:1768` (`outbox.sqlite`) look wrong
in the dirty tree and are **correct at HEAD** — they are not findings.

## Verdict

The file is still usable as the owner procedure: every script, Makefile target, workflow/job/step name,
artifact name, env var, CLI subcommand/flag, scheme, bundle id, Gradle task and API route it names
exists at HEAD, and the hardware/signing scoping claim holds. What has gone stale is (a) the recorded
CI "newest green" run IDs — the snapshot is only ~16 h old (both runs are 2026-12-04) but HEAD is
**295 commits** later (`git rev-list --count 543704d..HEAD`), so several of its "still outstanding"
clauses are now false, (b) the Apple workflow's watchOS skip list and ad-hoc-signature step count,
(c) both path-filter sentences, (d) one `M0-004` status claim, (e) one §6 claim about
`OutboxServerRestartTest` that a later fix commit invalidated, and (f) nine drifted `file:line`
citations. Nothing stale weakens a gate; two of them (items 2 and 3 below) would make an owner
*understate* what CI executes.

## A. Verified accurate (no change needed)

**Workflows** (`Linux core`, `Android`, `Apple Simulator CI`, `Security`, `OCI integration`): all five
exist with those `name:` values; job display names `verify (linux/amd64)`,
`standalone scaffold (AC-25)`, `e2e preview (AC-01)`, `console assets`,
`binary ${{ matrix.goos }}/${{ matrix.goarch }}` (linux/amd64, linux/arm64, darwin/amd64,
darwin/arm64, windows/amd64 — `linux-core.yml:291-301`), `agent workflow (AC-18)`, `build`, `emulator`,
`apple-simulators`, `secret scan (full history)`, `Go vulnerability scan`, `pnpm advisory audit`,
`license audit + SBOM`, `oci` all match. Artifacts `conformance-linux`,
`linux-core-failure-<attempt>` (`if: failure()`), `e2e-preview-screenshots-<attempt>`, `web-dist`,
`smush-<os>-<arch>` + `out/SHA256SUMS.txt` (`linux-core.yml:336-349`), `agent-workflow-evidence-<attempt>`
(`if: failure()`), `android-build-reports`, `android-instrumentation-reports`,
`conformance-android-build`, `conformance-android-emulator`, `apple-simulator-results`,
`conformance-apple`, `sbom` (`dist/sbom.json`, `dist/license-audit.json`) all match. The read-only /
pinned-claims hold: every `uses:` is a 40-hex SHA with a tag comment (zero unpinned), every workflow
declares `permissions: contents: read`, no workflow references `secrets.`, the only uploads are
`actions/upload-artifact`, and `scripts/check-workflows.mjs` (the `workflows` step of `verify`) enforces
exactly that. `macos-26`, Xcode `26.6` (`apple-simulator.yml:41`), pinned XcodeGen 2.49.0 with sha256
(`:50-73`), emulator KVM + `api-level: 35`, `arch: x86_64`,
`./clients/android/scripts/ci-emulator-test.sh` (`android.yml:100-118`), `platforms;android-37.1`,
`build-tools;37.0.0`, `ndk;30.0.16248370`, `cmake;4.1.2`, Java 21 (`android.yml:28-34`), gitleaks
`v8.30.1` + sha256, govulncheck `v1.10.0` (`security.yml:69` = `make vuln`), `pnpm audit --prod
--audit-level high`, `node scripts/license-audit.mjs --require-engine-source` / `--sbom dist/sbom.json`
/ `--json > dist/license-audit.json` (`security.yml:131-140`), and the `oci` job's `BLOCKED`+fail path
(`oci-integration.yml:30-35`) are all as described.

**Makefile / scripts / env**: `verify`→`scripts/verify.sh` (`exports CGO_ENABLED=0`, `set -uo pipefail`,
first failing step exits 1) and its cited step order `scripts/verify.sh:131-153` is exact, including
`SKIP_SMOKE=1`, `ONLY_STEPS` and the `regen-*-fixture.sh --check` fixture steps. `e2e-preview`,
`test-go` (vet/test/race-when-cc), `test-ts` (build/typecheck/lint/test/sdk:check), `test-engine`,
`test-android` (`:core:test :app:assembleDebug`), `test-apple` (Darwin-only, `BLOCKED` on no simulator,
never build-only), `test-oci`, `vuln`, `secret-scan`, `license-audit`, `build`, `web`, `clean` and
`help` all match. `E2E_INBOX_CAPTURE` / `E2E_OUT` (`scripts/e2e-preview.sh:12-23`), `SCAN_TREE=head`
(`scripts/secret-scan.sh:4,16-20`), `SMUSH_TESTSERVER_DESCRIPTOR` and the `test-standalone-scaffold.sh`
/ `test-agent-workflow.sh` (`EV=$REPO/.work-agent-workflow`, line 434) references check out.
`node scripts/conformance-report.mjs` exit codes were reproduced: required-runtime-not-run →
`exit=1`, bad flag → `exit=2`; its flags (`--cases/--mock/--preview/--go/--android/--apple/--require/
--out/--partial/--json-out`) all exist, `mock`/`preview` are the non-native classes, and
`fixtures/conformance/cases.json`, `docs/CONFORMANCE.md` exist.

**Apple**: `clients/apple/project.yml` bundles `dev.smush.local.watch` (:75) and `dev.smush.local.phone`
(:140), `bundleIdPrefix: dev.smush.local`, base `CODE_SIGNING_ALLOWED: NO` (:11), and schemes
`SmushWatch`, `SmushPhone`, `SmushCoreTests`, `SmushWatchUITests`, `SmushPhoneUITests` (schemes at
:88, :150, :173, :188, :203) — so §1's `xcodegen generate`, `-scheme SmushPhone` / `SmushWatch`,
`make test-apple` and `-showdestinations` commands are the right shapes. `clients/apple/scripts/sync-engine.sh`
exists, both plists set `NSAllowsArbitraryLoads=false`, and the §4 claim "no complication" is true:
`grep -rl 'WidgetKit\|WidgetExtension' clients/apple` prints nothing.
`HostShellView.swift:951-952 / 1010-1011 / 1448 / 1523-1525 / 1573-1587 / 1722-1730 / 1981-2018 /
1545-1553,1753-1766 / 2137 / 2202-2217 / 2221-2237 / 476-492`, `DebugSessionClient.swift:87-135`
(198×242 / 390×844 @2× → 396×484 / 780×1688, 1.45 MB envelope limit at :89),
`DebugSessionClient.swift:484-503,512-513,536-543`, `CapabilityBroker.swift:46-54,1388,1495,1768,2037-2046,2048-2052`
and `OutboxStore.swift:211` all land on the claimed content at HEAD.

**Android**: modules `:quickjs`, `:core`, `:app` (`settings.gradle.kts:4`); `buildToolsVersion = "37.0.0"`,
`compileSdk 37.1`, `minSdk 26`, `targetSdk 37`, `applicationId com.smush.app`; **no `signingConfig`**
anywhere in `app/build.gradle.kts`, so `:app:assembleRelease` → `app-release-unsigned.apk` as §3 says;
`:quickjs` is the CMake-4.1.2 NDK module (`quickjs/build.gradle.kts:13,15`). The exact Gradle task list
in §"Automated pre-release gates" matches `android.yml:63` verbatim.
`AndroidManifest.xml` sets `usesCleartextTraffic="false"` and has only MAIN/LAUNCHER — no `smush://`
intent filter, so §3's paste-only claim is right; `network_security_config.xml` has
`cleartextTrafficPermitted="false"` and no `<trust-anchors>`. `MainActivity.kt:219,285,299,518-526,542,568`,
`PairingLink.kt:29`, `AndroidHostUI.kt:513-528`, core `CapabilityBroker.kt:655-665` (`source: native`),
`SqliteOutboxStore.kt:9,18` (schema column list in §6 is verbatim), `DebugSessionClient.kt:543`,
`DebugScreenshots.kt:8,144-170` (`PixelCopy`) all check out.

**CLI / server / console**: built `go build ./cmd/smush` at HEAD and read the help output —
`smush serve` exposes exactly `--listen`, `--preview-listen`, `--tls-cert`, `--tls-key`, `--data-dir`,
`--dev-insecure-http`, `--no-open` and **no `--public-url`** (M9-003 stays fixed); `public_url` /
`tls_cert` / `tls_key` / `listen` are the real `server.toml` keys (`internal/config/config.go:19,36-40`);
`smush doctor network` has no local flags (global `--server/--json`), reports the cited check ids
(`health`, `tls-connect`, `listen`, `port`, `dns`, `interfaces`, `providers`, plus `oci`/`engine`/`assets`
— `internal/doctor/*.go`), `providers` ok-detail `N configured …; every base URL answered`
(`checks_db.go:163`), failure → exit 7 with `N doctor check(s) failed: <ids>` + `error.details.checks`
(`cmd_doctor.go:24-36,77-93`, `exit.go:71-96`); `smush debug start/command/list/stop` flags, kind list,
`--wait` 1 ms…10 m, `--output` screenshot-only, exit 2/5/8, TSV list columns, `screenshot <path> <bytes>
bytes <W>x<H>`, 0600 write-next-to-temp (`cmd_debug.go:231-237,243-266,278-296`) and
`internal/debugsess/debug.go:39-46,49-55,64-76,109,143-146` all match. `smush deploy` text line
(`cmd_deploy.go:120-126`), `smush deploy status`, `smush apps inspect`, `smush devices list`,
`smush pair`, `smush login --bootstrap/--token-stdin`, `$SMUSH_HOME/config/admin-token`
(`internal/auth`/`cmd_login.go:102`), `smush admin set-password --username` instance-lock note,
`smush preview start --profile` printing id + console URL (`cmd_preview.go:75`), `smush logs` flags —
all match. Endpoints `GET /api/v1/admin/pairing/qr` (`internal/pairing/qr.go:97`),
`GET/POST /api/v1/apps/{id}/jobs` (`internal/jobs/routes.go:202-204`), `POST /device/logs`
(`internal/obs/app_logs.go:67`) with **no caller under `clients/`, `packages/`, `web/` or `examples/`**
(§4 step 5's empty-logs expectation is right). Console routes/hash-links `/#/devices/pair`, `/#/jobs`
(columns App/Kind/Status/Attempts/Created/Updated), `/#/permissions` (**Create grant**),
`/#/connections` (**Add provider**, Kind `llm|stt`, Driver `openai|fake` with Base URL required only for
`openai`, table caption "AI and speech providers"), **Pending enrollments** / `No pending enrollments.`
/ **Expires in** / **Deny** / **Debug session active** pill + **Close** + TTL 5/15/60 min — all present.
`examples/*/smush.toml` ids, `examples/counter/src/main.ts:22-23`, `hello/src/main.ts:15-17`,
`idea-inbox/src/main.tsx:9-13,78-84,123-128` (status strings incl. `Saved; submitted|queued`,
`Not saved: CODE`, `Saved; sync failed: CODE`, `Dictating…`, `Cancelled`, `Nothing heard`),
`counter-react/src/main.tsx:8,44-47`, `words.go:24-25` (`PhraseWords = 4`), `pairing.go:47-48,71-72`,
`releases/deploy.go:18-51`, `devices.go:102,171-184`, `facades.ts:138-140`, `voice.json` source enum
`native|remote|typed`, `storage.json` (all five `storage.*` methods are `location: device`) — verified.

**Commands actually executed:** `go build ./cmd/smush`; `smush --help` + 17 subcommand helps;
`gofmt`-free package test `go test -p 1 -count=1 -run 'TestQRPayloadSpkiMatchesOpenSSL|TestQRPayloadFormat|TestQRPayloadRequiresHTTPS' ./internal/pairing/` → `ok` (§2 step 1's
pin pipeline is asserted against the Go implementation); the §2 step-1 `openssl` block verbatim in a
temp dir → SAN printed as `DNS:smush.lan, IP Address:192.168.1.20`, pin
`w3a6C1HoYHws1TfX9mpMUkKLWYugMIbAKbDu0MY6Uyk=` (unpadded base64url form matches the `spki=` wire form);
`node scripts/conformance-report.mjs …` exit-code probes; `scripts/secret-scan.sh`/`Makefile` and
workflow reads; `gh run view` on 14 run IDs; `.github` + Gradle + Swift + Kotlin greps. **Not executed:**
`make verify`, `make e2e-preview`, vitest/Playwright suites, any Apple/Android toolchain command.

## B. Stale items, with the correct current value

| # | Where | Says | Correct at HEAD |
|---|---|---|---|
| 1 | `docs/RELEASE-CHECKLIST.md:32-35` | watchOS runs `SmushCoreTests` "minus **seven** `URLProtocol`-mock network classes" | The step skips **eight** classes: the seven named plus `SmushCoreTests/RealServerReplayTests` (`.github/workflows/apple-simulator.yml:284-291`; the skip reason for that one is the missing server descriptor, `:297-298`, not URLProtocol). Correct wording: "minus eight (`…`, `RealServerReplayTests`)"; all eight still run on iOS. |
| 2 | `:78-81`, `:89`, `:231-234` | "the **three** host-app simulator **test** steps are ad-hoc signed" | **Four** host-app simulator test invocations carry `CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM=""`: `apple-simulator.yml:265` (iOS `SmushCoreTests`), `:313` (Phone half of the new process-kill step), `:403` (`SmushWatchUITests`), `:423` (`SmushPhoneUITests`). |
| 3 | `:89` (CI table) + `:270-283` | Apple job = build/test/package + UI tests only | Two newer evidence-producing steps are unmentioned: `Verify outbox recovery after process kill on Phone and Watch` (`apple-simulator.yml:299`, writes the `OutboxProcessKillTests` gate referenced by `AC-23`/NATIVE-011 and ad-hoc-signs the Phone half) and `Build Release apps and verify test-only fixtures and flags are excluded` (`:425`, the RR7-001/RR8-003 fixture-strip gate). `Report retried (flaky) UI tests` (`:474`) also feeds the failure triage. |
| 4 | `:88` (Android table row) | `build` = "unit + lint + debug/androidTest APKs + `:quickjs` NDK module" | True but incomplete: the Gradle run is wrapped in `Test Android with real replay server` (`android.yml:41-63`), which builds `scripts/testserver`, waits the bounded 420 s descriptor budget and exports `SMUSH_TESTSERVER_DESCRIPTOR`; that is why RR16-001/NATIVE-010 evidence appears in the `build` job log. |
| 5 | `:112-114` | "`android.yml` triggers automatically only on `clients/android/**`, `engines/**`, `protocol/**` or its own file, and `apple-simulator.yml` only on `clients/apple/**`, `engines/**`, `protocol/**` or its own file" | Both filters are broader now: `android.yml:5` and `apple-simulator.yml:7-14` add `scripts/testserver/**`, `internal/**`, `scripts/conformance-report.mjs`, `fixtures/conformance/**`. The docs-only-release-commit dispatch advice stays correct, but the sentence under-reports trigger surface (a `README`-only commit still triggers neither). |
| 6 | `:48-49` | "`M0-004` (Unicode Terms-of-Use notice for the fetched QuickJS-NG source) is still open." | `M0-004` is **fixed and re-reviewed**: `docs/THREAT-MODEL.md:52` (HEAD register row) — "fixed `7428929`, `f8b77fc`, `e4bec6d` (re-reviewed: fixed in `rereview-8` and `rereview-10`)"; the verbatim Unicode-3.0 notice is in `NOTICE:81-87` (+ `scripts/notices/unicode-3.0.txt`) and listed in `docs/THIRD-PARTY.md`. What is open on that row is the `P-02` **owner redistribution sign-off**, not the notice. Delete the clause or restate it as "`P-02` redistribution sign-off remains an owner governance record." |
| 7 | `:789-793` (§6 intro) | "`OutboxServerRestartTest` (`24ab298`) restarts the test server **in-process**, which RR16-001 says cannot prove process-restart recovery" | Superseded: RR16-001 was closed by `fd46fcb` — the test now SIGTERMs the API **child process** via `POST /__testserver/restart` and polls until `childPid()` differs (`clients/android/core/src/test/kotlin/com/smush/core/OutboxServerRestartTest.kt:40,111-156`; verdict recorded in the NATIVE-013 register row `docs/THREAT-MODEL.md:126` at HEAD, and in the `docs/STATUS.md` M5 row). The file also moved out of `app/src/androidTest`. Correct sentence: "restarts the server as a real child process (`fd46fcb`), which still is not a power cut." |
| 8 | `:22-26` + `:123-125` | Newest completed green `linux-core.yml` `verify` is `47109444005` (`c7eeb94`), whose job set predates the extra jobs, and "a green run of the current job set is **still outstanding**" | Superseded many times over, and the "still outstanding" clause is now **false**: `47390575327` (`18f4ce3`) is `completed/success` with all **10** jobs (`verify (linux/amd64)`, `standalone scaffold (AC-25)`, `e2e preview (AC-01)`, `console assets`, five `binary *` jobs, `agent workflow (AC-18)`); also green: `47388840670` (`32182f6`), `47386732725` (`6cb9183`). Red history since the refresh: `47383607035` (`51b50fc`), `47382020383` (`25263fb`), `47379979130` (`61c84e8`) — causes and repairs in `docs/STATUS.md` AC-20 row. |
| 9 | `:27-28` + `:126-127` | Newest green `android.yml` = `47238288549` (`8e86e31`) | `47390575091` (`18f4ce3`) — `build` + `emulator` both success; also `47388840712` (`32182f6`), `47386732609` (`6cb9183`), `47383607054` (`51b50fc`), `47382020357` (`25263fb`). |
| 10 | `:30-31` + `:128-129` | Newest green `apple-simulator.yml` = `47238288700` (`8e86e31`) | `47383607096` (`51b50fc`) is the newest **completed green**; `47388840755` (`32182f6`) was `in_progress` and `47386732698` (`6cb9183`) `cancelled` at read time, and `47382020690` (`25263fb`) / `47379979149` (`61c84e8`) concluded `failure`. The `47136995654` (`d9f6017`) AC-24 watch-UI failure cited at `:129` is confirmed `completed/failure`. |
| 11 | `:130` | "`Security` on `543704d`: run `47240942959` success. `OCI integration` … `47240942948` success." | Both recorded outcomes are correct as history. Newest green now: `security.yml` `47390575240` (`18f4ce3`), `oci-integration.yml` `47386732745` (`6cb9183`). No run exists for HEAD `3bbd619` yet (`3bbd619` runs were queued/in-progress at read time) and `af91683` has **no** run at all (`gh run list --commit af91683` → `[]`), so no green run covers the current head. Note also that the register in `docs/THREAT-MODEL.md` at HEAD is current against `779700b` and names no RR26/RR27; the RR26/RR27 dispositions the checklist's SEC-04 bullet leans on live in `docs/reviews/rereview-26.md`/`rereview-27.md` (committed `385680d`/`18f4ce3`) plus this tree's **uncommitted** register edit — the SEC-04 gate at `:44-46` stays unchecked either way. |
| 12 | `:117-130` (`§CI snapshot` — "Observed 2026-12-04 … on `main` at `543704d`") | whole snapshot section is a dated observation of a long-superseded head | Keep the "re-run for the release commit" instruction, but re-date/re-point the snapshot (head now `3bbd619`, with the values in rows 8-11) or move the section to `docs/research/`; a reader can currently conclude Linux core has never been green with the current job set, which row 8 contradicts. |
| 13 | `:223-225` | "…and the `NATIVE-010/011` **test work** named in each row's `open:` list." | NATIVE-010/011 are no longer pending test work: `docs/THREAT-MODEL.md:123-124` records both **fixed and CI-delivered** (`0930cf9` / `929b72e`+`b65bba1`+`7007624`, green Apple `47339597610`/`47342286359`/`47357428389`), and at HEAD only the **M5** row still names them, as delivery records. The honest residuals are the reviewer's own caveats: Android's real-server test uses a `FileStore` rather than the production SQLite store, and Apple's kill test runs against a file-backed keychain stand-in (`docs/THREAT-MODEL.md:125-126`). |
| 14 | `:157-160` | Gate item "`M0-005` CI run IDs on the release SHA" | The register no longer treats `M0-005` as open (`docs/STATUS.md` M0 row and AC-19 row: "closed by the `docs/TEST-MATRIX.md` refresh `8b945eb` (CI run-ID refresh item done for this cycle)"). The per-release-commit run-ID duty is real but belongs to the unchecked `AC-19`/`T-01`/`P-08` gate at `:36-40`; relabel this item "`AC-19`/`M0-005` pattern: record run IDs for the release SHA" so it does not read as an open finding. |
| 15 | `:631-633` (§4 step 1) | "allow `voice`, `storage.db`, `outbox` and `jobs.submit` — the four it **declares** in `examples/idea-inbox/smush.toml`" | The manifest declares `capabilities = ["storage.db", "voice.dictate", "outbox", "jobs.submit"]` (`examples/idea-inbox/smush.toml:10`) — the fourth string is `voice.dictate`, not `voice`. `voice` is the *grant* that method requires (`internal/permissions/capabilities/voice.json:8`), which is what the console **Grants** table shows, so the instruction is workable but the "the four it declares" wording is wrong. Quote the manifest strings, or say "the `voice` grant covering its declared `voice.dictate`". |

### Drifted `file:line` citations (content true, pointer wrong at HEAD)

| Checklist line | Cited | Correct pointer |
|---|---|---|
| `:153` | `.github/workflows/android.yml:51-56` for the CI's own Android conformance input | `android.yml:68-73` (`build`) and `android.yml:123-128` (`emulator`); `:51-56` is now the testserver startup wait loop |
| `:153` | `.github/workflows/apple-simulator.yml:555-588` | `apple-simulator.yml:577-601` (`Export xcresult test results to JSON`, the `xcrun xcresulttool get test-results tests` call is `:594`, output dir `clients/apple/build/conformance/`) |
| `:487` | `clients/android/app/src/main/kotlin/com/smush/app/HostBridge.kt:275` (host reports its own platform) | `HostBridge.kt:312` (`AndroidDeviceInfo.PLATFORM = "android"`, emitted at `:330`); `:275` is a log-line helper parameter |
| `:511` | `DebugSessionClient.swift:732` (`UNAVAILABLE: Remote debugging is disabled in Safe Mode`) | `DebugSessionClient.swift:756` (also `:1164`, `:1192`); `:732` is a `sessionId:` argument |
| `:722` | `DebugSessionClient.swift:754` (`tap`/`input` resolve `ref` from the preceding snapshot) | `DebugSessionClient.swift:563` (`case "tap":`) and `:778-795` (`activeRefs[ref]` + "ref is stale or belongs to another app; take a new snapshot" at `:789-793`) |
| `:573` | `PairingLink.kt:13-15,37-41` (bare HTTPS URL pairs with **no** pin) | `PairingLink.kt:44` (`if (!text.startsWith("$SCHEME://", …)) return PairingLink(httpsServer(text), null)`), documented at `:33-38` |
| `:437` | `internal/pairing/pairing.go:738-740` (expired rows excluded from the phrase lookup) | `internal/pairing/pairing.go:736` (the `… AND expires_at > ?` query); `:738-740` is its error path |
| `:793` | `SqliteOutboxStore.kt:25` (WAL + `synchronous=FULL`) | `SqliteOutboxStore.kt:63-64` (`PRAGMA journal_mode=WAL`, `PRAGMA synchronous=FULL`); `:25` is an ordering comment |
| `:899` | `CapabilityBroker.swift:1388` (the app's `voice/` sibling directory) | correct at HEAD as the voice handler entry; the directory itself is built at `:1396` and `:1947` — worth pointing at `:1396` for precision |

## C. Owner-blocked scope — confirmed

`docs/STATUS.md` at HEAD marks exactly 19 rows `blocked`: `M3`, `M5`, `M6`, `M9`, `P-08`, `P-09`,
`AC-04`, `AC-05`, `AC-10`, `AC-21`, `AC-22`, `AC-23`, `N-01`, `N-02`, `N-03`, `N-04`, `S-04`, `V-01`,
`V-02`. Every one of them appears in the checklist's "Blocked items → owner procedure" table, and each
blocker text is physical-device or signing work (`**blocked (hardware/signing)**` ×5,
`**blocked (hardware)**` ×1, `**blocked (signing)**` ×1 explicitly; the rest point at §1/§2/§3/§4/§5
owner steps). So the file's claim ("Milestone rows are `blocked` for hardware/signing only",
`:220-226`; `docs/STATUS.md:4` states the same rule) holds, and the software gates that ride on blocked
rows are enumerated separately at `:132-163`.

One nuance worth keeping in the wording: the task's shorthand "physical hardware and **Apple** signing"
is not the whole set — `§3` makes Android **APK signing** an owner-run local step too (`keytool` keystore
outside the repo, `zipalign`/`apksigner` from `build-tools;37.0.0`). Accurate framing: *owner-blocked work
is (a) physical-device execution on watchOS/iOS/Android and (b) code signing — Apple identity signing (§1)
and the owner's local Android release keystore (§3)*; nothing is blocked on a software gap.
`AC-11`/`NATIVE-013` are correctly not `blocked` rows and stay owner-gated by §6/§7 with an explicit
acceptance alternative (`:864-866`, `:909-911`).

## D. Things that are not stale (checked because they looked suspicious)

`scripts/verify.sh:131-153` (step order and range both exact); `js-deps` really is a
`pnpm install --frozen-lockfile --prefer-offline` no-op on an up-to-date store (`:40-46`);
`linux-core.yml` `binary windows/amd64` exists; the ad-hoc signature still cannot run on a device
(project-level `CODE_SIGNING_IDENTITY: ""` + `DEVELOPMENT_TEAM: ""` in `project.yml:11-14`); the
`.gitleaks.toml`/`SCAN_TREE` story in `:53-55` matches `scripts/secret-scan.sh`; `M9-001` is still
`fixed … (pending re-review)` (`docs/THREAT-MODEL.md:109` at HEAD), so `:53-55` is right to demand that
re-review; the `RR5-002` open item at `:163-165` is still named in the M9 row's `open:` list; no
workflow anywhere holds `contents: write`, `id-token`, `packages` or a publish/push step
(`scripts/check-workflows.mjs` enforces it in the `workflows` step of `make verify`); every internal
anchor link in the file and every `RELEASE-CHECKLIST.md#…` link in `docs/STATUS.md` resolves.

## E. Suggested minimal edits (not applied — this audit owns only this file)

1. `:32-35` seven → **eight** classes, add `RealServerReplayTests`; cite `apple-simulator.yml:284-291`.
2. `:78-81`, `:89`, `:231-234` three → **four** ad-hoc-signed host-app test steps; add the
   process-kill (`:299`) and Release fixture-strip (`:425`) steps to the Apple row; add the
   `Test Android with real replay server` wrapper (`android.yml:41-63`) to the Android row.
3. `:112-114` extend both path-filter lists with `scripts/testserver/**`, `internal/**`,
   `scripts/conformance-report.mjs`, `fixtures/conformance/**`.
4. `:48-49` drop "`M0-004` … still open"; point at `P-02` owner redistribution sign-off instead.
5. `:789-793` rewrite the `OutboxServerRestartTest` clause as a real child-process restart (`fd46fcb`)
   that is still not a power cut, and fix the path to `clients/android/core/src/test/kotlin/com/smush/core/`.
6. Re-date/re-point `:117-130` and rows `:22-31` with the run IDs in §B rows 8-11 (or delete the
   per-run IDs and keep only the "record them yourself" instruction, which is the part that stays true).
7. `:223-225` reframe `NATIVE-010/011` as recorded-delivered with named residuals; `:157-160` relabel
   `M0-005`; `:631-633` quote the manifest capability strings.
8. Fix the nine citation pointers in the "Drifted `file:line`" table.
9. `:6-8`, `:13-15`: the provenance line names `c891b97`/`c748f56`; add "re-audited at `3bbd619` —
   see `docs/research/release-checklist-audit-2.md`" so the next reader knows the audit trail.
