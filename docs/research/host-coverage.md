# Per-host test coverage of capability methods

Generated 2026-02-07 (report-only audit). Source of truth for the method list:
`protocol/capabilities/catalog.json` (53 methods; identical id set to the namespace files
`protocol/capabilities/*.json`). Every method declares targets `watchos,ios,android,preview`.

## Regions and cell meanings

| Column | Region | What a ✓ needs |
|---|---|---|
| mock | `packages/testing/test`, `packages/sdk/test` | behaviour asserted against the mock host. The testing package (`memoryFakes`) only implements db/files/jobs/outbox/storage/voice fakes; everything else is a default-result stub in `packages/sdk/test/mockHost.ts` (`defaultResultFor`) |
| preview | `packages/preview/test` | provider invocation asserted. Preview src has **no** handler at all for `log.*`, `navigation.*`, `notifications.*` |
| golden | `protocol/fixtures/bridge/*.json` | request fixture whose `"method"` is the id; replayed by Apple `BridgeFixtureTests.swift:7` and Android `FixtureTest.kt:18` (the only two goldens sets for those hosts) |
| apple | `clients/apple/**/Tests/**/*.swift` | behaviour asserted. Apple `CapabilityBroker` implements 29 methods; the other 24 are dispatch-tested only in `testRegistryGrantParity`'s loop (`CapabilityBrokerStorageTests.swift:279`), which asserts DENIED/UNAVAILABLE |
| android | `clients/android/**/src/test`, `src/androidTest` | behaviour asserted. Android `CapabilityBroker.kt` implements the same 29 methods; `CapabilityDenialTest.kt:123/135/172` dispatches every registry row (contract-only for the rest). Server-location methods (`ai.chat`, `backend.request`, `connections.request`, `jobs.*`) are proxied by `ApiClient.kt` / the outbox, not broker handlers |
| conformance | `fixtures/conformance/cases.json` | case names the method string literally (only `transaction-rollback-atomic` does, naming db.transaction + storage.transaction) |

Markers: **✓** behavioural test · **✓d** dispatch/contract-only (grant/deny/UNAVAILABLE asserted,
result not) · **P** exercised as an outbox/ApiClient *payload*, i.e. transport is tested, handler is
server-side · **S** mockHost.ts default-result stub registration only · **n/i** no handler exists in
that host's implementation (broker answers UNAVAILABLE; nothing else to test) · **—** no reference found.
`fakes`, `files.t`, `prov`, `db.t` below abbreviate test files; full paths are relative to repo root.

