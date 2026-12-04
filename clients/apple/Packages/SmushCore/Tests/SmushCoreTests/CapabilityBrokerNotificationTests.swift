import XCTest
@testable import SmushCore

final class CapabilityBrokerNotificationTests: XCTestCase {
    func testPermissionRequiresGrantAndReportsAuthorizationState() async {
        let broker = CapabilityBroker()
        let request = BridgeRequest(requestId: "permission", method: "notifications.permission")
        let denied = await broker.handle(request, context: .init(appId: "test.app"))
        XCTAssertEqual(denied.error?.code, .DENIED)

        let context = CapabilityBroker.AppContext(appId: "test.app", grantedCapabilities: ["notifications"])
        let response = await broker.handle(request, context: context)
        XCTAssertTrue(response.ok)
        let status = response.result?["status"]?.stringValue ?? ""
        XCTAssertTrue(["granted", "denied", "prompt", "unavailable"].contains(status))

        let invalid = await broker.handle(
            BridgeRequest(requestId: "invalid", method: "notifications.permission", args: ["extra": true]),
            context: context
        )
        XCTAssertEqual(invalid.error?.code, .INVALID_ARGUMENT)
    }
}
