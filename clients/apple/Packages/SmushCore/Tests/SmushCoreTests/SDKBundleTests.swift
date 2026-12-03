import Foundation
import XCTest
@testable import SmushCore

private final class SDKMessages: @unchecked Sendable {
    private let lock = NSLock()
    private var values: [String] = []
    func append(_ value: String) { lock.lock(); defer { lock.unlock() }; values.append(value) }
    func snapshot() -> [String] { lock.lock(); defer { lock.unlock() }; return values }
}

final class SDKBundleTests: XCTestCase {
    func testSDKCounterStartsAndIncrements() throws {
        let source = try TestResources.loadString(name: "bundle", ext: "js", subdirectory: "fixtures/bundles/sdk-counter")
        let messages = SDKMessages()
        let engine = try Engine(limits: .defaults(for: .watch)) { messages.append($0) }
        defer { engine.disposeSync() }
        // Same startup budget AppInstance uses for eval + start (the SDK bundle is ~230 KB).
        engine.setSliceMs(2000)
        try engine.evalSync(source: source, filename: "sdk-counter.js")
        try engine.startSync()
        engine.setSliceMs(0)
        func reply(_ method: String, result: [String: Any]) throws {
            let objects = try messages.snapshot().map { try JSONSerialization.jsonObject(with: Data($0.utf8)) as? [String: Any] }
            let request = try XCTUnwrap(objects.compactMap { $0?["request"] as? [String: Any] }.last { $0["method"] as? String == method },
                                        "no \(method) request; guest posted: \(messages.snapshot().map { String($0.prefix(300)) })")
            let response: [String: Any] = ["type": "bridge.response", "response": ["v": 1, "requestId": try XCTUnwrap(request["requestId"]), "ok": true, "result": result]]
            let data = try JSONSerialization.data(withJSONObject: response)
            try engine.deliverSync(json: String(decoding: data, as: UTF8.self))
        }
        func lastTree() throws -> UiTree {
            try XCTUnwrap(messages.snapshot().compactMap { raw in
                if case .uiCommit(let tree) = try? GuestMessage.decode(from: raw) { return tree }
                return nil
            }.last)
        }
        try reply("storage.get", result: ["found": false])
        let first = try lastTree()
        let stack = try XCTUnwrap(first.root.children.first)
        XCTAssertEqual(stack.children.first?.props["text"]?.stringValue, "0")
        let button = try XCTUnwrap(stack.children.last)
        let event = UiEvent(instanceId: first.instanceId, revision: first.revision, nodeId: button.id, eventType: .press, handlerId: try XCTUnwrap(button.props["onPress"]?.stringValue))
        try engine.deliverSync(json: HostMessage.encodeUiEvent(event))
        try reply("storage.set", result: [:])
        XCTAssertEqual(try lastTree().root.children.first?.children.first?.props["text"]?.stringValue, "1")
    }
}
