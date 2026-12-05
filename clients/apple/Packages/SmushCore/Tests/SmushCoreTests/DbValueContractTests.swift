import Foundation
import XCTest
@testable import SmushCore

/// ADR-0037 (`docs/DECISIONS.md`): one db value contract for every host, checked on the Apple side.
///
/// The verdicts live in `AppCollections` as pure static functions (rule 1 grammar and calendar, rule 2
/// declared types, rule 3 bounds, rule 5 primary keys); the SQLite paths in that file only turn an
/// accepted value into a bound parameter, and `CapabilityBroker.handleDB` applies rule 3 to every
/// `where` value before the store sees it. So covering the functions plus a few calls through the real
/// broker covers what the device answers. Rule numbers below are ADR-0037's. The same verdicts are
/// asserted by `DbValues`/`DbArgs` on Android, by the preview fake and by the `@smush/testing` fakes,
/// and `DbValueVectorsTests` replays the shared vector file those four executors agree on.
///
/// UNVERIFIED until the Apple core lane runs this file: there is no Swift toolchain in the worker
/// sandbox, so this suite was reviewed by hand rather than executed.
final class DbValueContractTests: XCTestCase {

    /// The declaration the shared vector file uses, with one field per declared type.
    private static let collectionFields: JSONValue = [
        "id": ["type": "string", "required": true],
        "title": ["type": "string", "required": true],
        "n": ["type": "integer"],
        "amount": ["type": "number"],
        "flag": ["type": "boolean"],
        "at": ["type": "datetime"],
        "payload": ["type": "json"],
    ]

    /// `where` values that contradict a `datetime` declaration: the wrong JSON type, a wrong-shaped
    /// string and a stamp the rule 1 grammar refuses. None of them is an argument error (rule 2).
    private static let wrongTypedWhereValues: [JSONValue] = [
        .number(7), .bool(true), .object(["a": .number(1)]), .array([.number(1)]),
        .string("today"), .string("2026-13-05T10:00:00Z"), .number(3.5),
    ]

    private let context = CapabilityBroker.AppContext(
        appId: "dev.smush.dbcontract",
        deviceId: "contract-dev",
        generation: 1,
        grantedCapabilities: ["storage.db"]
    )

    private func makeBroker() -> (CapabilityBroker, URL) {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-db-contract-\(UUID().uuidString)", isDirectory: true)
        return (CapabilityBroker(baseDirectory: dir, maxStorageBytes: 20 * 1024 * 1024), dir)
    }

    private func call(
        _ broker: CapabilityBroker,
        _ method: String,
        _ args: [String: JSONValue],
        requestId: String = "c"
    ) async -> BridgeResponse {
        await broker.handle(
            BridgeRequest(requestId: requestId, method: method, args: args),
            context: context
        )
    }

    /// Registry error code of a response, `OK` when the call succeeded.
    private func code(_ response: BridgeResponse) -> String {
        guard !response.ok else {
            return "OK"
        }
        return response.error?.code.rawValue ?? "UNKNOWN"
    }

    /** A broker with the test collection declared; the caller removes `dir`. */
    private func seededBroker() async throws -> (CapabilityBroker, URL) {
        let (broker, dir) = makeBroker()
        let created = await call(
            broker,
            "db.createCollection",
            ["name": "t", "primaryKey": "id", "fields": Self.collectionFields],
            requestId: "declare"
        )
        XCTAssertTrue(created.ok, "declaring the test collection failed: \(code(created))")
        return (broker, dir)
    }

    private func insert(
        _ broker: CapabilityBroker,
        _ record: [String: JSONValue],
        requestId: String
    ) async -> BridgeResponse {
        await call(broker, "db.insert", ["collection": "t", "record": .object(record)], requestId: requestId)
    }

    private func query(_ broker: CapabilityBroker, _ clause: JSONValue, requestId: String) async -> BridgeResponse {
        await call(broker, "db.query", ["collection": "t", "where": .array([clause])], requestId: requestId)
    }

    private func clause(field: String, op: String, value: JSONValue) -> JSONValue {
        .object(["field": .string(field), "op": .string(op), "value": value])
    }

