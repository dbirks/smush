# Is `db.*` required on the native hosts? (spec audit, no code)

Sibling of [files-capability.md](files-capability.md), which concluded `files.*` is required everywhere and
noted that `db.*` "stays open until it gets the same treatment" (§5, last bullet). Same method, same structure.

Audited: 2026-12-04 (UTC) at HEAD `a4a320b` **plus the in-flight `files.*` worker edits in this worktree** (uncommitted:
`AppFileSandbox.swift`, `AppFiles.kt`, `providers/files.ts`, and the matching broker/test changes). That matters for
this audit: the in-flight `files.*` work has already fixed Apple's `DENIED`-before-`UNAVAILABLE` ordering and has
already produced the per-app quota projection that `db.*` must join, so several of §5's steps are cheaper than they
were when `files-capability.md` was written. Static analysis only — no Apple simulator, emulator or device was run,
and nothing below claims one. Registry validated locally: `node protocol/capabilities/check.mjs` →
`OK: capability registry satisfies protocol/schemas/capability.v1.json (53 methods)`.

Trigger: the task line in `docs/research/files-capability.md`'s follow-up bullet — `db.*` is "the larger instance of
exactly this gap — the AC-09 row cannot honestly close while either namespace is a facade" (`:255`), plus the
worker-brief note that `db.*` "stays open until it gets the same treatment". This doc decides what is actually
required and what closing it takes.

## Verdict (short)

**Yes — `db.*` is required in V1, and `UNAVAILABLE` on the native hosts is not a conformant end state.** It is a
*larger* gap than `files.*` for three reasons that do not apply to files: (1) AC-09's subject **is** the local DB —
`files-capability.md` could only point at AC-09's "and files" clause, here the whole P0 line is at stake;
(2) the spec's own starter app (`examples/idea-inbox`) declares `storage.db` and persists through `db.insert`, so
the flagship cross-platform demo works in preview and does not work on a watch; (3) K-03 describes a richer
collection contract (typed fields, **indexes**, **collection versioning**, migration preview) than the registry's
7 methods can express, so the native implementation is design work, not just wiring.

Today the hosts fail **two independent ways**: no `db.*` implementation on watchOS/iOS/Android at all, and the
documented feature-detection route (`capabilities.status`) is itself undispatched on both native hosts — so a guest
cannot honestly discover the gap, it only discovers it by failing. The cheapest conformant answer is to implement
the seven methods against the contract already in `protocol/capabilities/db.json`, reusing the SQLite handles,
quota projections and disk-full handling the hosts already have (§5). Preview already implements all seven; its
remaining job is honesty fixes (op-count bound, `QUOTA`, mock/fixture shapes), not implementation.

## 1. What the registry says

`protocol/capabilities/db.json` (canonical; byte-identical copy embedded in the server at
`internal/permissions/capabilities/db.json`; 981 lines, 7 methods):

| Field | `db.collections` | `db.createCollection` | `db.query` | `db.insert` | `db.update` | `db.delete` | `db.transaction` |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `grant` | `storage.db` | `storage.db` | `storage.db` | `storage.db` | `storage.db` | `storage.db` | `storage.db` |
| `targets` | watchos, ios, android, preview | same | same | same | same | same | same |
| `location` / `interaction` | device / query | device / mutation | device / query | device / mutation | device / mutation | device / mutation | device / mutation |
| `offline` | `works` | `works` | `works` | `works` | `works` | `works` | `works` |
| `timeoutMs` | 5000 | 10000 | 5000 | 10000 | 10000 | 10000 | 10000 |
| `errors` | INVALID_ARGUMENT, DENIED, INTERNAL | +CONFLICT, QUOTA | +NOT_FOUND, QUOTA | +NOT_FOUND, CONFLICT, QUOTA | +NOT_FOUND, CONFLICT, QUOTA | +NOT_FOUND | +NOT_FOUND, CONFLICT, QUOTA |
| `limits` | — | `maxCollections` 64, `maxFields` 64 | `maxLimit` 500 | — | — | — | `maxOps` 200 |
| idempotent / sensitive | true / false | false / false | true / false | false / false | false / false | true / false | false / false |
| key shapes | — | name/field/primaryKey `^[a-z][A-Za-z0-9_]{0,63}$` | record property names same; `where` 1..32, `orderBy` 1..8, `limit` 1..500, `cursor` ≤256 | `record` 1..64 props | `id` `^[A-Za-z0-9_.:-]{1,128}$` | same `id` | `ops` 1..200, ops `insert`/`update`/`delete` |

Four points follow from the registry itself, independent of the prose spec:

- **`targets` is a claim of implementation, not aspiration.** `protocol/capabilities/README.md:53`: *"`targets` |
  Hosts that implement the method."* Declaring all four for all seven methods says all four implement them.
