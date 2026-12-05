import Foundation
import XCTest
@testable import SmushCore

/// ADR-0037 shared value vectors: the same `db-value-vectors.json` the preview fake, the
/// `@smush/testing` fakes and the Android core suite read, replayed through the Apple host.
///
/// The module copy (`Tests/SmushCoreTests/Resources/db-value-vectors.json`) is byte-identical to
/// `protocol/fixtures/db-value-vectors.json`; `TestSharedDbValueVectorsCopiesAreIdentical` in
/// `internal/appconfig/db_value_vectors_test.go` fails the control-plane suite when the copies drift,
/// which is the point: a grammar or bound edited in one host then fails CI in the other three.
///
/// Each vector gets a fresh broker over an empty temporary directory, declares its collection with an
/// ordinary `db.createCollection`, applies its `setup` calls, makes the call under test and then applies
/// any `after` follow-up calls (`RR39-006`'s shape for pinning that a refused `db.transaction` applied
/// none of its ops), so what is exercised is the guest-facing path: `CapabilityBroker.handleDB` (argument
/// layer, rule 3 on every `where` value, rule 6 on `limit`) and the SQLite store behind it (rules 1-2,
/// 4, 5, plus the all-or-nothing `inTransaction` wrapper a batch runs inside).
///
/// UNVERIFIED until the Apple core lane runs this file: there is no Swift toolchain in the worker
/// sandbox, so this runner was reviewed by hand rather than executed.
final class DbValueVectorsTests: XCTestCase {

    // MARK: - the vector file

    private struct VectorDocument: Decodable {
        let vectors: [JSONValue]
    }

    func testSharedValueVectorsProduceTheContractedVerdicts() async throws {
        let source = try TestResources.loadString(name: "db-value-vectors", ext: "json")
        let document = try JSONDecoder().decode(VectorDocument.self, from: Data(source.utf8))
        XCTAssertFalse(document.vectors.isEmpty, "the shared vector list holds no vectors")

        var seen: Set<String> = []
        for element in document.vectors {
            let vector = try XCTUnwrap(element.objectValue, "a vector is not an object")
            let id = try XCTUnwrap(vector["id"]?.stringValue, "a vector has no id")
            XCTAssertTrue(seen.insert(id).inserted, "duplicate vector '\(id)'")
            try await run(vector, label: id)
        }
    }

