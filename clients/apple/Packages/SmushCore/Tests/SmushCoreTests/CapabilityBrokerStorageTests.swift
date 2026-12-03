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

    func testRegistryGrantParity() async {
        let (broker, dir) = makeBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let context = CapabilityBroker.AppContext(appId: "dev.smush.parity", grantedCapabilities: ["storage"])
        for method in ["storage.get", "storage.set", "storage.delete", "storage.keys", "storage.transaction"] {
            let response = await broker.handle(BridgeRequest(requestId: method, method: method), context: context)
            XCTAssertFalse(response.ok, method)
            XCTAssertEqual(response.error?.code, .DENIED, method)
        }

        let ungranted = CapabilityBroker.AppContext(appId: "dev.smush.parity")
        let haptics = await broker.handle(
            BridgeRequest(requestId: "haptic", method: "haptics.play", args: ["pattern": "success"]),
            context: ungranted
        )
        XCTAssertTrue(haptics.ok)
    }
}
