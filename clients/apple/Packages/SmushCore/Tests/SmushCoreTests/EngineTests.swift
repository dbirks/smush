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
        // Functional round trip, not a slice-limit test (those set their own slices below): a loaded hosted
        // simulator overran the 100 ms watch slice during eval (CI 47268052848), as CounterParityTests notes.
        var limits = EngineLimits.defaults(for: .watch)
        limits.sliceMs = 2_000
        let engine = try Engine(limits: limits) { json in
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

    func testWatchDefaultLimitsMatchBudget() {
        let limits = EngineLimits.defaults(for: .watch)
        XCTAssertEqual(limits.memoryBytes, 16 * 1024 * 1024)
        XCTAssertEqual(limits.stackBytes, 512 * 1024)
        XCTAssertEqual(limits.sliceMs, 100)
        XCTAssertEqual(limits.maxPendingTimers, 256)
        XCTAssertEqual(limits.maxMessageBytes, 1024 * 1024)
    }

    func testWatchMemoryLimitTriggersOutOfMemoryAndDisposesEngine() throws {
        var limits = EngineLimits.defaults(for: .watch)
        limits.memoryBytes = 2 * 1024 * 1024
        limits.sliceMs = 5_000
        let engine = try Engine(limits: limits) { _ in }
        defer { engine.disposeSync() }
        XCTAssertThrowsError(try engine.evalSync(source: "const blocks = []; while (true) blocks.push(new ArrayBuffer(262144));")) { error in
            guard case EngineError.outOfMemory = error else {
                return XCTFail("Expected out of memory, got \(error)")
            }
        }
        XCTAssertThrowsError(try engine.evalSync(source: "1 + 1")) { error in
            XCTAssertEqual(error as? EngineError, .disposed)
        }
        let replacement = try Engine(limits: limits) { _ in }
        defer { replacement.disposeSync() }
        try replacement.evalSync(source: "1 + 1")
    }

    func testEventInterruptIsReported() throws {
        var limits = EngineLimits.defaults(for: .watch)
        limits.sliceMs = 50
        let engine = try Engine(limits: limits) { _ in }
        defer { engine.disposeSync() }
        try engine.evalSync(source: "globalThis.__smushGuest = { receive: function() { while (true) {} } };")
        let event = UiEvent(instanceId: "test", revision: 1, nodeId: "button", eventType: .press, handlerId: "h1")
        XCTAssertThrowsError(try engine.deliverSync(json: HostMessage.encodeUiEvent(event))) { error in
            guard case EngineError.interrupted = error else {
                return XCTFail("Expected interrupt, got \(error)")
            }
        }
        XCTAssertThrowsError(try engine.evalSync(source: "1")) { error in
            XCTAssertEqual(error as? EngineError, .disposed)
        }
    }

    func testTimerInterruptReportsFatal() throws {
        var limits = EngineLimits.defaults(for: .watch)
        limits.sliceMs = 50
        let fatal = expectation(description: "timer interrupt reports fatal")
        let engine = try Engine(limits: limits) { json in
            if let message = try? GuestMessage.decode(from: json), case .fatal(let detail, _) = message {
                XCTAssertTrue(detail.contains("interrupted"), "Unexpected timer fault: \(detail)")
                fatal.fulfill()
            }
        }
        defer { engine.disposeSync() }
        try engine.evalSync(source: "setTimeout(function() { while (true) {} }, 5);")
        wait(for: [fatal], timeout: 5)
        XCTAssertThrowsError(try engine.evalSync(source: "1")) { error in
            XCTAssertEqual(error as? EngineError, .disposed)
        }
    }

}