    private func run(_ vector: [String: JSONValue], label: String) async throws {
        let definition = try XCTUnwrap(
            vector["collection"]?.objectValue, "\(label): no collection declaration"
        )
        let op = try XCTUnwrap(vector["op"]?.stringValue, "\(label): no op")
        let expected = try XCTUnwrap(vector["expect"]?.objectValue, "\(label): no expectation")

        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-db-vectors-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let broker = CapabilityBroker(baseDirectory: dir, maxStorageBytes: 20 * 1024 * 1024)
        let context = CapabilityBroker.AppContext(
            appId: "dev.smush.vectors",
            deviceId: "vector-dev",
            generation: 1,
            grantedCapabilities: ["storage.db"]
        )

        func invoke(_ method: String, _ args: [String: JSONValue], requestId: String) async -> BridgeResponse {
            await broker.handle(
                BridgeRequest(requestId: requestId, method: method, args: args), context: context
            )
        }
        func verdict(_ response: BridgeResponse) -> String {
            guard !response.ok else {
                return "OK"
            }
            return response.error?.code.rawValue ?? "UNKNOWN"
        }
        // One call's verdict against its `expect`: `{code}` for the registry error the call must answer,
        // otherwise success plus every key `result` names. Used for the call under test and for `after`.
        func assertVerdict(
            _ response: BridgeResponse, _ expectation: [String: JSONValue], _ what: String
        ) {
            if let wantCode = expectation["code"]?.stringValue {
                XCTAssertEqual(verdict(response), wantCode, "\(label): \(what) verdict")
                return
            }
            XCTAssertEqual(verdict(response), "OK", "\(label): \(what) must succeed")
            guard let result = response.result?.objectValue else {
                XCTFail("\(label): \(what) returned a non-object result")
                return
            }
            DbValueVectorsTests.assertResult(result, expected: expectation["result"]?.objectValue, label: "\(label): \(what)")
        }

        // The declaration under test is itself an ordinary call, except for the vectors whose call under
        // test *is* the declaration (rule 1 constrains writes, not the declaration of a field type).
        if op != "createCollection" {
            let declared = await invoke(
                "db.createCollection", Self.declaration(from: .object(definition)), requestId: "declare"
            )
            XCTAssertEqual(verdict(declared), "OK", "\(label): declaring the vector collection failed")
        }

        for step in vector["setup"]?.arrayValue ?? [] {
            guard let item = step.objectValue else {
                XCTFail("\(label): a setup step is not an object")
                return
            }
            let stepOp = try XCTUnwrap(item["op"]?.stringValue, "\(label): a setup step has no op")
            let stepArgs = try XCTUnwrap(
                item["args"]?.objectValue, "\(label): a setup step has no args"
            )
            let response = await invoke(
                "db.\(stepOp)",
                Self.expandArgs(stepArgs, definition: definition),
                requestId: "setup-\(stepOp)"
            )
            // A setup call that does not succeed is a failure of this host, never an expected outcome.
            XCTAssertEqual(verdict(response), "OK", "\(label): setup db.\(stepOp) failed")
        }

        let callArgs = try XCTUnwrap(
            vector["args"]?.objectValue, "\(label): the call under test has no args"
        )
        let response = await invoke(
            "db.\(op)", Self.expandArgs(callArgs, definition: definition), requestId: "call"
        )
        assertVerdict(response, expected, "db.\(op)")

        // An `after` entry is an ordinary follow-up call judged by its own `expect` — the shape the file
        // uses to pin the state a call left behind (a refused db.transaction applies none of its ops).
        for step in vector["after"]?.arrayValue ?? [] {
            guard let item = step.objectValue else {
                XCTFail("\(label): an after step is not an object")
                return
            }
            let stepOp = try XCTUnwrap(item["op"]?.stringValue, "\(label): an after step has no op")
            let stepArgs = try XCTUnwrap(
                item["args"]?.objectValue, "\(label): an after step has no args"
            )
            let stepExpect = try XCTUnwrap(
                item["expect"]?.objectValue, "\(label): an after step has no expect"
            )
            let follow = await invoke(
                "db.\(stepOp)",
                Self.expandArgs(stepArgs, definition: definition),
                requestId: "after-\(stepOp)"
            )
            assertVerdict(follow, stepExpect, "after db.\(stepOp)")
        }
    }

    /// The `db.createCollection` arguments of a vector's `collection` declaration.
    private static func declaration(from collection: JSONValue) -> [String: JSONValue] {
        var args: [String: JSONValue] = [:]
        for key in ["name", "primaryKey", "fields"] {
            if let value = collection[key] {
                args[key] = value
            }
        }
        return args
    }

    /// Only the keys the vector names are compared; a host may return more. `records` is compared
    /// element-wise and in full, so an absent property (rule 4) is observable, and a `{"$match": …}`
    /// value stands for any string matching the pattern (a host-generated primary key).
    private static func assertResult(
        _ result: [String: JSONValue], expected: [String: JSONValue]?, label: String
    ) {
        for (key, want) in expected ?? [:] {
            let properties = want.objectValue
            if let properties, properties.count == 1, let pattern = properties["$match"]?.stringValue {
                let text = result[key]?.stringValue
                XCTAssertNotNil(text, "\(label): result.\(key) is not a string")
                if let text, let range = text.range(of: pattern, options: .regularExpression) {
                    XCTAssertEqual(
                        range, text.startIndex..<text.endIndex,
                        "\(label): result.\(key) = \(text) does not match \(pattern)"
                    )
                } else {
                    XCTFail("\(label): result.\(key) does not match \(pattern)")
                }
                continue
            }
            if key == "records", case .array(let wantRows) = want, case .array(let gotRows)? = result[key] {
                XCTAssertEqual(gotRows.count, wantRows.count, "\(label): result.records length")
                for index in 0 ..< min(gotRows.count, wantRows.count) {
                    XCTAssertEqual(gotRows[index], wantRows[index], "\(label): result.records[\(index)]")
                }
                continue
            }
            XCTAssertEqual(result[key], want as JSONValue?, "\(label): result.\(key)")
        }
    }