    private static func nested(_ depth: Int) -> JSONValue {
        var value: JSONValue = .number(1)
        for _ in 0 ..< depth {
            value = .array([value])
        }
        return value
    }

    // MARK: - Rule 1: the datetime grammar

    private static let goodDateTimes = [
        "2026-12-05T10:00:00Z",
        "2026-12-05T10:00:00+02:00",
        "2026-12-05T10:00:00-05:30",
        "2026-12-05T10:00:00.1Z",
        "2026-12-05T10:00:00.123456789Z",
        "2026-12-31T23:59:60Z",
        "2024-02-29T00:00:00Z",
        "2000-02-29T12:00:00.5+23:59",
        "0001-01-01T00:00:00Z",
        "2026-12-05T10:00:00+00:00",
    ]

    private static let badDateTimes = [
        "today",
        "",
        "2026-13-05T10:00:00Z",            // month 13
        "2026-00-05T10:00:00Z",            // month 00
        "2026-12-00T10:00:00Z",            // day 00
        "2026-12-32T10:00:00Z",            // day 32
        "2026-02-30T10:00:00Z",            // day invalid for the month
        "2025-02-29T10:00:00Z",            // common year, no leap day
        "1900-02-29T10:00:00Z",            // century year that is not a leap year
        "2026-12-05T24:00:00Z",            // hour 24
        "2026-12-05T10:60:00Z",            // minute 60
        "2026-12-05T10:00:61Z",            // second 61
        "2026-12-05T10:00:00+24:00",       // offset hour 24
        "2026-12-05T10:00:00+02:60",       // offset minute 60
        "2026-12-05T10:00:00",             // missing offset
        "2026-12-05T10:00:00+0200",        // offset without a colon
        "2026-12-05t10:00:00Z",            // lowercase t
        "2026-12-05T10:00:00z",            // lowercase z
        "2026-12-05 10:00:00Z",            // space separator
        "2026-12-05T10:00:00.1234567890Z", // ten fraction digits
        "2026-12-05T10:00Z",               // missing seconds
        "26-12-05T10:00:00Z",              // two-digit year
        "2026-12-05T10:00:00ZZ",           // trailing garbage
        "2026-12-05T10:00:00.Z",           // empty fraction
    ]

    /// The registry's published shape, verbatim from `db.createCollection.description`. The calendar
    /// pass may only narrow this set, never widen it, which is what `testCalendarChecks…` asserts.
    private static let registryGrammar =
        "^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,9})?(Z|[+-]\\d{2}:\\d{2})$"

    private func matchesGrammar(_ text: String) -> Bool {
        guard let range = text.range(of: Self.registryGrammar, options: .regularExpression) else {
            return false
        }
        return range == text.startIndex..<text.endIndex
    }

    func testDatetimeAcceptsExplicitOffsetsFractionsAndLeapSeconds() {
        for text in Self.goodDateTimes {
            XCTAssertTrue(AppCollections.isValidDatetime(text), "\(text) must be accepted")
        }
    }

    func testDatetimeRefusesBrokenCalendarCaseAndMissingOffset() {
        for text in Self.badDateTimes {
            XCTAssertFalse(AppCollections.isValidDatetime(text), "\(text) must be refused")
        }
    }

    func testCalendarChecksOnlyNarrowTheRegistryGrammar() {
        for text in Self.goodDateTimes + Self.badDateTimes where !matchesGrammar(text) {
            XCTAssertFalse(AppCollections.isValidDatetime(text), "\(text) breaks the published grammar")
        }
    }

    func testLeapSecondAndOffsetBoundsFollowTheRegistrySentence() {
        XCTAssertTrue(AppCollections.isValidDatetime("2026-12-31T23:59:60Z"))      // second 60 accepted
        XCTAssertFalse(AppCollections.isValidDatetime("2026-12-31T23:59:61Z"))
        XCTAssertTrue(AppCollections.isValidDatetime("2026-06-30T23:59:60+23:59")) // widest offset
        XCTAssertFalse(AppCollections.isValidDatetime("2026-06-30T23:59:60+24:00"))
    }

