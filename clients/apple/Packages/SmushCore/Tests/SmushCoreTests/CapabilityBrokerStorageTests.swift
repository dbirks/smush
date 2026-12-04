import Foundation
import XCTest
@testable import SmushCore

final class CapabilityBrokerStorageTests: XCTestCase {
    private func makeBroker(maxBytes: Int = 20 * 1024 * 1024) -> (CapabilityBroker, URL) {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-sqlite-test-\(UUID().uuidString)", isDirectory: true)
        return (CapabilityBroker(baseDirectory: dir, maxStorageBytes: maxBytes), dir)
    }

    func testSQLiteStorageCRUDPaginationTransactionQuotaAndWipe() async throws {
        let (broker, dir) = makeBroker(maxBytes: 256)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ctx = CapabilityBroker.AppContext(
            appId: "dev.smush.notes",
            deviceId: "dev-1",
            generation: 1,
            grantedCapabilities: ["storage.local", "haptics", "log", "device"]
        )

        // Initially absent -> found: false
        let getMissing = await broker.handle(
            BridgeRequest(requestId: "r1", method: "storage.get", args: ["key": "k1"]),
            context: ctx
        )
        XCTAssertTrue(getMissing.ok)
        XCTAssertEqual(getMissing.result?["found"]?.boolValue, false)

        // Set + Get
        let setResp = await broker.handle(
            BridgeRequest(requestId: "r2", method: "storage.set", args: ["key": "entries:1", "value": ["count": 3]]),
            context: ctx
        )
        XCTAssertTrue(setResp.ok)
        XCTAssertEqual(setResp.result?["applied"]?.boolValue, true)
        XCTAssertEqual(setResp.result?["sizeBytes"]?.intValue, 11)

        let getResp = await broker.handle(
            BridgeRequest(requestId: "r3", method: "storage.get", args: ["key": "entries:1"]),
            context: ctx
        )
        XCTAssertEqual(getResp.result?["found"]?.boolValue, true)
        XCTAssertEqual(getResp.result?["value"]?["count"]?.intValue, 3)

        // Add more keys and test prefix + pagination
        _ = await broker.handle(
            BridgeRequest(requestId: "r4", method: "storage.set", args: ["key": "entries:2", "value": "two"]),
            context: ctx
        )
        _ = await broker.handle(
            BridgeRequest(requestId: "r5", method: "storage.set", args: ["key": "other:1", "value": true]),
            context: ctx
        )

        let page1 = await broker.handle(
            BridgeRequest(requestId: "r6", method: "storage.keys", args: ["prefix": "entries:", "limit": 1]),
            context: ctx
        )
        XCTAssertTrue(page1.ok)
        XCTAssertEqual(page1.result?["keys"]?.arrayValue, [.string("entries:1")])
        XCTAssertEqual(page1.result?["truncated"]?.boolValue, true)
        let cursor = try XCTUnwrap(page1.result?["cursor"]?.stringValue)

        let page2 = await broker.handle(
            BridgeRequest(requestId: "r7", method: "storage.keys", args: ["prefix": "entries:", "limit": 10, "cursor": .string(cursor)]),
            context: ctx
        )
        XCTAssertEqual(page2.result?["keys"]?.arrayValue, [.string("entries:2")])
        XCTAssertEqual(page2.result?["truncated"]?.boolValue, false)

        // Transaction atomic rollback on quota failure
        let bigString = String(repeating: "x", count: 300)
        let txFail = await broker.handle(
            BridgeRequest(
                requestId: "r8",
                method: "storage.transaction",
                args: [
                    "ops": [
                        ["op": "set", "key": "tx:ok", "value": 1],
                        ["op": "set", "key": "tx:big", "value": .string(bigString)]
                    ]
                ]
            ),
            context: ctx
        )
        XCTAssertFalse(txFail.ok)
        XCTAssertEqual(txFail.error?.code, .QUOTA)

        let checkTxRollback = await broker.handle(
            BridgeRequest(requestId: "r9", method: "storage.get", args: ["key": "tx:ok"]),
            context: ctx
        )
        XCTAssertEqual(checkTxRollback.result?["found"]?.boolValue, false)

        // Delete
        let delResp = await broker.handle(
            BridgeRequest(requestId: "r10", method: "storage.delete", args: ["key": "entries:1"]),
            context: ctx
        )
        XCTAssertEqual(delResp.result?["deleted"]?.boolValue, true)
        let delAgain = await broker.handle(
            BridgeRequest(requestId: "r11", method: "storage.delete", args: ["key": "entries:1"]),
            context: ctx
        )
        XCTAssertEqual(delAgain.result?["deleted"]?.boolValue, false)

        // Denied without storage.local grant
        let deniedCtx = CapabilityBroker.AppContext(appId: "dev.smush.notes", grantedCapabilities: ["log"])
        let denied = await broker.handle(
            BridgeRequest(requestId: "r12", method: "storage.get", args: ["key": "entries:2"]),
            context: deniedCtx
        )
        XCTAssertFalse(denied.ok)
        XCTAssertEqual(denied.error?.code, .DENIED)

        // Local wipe removes database
        try await broker.wipeStorage(appId: "dev.smush.notes")
        let afterWipe = await broker.handle(
            BridgeRequest(requestId: "r13", method: "storage.get", args: ["key": "entries:2"]),
            context: ctx
        )
        XCTAssertEqual(afterWipe.result?["found"]?.boolValue, false)
    }

