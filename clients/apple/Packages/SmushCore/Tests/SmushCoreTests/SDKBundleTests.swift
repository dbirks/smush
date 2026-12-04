import Foundation
import XCTest
@testable import SmushCore

private final class SDKMessages: @unchecked Sendable {
    private let condition = NSCondition()
    private var values: [String] = []

    func append(_ value: String) {
        condition.lock()
        values.append(value)
        condition.broadcast()
        condition.unlock()
    }

    func snapshot() -> [String] {
        condition.lock()
        defer { condition.unlock() }
        return values
    }

    func waitForValue<T>(timeout: TimeInterval = 5.0, extract: ([String]) -> T?) -> T? {
        let deadline = Date().addingTimeInterval(timeout)
        condition.lock()
        defer { condition.unlock() }
        while true {
            if let found = extract(values) {
                return found
            }
            if !condition.wait(until: deadline) {
                return extract(values)
            }
        }
    }
}

private struct CounterTreeShape: Equatable {
    let screenTitle: String?
    let stackSpacing: Int?
    let stackAlignment: String?
    let countText: String?
    let countTestId: String?
    let buttonLabel: String?
    let buttonTestId: String?
    let buttonDisabled: Bool
    let hasOnPress: Bool
}

// In an extension so the struct keeps its memberwise initializer for expected shapes.
extension CounterTreeShape {
    init(tree: UiTree) throws {
        let screen = tree.root
        XCTAssertEqual(screen.type, "Screen")
        let stack = try XCTUnwrap(screen.children.first)
        XCTAssertEqual(stack.type, "VStack")
        XCTAssertEqual(stack.children.count, 2)
        let textNode = stack.children[0]
        let buttonNode = stack.children[1]
        XCTAssertEqual(textNode.type, "Text")
        XCTAssertEqual(buttonNode.type, "Button")

        self.screenTitle = screen.props["title"]?.stringValue
        self.stackSpacing = stack.props["spacing"]?.intValue
        self.stackAlignment = stack.props["alignment"]?.stringValue
        self.countText = textNode.props["text"]?.stringValue
        self.countTestId = textNode.props["testId"]?.stringValue
        self.buttonLabel = buttonNode.props["label"]?.stringValue
        self.buttonTestId = buttonNode.props["testId"]?.stringValue
        self.buttonDisabled = buttonNode.props["disabled"]?.boolValue ?? false
        self.hasOnPress = !(buttonNode.props["onPress"]?.stringValue ?? "").isEmpty
    }
}

private struct CounterRunResult {
    let initialTree: UiTree
    let updatedTree: UiTree
    let setRequest: BridgeRequest
    let rawMessages: [String]
}

final class SDKBundleTests: XCTestCase {
    private func runCounterBundle(subdirectory: String, filename: String) throws -> CounterRunResult {
        let source = try TestResources.loadString(name: "bundle", ext: "js", subdirectory: subdirectory)
        let messages = SDKMessages()
        let engine = try Engine(limits: .defaults(for: .watch)) { messages.append($0) }
        defer { engine.disposeSync() }

        // AppInstance uses 2000 ms for eval + start; this test checks behaviour, not the budget, and
        // a debug QuickJS build on a loaded hosted simulator overran 2000 ms for the React bundle
        // (CI 47278802956), so the test allows 10 s. The production budget is unchanged.
        engine.setSliceMs(10_000)
        try engine.evalSync(source: source, filename: filename)
        try engine.startSync()
        engine.setSliceMs(0)

        func waitForRequest(method: String) throws -> BridgeRequest {
            let found = messages.waitForValue { rawMessages in
                rawMessages.compactMap { raw -> BridgeRequest? in
                    if case .bridgeRequest(let req) = try? GuestMessage.decode(from: raw),
                       req.method == method {
                        return req
                    }
                    return nil
                }.last
            }
            return try XCTUnwrap(
                found,
                "no \(method) request from \(filename); guest posted: \(messages.snapshot().map { String($0.prefix(300)) })"
            )
        }

        func waitForCommit(where predicate: (UiTree) -> Bool) throws -> UiTree {
            let found = messages.waitForValue { rawMessages in
                rawMessages.compactMap { raw -> UiTree? in
                    if case .uiCommit(let tree) = try? GuestMessage.decode(from: raw),
                       predicate(tree) {
                        return tree
                    }
                    return nil
                }.last
            }
            return try XCTUnwrap(
                found,
                "missing expected ui.commit from \(filename); guest posted: \(messages.snapshot().map { String($0.prefix(300)) })"
            )
        }

        let getRequest = try waitForRequest(method: "storage.get")
        XCTAssertEqual(getRequest.args["key"]?.stringValue, "count")
        let getReply = try HostMessage.encodeBridgeResponse(
            .success(requestId: getRequest.requestId, result: .object(["found": .bool(false)]))
        )
        try engine.deliverSync(json: getReply)

        let initialTree = try waitForCommit { tree in
            tree.root.children.first?.children.first?.props["text"]?.stringValue == "0"
        }
        try TreeValidator.validate(initialTree, profile: .watch)

        let stack = try XCTUnwrap(initialTree.root.children.first)
        let button = try XCTUnwrap(stack.children.last)
        let handlerId = try XCTUnwrap(button.props["onPress"]?.stringValue)
        let event = UiEvent(
            instanceId: initialTree.instanceId,
            revision: initialTree.revision,
            nodeId: button.id,
            eventType: .press,
            handlerId: handlerId
        )
        try engine.deliverSync(json: HostMessage.encodeUiEvent(event))

        let setRequest = try waitForRequest(method: "storage.set")
        XCTAssertEqual(setRequest.args["key"]?.stringValue, "count")
        XCTAssertEqual(setRequest.args["value"]?.intValue, 1)
        let setReply = try HostMessage.encodeBridgeResponse(
            .success(requestId: setRequest.requestId, result: .object(["applied": .bool(true)]))
        )
        try engine.deliverSync(json: setReply)

        let updatedTree = try waitForCommit { tree in
            tree.revision > initialTree.revision &&
            tree.root.children.first?.children.first?.props["text"]?.stringValue == "1"
        }
        try TreeValidator.validate(updatedTree, profile: .watch)

        return CounterRunResult(
            initialTree: initialTree,
            updatedTree: updatedTree,
            setRequest: setRequest,
            rawMessages: messages.snapshot()
        )
    }

