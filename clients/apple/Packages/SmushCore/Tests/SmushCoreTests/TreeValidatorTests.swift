import Foundation
import XCTest
@testable import SmushCore

final class TreeValidatorTests: XCTestCase {
    func testRejectsUnknownNodeTypeAndHandlerInjection() {
        let unknownTree = UiTree(
            instanceId: "inst-1",
            revision: 1,
            root: UiNode(id: "r1", type: "ScriptTag", props: [:], children: [])
        )
        XCTAssertThrowsError(try TreeValidator.validate(unknownTree, profile: .watch))

        let badHandlerTree = UiTree(
            instanceId: "inst-1",
            revision: 1,
            root: UiNode(
                id: "b1",
                type: "Button",
                props: ["label": "Go", "onPress": "alert(1)"],
                children: []
            )
        )
        XCTAssertThrowsError(try TreeValidator.validate(badHandlerTree, profile: .watch))
    }

    func testRejectsExcessiveDepthAndDuplicateIds() {
        var current = UiNode(id: "leaf", type: "Text", props: ["text": "deep"], children: [])
        for idx in 0..<33 {
            current = UiNode(id: "n\(idx)", type: "VStack", props: [:], children: [current])
        }
        let deepTree = UiTree(instanceId: "inst-1", revision: 1, root: current)
        XCTAssertThrowsError(try TreeValidator.validate(deepTree, profile: .watch))

        let dupTree = UiTree(
            instanceId: "inst-1",
            revision: 1,
            root: UiNode(
                id: "root",
                type: "VStack",
                props: [:],
                children: [
                    UiNode(id: "dup", type: "Text", props: ["text": "a"], children: []),
                    UiNode(id: "dup", type: "Text", props: ["text": "b"], children: [])
                ]
            )
        )
        XCTAssertThrowsError(try TreeValidator.validate(dupTree, profile: .watch))
    }

    func testRejectsInvalidUIFixturesFromProtocol() throws {
        let invalidURLs = TestResources.fixtureURLs(in: "fixtures/ui", prefix: "invalid-")
        if invalidURLs.isEmpty {
            throw XCTSkip("No protocol/fixtures/ui/invalid-*.json fixtures present yet")
        }

        for url in invalidURLs {
            let data = try Data(contentsOf: url)
            if let tree = try? JSONDecoder().decode(UiTree.self, from: data) {
                XCTAssertThrowsError(
                    try TreeValidator.validate(tree, profile: .watch, rawByteCount: data.count),
                    "Expected invalid fixture \(url.lastPathComponent) to fail validation"
                )
            }
        }
    }
}
