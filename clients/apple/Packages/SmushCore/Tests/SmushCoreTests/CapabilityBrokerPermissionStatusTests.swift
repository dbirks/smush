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
}
