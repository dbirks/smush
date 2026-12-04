# Is `files.*` required on the native hosts? (spec audit, no code)

Audited: 2026-12-04 (UTC) at `2c3961c` + the in-flight `DebugSessionClient` edits. Method: read the canonical
registry, both native brokers and their tests, the preview provider registry, the SDK facade, the Go registry
loader, and the requirement lines in `SMUSH_IMPLEMENTATION_SPEC.md` / `docs/ARCHITECTURE.md`. Static analysis
only — no Apple simulator, emulator or device was run, and nothing below claims one.

Trigger: `docs/reviews/rereview-6.md:15` ("`files.*` has no implemented surface"), `docs/reviews/rereview-7.md:29`
("`files.*` remains unimplemented"), `docs/reviews/status-gap-audit-2.md:46` (AC-07 residual: "Still open:
`files.*` has no implemented Apple surface"). This doc decides what is actually required and what closing it takes.

## Verdict (short)

**Yes — `files.*` is required in V1, and returning `UNAVAILABLE` on native hosts is not spec-conformant as an
end state.** It is defensible as a *transitional* fail-closed behaviour only if the registry stops claiming the
targets, and neither of today's two behaviours (Apple `UNAVAILABLE` even ungranted; `targets` = all four hosts
with `offline: works` and no `UNAVAILABLE` error code) is conformant. The cheapest conformant answer is to
implement the four methods against the contract that already exists in `protocol/capabilities/files.json`;
the smallest plan is at the end (§5). Note the gap is **not Apple-only**: Android and browser preview are in the
same state, so the note "files.* has no implemented *Apple* surface" understates it.

## 1. What the registry says

`protocol/capabilities/files.json` (canonical; byte-identical copy embedded in the server at
`internal/permissions/capabilities/files.json`):

| Field | `files.read` | `files.write` | `files.list` | `files.remove` |
| --- | --- | --- | --- | --- |
| `grant` | `storage.files` | `storage.files` | `storage.files` | `storage.files` |
| `targets` | watchos, ios, android, preview | same | same | same |
| `location` / `interaction` | device / query | device / mutation | device / query | device / mutation |
| `offline` | `works` | `works` | `works` | `works` |
| `timeoutMs` | 5000 | 10000 | 5000 | 10000 |
| `errors` | INVALID_ARGUMENT, NOT_FOUND, DENIED, QUOTA, INTERNAL | INVALID_ARGUMENT, CONFLICT, DENIED, QUOTA, INTERNAL | INVALID_ARGUMENT, NOT_FOUND, DENIED, INTERNAL | INVALID_ARGUMENT, NOT_FOUND, DENIED, INTERNAL |
| `limits` | `maxFileBytes` 1 MiB | `maxFileBytes` 1 MiB, `maxAppBytes` 20 MiB | — | — |
| idempotent / sensitive | true / false | false / false | true / false | true / false |

Three points follow from the registry itself, independent of the prose spec:

- **`targets` is defined as implementation, not aspiration.** `protocol/capabilities/README.md` ("Field
  semantics"): *"`targets` | Hosts that implement the method."* Declaring `watchos`, `ios`, `android`, `preview`
  is a claim that all four hosts implement the method.
- **`UNAVAILABLE` is deliberately absent from `files.*`'s `errors`.** `protocol/capabilities/check.mjs:271-273`
  forces `UNAVAILABLE` only when a method is platform-dependent (fewer than four targets, or
  `offline: platform-dependent`); `docs/sdk/devices.md:10-11` states the mirror image: *"**All 53 registry methods
  declare all four targets.** That is the contract an app may write against — it is *not* a claim that every host
  serves every method today."* For `files.*` the two halves of the contract (`targets` = all four,
  `offline: works`, no `UNAVAILABLE`) jointly say *this works everywhere, offline, on the device*.
  A host that answers `UNAVAILABLE` violates the declared error set. (Compare `voice.dictate`, `navigation.*`,
  `notifications.*`, `ui.alert`: platform-dependent records that *do* declare `UNAVAILABLE`. `files.*` is not
  one of them.)