| method | mock | preview | golden | apple | android | conf |
|---|---|---|---|---|---|---|
| ai.chat | S `mockHost.ts:137` | ✓ `packages/preview/test/providers.test.ts:53` | — | P `OutboxTests.swift:1054` + `Resources/outbox-replay/ai.chat.json` (`OutboxReplayContractTests.swift`) | P `ApiClientTest.kt:104` | — |
| ai.models | S `mockHost.ts:139` | — | — | ✓d `CapabilityBrokerStorageTests.swift:279` | ✓d `CapabilityDenialTest.kt:135` | — |
| apps.listInstalled | S `mockHost.ts:72` | — | — | ✓d :279 | ✓d :135 | — |
| backend.request | S `mockHost.ts:127`; sdk err `errors.test.ts:27` | ✓ `providers.test.ts:218` | — | P `OutboxTests.swift:1066` + outbox-replay fixture | P `OutboxBridgeTest.kt:59` | — |
| capabilities.describe | S `mockHost.ts:57` | — | — | ✓ `CapabilityBrokerStorageTests.swift:486` | ✓d `CapabilityRegistryParityTest.kt:117` | — |
| capabilities.status | S `mockHost.ts:59` | ✓ `providers.test.ts:57` | — | ✓ `CapabilityBrokerStorageTests.swift:403` | ✓d :117 | — |
| config.get | S `mockHost.ts:61` | ✓ `providers.test.ts:214` | — | ✓ `ConfigCacheTests.swift:21` | ✓ `CapabilityBrokerTest.kt:199`; `BridgeDispatcherTest.kt:30` | — |
| connections.list | S `mockHost.ts:124` | — | — | ✓d :279 | ✓d :135 | — |
| connections.request | S `mockHost.ts:126` | — | — | P `OutboxTests.swift:1042` + outbox-replay fixture | P `ApiClientTest.kt:103` | — |
| db.collections | ✓ `packages/testing/test/fakes.test.ts:117` | ✓ `packages/preview/test/db.test.ts:19` | — | ✓ `AppCollectionsTests.swift:148` | ✓d `CapabilityDenialTest.kt:135` | — |
| db.createCollection | ✓ `fakes.test.ts:111` | ✓ `db.test.ts:76` | — | ✓ `AppCollectionsTests.swift:30` | ✓d :135 | — |
| db.delete | ✓ `fakes.test.ts:228` | ✓ `db.test.ts:208` | — | ✓ `AppCollectionsTests.swift:288` | ✓d :135 | — |
| db.insert | ✓ `fakes.test.ts:128` | ✓ `providers.test.ts:154` | `protocol/fixtures/bridge/request-db-insert.json:4` | ✓ `AppCollectionsTests.swift:55` | ✓d :135 | — |
| db.query | ✓ `fakes.test.ts:152` | ✓ `db.test.ts:86` | `request-db-query.json:4` | ✓ `AppCollectionsTests.swift:160` | ✓ `AppDataIsolationInstrumentedTest.kt:213` | — |
| db.transaction | ✓ `fakes.test.ts:234` | ✓ `db.test.ts:30` | — | ✓ `AppDataIsolationTests.swift:912` | ✓d :135 | ✓ `cases.json:233` |
| db.update | ✓ `fakes.test.ts:223` | ✓ `db.test.ts:130` | — | ✓ `AppCollectionsTests.swift:177` | ✓d :135 | — |
| device.capabilities | S `mockHost.ts:55` | — | — | ✓d :279 (grant-free ⇒ ok asserted) | ✓ `CapabilityBrokerTest.kt:165` | — |
| device.info | S `mockHost.ts:53` | ✓ `protocol.test.ts:157` | — | ✓ `CapabilityBrokerStorageTests.swift:140` | ✓ `CapabilityBrokerTest.kt:179` | — |
| files.list | ✓ `packages/testing/test/host.test.ts:106` | ✓ `packages/preview/test/files.test.ts:144` | `request-files-list.json:4` | ✓ `AppDataIsolationTests.swift:405` | ✓ `CapabilityBrokerTest.kt:378` | — |
| files.read | ✓ `packages/testing/test/files.test.ts:54` | ✓ `preview files.test.ts:67` | `request-files-read.json:4` (+`-escape`, `-missing`) | ✓ `AppDataIsolationTests.swift:398` | ✓ `AppDataIsolationTest.kt:220`; `AppFilesAnchorTest.kt:33` | — |
| files.remove | ✓ `testing files.test.ts:123` | ✓ `preview files.test.ts:141` | `request-files-remove.json:4` (+`-again`) | ✓ `AppDataIsolationTests.swift:412` | ✓ `AppFilesToctouTest.kt:60` | — |
| files.write | ✓ `testing files.test.ts:15` | ✓ `preview files.test.ts:63` | `request-files-write.json:4` (+`-quota`) | ✓ `AppDataIsolationTests.swift:358` | ✓ `AppFilesAnchorTest.kt:24` | — |
| haptics.play | ✓(args) `packages/sdk/test/args.test.ts:52` | ✓ `providers.test.ts:206` | — | ✓d :279 | ✓ `CapabilityBrokerTest.kt:294` | — |
| jobs.cancel | ✓ `fakes.test.ts:325` | — | — | ✓d :279 | ✓d :135 | — |
| jobs.get | ✓ `fakes.test.ts:317` | ✓ `providers.test.ts:240` | — | ✓d :279 | ✓d :135 | — |
| jobs.list | ✓ `fakes.test.ts:307` | ✓ `outbox.test.ts:139` | — | ✓d :279 | ✓d :135 | — |
| jobs.submit | ✓ `fakes.test.ts:281` | ✓ `providers.test.ts:233` | — | P `OutboxTests.swift:162` + outbox-replay fixture | P `OutboxTest.kt:18` | — |
| log.debug | S `mockHost.ts:158` | n/i | — | ✓d :279 | ✓ `CapabilityBrokerTest.kt:325` | — |
| log.error | ✓(sdk) `bridge.test.ts:56` | n/i | — | ✓d :279 | ✓d `CapabilityBrokerTest.kt:355` (grantless loop) | — |
| log.info | ✓(sdk) `bridge.test.ts:57` | n/i | — | ✓d :279 | ✓ `CapabilityBrokerTest.kt:316` | — |
| log.warn | S `mockHost.ts:160` | n/i | — | ✓d :279 | ✓ `CapabilityBrokerTest.kt:330` | — |
| navigation.openApp | S `mockHost.ts:70`; mock negative `testing files.test.ts:249` | n/i | — | ✓d :279 | ✓d :172 | — |
| navigation.pop | S `mockHost.ts:69` | n/i | — | ✓d :279 | ✓d :172 | — |
| navigation.push | S `mockHost.ts:67` | n/i | — | ✓d :279 | ✓d :172 | — |
| navigation.replace | S `mockHost.ts:68` | n/i | — | ✓d :279 | ✓d :172 | — |
| notifications.permission | S `mockHost.ts:152` | n/i | — | ✓d :279 | ✓d :135 | — |
| notifications.request | S `mockHost.ts:150` | n/i | — | ✓d :279 | ✓d :135 | — |
| outbox.cancel | ✓ `fakes.test.ts:393` | ✓ `outbox.test.ts:211` | — | ✓ `OutboxTests.swift:716` | ✓ `OutboxBridgeTest.kt:46` | — |
| outbox.enqueue | ✓ `fakes.test.ts:351` | ✓ `outbox.test.ts:123` | — | ✓ `OutboxTests.swift:161` | ✓ `OutboxBridgeTest.kt:33` | — |
| outbox.retry | ✓ `fakes.test.ts:385` | ✓ `outbox.test.ts:189` | — | ✓ `OutboxTests.swift:723` | ✓ `OutboxBridgeTest.kt:48` | — |
| outbox.status | ✓ `fakes.test.ts:366` | ✓ `outbox.test.ts:127` | — | ✓ `OutboxTests.swift:702` | ✓ `OutboxBridgeTest.kt:40` | — |
| permissions.request | S `mockHost.ts:156` | ✓ `providers.test.ts:62` | — | ✓d :279 | ✓d `CapabilityRegistryParityTest.kt:116` | — |
| permissions.status | S `mockHost.ts:154` | ✓ `providers.test.ts:49` | — | ✓d :279 | ✓d :116 | — |
| storage.delete | ✓ `fakes.test.ts:45` | — | — | ✓ `CapabilityBrokerStorageTests.swift:99` | ✓ `CapabilityBrokerTest.kt:346` | — |
| storage.get | ✓ `host.test.ts:26` | ✓ `providers.test.ts:117` | `request-storage-get.json:4` | ✓ `CapabilityBrokerStorageTests.swift:25` | ✓ `CapabilityBrokerTest.kt:337` | — |
| storage.keys | ✓ `host.test.ts:172` | ✓ `providers.test.ts:121` | — | ✓ `CapabilityBrokerStorageTests.swift:58` | ✓ `CapabilityBrokerTest.kt:62` | — |
| storage.set | ✓ `host.test.ts:140` | ✓ `providers.test.ts:115` | — | ✓ `CapabilityBrokerStorageTests.swift:33` | ✓ `CapabilityBrokerTest.kt:340` | — |
| storage.transaction | ✓ `fakes.test.ts:79` | ✓ `providers.test.ts:126` | — | ✓ `CapabilityBrokerStorageTests.swift:78` | ✓ `CapabilityBrokerTest.kt:98` | ✓ `cases.json:232` |
| ui.alert | ✓(sdk) `facades.test.ts:57` | — | — | ✓d :279 | ✓d :172 | — |
| ui.toast | S `mockHost.ts:65` | — | — | ✓d :279 | ✓d :172 | — |
| voice.dictate | ✓ `fakes.test.ts:417` | ✓ `providers.test.ts:92` | — | ✓d `CapabilityBrokerStorageTests.swift:431` (asserts NOT_SUPPORTED via status) | ✓d :135 | — |
| voice.record | ✓ `fakes.test.ts:439` | — | — | ✓d :279 | ✓d :135 | — |
| voice.transcribe | ✓ `fakes.test.ts:441` | — | — | ✓d :279 | ✓d :135 | — |

