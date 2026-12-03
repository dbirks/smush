import Foundation
import XCTest
@testable import SmushCore

private final class LockedMessages: @unchecked Sendable {
    private let lock = NSLock()
    private var items: [String] = []

    func append(_ value: String) {
        lock.lock()
        items.append(value)
        lock.unlock()
    }

    func snapshot() -> [String] {
        lock.lock()
        defer { lock.unlock() }
        return items
    }
}

final class EngineTests: XCTestCase {
    func testHelloBundleEmitsValidUiCommit() throws {
        let source = try TestResources.loadString(name: "hello", ext: "js")
        let posted = LockedMessages()
        let engine = try Engine(limits: .defaults(for: .watch)) { json in
            posted.append(json)
        }
        defer { engine.disposeSync() }

        try engine.evalSync(source: source, filename: "hello.js")
        try engine.startSync()

        let messages = try posted.snapshot().map { try GuestMessage.decode(from: $0) }
        XCTAssertTrue(messages.contains {
            if case .ready(let kind) = $0 { return kind == "script" }
            return false
        })

        guard let commit = messages.compactMap({ msg -> UiTree? in
            if case .uiCommit(let tree) = msg { return tree }
            return nil
        }).first else {
            return XCTFail("Expected ui.commit from hello.js")
        }

        try TreeValidator.validate(commit, profile: .watch)
        XCTAssertEqual(commit.root.type, "Screen")
        let textNode = commit.root.children.first?.children.first
        XCTAssertEqual(textNode?.props["text"]?.stringValue, "Hello from Smush")
    }

    func testCounterEventRoundtrip() throws {
        let source = try TestResources.loadString(name: "counter", ext: "js")
        let posted = LockedMessages()
        let engine = try Engine(limits: .defaults(for: .watch)) { json in
            posted.append(json)
        }
        defer { engine.disposeSync() }

        try engine.evalSync(source: source, filename: "counter.js")
        try engine.startSync()

        let initialCommits = try posted.snapshot().compactMap { raw -> UiTree? in
            if case .uiCommit(let t) = try GuestMessage.decode(from: raw) { return t }
            return nil
        }
        XCTAssertEqual(initialCommits.count, 1)
        let firstTree = try XCTUnwrap(initialCommits.first)
        XCTAssertEqual(firstTree.revision, 1)
        XCTAssertEqual(firstTree.root.children.first?.children.first?.props["text"]?.stringValue, "0")

        let event = UiEvent(
            instanceId: firstTree.instanceId,
            revision: firstTree.revision,
            nodeId: "inc-btn",
            eventType: .press,
            handlerId: "h1"
        )
        let eventJSON = try HostMessage.encodeUiEvent(event)
        try engine.deliverSync(json: eventJSON)

        let allCommits = try posted.snapshot().compactMap { raw -> UiTree? in
            if case .uiCommit(let t) = try GuestMessage.decode(from: raw) { return t }
            return nil
        }
        XCTAssertEqual(allCommits.count, 2)
        let secondTree = try XCTUnwrap(allCommits.last)
        XCTAssertEqual(secondTree.revision, 2)
        XCTAssertEqual(secondTree.root.children.first?.children.first?.props["text"]?.stringValue, "1")
    }

    func testInfiniteLoopIsInterrupted() throws {
        let limits = EngineLimits(
            memoryBytes: 8 * 1024 * 1024,
            stackBytes: 512 * 1024,
            sliceMs: 50,
            maxPendingTimers: 16,
            maxMessageBytes: 1024 * 1024
        )
        let engine = try Engine(limits: limits) { _ in }
        defer { engine.disposeSync() }

        XCTAssertThrowsError(try engine.evalSync(source: "while (true) {}", filename: "loop.js")) { error in
            guard case EngineError.interrupted = error else {
                return XCTFail("Expected EngineError.interrupted, got \(error)")
            }
        }
    }
}