    func testProfileQuotasAndDeviceInfoContract() async {
        XCTAssertEqual(TreeProfile.watch.maxAppStorageBytes, 20 * 1024 * 1024)
        XCTAssertEqual(TreeProfile.phone.maxAppStorageBytes, 100 * 1024 * 1024)

        let (broker, dir) = makeBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let ctx = CapabilityBroker.AppContext(
            appId: "dev.smush.info",
            platform: "watchos",
            screenClass: "compact",
            grantedCapabilities: []
        )
        let info = await broker.handle(BridgeRequest(requestId: "d1", method: "device.info"), context: ctx)
        XCTAssertTrue(info.ok)
        XCTAssertEqual(info.result?["platform"]?.stringValue, "watchos")
        XCTAssertEqual(info.result?["screenClass"]?.stringValue, "compact")
        XCTAssertNotNil(info.result?["sdkVersion"]?.stringValue)
        XCTAssertNotNil(info.result?["locale"]?.stringValue)
    }

    private struct CatalogEntry: Decodable {
        let id: String
        let version: Int
        let grant: String?
        let targets: [String]
    }

    func testRegistryGrantParity() async throws {
        let data = try TestResources.loadResource(name: "catalog", ext: "json", subdirectory: "capabilities")
        let catalog = try JSONDecoder().decode([CatalogEntry].self, from: data)
        XCTAssertFalse(catalog.isEmpty)

        let ids = catalog.map(\.id)
        XCTAssertEqual(Set(ids).count, ids.count, "catalog method ids must be unique")
        XCTAssertEqual(ids, ids.sorted(), "catalog must be sorted by id")
        XCTAssertTrue(catalog.allSatisfy { !$0.targets.isEmpty }, "every catalog entry must declare targets")

        // Canonical id -> grant table matching protocol/capabilities/catalog.json and Android's CapabilityRegistryParityTest.
        let canonicalGrants: [String: String?] = [
            "ai.chat": "ai.chat",
            "ai.models": "ai.chat",
            "apps.listInstalled": "launcher",
            "backend.request": "backend",
            "capabilities.describe": nil,
            "capabilities.status": nil,
            "config.get": nil,
            "connections.list": "connections",
            "connections.request": "connections",
            "db.collections": "storage.db",
            "db.createCollection": "storage.db",
            "db.delete": "storage.db",
            "db.insert": "storage.db",
            "db.query": "storage.db",
            "db.transaction": "storage.db",
            "db.update": "storage.db",
            "device.capabilities": nil,
            "device.info": nil,
            "files.list": "storage.files",
            "files.read": "storage.files",
            "files.remove": "storage.files",
            "files.write": "storage.files",
            "haptics.play": nil,
            "jobs.cancel": "jobs.submit",
            "jobs.get": "jobs.submit",
            "jobs.list": "jobs.submit",
            "jobs.submit": "jobs.submit",
            "log.debug": nil,
            "log.error": nil,
            "log.info": nil,
            "log.warn": nil,
            "navigation.openApp": "launcher",
            "navigation.pop": nil,
            "navigation.push": nil,
            "navigation.replace": nil,
            "notifications.permission": "notifications",
            "notifications.request": "notifications",
            "outbox.cancel": "outbox",
            "outbox.enqueue": "outbox",
            "outbox.retry": "outbox",
            "outbox.status": "outbox",
            "permissions.request": nil,
            "permissions.status": nil,
            "storage.delete": "storage.local",
            "storage.get": "storage.local",
            "storage.keys": "storage.local",
            "storage.set": "storage.local",
            "storage.transaction": "storage.local",
            "ui.alert": nil,
            "ui.toast": nil,
            "voice.dictate": "voice",
            "voice.record": "voice",
            "voice.transcribe": "voice"
        ]
        let actualGrants = Dictionary(uniqueKeysWithValues: catalog.map { ($0.id, $0.grant) })
        XCTAssertEqual(actualGrants.count, canonicalGrants.count)
        for (id, expectedGrant) in canonicalGrants {
            XCTAssertEqual(actualGrants[id], expectedGrant, "grant drift for \(id)")
        }
        XCTAssertEqual(CapabilityBroker.registryGrants.count, actualGrants.count)
        for (id, expectedGrant) in actualGrants {
            guard let registeredGrant = CapabilityBroker.registryGrants[id] else {
                XCTFail("CapabilityBroker.registryGrants missing \(id)")
                continue
            }
            XCTAssertEqual(registeredGrant, expectedGrant, "broker registry drift for \(id)")
        }

        let storageRows = catalog.filter { $0.id.hasPrefix("storage.") }
        XCTAssertFalse(storageRows.isEmpty)
        for row in storageRows {
            XCTAssertEqual(row.grant, "storage.local", row.id)
        }
        let outboxRows = catalog.filter { $0.id.hasPrefix("outbox.") }
        XCTAssertFalse(outboxRows.isEmpty)
        for row in outboxRows {
            XCTAssertEqual(row.grant, "outbox", row.id)
        }
        for prefix in ["device.", "log."] {
            let rows = catalog.filter { $0.id.hasPrefix(prefix) }
            XCTAssertFalse(rows.isEmpty)
            for row in rows {
                XCTAssertNil(row.grant, row.id)
            }
        }
        for grantFreeId in [
            "config.get", "haptics.play", "navigation.push", "navigation.pop", "navigation.replace",
            "ui.alert", "ui.toast", "permissions.request", "permissions.status",
            "capabilities.describe", "capabilities.status"
        ] {
            let declaredGrant = try XCTUnwrap(actualGrants[grantFreeId], grantFreeId)
            XCTAssertNil(declaredGrant, grantFreeId)
        }

        let (broker, dir) = makeBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let serverBackedOnApple: Set<String> = [
            "jobs.submit", "jobs.get", "jobs.list", "jobs.cancel",
            "connections.request", "connections.list",
            "ai.chat", "backend.request", "voice.transcribe"
        ]
        let hostUIBackedOnApple: Set<String> = [
            "ui.toast", "ui.alert", "voice.dictate", "voice.record",
            "navigation.push", "navigation.replace", "navigation.pop", "navigation.openApp",
            "apps.listInstalled"
        ]
        let implementedOnApple: Set<String> = Set([
            "log.debug", "log.info", "log.warn", "log.error",
            "device.info", "device.capabilities",
            "capabilities.describe", "capabilities.status",
            "config.get",
            "storage.get", "storage.set", "storage.delete", "storage.keys", "storage.transaction",
            "files.read", "files.write", "files.list", "files.remove",
            "db.collections", "db.createCollection", "db.query", "db.insert", "db.update", "db.delete", "db.transaction",
            "haptics.play", "notifications.permission", "notifications.request", "permissions.status", "permissions.request",
            "outbox.enqueue", "outbox.status", "outbox.cancel", "outbox.retry"
        ]).union(serverBackedOnApple).union(hostUIBackedOnApple)
        let allGrants = Set(catalog.compactMap(\.grant))
        let ungranted = CapabilityBroker.AppContext(appId: "dev.smush.parity")
        let fullyGranted = CapabilityBroker.AppContext(appId: "dev.smush.parity", grantedCapabilities: allGrants)

        for entry in catalog {
            let validArgs: [String: JSONValue]
            if entry.id.hasPrefix("log.") {
                validArgs = ["message": "parity"]
            } else if entry.id == "capabilities.describe" {
                validArgs = ["method": "device.info"]
            } else if entry.id == "capabilities.status" {
                validArgs = ["method": "db.query"]
            } else if entry.id == "permissions.status" || entry.id == "permissions.request" {
                validArgs = ["capability": "storage.get"]
            } else if entry.id == "notifications.request" {
                validArgs = ["title": "Parity", "body": "Parity"]
            } else if entry.id == "haptics.play" {
                validArgs = ["pattern": "success"]
            } else if entry.id == "storage.get" {
                validArgs = ["key": "parity"]
            } else if entry.id == "files.read" || entry.id == "files.remove" {
                validArgs = ["path": "parity.txt"]
            } else if entry.id == "files.write" {
                validArgs = ["path": "parity.txt", "data": "parity"]
            } else if entry.id == "jobs.submit" {
                validArgs = ["type": "parity.job", "input": .object(["k": "v"]), "idempotencyKey": "parity-key-1"]
            } else if entry.id == "jobs.get" || entry.id == "jobs.cancel" {
                validArgs = ["id": "3f2a1b6c-0d0e-4a5b-8c9d-000000000001"]
            } else if entry.id == "connections.request" {
                validArgs = ["alias": "weather", "method": "GET", "path": "/v1/forecast"]
            } else if entry.id == "ai.chat" {
                validArgs = ["messages": [.object(["role": "user", "content": "hi"])]]
            } else if entry.id == "backend.request" {
                validArgs = ["method": "GET", "path": "/v1/ping"]
            } else if entry.id == "ui.toast" {
                validArgs = ["message": "parity"]
            } else if entry.id == "ui.alert" {
                validArgs = ["title": "Parity"]
            } else if entry.id == "navigation.push" || entry.id == "navigation.replace" {
                validArgs = ["screen": "detail"]
            } else if entry.id == "navigation.openApp" {
                validArgs = ["appId": "dev.smush.parity-target"]
            } else {
                validArgs = [:]
            }

            if implementedOnApple.contains(entry.id) {
                if let grant = entry.grant {
                    let deniedUngranted = await broker.handle(
                        BridgeRequest(requestId: "u-\(entry.id)", method: entry.id, args: validArgs),
                        context: ungranted
                    )
                    XCTAssertFalse(deniedUngranted.ok, entry.id)
                    XCTAssertEqual(deniedUngranted.error?.code, .DENIED, entry.id)

                    let wrongGrant = grant == "storage.local" ? "storage" : "storage.local"
                    let wrongCtx = CapabilityBroker.AppContext(appId: "dev.smush.parity", grantedCapabilities: [wrongGrant])
                    let deniedWrong = await broker.handle(
                        BridgeRequest(requestId: "w-\(entry.id)", method: entry.id, args: validArgs),
                        context: wrongCtx
                    )
                    XCTAssertFalse(deniedWrong.ok, entry.id)
                    XCTAssertEqual(deniedWrong.error?.code, .DENIED, entry.id)

                    let ownCtx = CapabilityBroker.AppContext(appId: "dev.smush.parity", grantedCapabilities: [grant])
                    let withGrant = await broker.handle(
                        BridgeRequest(requestId: "g-\(entry.id)", method: entry.id, args: validArgs),
                        context: ownCtx
                    )
                    XCTAssertNotEqual(withGrant.error?.code, .DENIED, entry.id)
                    if serverBackedOnApple.contains(entry.id) || hostUIBackedOnApple.contains(entry.id) {
                        // With no ServerCapabilityClient or CapabilityHostUI injected, these methods fail with UNAVAILABLE.
                        XCTAssertFalse(withGrant.ok, entry.id)
                        XCTAssertEqual(withGrant.error?.code, .UNAVAILABLE, entry.id)
                    } else if entry.id == "storage.get" || entry.id == "storage.keys" || entry.id == "outbox.status"
                        || entry.id == "files.list" || entry.id == "files.write" || entry.id == "files.remove"
                        || entry.id == "db.collections" {
                        XCTAssertTrue(withGrant.ok, entry.id)
                    }
                } else {
                    let response = await broker.handle(
                        BridgeRequest(requestId: "f-\(entry.id)", method: entry.id, args: validArgs),
                        context: ungranted
                    )
                    if hostUIBackedOnApple.contains(entry.id) {
                        // With no CapabilityHostUI injected, host-UI methods fail with UNAVAILABLE.
                        XCTAssertFalse(response.ok, entry.id)
                        XCTAssertEqual(response.error?.code, .UNAVAILABLE, entry.id)
                    } else {
                        XCTAssertTrue(response.ok, entry.id)
                    }
                }
            } else {
                if let grant = entry.grant {
                    let ungrantedResponse = await broker.handle(
                        BridgeRequest(requestId: "nu-\(entry.id)", method: entry.id),
                        context: ungranted
                    )
                    XCTAssertFalse(ungrantedResponse.ok, entry.id)
                    XCTAssertEqual(ungrantedResponse.error?.code, .DENIED, entry.id)

                    let wrongGrant = grant == "storage.local" ? "storage" : "storage.local"
                    let wrongCtx = CapabilityBroker.AppContext(appId: "dev.smush.parity", grantedCapabilities: [wrongGrant])
                    let wrongResponse = await broker.handle(
                        BridgeRequest(requestId: "nw-\(entry.id)", method: entry.id),
                        context: wrongCtx
                    )
                    XCTAssertFalse(wrongResponse.ok, entry.id)
                    XCTAssertEqual(wrongResponse.error?.code, .DENIED, entry.id)
                } else {
                    let ungrantedResponse = await broker.handle(
                        BridgeRequest(requestId: "nu-\(entry.id)", method: entry.id),
                        context: ungranted
                    )
                    XCTAssertFalse(ungrantedResponse.ok, entry.id)
                    XCTAssertEqual(ungrantedResponse.error?.code, .UNAVAILABLE, entry.id)
                }

                let grantedResponse = await broker.handle(
                    BridgeRequest(requestId: "ng-\(entry.id)", method: entry.id),
                    context: fullyGranted
                )
                XCTAssertFalse(grantedResponse.ok, entry.id)
                XCTAssertEqual(grantedResponse.error?.code, .UNAVAILABLE, entry.id)
            }
        }

        for unknown in ["nope.missing", "storage.getMethod", "storage.getx", "camera.takePhoto", "Storage.Get", "storage"] {
            let ungrantedUnknown = await broker.handle(
                BridgeRequest(requestId: "unku-\(unknown)", method: unknown),
                context: ungranted
            )
            XCTAssertFalse(ungrantedUnknown.ok, unknown)
            XCTAssertEqual(ungrantedUnknown.error?.code, .UNAVAILABLE, unknown)

            let response = await broker.handle(
                BridgeRequest(requestId: "unk-\(unknown)", method: unknown),
                context: fullyGranted
            )
            XCTAssertFalse(response.ok, unknown)
            XCTAssertEqual(response.error?.code, .UNAVAILABLE, unknown)
        }

        try await broker.wipeAllStorage()
    }