Bridge goldens exist for only 7 of 53 methods (db.insert, db.query, files.list/read/remove/write,
storage.get); both mobile hosts replay the whole `request-*` set via `BridgeFixtureTests`/`FixtureTest`.
Conformance cases (`fixtures/conformance/cases.json`, 25 cases) name exactly two methods verbatim:
db.transaction and storage.transaction (case `transaction-rollback-atomic`).

## Top 15 gaps (registry targets include the host, but no behavioural test there)

1. **db.* on android** — broker implements all 7 (`CapabilityBroker.kt`), but only db.query has any
   test (`AppDataIsolationInstrumentedTest.kt:213`). collections/createCollection/insert/update/
   delete/transaction have no result-shape, constraint or pagination tests on android.
2. **permissions.request / permissions.status on apple + android** — grant-free user-initiated
   prompts; only negative dispatch (apple :279) / parity lists (android). No test of prompt,
   CANCELLED, or NOT_FOUND handling despite `permissions.request` being "user-initiated" per registry.
3. **storage.delete on preview** — implemented in preview src, zero preview tests (every other
   storage method has one at `providers.test.ts:115-133`).
4. **storage.set / keys / delete / transaction goldens** — golden bridge covers only storage.get and
   files.*; storage.transaction (an AC-30 conformance case) has no replay fixture, so mobile
   replayers never check it.
