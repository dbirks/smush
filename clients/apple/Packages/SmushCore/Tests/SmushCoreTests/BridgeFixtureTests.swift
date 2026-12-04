import Foundation
import XCTest
@testable import SmushCore

final class BridgeFixtureTests: XCTestCase {
    func testBridgeFixtures() throws {
        let requests = TestResources.fixtureURLs(in: "fixtures/bridge", prefix: "request-")
        let responses = TestResources.fixtureURLs(in: "fixtures/bridge", prefix: "response-")
        XCTAssertFalse(requests.isEmpty, "Missing bridge request fixtures")
        XCTAssertFalse(responses.isEmpty, "Missing bridge response fixtures")

        let decoder = JSONDecoder()
        var requestIDs: [String: String] = [:]
        for url in requests {
            let request = try decoder.decode(BridgeRequest.self, from: Data(contentsOf: url))
            let suffix = String(url.lastPathComponent.dropFirst("request-".count))
            requestIDs[suffix] = request.requestId
        }
        for url in responses {
            let response = try decoder.decode(BridgeResponse.self, from: Data(contentsOf: url))
            let suffix = String(url.lastPathComponent.dropFirst("response-".count))
            if let requestID = requestIDs[suffix] {
                XCTAssertEqual(response.requestId, requestID, url.lastPathComponent)
            }
            if !response.ok {
                let error = try XCTUnwrap(response.error, url.lastPathComponent)
                XCTAssertTrue(SmushErrorCode.allCases.contains(error.code), url.lastPathComponent)
            }
        }
    }
}
