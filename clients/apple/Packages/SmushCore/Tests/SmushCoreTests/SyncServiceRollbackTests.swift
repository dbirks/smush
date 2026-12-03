import Foundation
import XCTest
@testable import SmushCore

final class SyncServiceRollbackTests: XCTestCase {
    func testFirstInstallFailureSurvivesCacheRecreation() async throws {
        let directory = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-sync-failure-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: directory) }

        let cache = ReleaseCache(baseDirectory: directory)
        try await cache.recordPermanentFailure(
            appId: "dev.smush.failure",
            failedGeneration: 4,
            failureReason: "invalid signature",
            sequence: 7,
            releaseHash: "synthetic-fingerprint"
        )

        let reopened = ReleaseCache(baseDirectory: directory)
        let state = try await reopened.state(for: "dev.smush.failure")
        XCTAssertNil(state.currentGeneration)
        XCTAssertEqual(state.highestSeenSequence, 7)
        XCTAssertEqual(state.failedGenerations[4], "invalid signature")
        XCTAssertEqual(state.failedReleaseHashes[4], "synthetic-fingerprint")
    }
}
