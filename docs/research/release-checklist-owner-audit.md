# Audit: `blocked` rows vs. RELEASE-CHECKLIST owner steps

Audit only — this file is the only artifact written. Nothing here executes an owner procedure; no device, signing,
LAN or CI command was run. Line/command/label checks were static (`grep`, `sed -n`, `git log`, `git diff`,
`python3` for table parsing). Bases inspected: `docs/STATUS.md` (review at `b71fc2f`, evidence through `09d0fa5`),
`docs/RELEASE-CHECKLIST.md` (self-declared audit base `c891b97`), `docs/hardware/watch-capture.md`, working tree at
HEAD `efd4895`.

## Criterion being audited

> "`blocked` rows may only cover physical Apple Watch/iPhone/Android hardware and Apple signing, and must come with
> exact owner steps."

Two sub-questions per row: (a) is the stated blocker hardware/signing? (b) does the referenced checklist section give
commands, the device/model to name, the expected observation, and where to record evidence?

## Headline verdicts

1. **No hard violation of the criterion.** Every one of the 19 rows whose *status cell* is `blocked` names a
   hardware/signing blocker and links at least one of §1–§5 (all five anchors resolve; verified by slug recomputation).
   The three other rows that contain the word "blocked" (`P-01`, `P-03`, `AC-19`) use it outside the status cell and for
   signing/hardware too, so they do not breach it either.
2. **Four milestone rows use `blocked` while carrying open non-hardware work** (`M3`, `M5`, `M6`, `M9`), and `M9` is the
   worst case: its `open:` list contains `AC-30 conformance report`, `docs/THREAT-MODEL.md` refresh and pending
   re-reviews, none of which is hardware. `blocked` on those rows therefore does not mean "only hardware remains".
   See §"Borderline status uses" below.
