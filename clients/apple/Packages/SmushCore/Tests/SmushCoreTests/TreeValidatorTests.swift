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

    func testAcceptsValidUIFixturesAndAllR03NodeTypes() throws {
        let validURLs = TestResources.fixtureURLs(in: "fixtures/ui", prefix: "valid-")
        if !validURLs.isEmpty {
            for url in validURLs {
                let data = try Data(contentsOf: url)
                let tree = try JSONDecoder().decode(UiTree.self, from: data)
                try TreeValidator.validate(tree, profile: .watch, rawByteCount: data.count)
            }
        }

        let allTypesTree = UiTree(
            instanceId: "inst-r03",
            revision: 1,
            root: UiNode(
                id: "screen",
                type: "Screen",
                props: ["title": "R-03"],
                children: [
                    UiNode(id: "img1", type: "Image", props: ["asset": "icons/logo.png", "width": 32, "height": 32, "fit": "contain"], children: []),
                    UiNode(id: "pick1", type: "Picker", props: ["label": "Mode", "value": "a", "options": [["value": "a", "label": "A"]], "onChange": "h1"], children: []),
                    UiNode(id: "slide1", type: "Slider", props: ["label": "Level", "value": 0.5, "min": 0, "max": 1, "step": 0.1, "onChange": "h2"], children: []),
                    UiNode(id: "nav1", type: "NavigationLink", props: ["label": "Details", "onPress": "h3"], children: [
                        UiNode(id: "nav-txt", type: "Text", props: ["text": "Inside"], children: [])
                    ]),
                    UiNode(id: "modal1", type: "Modal", props: ["open": false, "title": "Confirm", "onDismiss": "h4"], children: [
                        UiNode(id: "modal-txt", type: "Text", props: ["text": "Body"], children: [])
                    ]),
                    UiNode(id: "list1", type: "List", props: ["onEndReached": "h5"], children: [
                        UiNode(id: "item1", type: "Text", props: ["text": "Row 1"], children: [])
                    ])
                ]
            )
        )
        try TreeValidator.validate(allTypesTree, profile: .watch)

        let assetsBase = URL(fileURLWithPath: "/tmp/smush-assets", isDirectory: true)
        XCTAssertNotNil(VerifiedAssetImageLoader.resolveAssetURL(assetPath: "icons/logo.png", assetsBaseURL: assetsBase))
        XCTAssertNil(VerifiedAssetImageLoader.resolveAssetURL(assetPath: "../secret.png", assetsBaseURL: assetsBase))
        XCTAssertNil(VerifiedAssetImageLoader.resolveAssetURL(assetPath: "/etc/passwd", assetsBaseURL: assetsBase))
    }
}
