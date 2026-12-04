import Foundation
import XCTest
@testable import SmushCore

final class CapabilityBrokerPersistenceTests: XCTestCase {
    func testNotificationLimitSurvivesBrokerRestart() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let first = CapabilityBroker(baseDirectory: directory)
        let second = CapabilityBroker(baseDirectory: directory)
        let now = Date(timeIntervalSince1970: 100_000)
        for _ in 0..<10 {
            let allowed = try await first.consumeNotificationSlot(appId: "test.app", now: now)
            XCTAssertTrue(allowed)
        }
        let denied = try await second.consumeNotificationSlot(appId: "test.app", now: now)
        XCTAssertFalse(denied)
        let later = try await second.consumeNotificationSlot(appId: "test.app", now: now.addingTimeInterval(3600))
        XCTAssertTrue(later)
    }

    func testVoiceBytesCountTowardStorageUsage() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: directory) }
        let voice = directory.appendingPathComponent("apps/test.app/voice")
        try FileManager.default.createDirectory(at: voice, withIntermediateDirectories: true)
        try Data(repeating: 1, count: 42).write(to: voice.appendingPathComponent("recording.m4a"))
        let broker = CapabilityBroker(baseDirectory: directory)
        let usage = try await broker.storageUsageBytes(appId: "test.app")
        XCTAssertEqual(usage, 42)
    }
}