    func testDatetimeFieldRefusesGarbageOnWriteAndStoresAnOffsetStampAsWritten() async throws {
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let garbage = await insert(
            broker, ["id": "g1", "title": "row", "at": "today"], requestId: "dt-garbage"
        )
        XCTAssertEqual(code(garbage), "INVALID_ARGUMENT")

        let impossible = await insert(
            broker, ["id": "g2", "title": "row", "at": "2026-13-45T99:99:99Z"], requestId: "dt-impossible"
        )
        XCTAssertEqual(code(impossible), "INVALID_ARGUMENT")

        let offset = await insert(
            broker, ["id": "g3", "title": "row", "at": "2026-12-05T10:00:00+02:00"], requestId: "dt-offset"
        )
        XCTAssertEqual(code(offset), "OK")

        // Rule 1: the stored text is never normalised, so an offset stamp reads back as written.
        let readBack = await query(
            broker, clause(field: "id", op: "=", value: "g3"), requestId: "dt-read"
        )
        let records = readBack.result?["records"]?.arrayValue ?? []
        XCTAssertEqual(records.first?["at"]?.stringValue, "2026-12-05T10:00:00+02:00")

        // The patch path takes the same verdict.
        let patch = await call(
            broker, "db.update",
            ["collection": "t", "id": "g3", "patch": ["at": "2026-02-30T00:00:00Z"]],
            requestId: "dt-patch"
        )
        XCTAssertEqual(code(patch), "INVALID_ARGUMENT")
    }

    // MARK: - Rule 2: typed values

    func testIntegerValueAcceptsWholeNumbersWithinTheSafeRange() {
        let accepted: [(JSONValue, Int64)] = [
            (.number(3), 3), (.number(3.0), 3), (.number(-3.0), -3), (.number(0), 0),
            (.number(0.0), 0), (.number(3e2), 300),
            (.number(9007199254740991), 9007199254740991),
            (.number(9007199254740991.0), 9007199254740991),
            (.number(-9007199254740991), -9007199254740991),
        ]
        for (value, expected) in accepted {
            XCTAssertEqual(AppCollections.integerValue(value), expected as Int64?, "\(value) must be an integer")
        }
    }

    func testIntegerValueRefusesFractionsNonNumbersAndTheUnsafeRange() {
        let refused: [JSONValue] = [
            .number(3.5), .number(-3.5), .number(1e30), .number(9007199254740992),
            .number(9007199254740993), .number(9.007199254740992e15),
            .string("3"), .bool(true), .null, .array([.number(3)]), .object(["a": .number(1)]),
        ]
        for value in refused {
            XCTAssertNil(AppCollections.integerValue(value), "\(value) is not an integer value")
        }
    }

    func testDeclaredFieldTypesGateEveryValue() {
        let cases: [(JSONValue, AppCollections.FieldType, Bool)] = [
            (.string("s"), .string, true),
            (.number(7), .string, false),
            (.bool(true), .string, false),
            (.null, .string, false),
            (.string("2026-12-05T10:00:00Z"), .datetime, true),
            (.string("2026-13-05T10:00:00Z"), .datetime, false),
            (.string("today"), .datetime, false),
            (.number(1733392800), .datetime, false),
            (.number(3), .integer, true),
            (.number(3.0), .integer, true),
            (.number(3.5), .integer, false),
            (.string("3"), .integer, false),
            (.number(1e30), .integer, false),
            (.number(7), .number, true),
            (.number(7.5), .number, true),
            (.number(-7), .number, true),
            (.string("7"), .number, false),
            (.bool(true), .number, false),
            (.bool(true), .boolean, true),
            (.bool(false), .boolean, true),
            (.string("true"), .boolean, false),
            (.number(1), .boolean, false),
            (.null, .boolean, false),
            (.null, .json, true),
            (.array([.number(1), .object(["a": .number(2)])]), .json, true),
            (.string("text"), .json, true),
            (.number(7), .json, true),
        ]
        for (value, type, expected) in cases {
            XCTAssertEqual(
                AppCollections.matchesFieldType(type, value), expected,
                "\(value) on a \(type.rawValue) field"
            )
        }
    }