- **`UNAVAILABLE` is deliberately absent from every `db.*` error set** — and, in fact, from the error set of
  *every* device-located, four-target, `offline: works` method in the registry (measured over all 19 files: the 20
  methods that do declare `UNAVAILABLE` are exactly the platform-dependent and server/queued ones — `voice.*`,
  `navigation.*`, `notifications.*`, `ui.*`, `jobs.*`, `ai.*`, `backend.request`, `connections.request`,
  `haptics.play`, `permissions.request`). `check.mjs:272-273` *requires* `UNAVAILABLE` only when a method is
  platform-dependent, and forbids nothing else — so the omission is the author's choice, and `docs/sdk/devices.md:10-11`
  states the mirror image of the same contract (*"All 53 registry methods declare all four targets … it is *not* a
  claim that every host serves every method today"*). For `db.*`, `targets` + `offline: works` + the error set
  jointly say *device-local, offline, everywhere, and never "can't run here"*.
- **`QUOTA` is mandatory wherever `limits` are declared** (`check.mjs:279`), and the reverse is *not* enforced: no
  host may report `QUOTA` for a `db.*` method that lacks it. `db.collections` and `db.delete` have no `QUOTA` in
  their sets, so a per-app byte-budget overflow surfacing through `db.delete`/`db.collections` must be reported
  some other way (see §5, R4 — this is a real contract detail, not a nitpick: the AC-09 "full disk reported"
  requirement has to be evidenced by methods that can actually say so).
- **There is no `required`/`optional` field and no per-platform support flag**; availability is expressed only
  through `targets`/`offline`/`errors`, and P0/P1 only in the spec's §"acceptance criteria" table. So "is `db.*`
  optional on native?" cannot be answered from the registry — hence §2.

Generated surfaces that already treat `db.*` as live on all four hosts: `protocol/capabilities/catalog.json`,
`packages/protocol/src/generated/capabilities.ts`, `docs/sdk/capabilities.md`, the facade
`packages/sdk/src/namespaces/db.ts` (83 lines; also mirrored into every guest bundle — the compiled
`fixtures/parity/counter/bundle.js` embeds the whole `db.*` table), `smush sdk describe --target watchos`
(`internal/sdkkit/describe.go`), `GET /api/v1/sdk/capabilities?target=…` (`internal/permissions/routes.go:86`) and
`GET /api/v1/devices/{id}/capabilities` (`internal/devices/capabilities.go:14-24`, `"source": "registry"`).
**The last one is an outright overstatement today**: the server reports `db.*` as the capability set of an enrolled
watchOS/Android device straight from `targets`, with no host-reported availability anywhere in the path.

## 2. What the spec says

Decisive lines (numbers at HEAD `a4a320b`):

- **K-01, §9** (`:292`): `| db | collections, createCollection, query, insert, update, delete, transaction |` —
  `db` is one of the V1 namespaces, and the row lists all seven methods, exactly as registered.
- **K-03** (`:310`, the namespace's whole reason to exist): *"Local data: SQLite via a small abstraction …, **one
  physical DB per app namespace** plus separate trusted host DB. **Collection API validates fields, indexes and
  query expressions; parameterized operations, no untrusted SQL identifiers without validation. V1 support typed
  scalar/JSON fields, primary key, filters, ordering, limit and pagination, atomic writes. Dynamic collections are
  versioned; destructive changes require migration preview/confirmation.** No arbitrary attach, extension loading
  or filesystem paths. **Files and records remain private across apps**; initial quotas watch 20 MiB per app,
  phones 100 MiB…"* — a positive, device-local, per-app requirement, and the source of the registry's limit
  constants. Note the three clauses the registry does **not** encode: index enforcement, collection versioning,
  and migration preview/confirmation.
- **AC-09, P0** (`:608`): *"**Local DB**/KV and files isolated, **survive restart**; full disk reported; safe
  migration and selective data restore tested."* This is the sharpest difference from `files.*`: the requirement's
  *subject* is the DB. A surface that answers `UNAVAILABLE` cannot be isolated, cannot survive a restart, and
  cannot report a full disk. The server-side app-data store (`internal/appdata`) does evidence the *server* half of
  that sentence (`appdata_test.go`, `diskfull_test.go`, `reopen_test.go`) — the device half is what is missing.
- **AC-07, P0** (`:606`): *"no ungranted filesystem, network, native calls or **cross-app reads**."* Negative;
  fail-closed satisfies it. Android's instrumented probe `db-foreign-collection`
  (`AppDataIsolationInstrumentedTest.kt:213`) is exactly this shape.
- **AC-04, P0** (`:603`): *"Same signed Hello/Counter JS bundle runs in watch, iOS, Android and isolated browser
  preview; stateful button behavior consistent."* Not the counter (it uses `storage`), but the shape of the promise.
- **AC-27, P0** (`:626`) and **AC-30, P0** (`:629`): *"native/server enforce the same contract; unsupported and
  denied calls have distinct results"* / *"Cross-platform conformance tests …; mocks are distinguished from native
  evidence."*
- **SDK-05** (`:395`): *"first release implements the concrete namespaces in §9; future camera, location, motion,
  Bluetooth, health, contacts/calendar, NFC, advanced notifications and canvas/drawing are optional,
  platform-dependent candidates."* `db` is in §9 and is not in the deferred list.
- **SDK-04 availability** (`:391`): *"Return discoverable statuses for `supported`, `configured`, `granted`,
  `online`, `available` and reason codes… **Availability is evaluated by trusted host**, not app-supplied claims."*
  A host may legitimately not implement something — provided it can answer `supported: false`. **Today neither
  native host can** (see §3, detection row): `capabilities.*` is not dispatched on watchOS/iOS/Android, so the
  documented discovery path (`docs/sdk/devices.md:22-30`) answers `UNAVAILABLE` on device.
- **M4** (`:585`): *"M4 — persistence + safe recovery | **App local DB/KV/files**, … Test two isolated apps …"*.
- **Starter-app evidence** (`:318`, `:330`, and the example in-tree): the spec's own §9.1 example is
  `const id = await db.insert('ideas', {…})`, and `examples/idea-inbox/smush.toml:8` grants `capabilities =
  ["storage.db", "voice.dictate", "outbox", "jobs.submit"]` while `src/main.tsx:65,98,114` calls
  `db.insert` / `db.createCollection` / `db.query`. So the repo's canonical app is broken on native hosts today —
  and it will read that breakage as `UNAVAILABLE`, a code its declared contract says cannot happen.
- **Negative constraints worth recording so nobody "solves" this by exposing SQL**: `:47` *"No unrestricted SQL or
  raw secret retrieval by generated code."*; `:310` *"No arbitrary attach, extension loading or filesystem paths."*;
  and `docs/ARCHITECTURE.md` names the preview providers *"fake capability providers"* (`:180`) while
  `SMUSH_IMPLEMENTATION_SPEC.md:340` says *"runtime feature detection handles divergence"* — feature detection
  covers divergence *within* a version; it does not license shipping a §9 namespace whose detector is undispatched.

## 3. Per-host reality: registry says / host does / tests prove

| Surface | Registry says | Host actually does | Tests prove |
| --- | --- | --- | --- |
| **watchOS / iOS** (`clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift`) | Implemented on `watchos`+`ios`, `offline: works`, grant `storage.db`, no `UNAVAILABLE` | **Not implemented.** No `db.` case in the `handle` switch (`:205-266`); the call lands in the default branch (`:267-282`), which (after the in-flight `files.*` fix) now applies the AC-27 order: `registryGrants` (`:288`, with all seven `db.*` → `storage.db` at `:298-304`) → `DENIED` when `storage.db` is missing, else `UNAVAILABLE "Unsupported capability method: db.query"`. Infrastructure that a `db.*` implementation would reuse already exists: per-app SQLite handle at `apps/<appId>/storage.sqlite` (`:822-827`, `AppStorageDB.swift`), quota projection `storageUsageBytes = dbBytes + filesBytes` (`:132-138`), `maxStorageBytes` 20 MiB watch / 100 MiB phone (`TreeValidator.swift:25-30`), and `wipeStorage`/`wipeAllStorage` (`:152-190`) which delete the whole app directory. | `CapabilityBrokerStorageTests.testRegistryGrantParity` (`:155-378`) lists the seven `db.*` grants (`:176-182`), excludes them from `implementedOnApple` (`:264-272`) and therefore **asserts `UNAVAILABLE` for all seven with the grant held** (`:354-359`) and `DENIED` without it (`:331-344`). `AppDataIsolationTests.swift` (`:142-905`) — which the in-flight work extends to KV **and files** — has **no `db.*` case at all**, so the AC-09 "Local DB … isolated" clause has no device-side collection evidence. Nothing here was re-run (simulator-only CI: `apple-simulator.yml`). |
| **Android** (`clients/android/core/…/CapabilityBroker.kt` + `app/…/AppStorage.kt`) | Implemented on `android`, same contract | **Not implemented, ordering correct.** `CapabilityRegistry.kt:25-31` registers the seven ids with grant `storage.db` (parity-checked against `protocol/capabilities` by `CapabilityRegistryParityTest.kt`). `CapabilityBroker.kt:74-83` enforces AC-27 order: unregistered → `UNAVAILABLE`; registered, grant missing → `DENIED`; registered + granted, not in `SUPPORTED` (`:267-275`, which has `files.*` after the in-flight work but no `db.*`) → `UNAVAILABLE "… not available on this host"`. Per-app SQLite exists with a single `kv` table (`AppStorage.kt:21-23`, `databases/smush-<sha256(appId)>.db`), the shared 100 MiB quota is `quotaLock` + `projectedBytes(...) + files.usedBytes()` (`:19-34,62-70`), and `SqliteTx.kt:11-29` + `replaceOrThrow` already make `SQLITE_FULL` surface instead of being swallowed by a secondary rollback error (RR2, `rereview-8.md:20`). `HostBridge.kt:61` wires `storage`, `files` and `outbox` into the broker — there is no collections parameter to wire. | `AppDataIsolationTest.kt:212` grants `storage.db` to the escape-corpus guest but never calls a `db.*` method (the corpus is `files.*` + KV keys). `CapabilityBrokerTest.kt` has no `db.*` row at all (`:365-386` covers `storage.*`, `outbox.*`, `files.*`, unknown methods). `AppDataIsolationInstrumentedTest.kt:213` *does* probe `db.query` with another install's app id as the collection — and its refusal set (`:235`) still permits `UNAVAILABLE`, because that line is written for an unimplemented surface, whereas `:237` now asserts `files.*` must **not** answer `UNAVAILABLE` ("files surface must be implemented"). That asymmetry is the whole gap in one pair of lines. |
| **Browser preview** (`packages/preview/src/providers/db.ts`) | Implemented on `preview`, `offline: works` | **Implemented — all seven** (`createDbStore` `:90`, `createDbMethods` `:315`, registered at `providers/index.ts:29,41`, reset at `:79`): in-memory `Map` collections, `where` ops `= != < <= > >= in prefix`, multi-key `orderBy`, numeric-string cursor pagination, `CONFLICT` on duplicate id, `NOT_FOUND` on unknown collection, field-type validation, whole-store snapshot/rollback for `db.transaction`. Four honesty defects, none of them missing features: (a) `db.transaction` rejects `ops.length > 100` (`:424`) while the registry declares `maxOps: 200` (`db.json:951`) and the input schema allows 200 — a valid call is refused; (b) no `QUOTA` is reachable for `createCollection`/`query` although the registry requires the code and `check.mjs:279` derives it from `limits` (the store caps collections at 64 in the *store*, `:5-6,112`, so `QUOTA` does exist there — but there is no byte budget at all); (c) `db.insert` accepts any primary-key value as `id` (`:214-219`) without the response schema's `^[A-Za-z0-9_.:-]{1,128}$`, so a host that validates its own output would fail `INTERNAL` where preview succeeds; (d) state is per-process memory, so it never survives a preview reload — acceptable for W-02's *"deterministic fixture data"*, but it means preview proves the contract shape only, never AC-09. | `providers.test.ts:139-178` covers createCollection + 3 inserts + one filtered/ordered/paginated query. Not covered: `CONFLICT`, `NOT_FOUND`, idempotent `delete`, transaction rollback, `QUOTA`, grant absence. `capabilities.status("db.query")` correctly reports `supported: true` here (`providers/capabilities.ts:30-60`). |
| **SDK guest layer** (`packages/sdk`) | Facade exists | Implemented: `src/namespaces/db.ts` (7 calls, `db.delete` exported as `remove` **and** `delete`), `wasCreated()` helper; the facade maps at `src/facades.ts`. The facade does **no** client-side arg validation for `db.*` (unlike `files`, which rejects `..`/absolute paths before the bridge), so registry bounds ride only on the host. | App-visible behaviour is therefore host-determined: works in preview, `UNAVAILABLE`/`DENIED` on every native runtime. |
| **Mock / conformance harness** | — | `packages/sdk/test/mockHost.ts:83-93` returns canned values, and **three of them violate their own registry output schema**: `db.collections` returns `{items:[…]}` where the registry declares a top-level **array** (`db.json:6-104`), `db.createCollection` returns `{ok:true}` instead of `{name,created}`, `db.update`/`db.delete`/`db.transaction` return `{ok:true}` instead of `{id,updated}` / `{id,deleted}` / `{applied,count}`. `fixtures/conformance/cases.json` (21 cases) has **no** `db.*` case, and `protocol/fixtures/bridge/` has no `db.*` vector (only `request-storage-get.json` for a granted device call) — so no cross-language replay of these contracts exists (AC-27's *"golden fixtures"*, AC-30). | Nothing here evidences a native collection store; the mock would also let a future conformance case pass against shapes the hosts must reject. |
| **Go server / backend** | Not a device target; `location: device` | No server-side broker for `db.*` — **correct** (device-local per K-03). Two distinct server-side things must not be confused with this namespace: the server's per-app data store `internal/appdata` (KV + quota + disk-full/reopen tests, backing AC-09's server half), and the WASM **backend** guest API `smush.db.{get,set,delete,list}` (`internal/backend/wasm/guest.go:209,303`, `driver.go:9`) — a *server-side* KV over app data, documented in `docs/THREAT-MODEL.md:19`, and *not* the SDK's `db.*`. | `internal/appdata/{appdata,diskfull,reopen,revision}_test.go`. |
| **Discovery path (`capabilities.status`)** | `capabilities.status` is registered, grant-free, all four targets | Preview: implemented and honest. **watchOS/iOS/Android: not dispatched** (Apple falls into the same default branch — `registryGrants` has it as grant-free `nil`, so it answers `UNAVAILABLE`; Android's `SUPPORTED` set omits it). | On device, an app cannot distinguish "`db.*` is absent" from "`db.*` is broken", and its own declared contract told it absence was impossible. This makes honest deferral impossible today without also implementing `capabilities.*` (§6). |

**Where the two native hosts agree.** Both now refuse `db.*` in the right order (`DENIED` ungranted →
`UNAVAILABLE` granted), and both pin that behaviour in tests. The remaining disagreement is only about which
unimplemented surfaces are *allowed* to answer `UNAVAILABLE` in the shared isolation test (Android: `files.*` no,
`db.*` yes).

## 4. Is "UNAVAILABLE on native" spec-conformant for V1?

**No, as an end state.** AC-09 is P0, the directive at `:642` (`*"Treat user-approved P-01 through P-18 and P0
acceptance tests as requirements"*) makes it a requirement, and AC-09's subject is literally *"Local DB"*. SDK-05
(`:395`) scopes V1 to the §9 namespaces, which list all seven `db.*` methods. Two violations exist today:

1. **Contract drift (registry + server + docs vs. hosts).** `targets` claims implementation, `offline: works`
   claims no connectivity dependency, and the error sets omit `UNAVAILABLE`, while both native runtime classes
   return it; `GET /api/v1/devices/{id}/capabilities` and `smush sdk describe --target watchos` propagate the claim
   to admins and coding agents. Against AC-27's *"native/server enforce the same contract"* this is the same failure
   `files-capability.md` §4 called out, and it is *worse* for `db.*` because the app that trips over it is the
   in-repo starter example.
2. **Undiscoverable divergence.** SDK-04 (`:391`) makes the host the author of availability and requires typed
   statuses; the native brokers do not dispatch `capabilities.status`, so the only mechanism the spec offers for
   "this host does not have it" is unavailable on that host. AC-30's conformance suite has no `db.*` case to catch
   it, and the mock host would pass it with the wrong shapes.

**Yes, as a transitional state, only if** (a) the registry is made honest (`targets` reduced, `UNAVAILABLE` added to
`errors` — which `check.mjs:272-273` then *requires* once `targets < 4`), (b) both native brokers dispatch
`capabilities.describe`/`capabilities.status` so `supported: false, reason: "unsupported"` is actually answerable,
(c) `docs/sdk/devices.md`, the device capability endpoint and the example app stop advertising the namespace, and
(d) AC-09 moves from "integration-tested" to "partial" with the narrowed wording recorded in `docs/DECISIONS.md`.
Narrowing `targets` for a v1 method is a **breaking** change by the repo's own rule
(`protocol/capabilities/README.md:105`: *"Additive changes only for a v1 method (new optional property, new example,
widened `targets`). Anything breaking a v1 contract gets a new `version` record"*) — narrowing is not on the
additive list. It would also contradict `docs/sdk/devices.md:10-11` ("All 53 registry methods declare all four
targets"). For `db.*` that route additionally means rewriting AC-09's subject and de-granting `storage.db` in
`examples/idea-inbox/smush.toml`, i.e. un-implementing the spec's own example app.

**Do not** narrow `targets` to `["preview"]`: that is the one host that implements it today, and the result would
be a namespace that works only in the fake (W-02 calls preview the *"same actual compiled bundle"*, not a substitute
for the device).

## 5. Smallest conformant implementation plan

**The contract, once, for all hosts** (all of it already in `db.json`, so no new product decisions are needed —
with one exception, R4 below):

- Names: collection / field / primaryKey must match `^[a-z][A-Za-z0-9_]{0,63}$` (the registry schema already
  enforces this on the *args*; a host must re-check before using any of them as a SQL identifier, and must bind
  every value as a parameter — K-03 *"no untrusted SQL identifiers without validation"*). Record ids:
  `^[A-Za-z0-9_.:-]{1,128}$`.
- `createCollection` → `{name, created, version}`; an existing collection with the **same** definition replays as
  `created: false, version: n` (idempotent declaration, mirrors `files.write`'s `created` flag); a **different**
  definition → `CONFLICT` (never an implicit alter — K-03's destructive changes need preview/confirmation, and V1
  registers no migration verb).
- `query` → `{records, truncated, nextCursor?}`; all `where` clauses AND together; ops `= != < <= > >= in prefix`;
  `orderBy` up to 8 keys; `limit` 1..500 (default 500); `truncated` true iff more rows remain; unknown collection →
  `NOT_FOUND`.
- `insert` → `{id, created}`; host generates the id when the primaryKey is absent (preview's UUIDv4-shaped value is
  conformant and stays stable in tests if the counter is seeded); duplicate id → `CONFLICT`; missing/typed-wrong
  required field → `INVALID_ARGUMENT`.
- `update` → `{id, updated}`; `delete` → `{id, deleted}` and **deleting an absent id succeeds** with
  `deleted: false` (registry marks `db.delete` `idempotent: true`, and preview already does this).
- `transaction` → `{applied: true, count}`; 1..200 ops; all-or-nothing; the first failing op's error is returned
  verbatim and nothing is committed (preview's snapshot/rollback is the semantic model).
- Quotas: one shared per-app byte budget (watch 20 MiB / phone 100 MiB, K-03) across KV + files + collections,
  reported as `QUOTA` on `createCollection` / `insert` / `update` / `transaction` and, at the declared-bound level,
  on `query`'s `maxLimit`; a real full disk must surface as `QUOTA` too, not `INTERNAL` (AC-09 *"full disk
  reported"*, precedent: `SqliteTx.kt` + `replaceOrThrow`, `OutboxDiskFullTest`, Apple's `AppStorageDB` quota
  throw).
- **R4 — one genuine spec gap to decide, not to invent around**: `db.collections` and `db.delete` have no `QUOTA`
  in their error sets, so a byte-budget refusal must not be reported there. Cheapest conformant reading: enforce
  the budget on the mutation surfaces only (`insert`/`update`/`createCollection`/`transaction`) and treat
  `collections`/`delete`/`query` as read-or-shrink operations. Anything else is a registry change (adding an error
  code to a v1 method is not on `README.md:105`'s additive list, so treat it as a contract edit needing its own
  review — but it is the honest place to make it, never a host-side deviation), and must be regenerated everywhere.

Order of work (each step independently landable and CI-visible):

**Step 0 — make the already-"implemented" surfaces honest (≈0.5 day; no native code).**
- `packages/preview/src/providers/db.ts`: accept `ops.length ≤ 200` (`:424`) per `maxOps`; give the store a byte
  budget so `QUOTA` is reachable on `createCollection`/`insert`/`update`/`transaction` the way
  `providers/files.ts` and `storage.ts` do it; validate the generated/chosen id against the response pattern before
  returning it (so preview cannot emit an id a device would reject); return `created: false` on an identical
  re-declaration.
- Tests: extend `packages/preview/test/providers.test.ts:139` (or add `test/db.test.ts` alongside the in-flight
  `test/files.test.ts`) with `CONFLICT` (dup id, redefining collection), `NOT_FOUND` (query/update/delete unknown
  collection), idempotent `delete`, `INVALID_ARGUMENT` (uppercase collection name, non-string id, unknown field in
  `where`), transaction rollback (second op fails → first op invisible), `QUOTA` (byte budget and >64
  collections), 201..200-op transaction acceptance, and `capabilities.status("db.query")` flipping only with the
  `storage.db` permission.
- Fix `packages/sdk/test/mockHost.ts:83-93` to return registry-shaped results (array for `db.collections`,
  `{name,created}`, `{id,updated}`, `{applied,count}`) — otherwise the next conformance case will be green against
  shapes the hosts must reject.
- Docs: `docs/sdk/devices.md:65-71` is doubly stale. It says preview implements *"39 of the 53 methods"* and lists
  `db.*` among them as *absent from that count* while simultaneously naming it as implemented — the sentence is
  self-contradictory. Measured reality at this tree: `createProviderRegistry()` registers **47 of 53** (`db.*` all
  seven, `files.*` all four after the in-flight work, `log.*` generated from four templates at
  `providers/log.ts:4-7`), and the only six missing are `navigation.push/pop/replace/openApp` and
  `notifications.request/permission`. The later paragraph (`:71`) claiming `outbox.*` has no preview provider is
  wrong too (`providers/outbox.ts` registers all four). Regenerate the count from the registry, not by hand.

**Step 1 — Apple (watchOS + iOS, shared `SmushCore`, no app-target change).**
- New `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift` (~350 lines) driving the existing
  per-app handle in `AppStorageDB.swift` — **same `storage.sqlite` file**, new tables, so K-03's *"one physical DB
  per app namespace"* holds and `wipeStorage`/`wipeAllStorage` (`CapabilityBroker.swift:152-190`, which delete the
  app directory) already remove the collections:
  `smush_collections(name TEXT PRIMARY KEY, definition_hash TEXT, version INTEGER, fields_json TEXT,
  primary_key TEXT)` plus one table per collection (`c_<name>`) created only from whitelisted, regex-checked
  identifiers, with `CREATE INDEX` for `indexed: true` fields. Type mapping: `string`/`datetime` → TEXT,
  `integer` → INTEGER, `number` → REAL, `boolean` → INTEGER 0/1, `json` → TEXT (canonical JSON), with the
  registry's `null`/absent semantics on the way in and out.
- Quota: extend the projection that already exists — `storageUsageBytes = dbBytes + filesBytes`
  (`CapabilityBroker.swift:132-138`) — to `kvBytes + filesBytes + collectionsBytes`, using the same
  "sum of stored payload" measure the KV side uses (`AppStorageDB.swift:213-224`) and the `AppFileSandbox`
  helper; enforce before writing, exactly as `AppStorageDB.setInTransaction` (`:238-250`) does today.
- Disk full: map `SQLITE_FULL` / `SQLITE_IOERR` to `QUOTA` (mirrors the Android RR2 decision), `INTERNAL` otherwise.
- `CapabilityBroker.swift`: add `case "db.collections", "db.createCollection", "db.query", "db.insert",
  "db.update", "db.delete", "db.transaction":` with `guard grants.contains("storage.db") else { return denied(…,
  grant: "storage.db") }` **before** dispatch (the AC-27 ordering fix has already landed in the default branch as
  part of the `files.*` work, so this is a copy of the `files.*` case at `:252-256`), then call the collection
  store.
- Tests: add the seven ids to `implementedOnApple` (`CapabilityBrokerStorageTests.swift:264-272`) — the parity test
  then gives ungranted→`DENIED`, wrong-grant→`DENIED`, granted→not-`DENIED` for free (`:293-330`); add a
  `testCollectionsAreSandboxedPerApp` to `AppDataIsolationTests.swift` next to
  `testFilesAreSandboxedPerApp` (`:325`) asserting: app A creates `notes` and inserts a sentinel; app B's
  `db.query`/`db.collections` for `notes` returns `NOT_FOUND`/no rows and never leaks A's bytes; A and B may each
  own a collection named `notes` with different fields (per-namespace tables, K-03 privacy); escaping identifiers
  (`Notes`, `notes;drop`, `notes--`, 64 chars, `notes/inj`) are `INVALID_ARGUMENT` and never create a file;
  re-creating the identical collection returns `created: false`; re-creating it with different fields is
  `CONFLICT` and leaves rows untouched; a broker re-created over the same `baseDirectory` reads rows back
  (AC-09 restart survival); the shared budget refuses app A after app A's files filled it (`QUOTA`, previous rows
  intact); a `db.transaction` whose second op conflicts commits nothing; and `SQLITE_FULL` (page-count limit, the
  `OutboxDiskFullTest` technique) reports `QUOTA`.
- Evidence: hosted `apple-simulator.yml` on both the iOS and watchOS `SmushCoreTests` jobs; record run IDs in
  `docs/STATUS.md`; still **not** hardware evidence (AC-30, N-01/N-02).

**Step 2 — Android (core + app).**
- `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt`: `interface AppCollectionStorage`
  (`collections/createCollection/query/insert/update/delete/transaction`, throwing `CapabilityException` with the
  registry codes) — the broker takes a port, not a SQLite dependency, mirroring the in-flight `AppFiles.kt` /
  `AppFileStorage` split.
- `CapabilityBroker.kt`: constructor param `collections: AppCollectionStorage? = null`; add the seven ids to
  `SUPPORTED` (`:267-275`); dispatch after the existing grant check (`:76-83` keeps the AC-27 order) alongside the
  `files.` branch (`:85`); `null` port keeps today's `UNAVAILABLE` so nothing else breaks until the app wires it.
- `clients/android/app`: implement it **inside `AppStorage.kt`** (or a sibling class sharing `AppStorage`'s
  `SQLiteDatabase`), i.e. the same `databases/smush-<sha256(appId)>.db` file — K-03's one-DB rule, and
  `context.getDatabasePath(...)` already deletes the whole file on uninstall. Bump the `SQLiteOpenHelper` version
  `1 → 2` (`:21-23`) and write `onUpgrade` to lay down `smush_collections` + per-collection tables (today it is a
  no-op `Unit`); use `inTransactionKeepingCause` (`SqliteTx.kt:11-29`) and `insertWithOnConflict`/
  `replaceOrThrow` so `SQLiteFullException` propagates as `QUOTA` (RR2 precedent). Wire it at `HostBridge.kt:61`.
  Quota: extend `AppStorage`'s projection so KV + files + collections share the 100 MiB budget — the existing
  `otherBytes` seam in `AppFiles.kt:21` means the files side then follows automatically, and `lockFor(name)`
  (`AppStorage.kt:19,100`) is already the per-install lock.
- Tests: `CapabilityBrokerTest.kt` gains the `files.*` shape for db — `db.query` ungranted → `DENIED`, granted with
  a null port → `UNAVAILABLE`, granted with a fake port → `OK` (`:377-386` region); extend
  `AppDataIsolationTest.kt` (`:192-236`) with a collection corpus: `db.query`/`db.collections` of another app's
  collection yields nothing, escaping identifiers → `INVALID_ARGUMENT`, and restart survival next to
  `TestValuesSurviveManagerReopen`'s Android analogue; `AppDataIsolationInstrumentedTest.kt` — keep
  `db-foreign-collection` (`:213`) but **stop letting `db.*` pass by answering `UNAVAILABLE`**: add the same
  `assertFalse("db surface must be implemented", code == "UNAVAILABLE")` guard `:237` applies to files, and add
  probes that insert/read A's own collection, a cross-app read of B's identically-named collection, a
  `SQLITE_FULL`-style refusal and a restart-survival read after re-opening `AppStorage`.
- Evidence: `flock ~/.cache/pi-orch/smush/gradle.lock ./gradlew --offline --no-daemon -Pkotlin.compiler.execution.strategy=in-process :core:test`
  locally; `android.yml` JVM + emulator jobs for the instrumentation (emulator proof still pending, `>= 6eb4eca`).

**Step 3 — shared conformance and honesty (closes the gap that `files.*` also depends on).**
- `fixtures/conformance/cases.json`: add `db-sandbox-isolation` and `db-transaction-atomic` (and the `files.*`
  siblings `files-capability.md` asked for), wired to the preview/Android/Apple test identifiers, then regenerate
  `docs/CONFORMANCE.md` via `scripts/conformance-report.mjs`. AC-30 needs at least one case where `db.*` is denied
  *and* one where it is unsupported — `denied-vs-unavailable-distinct` currently proves that on some other surface.
- `protocol/fixtures/bridge/`: add `db` goldens (`request-db-insert.json` / `response-db-insert.json` /
  `response-error-denied-db.json`) so Swift/Kotlin/TS replay the same vectors (README step 3), then
  `node protocol/capabilities/check.mjs` and `pnpm sdk:check`.
- Dispatch `capabilities.describe` + `capabilities.status` on both native brokers (grant-free, so `supported:false`
  is always answerable). This is required by SDK-04 for **every** unimplemented namespace and is the cheapest way
  to make future deferrals honest — it is also what lets `smush sdk describe` / the devices endpoint stay word-for-word
  registry-derived while `GET /api/v1/devices/{id}/capabilities` gains a second, host-reported section
  (`internal/devices/capabilities.go:14-24`) instead of pretending.
- Docs: `docs/sdk/devices.md` (preview count + the `db.*` sentence + the native dispatch table `:80-91`, which the
  in-flight `files.*` work must also update), `docs/sdk/errors-and-cancellation.md` (`UNAVAILABLE` wording for
  `db.*`), `docs/THREAT-MODEL.md` (new attack surface: SQL identifier injection, cross-app collection shadowing,
  unbounded `where`/`orderBy` fan-out — `SEC-04`), `docs/TEST-MATRIX.md`, and `docs/STATUS.md`: the AC-09 row
  (`:75`) and the open item at `:22`/`:176` can then close for `db` — the AC-09 row must **not** close while either
  `db.*` or `files.*` is a facade, because the row's own wording is *"Local DB/KV and files"*.

**Effort:** preview honesty ≈ 0.5 day; Apple ≈ 1.5–2 days (the collection DDL/type/quota mapping is real work and
has no `files.*` analogue); Android ≈ 1–1.5 days (helper upgrade + shared quota + instrumented probes); conformance
fixtures/docs ≈ 0.5 day. No new dependency, no wire change, no control-plane migration: the registry, generated
types, SDK facade and grant matrix already exist. Unlike `files.*`, this plan touches a *schema version* on
Android (`onUpgrade`) and adds tables inside an existing SQLite file on Apple, so the "safe migration" clause of
AC-09 is in scope for the change itself.

## 6. If the owner chooses deferral instead (what honesty costs)

1. New ADR + `docs/DECISIONS.md` entry + `docs/STATUS.md` line: `db.*` deferred past V1, explicitly narrowing
   AC-09's *"Local DB"* clause to the server-side app-data store, and moving AC-09 (and the K-03 row, `:125`) from
   "integration-tested" to "partial" per `:642` and AC-30.
2. Registry change: reduce `targets` on all seven methods (which `check.mjs:272-273` then forces `UNAVAILABLE` into
   `errors`), regenerate `catalog.json`, `docs/sdk/`, `packages/protocol/src/generated/capabilities.ts`
   (`pnpm sdk:generate` + `sdk:check`). Because this breaks a v1 contract, `README.md:105` points at a **new
   `version` record**, not an edit.
3. De-grant the example: `examples/idea-inbox/smush.toml:8` must drop `storage.db` and `src/main.tsx` must move to
   `storage.*` (or the example gains a `capabilities.status()` gate and a KV fallback) — the spec's §9.1 example
   (`:318`) then needs the same note, since it is quoted as the public API shape.
4. Host honesty: implement `capabilities.describe`/`capabilities.status` on both native brokers (SDK-04 `:391`) and
   keep every fail-closed refusal and isolation test exactly as it is (that is AC-07's evidence).
5. Correct `docs/sdk/devices.md` and stop rendering `db.*` into
   `GET /api/v1/devices/{id}/capabilities` as though the device served it.

Steps 2–4 cost about what Step 0 plus the Apple/Android dispatch does, and still leave AC-09 P0 unmet and the
in-repo starter app non-functional on native — a strictly worse trade than for `files.*`, where AC-09's subject was
the trailing "and files" clause.

## 7. Sources

- `SMUSH_IMPLEMENTATION_SPEC.md:47,282,292,310,318,330,340,391,395,477,585,603,606,608,626,629,642`
- `docs/ARCHITECTURE.md:138,180`
- `protocol/capabilities/db.json:1-981` (ids `:6,126,252,491,612,738,809`; limits `:223-224,462,951`),
  `protocol/capabilities/README.md:23,48-64,105`, `protocol/capabilities/check.mjs:232,263-279`
- `internal/permissions/registry.go:13-30,61,84-107`, `internal/permissions/capabilities/db.json` (embedded copy, 7 ids),
  `internal/permissions/routes.go:86-95`, `internal/devices/capabilities.go:10-24`, `internal/sdkkit/describe.go`
- `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:152-190,205-282,288-330,822-860`,
  `…/AppStorageDB.swift:56-70,182-224,238-250`, `…/TreeValidator.swift:21-30`, `…/AppFileSandbox.swift:52-104` (in-flight),
  `clients/apple/Packages/SmushCore/Tests/SmushCoreTests/CapabilityBrokerStorageTests.swift:155-378`,
  `…/AppDataIsolationTests.swift:1-16,142-217,256-280,325-,865-` (in-flight),
  `…/Tests/SmushCoreTests/Resources/capabilities/catalog.json`
- `clients/android/core/src/main/kotlin/com/smush/core/CapabilityRegistry.kt:25-31`,
  `…/CapabilityBroker.kt:61-95,267-275`, `…/AppFiles.kt:15-101` (in-flight),
  `clients/android/core/src/test/kotlin/com/smush/core/CapabilityBrokerTest.kt:365-386`,
  `…/AppDataIsolationTest.kt:192-236`, `…/CapabilityRegistryParityTest.kt`,
  `clients/android/app/src/main/kotlin/com/smush/app/AppStorage.kt:13-101`, `…/SqliteTx.kt:11-29`, `…/HostBridge.kt:52-62`,
  `clients/android/app/src/androidTest/kotlin/com/smush/app/AppDataIsolationInstrumentedTest.kt:40-60,190-245`,
  `clients/android/app/src/test/…/OutboxDiskFullTest.kt:39-52`
- `packages/preview/src/providers/{index.ts:25-81,db.ts:1-433,capabilities.ts:30-60,files.ts}` (in-flight),
  `packages/preview/test/{providers.test.ts:139-178,files.test.ts}` (in-flight),
  `packages/sdk/src/namespaces/db.ts`, `packages/sdk/src/facades.ts`, `packages/sdk/test/mockHost.ts:83-93`
- `docs/sdk/devices.md:10-11,43,60-91`, `docs/CONFORMANCE.md`, `docs/THREAT-MODEL.md:19`,
  `docs/STATUS.md:22,46,70,73,75,125,176`, `docs/research/files-capability.md` (§5 last bullet, §6)
- `fixtures/conformance/cases.json` (21 cases, no `db.*`), `protocol/fixtures/bridge/` (no `db.*` vector),
  `examples/idea-inbox/{smush.toml:8,src/main.tsx:65,98,114}`
