import Foundation
import XCTest
@testable import SmushCore

final class AckStateMachineTests: XCTestCase {
    func testHappyPathTransitionsAndJSONEncoding() throws {
        var sm = AckStateMachine(appUuid: "0a1b2c3d-0e0f-4111-8111-0d1e2f304152", sequence: 4)
        XCTAssertEqual(sm.currentStatus, .queued)

        let ack1 = try sm.transition(to: .downloading, observedGeneration: 1, detail: "Downloading gen 2")
        XCTAssertEqual(ack1.status, .downloading)
        XCTAssertEqual(sm.currentStatus, .downloading)

        let ack2 = try sm.transition(to: .activating, observedGeneration: 1, detail: "Staging gen 2")
        XCTAssertEqual(ack2.status, .activating)

        let ack3 = try sm.transition(to: .healthy, observedGeneration: 2, detail: "Healthy")
        XCTAssertEqual(ack3.status, .healthy)
        XCTAssertEqual(ack3.observedGeneration, 2)
        XCTAssertEqual(sm.history.count, 3)

        let encoded = try JSONEncoder().encode(ack3)
        let obj = try XCTUnwrap(JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        XCTAssertEqual(obj["appUuid"] as? String, "0a1b2c3d-0e0f-4111-8111-0d1e2f304152")
        XCTAssertEqual(obj["sequence"] as? Int, 4)
        XCTAssertEqual(obj["status"] as? String, "healthy")
        XCTAssertEqual(obj["observedGeneration"] as? Int, 2)
    }

    func testRollbackTransitionsAndRejectsIllegalTransitions() throws {
        var sm = AckStateMachine(appUuid: "app-uuid-1", sequence: 2)
        XCTAssertThrowsError(try sm.transition(to: .healthy)) { err in
            XCTAssertEqual(err as? AckTransitionError, .invalidTransition(from: .queued, to: .healthy))
        }
        XCTAssertThrowsError(try sm.transition(to: .activating))

        try sm.transition(to: .downloading)
        try sm.transition(to: .activating)
        XCTAssertThrowsError(try sm.transition(to: .rolledBack)) { err in
            XCTAssertEqual(err as? AckTransitionError, .invalidTransition(from: .activating, to: .rolledBack))
        }

        try sm.transition(to: .failed, observedGeneration: 2, detail: "Timeout")
        let rb = try sm.transition(to: .rolledBack, observedGeneration: 1, detail: "Fell back to gen 1")
        XCTAssertEqual(rb.status, .rolledBack)

        let encoded = try JSONEncoder().encode(rb)
        let jsonStr = String(decoding: encoded, as: UTF8.self)
        XCTAssertTrue(jsonStr.contains("\"rolled_back\""))

        XCTAssertThrowsError(try sm.transition(to: .healthy))
        XCTAssertThrowsError(try sm.transition(to: .failed))
    }
}
