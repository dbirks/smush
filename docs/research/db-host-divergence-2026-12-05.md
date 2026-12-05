# Where Android, Apple and preview disagree on `db.*` value validation

Read-only audit, 2026-12-05. Follow-up to the `825a46b` note ("where values refused at the jsonValue
bounds both native hosts enforce; value-type contradiction stays accepted"). Nothing here was run on a
device: every claim is a line in the tree.

Files read (line numbers are the current main tree):

| surface | files |
| --- | --- |
| preview fake | `packages/preview/src/providers/db.ts` (bounds `:34-45`, `VALUE_CHECKS :200-206`, `validateValues :230-247`, `parseWhere :378-425`, `insertInto :481-518`, `updateIn :521-537`, `query :647-694`) |
| Android arg/result gate | `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt` (`DbArgs :66-261`, `DbResults :268-391`), dispatch `clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt:150-206` |
| Android SQLite port | `clients/android/app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt` (`insertInto :475-521`, `bindValue :523-558`, `updateIn :580-626`, `query :263-311`, `neverMatches :319-346`, `buildWhere :353-408`, `rowToJson :441-455`, `DATETIME_RE :735`) |
| Apple broker gate | `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift` (`db` dispatch `:1028-1214`, `parseCollectionFields :1216-1256`, `parseWhereClauses :1258-1281`, `parseQueryCursor :1315-1326`, `parseTransactionOps :1328-1372`) |
| Apple store | `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift` (`createCollection :149-238`, `query :240-326`, `insertInTransaction :367-453`, `updateInTransaction :455-549`, `decodeRow :739-777`, `buildWhereFragment :781-876`, `validateAndBindField :891-924`, `boundValueForEquality/Comparison :926-970`, `isValidRecordId :972-981`) |
| registry | `protocol/capabilities/db.json` (`$defs/jsonValue` repeated per method, e.g. insert `:520-560`, query input `:345-380`), `SMUSH_IMPLEMENTATION_SPEC.md` **K-03** (`:310`), **SDK-03** (`:371`) |

## What the contract actually says

K-03 gives the *authority* ("the Collection API validates fields, indexes and query expressions … no
untrusted SQL identifiers without validation") but no value grammar. The only machine-readable value
bounds are `$defs/jsonValue`: `string ≤ 262144` code points, `array ≤ 1024 items`, `object ≤ 1024
properties`, `propertyNames maxLength 256`, recursion **unbounded** (no depth keyword anywhere in
`protocol/capabilities/db.json`), plus `record`/`patch` `1..64 properties` with names
`^[a-z][A-Za-z0-9_]{0,63}$`. `docs/research/db-capability.md:251` adds the intended null rule — "the
registry's `null`/absent semantics on the way in **and out**".

Three things the registry does **not** say, which is the root of most rows below: (a) the wire format
of a `datetime` field (the type is only an enum member; `format` appears nowhere in
`protocol/capabilities/` — verified by grep); (b) that a value must match its **declared** field type
(the schema is plain `jsonValue`, so a `number` on a `string` field is schema-legal); (c) any depth cap
on `jsonValue`. SDK-03 forbids "a second handwritten definition of the same wire contract", so the fix
for (a)/(b) belongs in the registry text, not in three regexes.

## Divergence table

Cells are `accept` / `INVALID_ARGUMENT(IA)` / other behaviour, with file:line. "spec" = registry verdict
for the same input.

### 1. value vs declared field type

| surface | preview | Android | Apple | spec | wrong host |
| --- | --- | --- | --- | --- | --- |
| insert | IA `db.ts:230-240` | IA `AppCollections.kt:193-196` + `AppCollectionsSqlite.kt:523-558` | IA `AppCollections.swift:891-924` | silent (schema is `jsonValue`) | none — all three agree, none documents it |
| update patch | IA `db.ts:230-240,532` | IA `AppCollectionsSqlite.kt:603` | IA `AppCollections.swift:503` | silent | none |
| query `where` | **accept**, matches nothing (`db.ts:378-425`, `matchesFilter :319-336`) | **accept** → empty page (`neverMatches :319-337`) / `!=` matches all (`:331,392-395`) | **accept** → `0 = 1` / `1 = 1` fragment (`AppCollections.swift:794-808`) | silent | none — but see §4 for the *json + prefix* exception |

### 2. `datetime` format

| surface | preview | Android | Apple | spec | wrong host |
| --- | --- | --- | --- | --- | --- |
| insert | IA unless `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,6})?Z$` (`db.ts:26,202`) | IA unless `DATETIME_RE` — same **plus** `[+-]HH:MM` offsets and **1–9** fraction digits (`:529-536,735`) | **accept any string** (`:893-900` — `.datetime` shares the `.string` branch, no format check) | nothing | **Apple** (accepts `"today"`); Android wider than preview, preview narrower than Android |
| update | same | same (`:603`) | accept (`:503`) | nothing | Apple |
| query `where` | format never checked (`:411-420` only bounds length) | format never checked (`isCompatibleValue :340` — string is enough) | not checked (`:928-933`) | nothing | all three (a `datetime` filter with a garbage value is accepted everywhere, it just matches nothing) |

Consequence: `2026-12-05T10:00:00+02:00` is a valid stored value on Android and Apple, and rejected by
the preview fake and by any later tightening of Apple.

### 3. `jsonValue` bounds (depth, array items, object props, key length, string length)

| surface | preview | Android | Apple | spec | wrong host |
| --- | --- | --- | --- | --- | --- |
| insert / update record | **only** the 20 MiB app budget (`db.ts:36-37,515`): a 1 MiB string on a `string` field, a 5000-item array or a 60-level `json` value are all **accepted** | **every** value re-bounded at `AppCollections.kt:193-196 → :237-259`: string >262144 → IA, array >1024 → IA, object >1024 → IA, key >256 → IA, depth >32 → IA | length **only for `string`/`datetime`** (`:897-899`); `json` values get no length, item, property, key or depth bound (`:920-923`) | string ≤262144, array ≤1024, object ≤1024, key ≤256, **no depth cap** | **preview** (0 of 4 bounds), **Apple** (1 of 4); Android right on 4, over-strict on depth |
| query `where` | documented intersection only: `in` >1024 items (`:408-409`), over-long string on `string`/`datetime` or on `prefix` (`:411-420`) | every clause value bounded (`:143 → :237-259`) — so an over-long string on an `integer` field, or a 40-level `json` clause, is IA | `in` ≤1024 (`:824`), `prefix` ≤262144 (`:850`), text-bound `=`/`<`/`>` values on `string`/`datetime` ≤262144 (`:930,953`) | as above | Android over-strict vs schema (depth, and any-type string length); Apple under-strict (`=` on `integer` with a 300k string); preview mirrors the intersection by design (`db.ts:357-377`) |
| result path | no output validation | `DbResults.query` re-checks every returned value (`AppCollections.kt:349-358`) → `INTERNAL` if a port ever returns an out-of-bounds value | none | output `records` uses `jsonValue` | Android is the only host that enforces its own output schema |

### 4. unknown / undeclared field

| surface | preview | Android | Apple | spec | wrong host |
| --- | --- | --- | --- | --- | --- |
| insert | IA `db.ts:218-227` | IA `AppCollectionsSqlite.kt:476-478` (after `NOT_FOUND` for the collection) | IA `AppCollections.swift:380-385` | `propertyNames` pattern + "validated" (K-03) | none |
| update | IA, **checked before** the record exists (`db.ts:523 → :528`) | `NOT_FOUND` wins: row is read first (`AppCollectionsSqlite.kt:581 → :583`) | IA, checked before the row is read (`:472 → :482`) | unspecified precedence | Android (error precedence only) |
| query `where` / `orderBy` | IA `db.ts:391-393,443` | IA `AppCollectionsSqlite.kt:271-280` | IA `AppCollections.swift:270-273,280-283` | `field` pattern in schema | none — implicit primary key is treated as a text column on all three (`db.ts:403-406`, `AppCollectionsSqlite.kt:75-82`, `AppCollections.swift:786,108-113`) |

### 5. `null` for a required field (and null round-trip)

| surface | preview | Android | Apple | spec | wrong host |
| --- | --- | --- | --- | --- | --- |
| insert | IA — required + `null`/absent (`db.ts:234,242`); **but** `null` on an *optional* field is stored and comes back as `"field": null` (`:488,532`) | IA `AppCollectionsSqlite.kt:495-498`; optional `null` → SQL `NULL` → **omitted** from the returned record (`rowToJson :443`) | IA `AppCollections.swift:415-417`; optional `null` → `NULL` → omitted (`decodeRow :754`) | `db-capability.md:251` ("null/absent semantics in and out") | **preview** on the read-back shape |
| update | IA `db.ts:234,532`; `patch: {id: null}` → **CONFLICT** (`:525-527`) | IA `AppCollectionsSqlite.kt:496-498,598-600`; `patch: {id: null}` → IA "must be a string" (`:587-588`) | IA `:507-509`; `patch: {id: null}` → IA "Cannot modify primary key" (`:478-480`) | CONFLICT is a declared `db.update` error, null-pk is not specified | **preview** (different code for the same input) |
| query `where` | `= null` → three-valued logic (`db.ts:319-336`) | `= null` → `IS NULL`, `<`,`>`,`in`,`prefix` with null → empty page (`:322,361-364`) | `= null` → `IS NULL`, `!=` → `IS NOT NULL`, ordering with null → `0 = 1` (`:791-816`) | `jsonValue` allows `null` | none |

### 6. number range / NaN / integer-ness

| surface | preview | Android | Apple | spec | wrong host |
| --- | --- | --- | --- | --- | --- |
| insert | `integer`: `Number.isInteger` → **accepts `1e30`** (`db.ts:204`); `number`: `Number.isFinite` (`:203`); NaN cannot survive the bridge | `integer`: `longOrNull` → rejects `1e30` **and `3.0`** (`:537-541`); `number`: `isFinite` (`:542-547`); NaN impossible (strict kotlinx parse) | `integer`: `Int64(exactly:)` → rejects `1e30`, **accepts `3.0`** (`:902-906`); `number`: `isFinite` (`:908-912`) | registry puts no `minimum`/`maximum` on numbers; JSON has no NaN | **preview** (stores what both devices refuse); Android stricter than schema on `3.0` |
| update | same (`:532`) | same (`:603`) | same (`:503`) | — | same |
| query `where`, `limit` | `limit` `Number.isInteger` → `2.0` accepted (`:663`) | `limit`: `intOrNull` → **`2.0` is IA** (`AppCollections.kt:165-174`); `limit: null` → default 500 (`:166`) | `limit`: `Int(exactly:)` → `2.0` accepted (`CapabilityBroker.swift:1102` + `Protocol.swift:116-121`); `limit: null` → IA | `"limit": {"type":"integer",1..500}` — JSON Schema counts `2.0` as an integer, and `null` is not an integer | **Android** both ways (too strict on `2.0`, too lenient on `null`) |

### 7. id / cursor shape (adjacent, found while checking the record path)

| surface | preview | Android | Apple | spec | wrong host |
| --- | --- | --- | --- | --- | --- |
| `record[pk] = null` | host generates an id (`db.ts:488-499`) | host generates an id (`AppCollectionsSqlite.kt:484-492`) | **IA** — `record[schema.primaryKey]` present, `stringValue` nil (`AppCollections.swift:388-391`, `Protocol.swift:123-126`) | output `id` pattern only | **Apple** |
| `record[pk] = ""` | IA (pattern is `{1,128}`) (`db.ts:506`) | **treated as absent → generated id** (`:485`) | IA (`:389`) | `^[A-Za-z0-9_.:-]{1,128}$` | **Android** |
| `cursor: "007"` | IA (`db.ts:25,671`) | IA (`AppCollectionsSqlite.kt:268,734`) | accepted as offset 7 (`CapabilityBroker.swift:1315-1326`) | registry says only `type: string, maxLength: 256` | nobody per schema; the *format* is undocumented and Apple is the loose reader |
| `where: []` | IA (`db.ts:380-382`) | IA (`AppCollections.kt:126`) | IA (`CapabilityBroker.swift:1260-1266`) | `minItems: 1` | none |
| `prefix` on a `json` field | matches stored **value** only if it is a string scalar (`db.ts:329-330`) | matches the **canonical JSON text** (`AppCollectionsSqlite.kt:329,390` — `LIKE '"abc%'`) | **never matches** (`AppCollections.swift:853-855`) | undeclared | Apple vs the other two |

## Prioritized fix list

P1 changes are the ones where a guest's data is accepted by one host and rejected by another, i.e.
release-portable bugs; P2 are shape/precedence differences that only make tests disagree.

1. **Apple — validate `datetime` on write.** Smallest change: one `isValidDatetime(_:)` helper in
   `AppCollections.swift` applied in `validateAndBindField` `:893` for `.datetime`, using the regex the
   registry adopts (see 2). ~10 lines, no schema change. Pin: a `datetime` case next to
   `AppCollectionsTests.swift:41` (`dueAt` is already declared there), asserting
   `"2026-13-45T99:99:99Z"` and `"today"` are `INVALID_ARGUMENT` and `"2026-12-05T10:00:00+02:00"`
   behaves as the registry says.
2. **Registry — write the grammar down once.** Add the `datetime` pattern (and the sentence "a value
   must match its declared field type; violations on `where` are not errors but never match") to
   `db.createCollection.description` / `db.insert.description` in `protocol/capabilities/db.json`, keep
   the shape in `docs/sdk/capabilities.md`, then `pnpm sdk:gen` + `scripts/regen-sdk-fixture.sh` +
   `scripts/regen-a2ui-android-fixture.sh` + the parity rerun and fixture copies named in the worker
   rules, and `go generate ./internal/permissions/` (the copy under
   `internal/permissions/capabilities/` is produced by `internal/permissions/embed.go:5` and pinned by
   `TestRegistryCopySync`, `internal/permissions/sync_test.go:14`). Without this
   step every host change below is a fourth handwritten contract (SDK-03, `SMUSH_IMPLEMENTATION_SPEC.md:371`).
3. **preview — enforce `jsonValue` on the record path.** `packages/preview/src/providers/db.ts`: reuse
   the bounds already in the file — call a `checkValueBounds(value)` (262144 chars / 1024 items / 1024
   properties / 256 key chars, depth bounded to match 4) from `checkRecordKeys` `:218-227` so insert,
   update and transaction share it; keep the `where` behaviour as-is only after 4 lands. Pin: extend
   `packages/preview/test/db.test.ts:216` ("validates field declarations and record values").
4. **Android — stop inventing bounds the registry lacks.** `AppCollections.kt:237-259`: drop
   `MAX_VALUE_DEPTH` (or raise it to the registry's recursion limit and say so), and make `where`
   (`:143`) bound what `buildWhere` will bind as text rather than every clause, so Apple and Android
   refuse the same `where` set. Also `bindValue :538` should accept `3.0` for an `integer`
   (`doubleOrNull` → integral test) and `DbArgs.limit :166-173` should reject `JsonNull` instead of
   defaulting. Pin: `clients/android/core/src/test/kotlin/com/smush/core/CapabilityBrokerTest.kt` (a
   `DbArgs` case per rule — pure JVM, no device).
5. **Apple — bound `json` values and where-value shapes at the broker.** `CapabilityBroker.swift:1258-1281`
   should apply the `jsonValue` bounds to every `where` value (mirroring `AppCollections.kt:237-259`) and
   `AppCollections.swift:920-923` should bound the canonical-JSON text it stores. Pin: extend
   `CapabilityBrokerStorageTests.swift:12` (`testSQLiteStorageCRUDPaginationTransactionQuotaAndWipe`).
6. **preview — stop returning explicit `null`s for optional fields.** Normalise in `insertInto`/`updateIn`
   (`db.ts:488,532`) so a `null` write becomes an absent property, matching
   `AppCollectionsSqlite.kt:443` / `AppCollections.swift:754` and `docs/research/db-capability.md:251`.
   Pin: `packages/preview/test/db.test.ts:349` (registry-shaped results).
7. **Apple — accept `record[pk]: null` as "generate an id"**, and **Android — reject `record[pk]: ""`**:
   one-line conditions at `AppCollections.swift:388` and `AppCollectionsSqlite.kt:485`. Pin: the id
   tests already exist (`packages/preview/test/db.test.ts:281`, Apple `AppCollectionsTests.swift:22`,
   `CapabilityBrokerTest.kt`).
8. **preview — align the update primary-key code.** `db.ts:525-527` should return `INVALID_ARGUMENT`
   when the patched pk is not a string (devices) and keep `CONFLICT` for a different *string* pk;
   alternatively both hosts move to `CONFLICT`, which is the code the registry actually declares for
   `db.update`. Decide with 2, then pin the same call on all three surfaces.
9. **Cross-host vectors file.** The precedent already exists for exactly this class of drift: one
   byte-identical JSON file read by three suites
   (`clients/android/core/src/test/resources/config-schema-vectors.json` + its Apple copy under
   `SmushCoreTests/Resources/` + `internal/appconfig/keywords_test.go`, which asserts the copies have
   not diverged). Ship `db-value-vectors.json` the same way: one entry per row above with the expected
   `{code|accepted}` verdict, plus an Apple-side copy and preview test, so a future regex edit in one
   host fails CI in the other two. This is the only item that *keeps* the table honest.
10. **preview — document the `where` intersection after 4/5 land.** The comment block at
    `db.ts:357-377` currently encodes "what both devices do"; once 4 and 5 land it becomes "what the
    registry says" and should cite the registry, not two host files.

Not a bug, worth a line in `docs/STATUS.md`: only Android validates its own *results* against the
registry output schemas (`AppCollections.kt:268-391`); preview and Apple trust the store. A fake or a
corrupt table therefore surfaces as `INTERNAL` on Android and as a normal response elsewhere.