    func testWriteRejectsAValueThatContradictsItsDeclaredType() async throws {
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let cases: [(String, JSONValue)] = [
            ("title", .number(5)),                    // number on a string field
            ("title", .object(["a": .number(1)])),    // object on a string field
            ("n", .string("5")),                      // string on an integer field
            ("n", .number(3.5)),                      // fraction on an integer field
            ("flag", .string("yes")),                 // string on a boolean field
            ("flag", .number(1)),                     // number on a boolean field
            ("at", .number(1733392800)),              // number on a datetime field
        ]
        for (field, value) in cases {
            var record: [String: JSONValue] = ["id": "v1", "title": "row"]
            record[field] = value
            let response = await insert(broker, record, requestId: "typed-\(field)")
            XCTAssertEqual(code(response), "INVALID_ARGUMENT", "\(field) = \(value)")
        }
    }

    // MARK: - Rule 3: bounds on writes and every where value

    func testBoundsDepthCountsAScalarAtZero() throws {
        XCTAssertNoThrow(try AppCollections.checkValueBounds(.number(3)))
        XCTAssertNoThrow(try AppCollections.checkValueBounds(.null))
        XCTAssertNoThrow(try AppCollections.checkValueBounds(Self.nested(32)))
        XCTAssertNoThrow(try AppCollections.checkValueBounds(.object(["a": Self.nested(31)])))
        XCTAssertThrowsError(try AppCollections.checkValueBounds(Self.nested(33))) { error in
            XCTAssertEqual((error as? SmushError)?.code, .INVALID_ARGUMENT)
        }
        XCTAssertThrowsError(try AppCollections.checkValueBounds(.object(["a": Self.nested(32)]))) { error in
            XCTAssertEqual((error as? SmushError)?.code, .INVALID_ARGUMENT)
        }
    }

    func testWritePatchAndWhereValuesShareEveryBound() async throws {
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let seed = await insert(broker, ["id": "b1", "title": "row"], requestId: "seed")
        XCTAssertEqual(code(seed), "OK")

        let bigArray = JSONValue.array((1 ... 1024).map { .number(Double($0)) })
        let biggerArray = JSONValue.array((1 ... 1025).map { .number(Double($0)) })
        let bigObject = JSONValue.object(Dictionary(uniqueKeysWithValues: (1 ... 1024).map { ("k\($0)", JSONValue.number(1)) }))
        let biggerObject = JSONValue.object(Dictionary(uniqueKeysWithValues: (1 ... 1025).map { ("k\($0)", JSONValue.number(1)) }))
        let boundaries: [(String, JSONValue, Bool)] = [
            ("string 262144", .string(String(repeating: "x", count: 262144)), true),
            ("string 262145", .string(String(repeating: "x", count: 262145)), false),
            ("array 1024", bigArray, true),
            ("array 1025", biggerArray, false),
            ("object 1024 props", bigObject, true),
            ("object 1025 props", biggerObject, false),
            ("key 256", .object([String(repeating: "k", count: 256): .number(1)]), true),
            ("key 257", .object([String(repeating: "k", count: 257): .number(1)]), false),
            ("depth 32", Self.nested(32), true),
            ("depth 33", Self.nested(33), false),
        ]
        for (index, boundary) in boundaries.enumerated() {
            let label = boundary.0
            let value = boundary.1
            let verdict = boundary.2 ? "OK" : "INVALID_ARGUMENT"

            let written = await insert(
                broker, ["id": .string("ins-\(index)"), "title": .string("row"), "payload": value], requestId: "bounds-insert"
            )
            XCTAssertEqual(code(written), verdict, "db.insert \(label)")

            let patched = await call(
                broker, "db.update",
                ["collection": "t", "id": "b1", "patch": ["payload": value]],
                requestId: "bounds-update"
            )
            XCTAssertEqual(code(patched), verdict, "db.update \(label)")

            let filtered = await query(
                broker, clause(field: "payload", op: "=", value: value), requestId: "bounds-query"
            )
            XCTAssertEqual(code(filtered), verdict, "db.query where \(label)")

            let batched = await call(
                broker, "db.transaction",
                ["ops": .array([.object([
                    "op": .string("insert"), "collection": .string("t"),
                    "record": .object(["id": .string("tx-\(index)"), "title": .string("row"), "payload": value]),
                ])])],
                requestId: "bounds-transaction"
            )
            XCTAssertEqual(code(batched), verdict, "db.transaction \(label)")
        }
    }