    // MARK: - the three size shorthands the vector file documents

    /// The container kind a shorthand's destination expects: an `in` value and a `json` field hold an
    /// array, every other field a string.
    private enum Container {
        case text
        case array
    }

    /// The declared type of `field`; an undeclared primary key is a text column on every host.
    private static func declaredType(_ definition: [String: JSONValue], _ field: String) -> String {
        let fields = definition["fields"]?.objectValue ?? [:]
        let primaryKey = definition["primaryKey"]?.stringValue ?? "id"
        if field == primaryKey, fields[field] == nil {
            return "string"
        }
        return fields[field]?["type"]?.stringValue ?? "string"
    }

    private static func expandArgs(
        _ args: [String: JSONValue], definition: [String: JSONValue]
    ) -> [String: JSONValue] {
        var expanded = args
        for key in ["record", "patch"] {
            guard let body = args[key]?.objectValue else {
                continue
            }
            var values: [String: JSONValue] = [:]
            for (field, value) in body {
                let container: Container = declaredType(definition, field) == "json" ? .array : .text
                values[field] = expand(value, container: container)
            }
            expanded[key] = .object(values)
        }
        if let clauses = args["where"]?.arrayValue {
            var items: [JSONValue] = []
            items.reserveCapacity(clauses.count)
            for clause in clauses {
                guard let item = clause.objectValue else {
                    items.append(clause)
                    continue
                }
                let field = item["field"]?.stringValue ?? ""
                let op = item["op"]?.stringValue ?? ""
                let container: Container =
                    (op == "in" || declaredType(definition, field) == "json") ? .array : .text
                var mapped: [String: JSONValue] = [:]
                for (name, value) in item {
                    mapped[name] = name == "value" ? expand(value, container: container) : value
                }
                items.append(.object(mapped))
            }
            expanded["where"] = .array(items)
        }
        // `db.transaction` carries nested `record`/`patch` bodies, so an `ops` entry is expanded by the
        // same rule against the same declaration (as `DbValueVectorsPortInstrumentedTest` expands it too).
        if let ops = args["ops"]?.arrayValue {
            expanded["ops"] = .array(
                ops.map { item in
                    guard let op = item.objectValue else {
                        return item
                    }
                    return .object(expandArgs(op, definition: definition))
                }
            )
        }
        return expanded
    }

    /// `{"$repeat": ["a", 262145]}` is the string `"a"` 262145 times, or — when the first element is not
    /// a string, or the destination is an array — an array holding that value that many times.
    /// `{"$props": 1025}` is an object of the properties `k0..k1024`, each the integer 1.
    /// `{"$depth": 33}` is an object nested 33 levels deep, `{"k": {"k": … 1}}`, whose leaf sits at
    /// depth 33 counting a scalar as 0.
    private static func expand(_ value: JSONValue, container: Container) -> JSONValue {
        switch value {
        case .array(let items):
            return .array(items.map { expand($0, container: container) })
        case .object(let properties):
            if properties.count == 1 {
                if let parts = properties["$repeat"]?.arrayValue,
                   parts.count == 2, let count = parts[1].intValue, count >= 0 {
                    if container == .array {
                        return .array(Array(repeating: parts[0], count: count))
                    }
                    if case .string(let text) = parts[0] {
                        return .string(String(repeating: text, count: count))
                    }
                    return .array(Array(repeating: parts[0], count: count))
                }
                if let count = properties["$props"]?.intValue, count >= 0 {
                    var object: [String: JSONValue] = [:]
                    object.reserveCapacity(count)
                    for index in 0 ..< count {
                        object["k\(index)"] = .number(1)
                    }
                    return .object(object)
                }
                if let depth = properties["$depth"]?.intValue, depth >= 0 {
                    var inner: JSONValue = .number(1) // a scalar is depth 0
                    for _ in 0 ..< depth {
                        inner = .object(["k": inner])
                    }
                    return inner
                }
            }
            return .object(properties.mapValues { expand($0, container: container) })
        case .null, .bool, .number, .string:
            return value
        }
    }
}