- **There is no `required`/`optional` or per-platform support flag in the registry.** Availability is expressed
  only through `targets`/`offline`/`errors`; P0/P1 live exclusively in the §"acceptance criteria" table of the
  spec. So "is it optional on native?" cannot be answered from the registry — hence §2.

Generated surfaces that already treat `files.*` as available everywhere: `packages/protocol/src/generated/capabilities.ts`
(types), `docs/sdk/capabilities.md:2516+` (reference), `packages/sdk/src/namespaces/files.ts` (facade with
path validation client-side, `packages/sdk/src/args.ts:15-23`), `protocol/capabilities/catalog.json`,
`smush sdk describe --target watchos` (`internal/sdkkit/describe.go:44,66`), `GET /api/v1/sdk/capabilities?target=…`
(`internal/permissions/routes.go:86`), `GET /api/v1/devices/{id}/capabilities`
(`internal/devices/capabilities.go:23`, `"source": "registry"`). **That last one is an outright overstatement
today:** the server reports `files.*` (and `db.*`) as the capability set of an enrolled watchOS/Android device
straight from `targets`, with no host-reported availability in the path.

## 2. What the spec says

Decisive lines (line numbers at `2c3961c`):

- **K-01, §9** (`:282`, `:294`): `**K-01.** SDK namespaces (names proposed but stabilize before V1 …)` …
  `| files | read, write, list, remove in app-private sandbox; relative paths only |` — `files` is one of the
  V1 namespaces, all async.
- **K-03** (`:310`): *"Files and records remain private across apps; initial quotas watch 20 MiB per app, phones
  100 MiB (measure and adjust), explicit warnings and export."* The quota constants the registry encodes for
  `files.write` come from here — i.e. the spec budgets the app's **files** into the per-app sandbox it expects
  to exist.
- **AC-07, P0** (`:606`): *"JS loop/memory exhaustion terminated; **no ungranted filesystem**, network, native
  calls or cross-app reads."* Fail-closed satisfies *this* line, and satisfies it trivially — it is a
  negative requirement.
- **AC-09, P0** (`:608`): *"Local DB/KV **and files** isolated, **survive restart**; full disk reported; safe
  migration and selective data restore tested."* This is a positive requirement. It cannot be evidenced by a
  method that always returns `UNAVAILABLE`: there is nothing to isolate and nothing to survive a restart.
  `docs/STATUS.md:75` marks AC-09 "integration-tested" with the open item `AC-09/AC-07 native isolation
  (Android+Apple)` — *"native per-app DB/KV/**files** isolation and restart survival tests on Watch, iOS, and
  Android"* — and `clients/apple/.../AppDataIsolationTests.swift:9-14` says outright that the files half is not
  covered because there is no surface.
- **M4** (`:585`): *"M4 — persistence + safe recovery | **App local DB/KV/files**, … Test two isolated apps …"*.
- **SDK-05** (`:395`): *"Capability expansion strategy: **first release implements the concrete namespaces in §9**;
  future camera, location, motion, Bluetooth, health, contacts/calendar, NFC, advanced notifications and
  canvas/drawing are optional, platform-dependent candidates."* `files` is in §9; it is not in the deferred list.
- **SDK-04 availability** (`:391`): *"Return discoverable statuses for `supported`, `configured`, `granted`,
  `online`, `available` and reason codes… **Availability is evaluated by trusted host**, not app-supplied claims."*
  So a host may legitimately not implement something — provided it reports `supported: false`.
  **Today neither native host can**: `capabilities.status`/`capabilities.describe` are themselves undispatched on
  watchOS/iOS/Android (`clients/android/.../CapabilityBroker.kt:265-273` `SUPPORTED` set; Apple's `handle`
  default branch at `CapabilityBroker.swift:259-266`), so on device the SDK's documented detection path
  (`docs/sdk/devices.md:22-30,57-60`) also answers `UNAVAILABLE`.