    func testOverLongWhereStringIsRefusedEvenOnAnIntegerField() async throws {
        // Rule 3 bounds every where value; the declared type only decides matching, never the bound.
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let response = await query(
            broker,
            clause(field: "n", op: "=", value: .string(String(repeating: "x", count: 262145))),
            requestId: "where-long"
        )
        XCTAssertEqual(code(response), "INVALID_ARGUMENT")
    }

    // MARK: - Rules 1-2 on the read path: never an error, never a match

    func testWhereValueThatContradictsTheDeclarationMatchesNothingWithoutAnError() async throws {
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let seed = await insert(
            broker,
            ["id": "w1", "title": "row", "n": .number(3), "at": "2026-12-05T10:00:00Z"],
            requestId: "seed"
        )
        XCTAssertEqual(code(seed), "OK")

        for value in Self.wrongTypedWhereValues {
            let equal = await query(
                broker, clause(field: "at", op: "=", value: value), requestId: "where-eq"
            )
            XCTAssertEqual(code(equal), "OK", "where value \(value) must not be an argument error")
            XCTAssertEqual(equal.result?["records"]?.arrayValue?.count, 0, "= \(value)")

            // Rule 2 as the Android host answers it: a value the host cannot compare differs from no
            // row either, so `!=` no longer matches the whole table.
            let notEqual = await query(
                broker, clause(field: "at", op: "!=", value: value), requestId: "where-neq"
            )
            XCTAssertEqual(code(notEqual), "OK", "where value \(value)")
            XCTAssertEqual(notEqual.result?["records"]?.arrayValue?.count, 0, "!= \(value)")
        }

        let ordering = await query(
            broker, clause(field: "n", op: ">", value: .string("text")), requestId: "where-order"
        )
        XCTAssertEqual(code(ordering), "OK")
        XCTAssertEqual(ordering.result?["records"]?.arrayValue?.count, 0)

        // A `3.0` on an integer field is an integer (rule 2), so it matches the stored 3.
        let integral = await query(
            broker, clause(field: "n", op: "=", value: .number(3.0)), requestId: "where-integral"
        )
        XCTAssertEqual(code(integral), "OK")
        XCTAssertEqual(integral.result?["records"]?.arrayValue?.count, 1)

        // A malformed datetime in an `in` list never matches; the well-formed item beside it does.
        let mixedIn = await query(
            broker,
            clause(field: "at", op: "in", value: .array([.string("today"), .string("2026-12-05T10:00:00Z")])),
            requestId: "where-in"
        )
        XCTAssertEqual(code(mixedIn), "OK")
        XCTAssertEqual(mixedIn.result?["records"]?.arrayValue?.count, 1)

        // A `datetime` value that only differs in its offset matches nothing: values are not normalised.
        let otherOffset = await query(
            broker, clause(field: "at", op: "=", value: .string("2026-12-05T10:00:00+00:00")),
            requestId: "where-offset"
        )
        XCTAssertEqual(code(otherOffset), "OK")
        XCTAssertEqual(otherOffset.result?["records"]?.arrayValue?.count, 0)
    }

    // MARK: - Rule 4: null is absent

