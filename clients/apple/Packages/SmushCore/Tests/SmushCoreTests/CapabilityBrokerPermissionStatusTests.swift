import Foundation
import XCTest
@testable import SmushCore

final class CapabilityBrokerPermissionStatusTests: XCTestCase {
    func testStatusUsesEffectiveMethodAndRegistryGrants() async {
        let broker = CapabilityBroker()
        let context = CapabilityBroker.AppContext(appId: "dev.smush.test", grantedCapabilities: ["ai.chat"])
        let method = await broker.handle(
            BridgeRequest(requestId: "1", method: "permissions.status", args: ["capability": "ai.chat"]), context: context
        )
        XCTAssertEqual(method.result?["state"]?.stringValue, "granted")
        let registryGrant = await broker.handle(
            BridgeRequest(requestId: "2", method: "permissions.status", args: ["capability": "ai.models"]), context: context
        )
        XCTAssertEqual(registryGrant.result?["state"]?.stringValue, "granted")
        await broker.setGrants([], for: context.appId)
        let denied = await broker.handle(
            BridgeRequest(requestId: "3", method: "permissions.status", args: ["capability": "ai.models"]), context: context
        )
        XCTAssertEqual(denied.result?["state"]?.stringValue, "denied")
        let invalid = await broker.handle(
            BridgeRequest(requestId: "4", method: "permissions.status", args: [:]), context: context
        )
        XCTAssertEqual(invalid.error?.code, .INVALID_ARGUMENT)
    }
    func testRequestUsesNativeAndGrantFallbacks() async {
        let broker = CapabilityBroker()
        let context = CapabilityBroker.AppContext(appId: "test.app", grantedCapabilities: ["ai.chat"])
        for capability in ["permissions", "permissions.status", "permissions.request"] {
            let result = await broker.handle(BridgeRequest(requestId: "deny", method: "permissions.request", args: ["capability": .string(capability)]), context: context)
            XCTAssertEqual(result.error?.code, .DENIED)
        }
        for capability in ["notifications", "notifications.request", "notifications.permission"] {
            let result = await broker.handle(BridgeRequest(requestId: "notification", method: "permissions.request", args: ["capability": .string(capability)]), context: context)
            XCTAssertEqual(result.result?["state"]?.stringValue, "unavailable")
        }
        let voice = await broker.handle(BridgeRequest(requestId: "voice", method: "permissions.request", args: ["capability": "voice"]), context: context)
        XCTAssertEqual(voice.error?.code, .UNAVAILABLE)
        let fallback = await broker.handle(BridgeRequest(requestId: "grant", method: "permissions.request", args: ["capability": "ai.models"]), context: context)
        XCTAssertEqual(fallback.result?["state"]?.stringValue, "granted")
        let invalid = await broker.handle(BridgeRequest(requestId: "invalid", method: "permissions.request", args: [:]), context: context)
        XCTAssertEqual(invalid.error?.code, .INVALID_ARGUMENT)
    }

}

extension CapabilityBrokerPermissionStatusTests {
    func testUnknownCapabilityReturnsNotFound() async {
        let broker = CapabilityBroker()
        let context = CapabilityBroker.AppContext(appId: "test.app")
        for method in ["permissions.status", "permissions.request"] {
            let result = await broker.handle(BridgeRequest(requestId: "unknown", method: method, args: ["capability": "voice.unknown"]), context: context)
            XCTAssertEqual(result.error?.code, .NOT_FOUND)
        }
    }
}