    func testSDKCounterStartsAndIncrements() throws {
        let result = try runCounterBundle(subdirectory: "fixtures/bundles/sdk-counter", filename: "sdk-counter.js")
        XCTAssertEqual(result.initialTree.root.children.first?.children.first?.props["text"]?.stringValue, "0")
        XCTAssertEqual(result.updatedTree.root.children.first?.children.first?.props["text"]?.stringValue, "1")
    }

    func testSDKReactCounterStartsAndIncrements() throws {
        let result = try runCounterBundle(subdirectory: "fixtures/bundles/sdk-react-counter", filename: "sdk-react-counter.js")
        let decoded = result.rawMessages.compactMap { try? GuestMessage.decode(from: $0) }
        XCTAssertTrue(decoded.contains {
            if case .ready(let entryKind) = $0 { return entryKind == "react" }
            return false
        })
        let loadingCommit = try XCTUnwrap(decoded.compactMap { msg -> UiTree? in
            if case .uiCommit(let tree) = msg { return tree }
            return nil
        }.first)
        try TreeValidator.validate(loadingCommit, profile: .watch)
        XCTAssertEqual(loadingCommit.root.children.first?.children.first?.props["text"]?.stringValue, "…")
        XCTAssertEqual(loadingCommit.root.children.first?.children.last?.props["disabled"]?.boolValue, true)
    }

    func testRawTSAndReactCountersProduceMatchingTreesAndStateChanges() throws {
        let rawTS = try runCounterBundle(subdirectory: "fixtures/bundles/sdk-counter", filename: "sdk-counter.js")
        let react = try runCounterBundle(subdirectory: "fixtures/bundles/sdk-react-counter", filename: "sdk-react-counter.js")

        let rawInitialShape = try CounterTreeShape(tree: rawTS.initialTree)
        let reactInitialShape = try CounterTreeShape(tree: react.initialTree)
        XCTAssertEqual(rawInitialShape, reactInitialShape)
        XCTAssertEqual(rawInitialShape, CounterTreeShape(
            screenTitle: "Counter",
            stackSpacing: 12,
            stackAlignment: "center",
            countText: "0",
            countTestId: "count",
            buttonLabel: "Increment",
            buttonTestId: "increment",
            buttonDisabled: false,
            hasOnPress: true
        ))

        XCTAssertEqual(rawTS.setRequest.args["key"], react.setRequest.args["key"])
        XCTAssertEqual(rawTS.setRequest.args["value"], react.setRequest.args["value"])

        let rawUpdatedShape = try CounterTreeShape(tree: rawTS.updatedTree)
        let reactUpdatedShape = try CounterTreeShape(tree: react.updatedTree)
        XCTAssertEqual(rawUpdatedShape, reactUpdatedShape)
        XCTAssertEqual(rawUpdatedShape.countText, "1")
        XCTAssertGreaterThan(rawTS.updatedTree.revision, rawTS.initialTree.revision)
        XCTAssertGreaterThan(react.updatedTree.revision, react.initialTree.revision)
    }
}