    func testNullOnAnOptionalFieldIsTheSameAsOmittingIt() async throws {
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let insertWithNull = await insert(
            broker, ["id": "n1", "title": "row", "payload": .null], requestId: "null-insert"
        )
        XCTAssertEqual(code(insertWithNull), "OK")

        let read = await query(
            broker, clause(field: "id", op: "=", value: "n1"), requestId: "null-read"
        )
        let stored = read.result?["records"]?.arrayValue?.first
        XCTAssertEqual(code(read), "OK")
        XCTAssertNil(stored?["payload"], "an explicit null must never come back")
        XCTAssertEqual(stored?["id"]?.stringValue, "n1")

        let seeded = await insert(
            broker, ["id": "n2", "title": "row", "n": .number(7)], requestId: "null-seed"
        )
        XCTAssertEqual(code(seeded), "OK")
        let removed = await call(
            broker, "db.update",
            ["collection": "t", "id": "n2", "patch": ["n": .null]],
            requestId: "null-remove"
        )
        XCTAssertEqual(code(removed), "OK")
        let afterRemove = await query(
            broker, clause(field: "id", op: "=", value: "n2"), requestId: "null-read-again"
        )
        XCTAssertNil(afterRemove.result?["records"]?.arrayValue?.first?["n"])
    }

    func testNullOnARequiredFieldIsRefusedOnWriteAndPatch() async throws {
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let insertNull = await insert(broker, ["id": "r1", "title": .null], requestId: "required-null")
        XCTAssertEqual(code(insertNull), "INVALID_ARGUMENT")

        let seed = await insert(broker, ["id": "r1", "title": "row"], requestId: "required-seed")
        XCTAssertEqual(code(seed), "OK")

        let patchNull = await call(
            broker, "db.update",
            ["collection": "t", "id": "r1", "patch": ["title": .null]],
            requestId: "required-patch"
        )
        XCTAssertEqual(code(patchNull), "INVALID_ARGUMENT")
    }

    // MARK: - Rule 5: primary keys

    func testInsertPrimaryKeyAbsentOrNullGeneratesAnythingElseIsRefused() async throws {
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let cases: [([String: JSONValue], String)] = [
            (["title": "row"], "OK"),
            (["id": .null, "title": "row"], "OK"),
            (["id": .string(""), "title": "row"], "INVALID_ARGUMENT"),
            (["id": .number(7), "title": "row"], "INVALID_ARGUMENT"),
            (["id": .bool(true), "title": "row"], "INVALID_ARGUMENT"),
            (["id": .string("bad id"), "title": "row"], "INVALID_ARGUMENT"),
            (["id": .string(String(repeating: "x", count: 129)), "title": "row"], "INVALID_ARGUMENT"),
            (["id": .string("a.b:c-d:e"), "title": "row"], "OK"),
        ]
        for (index, pair) in cases.enumerated() {
            var record = pair.0
            record["title"] = .string("row")
            let response = await insert(broker, record, requestId: "pk-\(index)")
            XCTAssertEqual(code(response), pair.1, "record \(String(describing: record))")
            let provided = pair.0["id"]
            if pair.1 == "OK", provided == nil || provided == .null {
                let generated = response.result?["id"]?.stringValue ?? ""
                XCTAssertFalse(generated.isEmpty, "a host-generated id is expected")
                XCTAssertTrue(
                    AppCollections.isValidRecordId(generated),
                    "generated id \(generated) must satisfy the registry pattern"
                )
            }
        }
    }

    func testPatchPrimaryKeyRules() async throws {
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let seed = await insert(broker, ["id": "p", "title": "row"], requestId: "pk-seed")
        XCTAssertEqual(code(seed), "OK")

        let same = await call(
            broker, "db.update",
            ["collection": "t", "id": "p", "patch": ["id": "p", "title": "renamed"]],
            requestId: "pk-same"
        )
        XCTAssertEqual(code(same), "OK", "repeating the key is a no-op patch")
        XCTAssertEqual(same.result?["id"]?.stringValue, "p")

        let moved = await call(
            broker, "db.update",
            ["collection": "t", "id": "p", "patch": ["id": .string("q")]],
            requestId: "pk-move"
        )
        XCTAssertEqual(code(moved), "CONFLICT", "a different string moves the key")

        let number = await call(
            broker, "db.update",
            ["collection": "t", "id": "p", "patch": ["id": .number(7)]],
            requestId: "pk-number"
        )
        XCTAssertEqual(code(number), "INVALID_ARGUMENT")

        let null = await call(
            broker, "db.update",
            ["collection": "t", "id": "p", "patch": ["id": .null]],
            requestId: "pk-null"
        )
        XCTAssertEqual(code(null), "INVALID_ARGUMENT", "rule 5 keeps CONFLICT for a different string")
    }