    func testCapabilitiesStatusAndDescribeContract() async throws {
        let (broker, dir) = makeBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let ungranted = CapabilityBroker.AppContext(appId: "dev.smush.caps", grantedCapabilities: [])
        let dbGranted = CapabilityBroker.AppContext(appId: "dev.smush.caps", grantedCapabilities: ["storage.db"])
        let voiceGranted = CapabilityBroker.AppContext(appId: "dev.smush.caps", grantedCapabilities: ["voice"])
        let outboxUngrantedPairing = CapabilityBroker.AppContext(appId: "dev.smush.caps", grantedCapabilities: ["outbox"])
        let outboxPaired = CapabilityBroker.AppContext(
            appId: "dev.smush.caps",
            grantedCapabilities: ["outbox"],
            serverId: "srv-1"
        )

        // capabilities.status on db.query without storage.db grant -> supported, not_granted
        let dbMissingGrant = await broker.handle(
            BridgeRequest(requestId: "cs-1", method: "capabilities.status", args: ["method": "db.query"]),
            context: ungranted
        )
        XCTAssertTrue(dbMissingGrant.ok)
        XCTAssertEqual(dbMissingGrant.result?["supported"]?.boolValue, true)
        XCTAssertEqual(dbMissingGrant.result?["configured"]?.boolValue, true)
        XCTAssertEqual(dbMissingGrant.result?["granted"]?.boolValue, false)
        XCTAssertEqual(dbMissingGrant.result?["online"]?.boolValue, true)
        XCTAssertEqual(dbMissingGrant.result?["available"]?.boolValue, false)
        XCTAssertEqual(dbMissingGrant.result?["reason"]?.stringValue, "not_granted")

        // capabilities.status on db.query with storage.db grant -> available: true, no reason
        let dbAvailable = await broker.handle(
            BridgeRequest(requestId: "cs-2", method: "capabilities.status", args: ["method": "db.query"]),
            context: dbGranted
        )
        XCTAssertTrue(dbAvailable.ok)
        XCTAssertEqual(dbAvailable.result?["supported"]?.boolValue, true)
        XCTAssertEqual(dbAvailable.result?["configured"]?.boolValue, true)
        XCTAssertEqual(dbAvailable.result?["granted"]?.boolValue, true)
        XCTAssertEqual(dbAvailable.result?["online"]?.boolValue, true)
        XCTAssertEqual(dbAvailable.result?["available"]?.boolValue, true)
        XCTAssertNil(dbAvailable.result?["reason"])

        // Dictation needs a host UI and the voice grant.
        let voiceUngranted = await broker.handle(
            BridgeRequest(requestId: "cs-3", method: "capabilities.status", args: ["method": "voice.dictate"]),
            context: ungranted
        )
        XCTAssertTrue(voiceUngranted.ok)
        XCTAssertEqual(voiceUngranted.result?["supported"]?.boolValue, true)
        XCTAssertEqual(voiceUngranted.result?["configured"]?.boolValue, false)
        XCTAssertEqual(voiceUngranted.result?["granted"]?.boolValue, false)
        XCTAssertEqual(voiceUngranted.result?["available"]?.boolValue, false)
        XCTAssertEqual(voiceUngranted.result?["reason"]?.stringValue, "not_granted")

        let voiceWithGrant = await broker.handle(
            BridgeRequest(requestId: "cs-4", method: "capabilities.status", args: ["method": "voice.dictate"]),
            context: voiceGranted
        )
        XCTAssertTrue(voiceWithGrant.ok)
        XCTAssertEqual(voiceWithGrant.result?["supported"]?.boolValue, true)
        XCTAssertEqual(voiceWithGrant.result?["granted"]?.boolValue, true)
        XCTAssertEqual(voiceWithGrant.result?["available"]?.boolValue, false)
        XCTAssertEqual(voiceWithGrant.result?["reason"]?.stringValue, "not_configured")

        // capabilities.status on outbox.enqueue reflects server pairing configuration
        let outboxNoPairing = await broker.handle(
            BridgeRequest(requestId: "cs-5", method: "capabilities.status", args: ["method": "outbox.enqueue"]),
            context: outboxUngrantedPairing
        )
        XCTAssertTrue(outboxNoPairing.ok)
        XCTAssertEqual(outboxNoPairing.result?["supported"]?.boolValue, true)
        XCTAssertEqual(outboxNoPairing.result?["configured"]?.boolValue, false)
        XCTAssertEqual(outboxNoPairing.result?["granted"]?.boolValue, true)
        XCTAssertEqual(outboxNoPairing.result?["available"]?.boolValue, false)
        XCTAssertEqual(outboxNoPairing.result?["reason"]?.stringValue, "not_configured")

        let outboxReady = await broker.handle(
            BridgeRequest(requestId: "cs-6", method: "capabilities.status", args: ["method": "outbox.enqueue"]),
            context: outboxPaired
        )
        XCTAssertTrue(outboxReady.ok)
        XCTAssertEqual(outboxReady.result?["available"]?.boolValue, true)
        XCTAssertNil(outboxReady.result?["reason"])

        // Unknown / invalid capabilities.status targets
        let unknownStatus = await broker.handle(
            BridgeRequest(requestId: "cs-7", method: "capabilities.status", args: ["method": "nope.missing"]),
            context: ungranted
        )
        XCTAssertFalse(unknownStatus.ok)
        XCTAssertEqual(unknownStatus.error?.code, .NOT_FOUND)

        let badStatusArg = await broker.handle(
            BridgeRequest(requestId: "cs-8", method: "capabilities.status", args: ["method": "db"]),
            context: ungranted
        )
        XCTAssertFalse(badStatusArg.ok)
        XCTAssertEqual(badStatusArg.error?.code, .INVALID_ARGUMENT)

        // capabilities.describe for db namespace and single method
        let describeDb = await broker.handle(
            BridgeRequest(requestId: "cd-1", method: "capabilities.describe", args: ["method": "db"]),
            context: ungranted
        )
        XCTAssertTrue(describeDb.ok)
        let dbMethods = try XCTUnwrap(describeDb.result?["methods"]?.arrayValue)
        XCTAssertEqual(dbMethods.count, 7)
        XCTAssertEqual(Set(dbMethods.compactMap { $0["id"]?.stringValue }), [
            "db.collections", "db.createCollection", "db.delete", "db.insert", "db.query", "db.transaction", "db.update"
        ])
        let queryMeta = try XCTUnwrap(dbMethods.first { $0["id"]?.stringValue == "db.query" })
        XCTAssertEqual(queryMeta["grant"]?.stringValue, "storage.db")
        XCTAssertEqual(queryMeta["timeoutMs"]?.intValue, 5000)
        XCTAssertEqual(queryMeta["idempotent"]?.boolValue, true)

        let describeAi = await broker.handle(
            BridgeRequest(requestId: "cd-2", method: "capabilities.describe", args: ["method": "ai.chat"]),
            context: ungranted
        )
        XCTAssertTrue(describeAi.ok)
        let aiMethods = try XCTUnwrap(describeAi.result?["methods"]?.arrayValue)
        XCTAssertEqual(aiMethods.count, 1)
        XCTAssertEqual(aiMethods.first?["consent"]?.stringValue, "ai-provider")

        let describeMissing = await broker.handle(
            BridgeRequest(requestId: "cd-3", method: "capabilities.describe", args: ["method": "nope"]),
            context: ungranted
        )
        XCTAssertFalse(describeMissing.ok)
        XCTAssertEqual(describeMissing.error?.code, .NOT_FOUND)
    }
}
