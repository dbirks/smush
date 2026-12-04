import Foundation
import SQLite3
import XCTest
@testable import SmushCore

final class AppCollectionsTests: XCTestCase {
    private func makeBroker(maxBytes: Int = 20 * 1024 * 1024) -> (CapabilityBroker, URL) {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-collections-test-\(UUID().uuidString)", isDirectory: true)
        return (CapabilityBroker(baseDirectory: dir, maxStorageBytes: maxBytes), dir)
    }

    private func dbContext(appId: String = "dev.smush.collections") -> CapabilityBroker.AppContext {
        CapabilityBroker.AppContext(
            appId: appId,
            deviceId: "col-dev",
            generation: 1,
            grantedCapabilities: ["storage.db", "storage.local", "storage.files"]
        )
    }

    func testAllFieldTypesWhereOperatorsOrderingAndPagination() async throws {
        let (broker, dir) = makeBroker()
        defer { try? FileManager.default.removeItem(at: dir) }
        let ctx = dbContext()

        let createResp = await broker.handle(
            BridgeRequest(
                requestId: "c1",
                method: "db.createCollection",
                args: [
                    "name": "tasks",
                    "primaryKey": "id",
                    "fields": [
                        "id": ["type": "string", "required": true],
                        "title": ["type": "string", "indexed": true, "required": true],
                        "priority": ["type": "integer", "indexed": true, "required": true],
                        "score": ["type": "number"],
                        "done": ["type": "boolean", "indexed": true],
                        "meta": ["type": "json"],
                        "dueAt": ["type": "datetime"]
                    ]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(createResp.ok)
        XCTAssertEqual(createResp.result?["created"]?.boolValue, true)
        XCTAssertEqual(createResp.result?["version"]?.intValue, 1)

        // Validation errors on insert
        let missingRequired = await broker.handle(
            BridgeRequest(
                requestId: "bad-req",
                method: "db.insert",
                args: ["collection": "tasks", "record": ["title": "no priority"]]
            ),
            context: ctx
        )
        XCTAssertFalse(missingRequired.ok)
        XCTAssertEqual(missingRequired.error?.code, .INVALID_ARGUMENT)

        let badInt = await broker.handle(
            BridgeRequest(
                requestId: "bad-int",
                method: "db.insert",
                args: ["collection": "tasks", "record": ["title": "float priority", "priority": 1.5]]
            ),
            context: ctx
        )
        XCTAssertFalse(badInt.ok)
        XCTAssertEqual(badInt.error?.code, .INVALID_ARGUMENT)

        let badBool = await broker.handle(
            BridgeRequest(
                requestId: "bad-bool",
                method: "db.insert",
                args: ["collection": "tasks", "record": ["title": "str bool", "priority": 1, "done": "yes"]]
            ),
            context: ctx
        )
        XCTAssertFalse(badBool.ok)
        XCTAssertEqual(badBool.error?.code, .INVALID_ARGUMENT)

        // Insert records (both explicit id and host-generated id)
        let r1 = await broker.handle(
            BridgeRequest(
                requestId: "i1",
                method: "db.insert",
                args: [
                    "collection": "tasks",
                    "record": [
                        "id": "t-1",
                        "title": "100% done_check",
                        "priority": 2,
                        "score": 4.5,
                        "done": false,
                        "meta": ["tags": ["work", "urgent"], "nested": ["k": 1]],
                        "dueAt": "2026-12-10T10:00:00Z"
                    ]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(r1.ok)
        XCTAssertEqual(r1.result?["id"]?.stringValue, "t-1")

        let r2 = await broker.handle(
            BridgeRequest(
                requestId: "i2",
                method: "db.insert",
                args: [
                    "collection": "tasks",
                    "record": [
                        "id": "t-2",
                        "title": "100A other",
                        "priority": 1,
                        "score": 9.25,
                        "done": true,
                        "meta": ["tags": ["home"]]
                    ]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(r2.ok)

        let r3 = await broker.handle(
            BridgeRequest(
                requestId: "i3",
                method: "db.insert",
                args: [
                    "collection": "tasks",
                    "record": [
                        "title": "alpha task",
                        "priority": 2,
                        "done": false
                    ]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(r3.ok)
        let autoId = try XCTUnwrap(r3.result?["id"]?.stringValue)
        XCTAssertFalse(autoId.isEmpty)

        // db.collections reports exact count and metadata
        let colsResp = await broker.handle(BridgeRequest(requestId: "cols", method: "db.collections"), context: ctx)
        XCTAssertTrue(colsResp.ok)
        let cols = try XCTUnwrap(colsResp.result?.arrayValue)
        XCTAssertEqual(cols.count, 1)
        XCTAssertEqual(cols.first?["name"]?.stringValue, "tasks")
        XCTAssertEqual(cols.first?["primaryKey"]?.stringValue, "id")
        XCTAssertEqual(cols.first?["recordCount"]?.intValue, 3)

        // Prefix filter treats '%' and '_' literally (never as SQL LIKE wildcards)
        let prefixResp = await broker.handle(
            BridgeRequest(
                requestId: "q-prefix",
                method: "db.query",
                args: [
                    "collection": "tasks",
                    "where": [["field": "title", "op": "prefix", "value": "100%"]]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(prefixResp.ok)
        let prefixRecords = try XCTUnwrap(prefixResp.result?["records"]?.arrayValue)
        XCTAssertEqual(prefixRecords.map { $0["id"]?.stringValue }, ["t-1"])
        XCTAssertEqual(prefixRecords.first?["score"]?.doubleValue, 4.5)
        XCTAssertEqual(prefixRecords.first?["done"]?.boolValue, false)
        XCTAssertEqual(prefixRecords.first?["dueAt"]?.stringValue, "2026-12-10T10:00:00Z")
        XCTAssertEqual(prefixRecords.first?["meta"]?["nested"]?["k"]?.intValue, 1)

        let nulUpdate = await broker.handle(
            BridgeRequest(requestId: "nul-update", method: "db.update", args: [
                "collection": "tasks", "id": "t-1", "patch": ["dueAt": "before\0after"]
            ]),
            context: ctx
        )
        XCTAssertTrue(nulUpdate.ok)
        let nulQuery = await broker.handle(
            BridgeRequest(requestId: "nul-query", method: "db.query", args: [
                "collection": "tasks", "where": [["field": "id", "op": "=", "value": "t-1"]]
            ]),
            context: ctx
        )
        XCTAssertEqual(nulQuery.result?["records"]?.arrayValue?.first?["dueAt"]?.stringValue, "before\0after")
        let restoreDate = await broker.handle(
            BridgeRequest(requestId: "restore-date", method: "db.update", args: [
                "collection": "tasks", "id": "t-1", "patch": ["dueAt": "2026-12-10T10:00:00Z"]
            ]),
            context: ctx
        )
        XCTAssertTrue(restoreDate.ok)

        // Boolean '=' and 'in' + multi-key orderBy + cursor pagination
        let page1 = await broker.handle(
            BridgeRequest(
                requestId: "q-p1",
                method: "db.query",
                args: [
                    "collection": "tasks",
                    "where": [["field": "priority", "op": "in", "value": [1, 2]]],
                    "orderBy": [
                        ["field": "priority", "dir": "desc"],
                        ["field": "title", "dir": "asc"]
                    ],
                    "limit": 2
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(page1.ok)
        XCTAssertEqual(page1.result?["truncated"]?.boolValue, true)
        let p1Records = try XCTUnwrap(page1.result?["records"]?.arrayValue)
        XCTAssertEqual(p1Records.map { $0["id"]?.stringValue }, ["t-1", autoId])
        let cursor = try XCTUnwrap(page1.result?["nextCursor"]?.stringValue)

        let page2 = await broker.handle(
            BridgeRequest(
                requestId: "q-p2",
                method: "db.query",
                args: [
                    "collection": "tasks",
                    "where": [["field": "priority", "op": "in", "value": [1, 2]]],
                    "orderBy": [
                        ["field": "priority", "dir": "desc"],
                        ["field": "title", "dir": "asc"]
                    ],
                    "limit": 2,
                    "cursor": .string(cursor)
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(page2.ok)
        XCTAssertEqual(page2.result?["truncated"]?.boolValue, false)
        XCTAssertNil(page2.result?["nextCursor"])
        let p2Records = try XCTUnwrap(page2.result?["records"]?.arrayValue)
        XCTAssertEqual(p2Records.map { $0["id"]?.stringValue }, ["t-2"])

        // '!=' includes rows where optional field is NULL/absent
        let neqResp = await broker.handle(
            BridgeRequest(
                requestId: "q-neq",
                method: "db.query",
                args: [
                    "collection": "tasks",
                    "where": [["field": "dueAt", "op": "!=", "value": "2026-12-10T10:00:00Z"]],
                    "orderBy": [["field": "id", "dir": "asc"]]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(neqResp.ok)
        XCTAssertEqual(neqResp.result?["records"]?.arrayValue?.count, 2)

        // Update + Delete idempotency
        let updResp = await broker.handle(
            BridgeRequest(
                requestId: "u1",
                method: "db.update",
                args: [
                    "collection": "tasks",
                    "id": "t-1",
                    "patch": ["done": true, "score": 8.0]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(updResp.ok)
        XCTAssertEqual(updResp.result?["updated"]?.boolValue, true)

        let updMissing = await broker.handle(
            BridgeRequest(
                requestId: "u-miss",
                method: "db.update",
                args: ["collection": "tasks", "id": "missing-id", "patch": ["done": true]]
            ),
            context: ctx
        )
        XCTAssertFalse(updMissing.ok)
        XCTAssertEqual(updMissing.error?.code, .NOT_FOUND)

        let del1 = await broker.handle(
            BridgeRequest(requestId: "d1", method: "db.delete", args: ["collection": "tasks", "id": "t-2"]),
            context: ctx
        )
        XCTAssertTrue(del1.ok)
        XCTAssertEqual(del1.result?["deleted"]?.boolValue, true)

        let del2 = await broker.handle(
            BridgeRequest(requestId: "d2", method: "db.delete", args: ["collection": "tasks", "id": "t-2"]),
            context: ctx
        )
        XCTAssertTrue(del2.ok)
        XCTAssertEqual(del2.result?["deleted"]?.boolValue, false)
    }

    func testTransactionAtomicCommitAndRollback() async throws {
        let (broker, dir) = makeBroker(maxBytes: 1024)
        defer { try? FileManager.default.removeItem(at: dir) }
        let ctx = dbContext()

        let createNotes = await broker.handle(
            BridgeRequest(
                requestId: "tx-c1",
                method: "db.createCollection",
                args: [
                    "name": "notes",
                    "fields": ["body": ["type": "string", "required": true]]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(createNotes.ok)

        let createAudit = await broker.handle(
            BridgeRequest(
                requestId: "tx-c2",
                method: "db.createCollection",
                args: [
                    "name": "audit",
                    "fields": ["event": ["type": "string", "required": true]]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(createAudit.ok)

        // Seed initial record
        let seed = await broker.handle(
            BridgeRequest(
                requestId: "tx-seed",
                method: "db.insert",
                args: ["collection": "notes", "record": ["id": "n1", "body": "initial"]]
            ),
            context: ctx
        )
        XCTAssertTrue(seed.ok)

        // 1. Atomic multi-collection transaction commits all ops
        let txSuccess = await broker.handle(
            BridgeRequest(
                requestId: "tx-ok",
                method: "db.transaction",
                args: [
                    "ops": [
                        ["op": "insert", "collection": "notes", "record": ["id": "n2", "body": "second"]],
                        ["op": "update", "collection": "notes", "id": "n1", "patch": ["body": "updated"]],
                        ["op": "insert", "collection": "audit", "record": ["id": "a1", "event": "batch"]]
                    ]
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(txSuccess.ok)
        XCTAssertEqual(txSuccess.result?["applied"]?.boolValue, true)
        XCTAssertEqual(txSuccess.result?["count"]?.intValue, 3)

        // 2. Rollback when a later op fails with NOT_FOUND -> earlier insert/update/delete undone
        let txNotFound = await broker.handle(
            BridgeRequest(
                requestId: "tx-nf",
                method: "db.transaction",
                args: [
                    "ops": [
                        ["op": "delete", "collection": "notes", "id": "n2"],
                        ["op": "insert", "collection": "audit", "record": ["id": "a2", "event": "should-rollback"]],
                        ["op": "update", "collection": "notes", "id": "missing", "patch": ["body": "nope"]]
                    ]
                ]
            ),
            context: ctx
        )
        XCTAssertFalse(txNotFound.ok)
        XCTAssertEqual(txNotFound.error?.code, .NOT_FOUND)

        let notesAfterNf = await broker.handle(
            BridgeRequest(
                requestId: "q-nf",
                method: "db.query",
                args: ["collection": "notes", "orderBy": [["field": "id", "dir": "asc"]]]
            ),
            context: ctx
        )
        XCTAssertEqual(notesAfterNf.result?["records"]?.arrayValue?.map { $0["id"]?.stringValue }, ["n1", "n2"])

        let auditAfterNf = await broker.handle(
            BridgeRequest(requestId: "qa-nf", method: "db.query", args: ["collection": "audit"]),
            context: ctx
        )
        XCTAssertEqual(auditAfterNf.result?["records"]?.arrayValue?.map { $0["id"]?.stringValue }, ["a1"])

        // 3. Rollback when a later op exceeds QUOTA -> earlier op undone
        let txQuota = await broker.handle(
            BridgeRequest(
                requestId: "tx-quota",
                method: "db.transaction",
                args: [
                    "ops": [
                        ["op": "insert", "collection": "notes", "record": ["id": "n3", "body": "small"]],
                        ["op": "insert", "collection": "notes", "record": ["id": "n4", "body": .string(String(repeating: "q", count: 1500))]]
                    ]
                ]
            ),
            context: ctx
        )
        XCTAssertFalse(txQuota.ok)
        XCTAssertEqual(txQuota.error?.code, .QUOTA)

        let notesAfterQuota = await broker.handle(
            BridgeRequest(
                requestId: "q-quota",
                method: "db.query",
                args: ["collection": "notes", "where": [["field": "id", "op": "=", "value": "n3"]]]
            ),
            context: ctx
        )
        XCTAssertEqual(notesAfterQuota.result?["records"]?.arrayValue, [JSONValue]())

        // 4. 200-op transaction succeeds; 201-op transaction is INVALID_ARGUMENT
        let bigBatchBroker = makeBroker()
        defer { try? FileManager.default.removeItem(at: bigBatchBroker.1) }
        let createBatch = await bigBatchBroker.0.handle(
            BridgeRequest(
                requestId: "bc",
                method: "db.createCollection",
                args: ["name": "items", "fields": ["n": ["type": "integer", "required": true]]]
            ),
            context: ctx
        )
        XCTAssertTrue(createBatch.ok)

        let ops200: [JSONValue] = (1...200).map { idx in
            .object([
                "op": .string("insert"),
                "collection": .string("items"),
                "record": .object(["id": .string("id-\(idx)"), "n": .number(Double(idx))])
            ])
        }
        let tx200 = await bigBatchBroker.0.handle(
            BridgeRequest(requestId: "tx-200", method: "db.transaction", args: ["ops": .array(ops200)]),
            context: ctx
        )
        XCTAssertTrue(tx200.ok)
        XCTAssertEqual(tx200.result?["count"]?.intValue, 200)

        let ops201 = ops200 + [
            .object([
                "op": .string("insert"),
                "collection": .string("items"),
                "record": .object(["id": .string("id-201"), "n": .number(201)])
            ])
        ]
        let tx201 = await bigBatchBroker.0.handle(
            BridgeRequest(requestId: "tx-201", method: "db.transaction", args: ["ops": .array(ops201)]),
            context: ctx
        )
        XCTAssertFalse(tx201.ok)
        XCTAssertEqual(tx201.error?.code, .INVALID_ARGUMENT)
    }

    func testCollectionLimitAndSQLiteIndexesCreated() async throws {
        let (broker, dir) = makeBroker()
        defer { try? FileManager.default.removeItem(at: dir) }
        let ctx = dbContext()

        for idx in 1...64 {
            let fields: [String: JSONValue] = idx == 1
                ? ["title": ["type": "string", "indexed": true]]
                : ["title": ["type": "string"]]
            let resp = await broker.handle(
                BridgeRequest(
                    requestId: "lim-\(idx)",
                    method: "db.createCollection",
                    args: ["name": .string("col_\(idx)"), "fields": .object(fields)]
                ),
                context: ctx
            )
            XCTAssertTrue(resp.ok, "collection \(idx) should succeed")
        }

        let overLimit = await broker.handle(
            BridgeRequest(
                requestId: "lim-65",
                method: "db.createCollection",
                args: ["name": "col_65", "fields": ["title": ["type": "string"]]]
            ),
            context: ctx
        )
        XCTAssertFalse(overLimit.ok)
        XCTAssertEqual(overLimit.error?.code, .QUOTA)

        // Verify SQLite index exists in storage.sqlite for col_1.title
        let dbPath = dir.appendingPathComponent("apps", isDirectory: true)
            .appendingPathComponent("dev.smush.collections", isDirectory: true)
            .appendingPathComponent("storage.sqlite", isDirectory: false)
            .path
        var rawHandle: OpaquePointer?
        let openRc = sqlite3_open_v2(dbPath, &rawHandle, SQLITE_OPEN_READONLY, nil)
        XCTAssertEqual(openRc, SQLITE_OK)
        let handle = try XCTUnwrap(rawHandle)
        defer { sqlite3_close_v2(handle) }
        var rawStmt: OpaquePointer?
        let sql = "SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'c_col_1';"
        let prepRc = sqlite3_prepare_v2(handle, sql, -1, &rawStmt, nil)
        XCTAssertEqual(prepRc, SQLITE_OK)
        let stmt = try XCTUnwrap(rawStmt)
        defer { sqlite3_finalize(stmt) }
        var indexNames: [String] = []
        while sqlite3_step(stmt) == SQLITE_ROW {
            if let cStr = sqlite3_column_text(stmt, 0) {
                indexNames.append(String(cString: cStr))
            }
        }
        XCTAssertTrue(indexNames.contains { $0.contains("col_1_title") })
    }
}