    func testPurePrimaryKeyHelpersAnswerTheSameCodes() throws {
        XCTAssertNil(try AppCollections.insertPrimaryKey(nil, fieldName: "id"))
        XCTAssertNil(try AppCollections.insertPrimaryKey(.null, fieldName: "id"))
        XCTAssertEqual(
            try AppCollections.insertPrimaryKey("n1", fieldName: "id"), "n1" as String?,
            "a plain string key is kept"
        )
        let refused: [JSONValue] = [
            .string(""), .number(5), .number(5.0), .bool(true), .array([.number(1)]), .object([:]),
            .string("bad id"), .string("é"), .string(String(repeating: "x", count: 129)),
        ]
        for value in refused {
            XCTAssertThrowsError(try AppCollections.insertPrimaryKey(value, fieldName: "id"), "\(value)") { error in
                XCTAssertEqual((error as? SmushError)?.code, .INVALID_ARGUMENT)
            }
        }
        XCTAssertNoThrow(try AppCollections.checkPatchPrimaryKey("n1", currentId: "n1", fieldName: "id"))
        XCTAssertThrowsError(try AppCollections.checkPatchPrimaryKey(.number(5), currentId: "n1", fieldName: "id")) { error in
            XCTAssertEqual((error as? SmushError)?.code, .INVALID_ARGUMENT)
        }
        XCTAssertThrowsError(try AppCollections.checkPatchPrimaryKey(.null, currentId: "n1", fieldName: "id")) { error in
            XCTAssertEqual((error as? SmushError)?.code, .INVALID_ARGUMENT)
        }
        XCTAssertThrowsError(try AppCollections.checkPatchPrimaryKey("n2", currentId: "n1", fieldName: "id")) { error in
            XCTAssertEqual((error as? SmushError)?.code, .CONFLICT)
        }
        // Rule 5 reserves INVALID_ARGUMENT for a non-string patch value; "" is a different string.
        XCTAssertThrowsError(try AppCollections.checkPatchPrimaryKey("", currentId: "n1", fieldName: "id")) { error in
            XCTAssertEqual((error as? SmushError)?.code, .CONFLICT)
        }
    }

    // MARK: - Rule 6: limit

    func testLimitDefaultsWhenAbsentRefusesNullAndKeepsIntegralDoubles() async throws {
        let (broker, dir) = try await seededBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let seed = await insert(broker, ["id": "l1", "title": "row"], requestId: "limit-seed")
        XCTAssertEqual(code(seed), "OK")

        let absent = await call(broker, "db.query", ["collection": "t"], requestId: "limit-absent")
        XCTAssertEqual(code(absent), "OK")
        XCTAssertEqual(absent.result?["records"]?.arrayValue?.count, 1)
        XCTAssertEqual(absent.result?["truncated"]?.boolValue, false)

        let integral = await call(broker, "db.query", ["collection": "t", "limit": .number(2.0)], requestId: "limit-2")
        XCTAssertEqual(code(integral), "OK", "the registry counts 2.0 an integer")

        let maxed = await call(broker, "db.query", ["collection": "t", "limit": .number(500)], requestId: "limit-500")
        XCTAssertEqual(code(maxed), "OK")

        let refused: [JSONValue] = [
            .number(0), .number(-1), .number(501), .number(2.5), .string("5"), .bool(true), .null,
            .array([.number(1)]), .number(1e30),
        ]
        for value in refused {
            let response = await call(
                broker, "db.query", ["collection": "t", "limit": value], requestId: "limit-case"
            )
            XCTAssertEqual(code(response), "INVALID_ARGUMENT", "limit \(value)")
        }
    }
}