3. **The reverse mapping is broken:** `RELEASE-CHECKLIST.md` §6/§7 (outbox power-loss, `NATIVE-013`) are the most exact
   owner procedures in the file, yet `grep -c '6-android-outbox\|7-apple-outbox' docs/STATUS.md` → **0**. An owner
   working from `STATUS.md` never reaches them, and the §6/§7 escape hatch ("record an explicit acceptance … not
   executed") is recorded nowhere.
4. **`STATUS.md` "Blocked gates (owner action required)" lists 15 IDs and omits the four blocked milestone rows**
   (`M3`, `M5`, `M6`, `M9`) and the whole power-loss gate.
5. **Two blocked rows reference procedures that do not fully cover their requirement:** `AC-21` (complication branch —
   the word "complication" appears 0× in both `RELEASE-CHECKLIST.md` and `watch-capture.md`) and `V-01` (§4 never tells
   the owner how to point the device at a real STT endpoint; `connection`/`provider`/`SMUSH_LIVE` appear 0× in the
   checklist, and `docs/PROVIDERS-LIVE-TEST.md` is not referenced from it).
6. **Evidence-sheet gap:** §4 step 6 says the sheet to fill in is `docs/hardware/watch-capture.md`, but that file's
   only result line is `Results: not yet measured.` — no per-trial table, no latency column, no online/offline capture,
   no Android branch, no transcription-path/consent field. `AC-10`, `AC-21`, `V-01`, `V-02` all point at it.

## A. Rows whose status cell is `blocked` (19)

| Row | Blocker as stated in STATUS.md | Checklist § | Steps exact? | Missing detail |
|---|---|---|---|---|
| `M3` | Apple signing, LAN HTTPS + QR/phrase pairing, physical Watch/iPhone tests | §1, §2 | Yes | §7 step 7 records Apple power-loss evidence on the `M3` row, but the row does not cite §7. Row also carries non-hardware open items (`M3-002/003/004` re-review, pending Apple CI) — see borderline section. |
| `M5` | physical voice dictation capture and latency | §1, §2, §4, `watch-capture.md` | Partial | Inherits every §4/`watch-capture.md` gap below (latency measurement method, evidence sheet with no fields). Row also lists `NATIVE-010/011` suspend-flush/live-server gaps, which are code work, not hardware. |
| `M6` | Apple signing, physical Watch/iPhone, signed Android APK | §1, §2, §3 | Yes | §6 step 9 and §7 step 7 both name `M6` as an evidence row; the `M6` row cites neither. Row is `blocked` while three **non-hardware** items are `in progress` (`M6-002` ack schema, `AC-09/AC-07` native isolation, `AC-26` shared counter contract). |
| `M9` | signing and physical device verification (§1–§5) | §1–§5 | Partial | The checklist maps the CI part of M9 to `CI gates`, but the row links only §1–§5, so its non-hardware release gates (`AC-30` conformance report, `M0-005` CI-ID refresh, threat-model refresh, `RR5-002` re-review) have no owner procedure and should not sit under a `blocked` label. `CI gates` → the `make verify` step list there is stale (see staleness note). |
| `P-08` | owner must sign/install Watch/iPhone/Android, run physical LAN, parity, capture, offline checks | §1–§4 | Yes | "offline checks" is covered by §2 step 5 / §3 step 7, but the harder power-loss half (§6/§7) is not referenced from the umbrella row. |
| `P-09` | Apple Developer Program signing cannot run on CI (ADR-0011) | §1 | Yes | No expected success line for `xcodebuild archive` (only `codesign --verify --deep --strict` afterwards); no post-install "app launches" observation; no fallback if Organizer export differs on the owner's Xcode. |
| `AC-04` | Apple signing/install, LAN HTTPS + pairing + Watch/iPhone Hello/Counter, signed Android APK + physical Counter | §1, §2, §3 | Partial | §2 step 5 says "Counter increments and the value matches the browser preview and the Android device" but never names the control (`Button label: 'Increment'`, `testId: 'increment'`, reading `testId: 'count'` — `examples/counter/src/main.ts:22-23`); no preview command is given (`make e2e-preview` exists); `hello` is deployed in step 4 but has no interactive control (`examples/hello/src/main.ts`), so the "Hello" half of AC-04 has no stated observation. |
| `AC-05` | sign/install Phone & Watch, trust LAN CA, `public_url`, Watch with iPhone nearby + independent Watch Wi-Fi, record routing limits | §1, §2 | Yes | No server-side observation proving the *Watch* (not the phone) reached the server — e.g. `smush devices list --json` / `smush logs --device <watch-id>` are given in §2 step 6 for pairing but not tied to the independent-Wi-Fi trial; no precondition naming which Watch models can join Wi-Fi alone. |
| `AC-10` | no physical-device capture, offline-durability or latency measurement exists | §1, §2, §4, `watch-capture.md` | Partial | Latency: §4 step 3/4 ask for "delay"/"end-to-end latency" but no method (stopwatch vs `smush logs` timestamps). Offline: covered in §4 step 4 but **not** by `watch-capture.md`, which the row also cites. Evidence sheet has no fields (see verdict 6). |
| `AC-21` | sign/install, pair, bind shortcut to Smart Stack/Action button, wrist-raise trials, record model/watchOS/route/taps/latency | §1, §2, §4 | No (for the complication half) | The requirement is "complication **or** supported shortcut"; "complication" appears 0× in the checklist and in `watch-capture.md`. Shortcut branch is exact (§4 steps 2–3). Same evidence-sheet gap. |
| `AC-22` | sign/install iPhone, LAN cert, trust CA, `public_url`, scan `/devices/pair` QR, verify SPKI pin | §1, §2 step 3 | Yes | Labels/commands check out: `#/devices/pair`, `GET /api/v1/admin/pairing/qr`, `Scan QR` / `Paste pairing link` → `Apply Pairing Link` / `Server Cert SPKI:` / `Pending enrollments` → Approve, `smush pair PHRASE`. Missing: expected console state after approval (row/`device id` shown), and no observation for a stale/expired phrase. |
| `AC-23` | physical-device evidence only | §5 | Yes | Commands and kinds verified (`smush debug start --app --device --ttl`, `debug list`, `debug command SESSION KIND --output --wait --args-json`; valid kinds match `internal/cli/cmd_ui.go:20`); Android strings verified (`Remote debugging`, banner text `Remote debugging on`, testTag `debug-session-active`). Missing: no Apple-side indicator/label to observe, no TTL-expiry check, and no Watch branch although §5 is "authorized physical device". Row's `open:` item (Apple background-close test) is code work. |
| `N-01` | owner steps §1/§2 (Watch host) | §1, §2 | Yes | §7 step 7 also names `N-01` — not cited. Only open item is a pending Apple CI run (non-hardware). |
| `N-02` | owner steps §1/§2 (Phone host) | §1, §2 | Yes | Same as `N-01`: §7 names `N-02`, row cites only §1/§2; pending CI is non-hardware. |
| `N-03` | signed Android APK + physical Android | §3 | Yes | §6 step 9 explicitly names the `N-03` row for power-loss evidence; row cites only §3 and lists `NATIVE-013` re-review as open. |
| `N-04` | Apple signing (hosted macOS, `CODE_SIGNING_ALLOWED=NO`) | §1 | Yes | §1 step 4 explicitly handles N-04's "never assume simulator names" (`xcodebuild -showdestinations`). Nothing material missing. |
| `S-04` | physical LAN HTTPS + routing checks | §2 | Partial | `smush doctor network --json` is prescribed, but no pass criterion: the command exits 7 when a check fails (`internal/cli/cmd_doctor.go:48-50`) and the checklist never says which output/exit status counts as satisfying S-04. §2 itself states the LAN procedure "has not been executed" by the `M9-003` doc pass. |
| `V-01` | owner steps §1/§2/§4 + `watch-capture.md` | §1, §2, §4 | Partial | No step configures or verifies the STT endpoint/alias: `connection`, `provider`, `SMUSH_LIVE` appear 0× in the checklist and `docs/PROVIDERS-LIVE-TEST.md` (which owns `SMUSH_LIVE_STT_URL`) is not referenced; the console route `/connections` (`web/src/router.tsx:8`) is not named. §4 step 4 does require recording dictation-vs-recorded-upload and consent. |
| `V-02` | owner steps §1/§2/§4 + `watch-capture.md` | §1, §2, §4 | Yes | §4 step 3 is exact about ≤2 intentional actions being a target, not a result ("report the real number, never the target"). Same evidence-sheet gap as `AC-10`. |

## B. Rows that mention blocked / hardware / owner without a `blocked` status (9)

| Row | Statement | Checklist § | Steps exact? | Missing detail |
|---|---|---|---|---|
| `M0` | "physical watch verification (§1, §2)" inside `open:` | §1, §2 | Yes | Correctly *not* `blocked` (status `simulator-tested`); no evidence-field naming in the row itself. |
| `P-01` | "blocked on personal signed build execution" | §1, §2, §3 | Yes | `P-01` is absent from the checklist's "Blocked items → owner procedure" table, so signing-blocked language with no mapping entry. |
| `P-03` | "blocked for physical Watch/iPhone/Android execution (§1–§3)" | §1–§3 | Partial | §1–§3 have no engine-specific on-device observation (nothing tells the owner what proves "local JS execution" on hardware beyond the Counter check). |
| `P-12` | "physical device verification (§1–§3)" | §1–§3 | Partial | §2 step 5 / §3 step 7 have no launcher-specific hardware observation, although AC-08/P-12 is about the launcher and recovery. |
| `P-13` | "physical Watch STT capture (§1, §2, §4, watch-capture)" | §1, §2, §4 | Partial | Same provider-configuration gap as `V-01`. |
| `P-17` | "physical parity (§1–§3)" | §1–§3 | Yes | Would benefit from naming the raw-TS vs React fixtures on-device; §2/§3 only deploy `examples/hello`/`examples/counter`. |
| `AC-12` | "owner opt-in `SMUSH_LIVE_PROVIDER=1` check (optional external provider check)" | — (none cited) | n/a | Not hardware, correctly not `blocked`; the checklist's release gates never mention this opt-in, so the only owner reference is `docs/PROVIDERS-LIVE-TEST.md`. |
| `AC-19` | "(hardware stays distinct, not `blocked`)" | `CI gates` (implied) | Partial | Row links no checklist section; the `CI gates` list of `make verify` steps is stale (see below). |
| `AC-20` | "`M0-002` hardware gate" in `open:` | §1–§2 (per `docs/THREAT-MODEL.md:50`) | Yes | `THREAT-MODEL.md` already classifies M0-002 `closed-hardware` with owner work §1–2; the row's `open:` wording reads as if a code gap remained. |

## Borderline status uses (the only place the criterion is strained)

The header rule at `docs/STATUS.md:4` says `blocked` is hardware/signing-only and that remaining non-hardware work is
expressed as `open:`. That is literally satisfied, but for `M3`, `M5`, `M6`, `M9`, `N-01`, `N-02` and `AC-23` the row
cannot be flipped to a higher level by hardware evidence alone, because the same cell still carries code/CI work:

- `M9`: `AC-30 conformance report` is an M9 deliverable and is pure software work; `M0-005` CI-ID refresh,
  `THREAT-MODEL.md` refresh (`SEC-04`) and re-reviews likewise.
- `M6`: three `in progress` items, all software.
- `M3` / `N-01` / `N-02`: pending re-reviews / pending Apple CI green.
- `AC-23`: Apple `DebugSessionClientTests` background-close test.
- `M5` / `P-06` / `AC-11`: `NATIVE-010/011` live-server and suspend-flush tests are software; only `NATIVE-013`
  (power-loss) is hardware — and that half has no STATUS anchor at all.

Recommendation: on those rows add the qualifier the checklist already uses elsewhere — e.g.
`blocked (hardware/signing only; non-hardware open: …)` — or split milestone status, so `blocked` never implies
"hardware is the last thing".

## Cross-document mapping gaps

| Check | Result |
|---|---|
| Blocked-mapping table in `RELEASE-CHECKLIST.md` covers every `blocked` STATUS row | **Yes** — union of its 5 hardware rows = all 19 blocked IDs. `P-01` is the only row that says "blocked" without a table entry. |
| §6/§7 referenced from STATUS.md | **No** — `grep -c '6-android-outbox\|7-apple-outbox' docs/STATUS.md` → 0 |
| STATUS "Blocked gates (owner action required)" covers all blocked rows | **No** — 15 IDs listed; `M3`, `M5`, `M6`, `M9` absent; power-loss gate absent |
| All five §1–§5 anchors used by STATUS.md resolve | **Yes** (recomputed GitHub slugs matched all 5; §6/§7 slugs exist and are unused) |
| `watch-capture.md` can hold the evidence §4 step 6 demands | **No** — file is 4 numbered steps + `Results: not yet measured.`; no table, no latency/offline/Android/consent fields |
| Checklist cites §1–§7 in the §-procedure table | Yes, but §6/§7 map to `NATIVE-013` / `AC-11`, which are `integration-tested` (not `blocked`) rows — a hardware gate recorded under a non-hardware status |

## Accuracy of the checklist's own factual claims (spot checks)

Verified true against the working tree at HEAD `efd4895`:

- `smush serve` flags listed in §2 step 2 exactly match `internal/cli/cmd_serve.go:141-147` (no `--public-url`), and
  `public_url` validation (https, no credentials) is in `internal/config/config.go:185-194`.
- Every CLI command used in §2/§3/§4/§5/§6/§7 exists with the documented flags: `doctor network --json`,
  `pair PHRASE`, `devices list --json`, `deploy [path] --device --json`, `deploy status APP_ID --device`,
  `apps inspect APP_ID`, `logs --app --device --json`, `debug start --app --device --ttl`, `debug list`,
  `debug command SESSION KIND --output --wait --args-json`, `debug stop SESSION`,
  `admin set-password --username`, `login --server --bootstrap|--token-stdin`.
- Apple bundle ids `dev.smush.local.phone` / `dev.smush.local.watch` and schemes `SmushPhone` / `SmushWatch`
  (`clients/apple/project.yml:19,75,92,140`); `scripts/fetch-quickjs.sh` and `clients/apple/scripts/sync-engine.sh`
  exist and are executable; `make test-apple|test-android|test-oci|e2e-preview|secret-scan|license-audit|verify` exist.
- §3 claims: `applicationId = "com.smush.app"`, `buildToolsVersion = "37.0.0"`, no `signingConfig` in
  `clients/android/app/build.gradle.kts` (so an unsigned release APK line is right),
  `network_security_config.xml` is exactly `<base-config cleartextTrafficPermitted="false" />` with no
  `<trust-anchors>`, CI installs `platforms;android-37.1`, `build-tools;37.0.0`, `ndk;30.0.16248370`, `cmake;4.1.2`,
  Java 21 (`.github/workflows/android.yml:22,25`).
- §5 claims: `dev` scope on all `/debug/sessions*` routes (`internal/debugsess/debug.go:29-33`); Android strings and
  testTag verified (`MainActivity.kt:299,496,500`; `DebugSessionClient.kt` returns `UNAVAILABLE` "Remote debugging is
  disabled in Safe Mode").
- ADR references exist: ADR-0011, ADR-0012, ADR-0015, ADR-0024, ADR-0025 (`docs/DECISIONS.md:67,76,135,409,414`).

Minor inaccuracies worth fixing:

1. §7 cites `CapabilityBroker.swift:1764` for the `baseDirectory/outbox.sqlite` store; :1764 is
   `private func resolveOutbox() throws -> Outbox {` — the path is built at :1768 (and :205). `OutboxStore.swift:211`
   (`public final class SQLiteOutboxStore`) and `SqliteOutboxStore.kt:25` (WAL; `synchronous=FULL` is :26) are right.
2. Release-gates bullet still says "resolve `M9-001`/`M9-002` before relying on scan/log evidence" while `STATUS.md`
   cites `d8790d8 · scripts/test-secret-scan.sh` as `M9-001` evidence in the `M9`/`AC-20` rows.
3. `CI gates` / automated-gates prose lists 18 `make verify` steps ending with `smoke`; `scripts/verify.sh` now runs
   19 named steps plus the conditional `smoke` (`test-e2e-redaction` and `quickjs-cache-test` were added since the
   checklist's own base). Per the file's own rule ("Refresh this file whenever a cited command changes") this is stale.
4. §2 step 1 asks the owner to "Provision a LAN HTTPS certificate" and trust its CA but gives no command to create the
   CA/leaf/SAN, so the pin-computation command has no documented input other than a fixed `/etc/smush/host.pem`.
5. Checklist base `c891b97` is 56 commits behind HEAD (56 commits touched files the checklist cites, incl.
   `scripts/verify.sh`, `.github/workflows/apple-simulator.yml`, `.github/workflows/android.yml`,
   `clients/android/app/build.gradle.kts`, `internal/cli/cmd_serve.go` — the last two changed in ways that do **not**
   alter the cited commands, verified by `git diff c891b97..HEAD -- internal/cli/cmd_serve.go`, which shows no
   flag changes).

## Suggested fixes (owner of STATUS.md / RELEASE-CHECKLIST.md, not this audit)

1. Add §6/§7 links to `AC-11`, `N-03`, `N-01`, `N-02`, `M3`, `M6`, `P-06` rows (or record the §6 step-9 explicit
   acceptance line), and extend "Blocked gates" with the power-loss gate plus the four milestone rows.
2. Add a complication branch (or an explicit "no complication in V1; shortcut route only" decision note) to §4 for
   `AC-21`.
3. Expand `docs/hardware/watch-capture.md` into the sheet §4 step 6 assumes: trial table (route, taps, latency ms,
   path = dictation|recorded, consent), online capture, offline capture + `smush logs` counts, Android branch.
4. Add to §4 a provider-setup line (console `/#/connections`, and `docs/PROVIDERS-LIVE-TEST.md` for the opt-in live
   STT check) so `V-01` has a config step; add a pass criterion + expected exit code for `smush doctor network --json`
   in §2 step 2 for `S-04`.
5. Name the on-device controls in §2 step 5 / §3 step 7 (`Increment` button, `testId: count`/`increment`; Hello = static
   render) so `AC-04` parity observations are reproducible between Apple and Android runs.
6. Qualifier text on `M3`/`M5`/`M6`/`M9`/`N-01`/`N-02`/`AC-23`: `blocked (hardware/signing only; non-hardware open: …)`.