- **AC-27, P0** (`:626`): *"…native/server enforce the same contract; **unsupported and denied calls have distinct
  results**."* **AC-30, P0** (`:629`): *"Cross-platform conformance tests …; mocks are distinguished from native
  evidence."*
- **W-02** (`:477`): *"Browser preview uses same actual compiled bundle …, **native SDK simulation** and
  deterministic fixture data."*
- Meta-rule (`:642`): *"Treat user-approved P-01 through P-18 and **P0 acceptance tests as requirements**"*;
  P-03 (`:28`) is *"Local JavaScript execution on all native devices"*, which `docs/STATUS.md:176` cites for the
  same open item.
- Counter-reading worth recording: `docs/ARCHITECTURE.md:180` labels the preview providers *"fake capability
  providers"*, and `SMUSH_IMPLEMENTATION_SPEC.md:340` says *"runtime feature detection handles divergence"*.
  Feature detection is the mechanism for divergence *within* a version — it does not license shipping a
  namespace that §9 lists and AC-09 (P0) requires while disabling the detector that would reveal it.

`grep` for `files.` in the spec also shows the negative side of the same contract: `:253` (no *"filesystem/network
globals"* in the guest), `:310`/`:443` (*"No arbitrary … filesystem paths"*, *"no raw filesystem path"*),
`:613` (AC-14 *"no default network/filesystem"* for backends). Those constrain **how** files must be implemented
(app-relative sandbox only, never a path passthrough); none of them says the namespace may stay unimplemented.

## 3. Per-platform reality: registry says / host does / tests prove

| Surface | Registry says | Host actually does | Tests prove |
| --- | --- | --- | --- |
| **watchOS / iOS** (`clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift`) | Implemented on `watchos`+`ios`, `offline: works`, grant `storage.files`, no `UNAVAILABLE` in errors | **Not implemented.** No `files.` case anywhere in the broker's `handle` switch (`:191-268`); the request falls through to the default branch (`:259-266`) → `UNAVAILABLE "Unsupported capability method: files.read"`, **even with `storage.files` granted and even without it**. The grant check at `:245-247` covers only `storage.*`; `db.*`/`files.*` never reach a grant test. Per-app dir exists (`appDirectory(for:)` `:635`, SQLite only) and `rejectSymbolicStoragePath` (`:615`) already guards it. `maxStorageBytes` = 20 MiB watch / 100 MiB phone (`TreeValidator.swift:24-30`) matches K-03. | `AppDataIsolationTests.testFileCapabilityHasNoSurfaceAndWritesNothing` (`:327-364`) asserts `UNAVAILABLE` for 5 escaping/granted and ungranted `files.*` calls and that no directory is created; `CapabilityBrokerStorageTests.testRegistryGrantParity` (`:155,256-330`) asserts `UNAVAILABLE` for every non-implemented method in **both** grant states. Both are JVM/simulator-green evidence only via hosted CI (`apple-simulator.yml`); nothing here was re-run. |
| **Android** (`clients/android/core/src/main/kotlin/com/smush/core/`) | Implemented on `android`, same contract | **Not implemented, but correctly ordered.** `CapabilityRegistry.kt:34-37` registers all four ids with grant `storage.files` (parity-checked against `protocol/capabilities` by `CapabilityRegistryParityTest.kt`). `CapabilityBroker.kt:72-82` enforces AC-27 order — unregistered → `UNAVAILABLE`; registered, grant missing → `DENIED`; registered + granted, not in `SUPPORTED` (`:265-273`, no `files.*`, no `db.*`) → `UNAVAILABLE "… not available on this host"`. | `CapabilityBrokerTest.kt:378-379`: `files.list` → `DENIED` ungranted, `UNAVAILABLE` with `storage.files`. `AppDataIsolationTest.kt:194-236` (JVM, escape corpus at `:200-212`): 11 escape paths × 4 methods must be refused with `DENIED`/`UNAVAILABLE`/`INVALID_ARGUMENT`, never a result, and *"files.read without the grant must be DENIED, never UNAVAILABLE"*; `AppDataIsolationInstrumentedTest.kt:175-178,243-312` does the same on-device with a real planted symlink (RR7-009, `rereview-8.md:19`; emulator CI pending at `6eb4eca`). |
| **Browser preview** (`packages/preview/src/providers/`) | Implemented on `preview`, `offline: works` | **Not implemented.** `createProviderRegistry()` registers 43 methods (`index.ts:36-49`); there is no `files` provider, so `invoke()` fails closed with `UNAVAILABLE "… not available in preview"` (`index.ts:51-56`) and `capabilities.status("files.read")` honestly returns `supported: false, reason: "unsupported"` (`providers/capabilities.ts:30-50`). It is the **only** `offline: works`, device-located, four-target namespace missing from preview — `files.*` and `navigation.*`/`notifications.*` are the entire gap. | `docs/sdk/devices.md:64-72` states it in prose ("39 of the 53 methods", "`files.*` … no preview provider") — note that sentence is itself stale: `outbox.*` **is** registered (`providers/outbox.ts:151,212,232,255`) and `log.*` is generated (`providers/log.ts:6`), so the correct count is 43 implemented / 10 missing, all of them `files.*`, `navigation.*`, `notifications.*`. |
| **SDK guest layer** (`packages/sdk`) | Facade exists | Implemented. `src/namespaces/files.ts` builds and validates args, `src/args.ts:15-23` rejects `..`/absolute paths before the bridge, `src/facades.ts:106-109` maps the facade; `packages/sdk/test/args.test.ts:25-32` covers rejections. | The app-visible behaviour today is therefore host-determined: `UNAVAILABLE` on every runtime except the mock. |
| **Mock / conformance harness** | — | `packages/sdk/test/mockHost.ts:95-101` returns canned successes for all four (mock evidence only, never device evidence, AC-30). `fixtures/conformance/cases.json` (21 cases) has **no** `files.*` case; `docs/CONFORMANCE.md:27` only proves `denied-vs-unavailable-distinct`. | Nothing here evidences a native files sandbox. |
| **Go server / backend** | Not a device target; `location: device` | No server-side files broker — correct (files are device-local per K-03; `:443` "no raw filesystem path", AC-14 backends get *"no default network/filesystem"*). Server-side per-app data is separate: `internal/appdata` (KV + quota + disk-full tests). | `internal/appdata/{appdata,diskfull,reopen,revision}_test.go` cover the *server* store, not the device surface. |

**Where the two native hosts disagree.** Android distinguishes "not permitted" from "not here"; Apple does not
(`UNAVAILABLE` in both states, asserted by `AppDataIsolationTests.swift:348-355` and
`CapabilityBrokerStorageTests.swift:316-327`). Against AC-27 ("unsupported and denied calls have distinct
results") and against Android's own rule (*"A missing grant is never reported as UNAVAILABLE"*,
`CapabilityBroker.kt:72-74`), Apple's ordering is the non-conformant one — and it is a defect worth fixing
whether or not `files.*` is ever implemented, because it hides every future grant denial (e.g. `storage.db`).

## 4. Is "UNAVAILABLE on native" spec-conformant for V1?

**No, as an end state.** AC-09 is P0 and the directive at `:642` makes P0 criteria requirements; AC-09's wording
("Local DB/KV **and files** isolated, survive restart") cannot be met by a surface that answers `UNAVAILABLE`,
and SDK-05 (`:395`) explicitly scopes V1 to "the concrete namespaces in §9", which include `files`. Keeping
`files.*` unimplemented on watchOS/iOS/Android is a scope decision, not a conformance decision — and it is also
inconsistent with the app-facing artefacts, which all advertise the namespace as available on all four targets
(§1). Two distinct violations exist today:

1. **Contract drift (registry + server + docs vs. hosts).** `targets` claims implementation
   (`protocol/capabilities/README.md`), `offline: works` claims no connectivity dependency, and the error set
   omits `UNAVAILABLE`, while all three runtime classes return `UNAVAILABLE`. `GET /api/v1/devices/{id}/capabilities`
   and `smush sdk describe --target watchos` propagate that claim to admins and agents. This alone fails
   AC-27's "native/server enforce the same contract" in spirit.
2. **Refusal-order bug on Apple.** Ungranted `files.*` must be `DENIED` before it is `UNAVAILABLE` (AC-27;
   Android does this; Apple's own tests pin the wrong behaviour).

**Yes, as a transitional state, if and only if** the registry is made honest (`targets` reduced to what the host
implements, `offline`/`errors` updated — `UNAVAILABLE` added, which `check.mjs:271-273` then *requires* once
`targets < 4`) **and** the host reports `supported: false` through `capabilities.status` **and** `db.*` is treated
the same way (identical shape: 4 targets, `works`, no `UNAVAILABLE`, unimplemented on both native hosts).
Narrowing `targets` for a v1 method is a *breaking* change by the repo's own rule
(`protocol/capabilities/README.md`: *"Additive changes only for a v1 method … Anything breaking a v1 contract gets
a new `version` record"*) and would additionally contradict `docs/sdk/devices.md:10-11` ("All 53 methods declare
all four targets"). That route is therefore a product/spec decision for the owner (it effectively rewrites AC-09's
"and files" clause), not a code fix — and it must be recorded in `docs/DECISIONS.md` + `docs/STATUS.md`, not
discovered in a review.

**Do not** narrow `targets` to `["preview"]` to make the registry look honest: preview doesn't implement it either.

## 5. Smallest conformant implementation plan

Contract, once, for all hosts (from `files.json`, so no new decisions are needed): app-relative paths matching
`^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$` with `..` rejected (the SDK already rejects client-side), 1 MiB per file,
one shared per-app 20 MiB budget (watch; 100 MiB phone per `TreeValidator`/`AppStorage.QUOTA_BYTES`), atomic
replace (`write` → `{path,sizeBytes,created}`), `list` ≤ 2000 entries with synthetic dir rows, `remove` of an
absent path succeeds with `deleted: false`, `utf8`/`base64`, UTC `modifiedAt`, errors exactly
`INVALID_ARGUMENT`/`NOT_FOUND`/`DENIED`/`QUOTA`/`INTERNAL` (+`CONFLICT` on write). Never resolve a guest path with
`open(2)` on an app-supplied string; map → `<app sandbox>/files/<normalized relative path>` after validation,
with symlink rejection. This also *raises* AC-07 evidence, since it replaces an implicit refusal with an enforced
one (`docs/THREAT-MODEL.md` should be refreshed with the new attack surface, `SEC-04`).

Order of work (each step is independently landable and CI-visible):

**Step 0 — preview first (unblocks the docs claim and the AC-30 report; ~150 lines).**
- `packages/preview/src/providers/files.ts`: in-memory `Map<string,{bytes,kind,modifiedAt}>` store + the four
  methods, mirroring `providers/storage.ts`'s shape (`createFileStore()`, `createFilesMethods(store)`), quota
  from the registry limits, `reset()`.
- Register it in `packages/preview/src/providers/index.ts` (create the store, `register(createFilesMethods(files))`,
  add `files.reset()` to `reset()`).
- Tests: `packages/preview/test/` vitest cases for round-trip (utf8+base64), `..`/absolute rejection
  (`INVALID_ARGUMENT`), `NOT_FOUND` on read/list, `QUOTA` at 1 MiB and at the app budget, `created` true/false,
  idempotent `remove`, deterministic `list` order, and `capabilities.status("files.read")` flipping to
  `available: true` only with the `storage.files` permission granted (`sim.permissions` + `getPermissionState`
  path, preview `index.ts:59-72`).
- Regenerate `docs/sdk/devices.md` wording (43+4 = 47 of 53; `files.*` implemented; `outbox.*` line fixed).

**Step 1 — Apple (watchOS + iOS, shared `SmushCore`, no app-target changes needed).**
- New `clients/apple/Packages/SmushCore/Sources/SmushCore/AppFileSandbox.swift` (~250 lines): validates +
  normalizes the relative path (no `..`, no absolute, no symlink component — reuse and widen
  `CapabilityBroker.rejectSymbolicStoragePath` (`:615`) into a shared helper), stores under
  `appDirectory(for: appId)/files/<path>` (so the existing `wipeStorage` (`:152-165`) and `wipeAllStorage`
  (`:167-186`) already delete it — verify with a test), atomic replace via temp file in the same dir +
  `FileManager` move, and a per-app byte budget shared with SQLite: `used = db.totalStoredBytes() + filesBytes`
  versus `maxStorageBytes` (`AppStorageDB.swift:207-219,236-243` already implements exactly this projection
  style, so the quota code shape is precedent, not invention).
- `CapabilityBroker.swift`: add `case "files.read", "files.write", "files.list", "files.remove":` with
  `guard grants.contains("storage.files") else { return denied(..., grant: "storage.files") }` **before** the
  dispatch — i.e. mirror Android's AC-27 order — then call the sandbox.
- Fix the refusal order for the default branch while in the file: unknown-or-unimplemented methods **that carry a
  registry grant** must return `DENIED` when the grant is missing (`AC-27`). A small static id→grant table in
  `SmushCore` (mirroring `CapabilityRegistry.kt`) is enough; the test bundle already ships
  `Tests/SmushCoreTests/Resources/capabilities/catalog.json` and reads it in `testRegistryGrantParity`.
- Tests: add to `implementedOnApple` in `CapabilityBrokerStorageTests.swift` (parity then asserts
  ungranted→`DENIED`, wrong-grant→`DENIED`, granted→not `DENIED` for free); replace
  `AppDataIsolationTests.testFileCapabilityHasNoSurfaceAndWritesNothing` (`:327-364`) with
  `testFilesAreSandboxedPerApp`: app A writes `notes/a.txt`, app B's identical `files.read`/`files.list` returns
  `NOT_FOUND`, `../<appB>/storage.sqlite` and `/etc/passwd` return `INVALID_ARGUMENT` (never `DENIED`/`UNAVAILABLE`
  with the grant, and never leak bytes), a broker re-created over the same `baseDirectory` reads the file back
  (AC-09 restart survival), 1 MiB/20 MiB `QUOTA` leaves the previous content intact, `remove` is idempotent,
  and a planted symlink under app A's files dir is refused (`XCTSkip` where the FS refuses symlinks, as
  `:494,:541` already do). The KDoc at `AppDataIsolationTests.swift:9-14` must be rewritten with the surface.
- Evidence: hosted `apple-simulator.yml` (no signing, `CODE_SIGNING_ALLOWED=NO`) on both the iOS and watchOS
  SmushCoreTests jobs; record run IDs in `docs/STATUS.md`. Still **not** hardware evidence (AC-30, N-04).

**Step 2 — Android (core + app).**
- New `clients/android/core/src/main/kotlin/com/smush/core/AppFiles.kt`: `interface AppFileStorage` (read/write/
  list/remove) + `class JvmFileStorage(root: Path, appId: String, maxFileBytes, maxAppBytes, io: CacheIo)`
  modelled on `ReleaseCache`'s injectable `CacheIo` (`ReleaseCache.kt:20-35`) so JVM tests need no Robolectric,
  with the same quarantine-on-symlink discipline (`ReleaseCache.kt:88-100`) and `ATOMIC_MOVE` replace.
- `CapabilityBroker.kt`: constructor param `files: AppFileStorage? = null`; add the four ids to `SUPPORTED`
  (`:265-273`); dispatch after the existing grant check (`:76-82` keeps the AC-27 order); `null` store → the
  current `UNAVAILABLE` (keeps existing callers/tests working until the app wires it).
- `clients/android/app/.../AppStorage.kt` (or a new `AppFileStorageImpl`): sandbox under
  `context.getNoBackupFilesDir()/apps/<sha256(appId)>/files` — deliberately *not* the SQLite `smush-<hash>.db`
  directory, and not `filesDir` (auto-backed-up); wire it in `HostBridge.kt:61` where the broker is constructed;
  extend `AppStorage`'s quota projection so KV+files share the 100 MiB K-03 budget.
- Tests: flip `CapabilityBrokerTest.kt:378-379` to `DENIED`/success, extend
  `AppDataIsolationTest.escapingGuestPathsAreRefusedAndNeverLeakAnotherInstall` so the escape corpus must yield
  `INVALID_ARGUMENT`/`NOT_FOUND`/`DENIED` (never `UNAVAILABLE`) and cross-app reads return nothing, add
  restart-survival + quota tests next to `TestValuesSurviveManagerReopen`'s Android analogue, and extend the
  instrumented `AppDataIsolationInstrumentedTest` (already plants a real symlink after RR7-009) with a
  `../<appB>/…` probe on the **implemented** surface. (`RR7-009` itself — the on-disk symlink probe and the
  `@After deleteTempRoot()` at `AppDataIsolationTest.kt:144-149` — already landed per `rereview-8.md:19`; its
  instrumented half still awaits an emulator CI run at `>= 6eb4eca`.)
- Evidence: `flock … ./gradlew --offline --no-daemon :core:test` locally, `android.yml` JVM + emulator jobs for the
  instrumentation (still pending CI proof even after `6eb4eca`).

**Step 3 — shared conformance and honesty.**
- `packages/testing`: mock host gains a stateful `files.*` fake (AC-30 `denied-vs-unavailable-distinct` must not
  accidentally become "everything is a mock"), plus a new case in `fixtures/conformance/cases.json`
  (e.g. `files-sandbox-isolation`) wired to the preview/Android/Apple test identifiers, then regenerate
  `docs/CONFORMANCE.md` via `scripts/conformance-report.mjs`.
- Add the four ids to the `files` golden fixture set under `protocol/fixtures/bridge/` (`README.md` step 3) so
  Swift/Kotlin/TS all replay the same vectors, and run `node protocol/capabilities/check.mjs` +
  `pnpm sdk:check`.
- Docs: `docs/sdk/devices.md` native dispatch table + preview paragraph, `docs/sdk/errors-and-cancellation.md`
  (`UNAVAILABLE` wording for `files.*`), `docs/THREAT-MODEL.md`, `docs/TEST-MATRIX.md`, and the AC-07/AC-09
  residual lines in `docs/STATUS.md` (`:73`, `:75`, `:176`) (the `:176` open item can then close for files, staying open for `db.*`
  until that gets the same treatment).
- Follow-up, same shape, same week: `db.*` (7 methods, `storage.db`, granted by `examples/idea-inbox/smush.toml:10`
  and yet unimplemented on **both** native hosts, while preview implements it) is the larger instance of exactly
  this gap — the AC-09 row cannot honestly close while either namespace is a facade.

**Effort:** preview ≈ 0.5 day, Android ≈ 1 day, Apple ≈ 1–1.5 days (incl. hosted-CI turnaround), docs/fixtures ≈
0.5 day. No new dependencies, no migration, no wire change: the registry, the generated types, the SDK facade and
the server's grant matrix are already in place, which is why implementation is cheaper than honest deferral.

## 6. If the owner chooses deferral instead (what honesty costs)

1. New ADR (`docs/adr/`) + `docs/DECISIONS.md` entry + `docs/STATUS.md` line: `files.*` deferred past V1, with an
   explicit note that AC-09's "and files" clause is narrowed; AC-07/AC-09 must move from "integration-tested" to
   "partial" until then, per `:642` and AC-30.
2. Registry change: `targets: []`-narrowing for all four methods → `check.mjs` then *requires* `UNAVAILABLE` in
   `errors`; regenerate `catalog.json`, `docs/sdk/`, `packages/protocol/src/generated/capabilities.ts`
   (`pnpm sdk:generate`, `sdk:check`). Because this breaks a v1 contract, `protocol/capabilities/README.md`'s
   rule points at a new `version` record rather than an edit.
3. Host honesty: implement `capabilities.describe`/`capabilities.status` on both native brokers so
   `supported: false, reason: "unsupported"` is actually answerable (SDK-04 `:391`), and fix Apple's
   `DENIED`-before-`UNAVAILABLE` order regardless.
4. Keep the fail-closed refusals and the isolation tests as they are (they are the AC-07 evidence), and correct
   `docs/sdk/devices.md` so no agent writes an app against `smush.files.write` on a watch.

Steps 2–4 are comparable in cost to Step 0 + the Apple dispatch fix, and they still leave AC-09 P0 unmet. That
asymmetry is the argument for implementing.

## 7. Sources

- `SMUSH_IMPLEMENTATION_SPEC.md:28,282,294,306,310,340,371,391,395,443,477,585,587,606,608,626,629,642`
- `docs/ARCHITECTURE.md:64,138,180,183`
- `protocol/capabilities/files.json`, `protocol/capabilities/README.md`, `protocol/capabilities/check.mjs:263-279`
- `internal/permissions/registry.go:13-30,61,84-107`, `internal/permissions/capabilities/files.json` (embedded copy),
  `internal/devices/capabilities.go:14-24`, `internal/sdkkit/describe.go:33-49`, `internal/permissions/routes.go:86-96`
- `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:191-268,600-641`,
  `clients/apple/Packages/SmushCore/Sources/SmushCore/AppStorageDB.swift:207-243`,
  `clients/apple/Packages/SmushCore/Sources/SmushCore/TreeValidator.swift:21-30`,
  `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/AppDataIsolationTests.swift:9-14,327-364`,
  `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/CapabilityBrokerStorageTests.swift:155,256-330`,
  `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources/capabilities/catalog.json`
- `clients/android/core/src/main/kotlin/com/smush/core/CapabilityRegistry.kt:20-37`,
  `clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt:61-95,265-277`,
  `clients/android/core/src/main/kotlin/com/smush/core/ReleaseCache.kt:20-35,88-100`,
  `clients/android/core/src/test/kotlin/com/smush/core/CapabilityBrokerTest.kt:378-379`,
  `clients/android/core/src/test/kotlin/com/smush/core/AppDataIsolationTest.kt:144-149,186-236`,
  `clients/android/core/src/test/kotlin/com/smush/core/CapabilityRegistryParityTest.kt:117`,
  `clients/android/app/src/main/kotlin/com/smush/app/AppStorage.kt:13-45,92`,
  `clients/android/app/src/main/kotlin/com/smush/app/HostBridge.kt:28-61`,
  `clients/android/app/src/main/kotlin/com/smush/app/HostRepository.kt:629-640`,
  `clients/android/app/src/androidTest/kotlin/com/smush/app/AppDataIsolationInstrumentedTest.kt:175-312`
- `packages/preview/src/providers/{index.ts:25-81,storage.ts:1-20,capabilities.ts:30-50,log.ts:6,outbox.ts:151}`,
  `packages/sdk/src/{namespaces/files.ts,args.ts:15-23,facades.ts:106-109}`, `packages/sdk/test/mockHost.ts:95-101`
- `docs/sdk/devices.md:1-30,60-72`, `docs/sdk/errors-and-cancellation.md:41`, `docs/CONFORMANCE.md:27`,
  `docs/STATUS.md:8,52,73,75,80,176`, `docs/reviews/{rereview-6.md:15,rereview-7.md:17,29,rereview-8.md:19,status-gap-audit-2.md:46,73}`
- `fixtures/conformance/cases.json`, `protocol/fixtures/bridge/` (no `files.*` fixture today)
