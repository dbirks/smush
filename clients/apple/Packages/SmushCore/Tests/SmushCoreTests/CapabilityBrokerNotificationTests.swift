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
        XCTAssertEqual(response.result?["status"]?.stringValue, "unavailable")

        let invalid = await broker.handle(
            BridgeRequest(requestId: "invalid", method: "notifications.permission", args: ["extra": true]),
            context: context
        )
        XCTAssertEqual(invalid.error?.code, .INVALID_ARGUMENT)
    }
    func testRequestValidatesBeforeUnavailable() async {
        let broker = CapabilityBroker()
        let context = CapabilityBroker.AppContext(appId: "test.app", grantedCapabilities: ["notifications"])
        let invalidArguments: [[String: JSONValue]] = [
            [:], ["title": "", "body": "body"], ["title": "title", "body": "body", "extra": true],
            ["title": "title", "body": "body", "at": "2020-01-01T00:00:00Z"],
            ["title": "title", "body": "body", "at": "2030-01-01T00:00:00+00:00"],
            ["title": .string(String(repeating: "é", count: 97)), "body": "body"]
        ]
        for args in invalidArguments {
            let result = await broker.handle(BridgeRequest(requestId: "invalid", method: "notifications.request", args: args), context: context)
            XCTAssertEqual(result.error?.code, .INVALID_ARGUMENT)
        }
        let result = await broker.handle(BridgeRequest(requestId: "valid", method: "notifications.request", args: ["title": "Title", "body": "Body"]), context: context)
        XCTAssertEqual(result.error?.code, .UNAVAILABLE)
    }
}