5. **db goldens** — only insert/query have fixtures; db.update/delete/transaction/createCollection/
   collections diverge silently between mobile replay and mock conformance.
6. **capabilities.describe / capabilities.status on android** — implemented by the android broker;
   tested only in the denial loop, no contract test like Apple's `testCapabilitiesStatusAndDescribeContract`.
7. **outbox.* goldens** — all four methods are behaviour-tested per host but have no bridge golden,
   so the wire envelope for the most crash-sensitive path is unpinned across hosts.
8. **jobs.get / jobs.list / jobs.cancel on apple + android** — server-proxied; only mock + preview
   exercise them. Outbox payloads use jobs.submit only; the job-read/cancel proxy is untested on mobile.
9. **connections.list on every host** — no behavioural test anywhere (mock stub, no preview test,
   broker UNAVAILABLE contract on mobile, no golden) while connections.request is proxied+tested.
10. **ai.models everywhere** — mock stub only; no preview test even though `ai.models` is implemented
    in preview src; mobile only negative dispatch.
11. **notifications.request / permission** — sensitive, consent `os-notifications`; nothing beyond
    stubs (mock) and negative dispatch (mobile). Zero positive tests on any host.
12. **voice.record / voice.transcribe on apple, android, preview** — mock fakes + preview dictate
    only; record/transcribe untested on all three hosts (apple additionally asserts NOT_SUPPORTED).
13. **ui.alert / ui.toast on apple, android, preview** — user-initiated dialogs; only the sdk
    facade test and mobile negative dispatch; no host shows/chooses/asserts a button index.
14. **navigation.push / replace / pop / openApp on apple, android, preview** — push-family is a stub
    or UNAVAILABLE contract everywhere; the only mock assertion is the deliberate UNAVAILABLE
    (`testing files.test.ts:249`). Preview/mobile app layers do route screens, but no test names these.
15. **apps.listInstalled on preview/apple/android + log.* on preview** — launcher list and the log
    sink family: preview src has no log handler or test; mobile brokers return UNAVAILABLE with no
    positive test; mock is stub-only.

Notable observations (not gaps per se): the mobile brokers each implement exactly 29 methods and the
remaining 24 have `targets` claiming all four hosts — for device-family methods (ui, navigation,
notifications, permissions, voice, apps) this means the catalog's declared targets overstate what the
mobile brokers currently do, and the only mobile coverage of the contract for those is the
deny/unavailable loop in `testRegistryGrantParity` / `CapabilityDenialTest`.

## Method

Method list extracted from namespace JSONs (== catalog, 53/53). For each method, exact `"ns.method"`
string greps over the six regions; hits in registry data files (`Resources/capabilities/catalog.json`,
`parity/counter/bundle.js`, grant tables) and `mockHost.ts` `defaultResultFor` cases were recorded as
stub/parity, not behavioural. Server-location methods counted as P when exercised only as an
outbox/ApiClient payload.
