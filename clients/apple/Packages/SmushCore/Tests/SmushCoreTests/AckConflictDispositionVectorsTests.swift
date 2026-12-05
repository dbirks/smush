import Foundation
import XCTest
@testable import SmushCore

/// AC-11 / RR39-009: the ack-conflict disposition table, run against the shared vector file.
///
/// `protocol/fixtures/ack-conflict-dispositions.json` is the one table; this target carries a
/// byte-identical copy at `Tests/SmushCoreTests/Resources/ack-conflict-dispositions.json` (bundled by the
/// `.copy("Resources")` rule in `Package.swift`, the same way `db-value-vectors.json` arrives), and
/// Android's `AckConflictDispositionVectorsTest` runs the same bytes through
/// `com.smush.app.ackConflictDisposition`. Edit the table on one host and the other host's suite goes red
/// — that is the point: this is the second cross-host ack table, and the first one had no shared fixture.
///
/// The vectors cover every status a host can report × every status the server can name in
/// `error.details.currentStatus`, plus the two shapes of an unusable status (an absent key, which decodes
/// to `nil` exactly like an explicit null, and a string that is no deployment status). Only the decision
/// is exercised here; what the host then *does* with each outcome is
/// `SyncServicePendingAckReadErrorTests`, `AckConflictBackoffJournalTests` and, on a device,
/// `AckConflictBackoffInstrumentedTest` on the Android side.
///
/// UNVERIFIED until the Apple core lane runs this file: there is no Swift toolchain in the worker
/// sandbox, so this runner was reviewed by hand rather than executed.
final class AckConflictDispositionVectorsTests: XCTestCase {

    func testSharedDispositionVectorsProduceTheContractedOutcomes() throws {
        let source = try TestResources.loadString(name: "ack-conflict-dispositions", ext: "json")
        let json = try JSONSerialization.jsonObject(with: Data(source.utf8))
        let vectors = try XCTUnwrap(json as? [[String: Any]], "the shared vector file is not an array of objects")
        XCTAssertFalse(vectors.isEmpty, "the shared vector list holds no vectors")

        var seen: Set<String> = []
        for vector in vectors {
            let name = try XCTUnwrap(vector["name"] as? String, "a vector has no name")
            XCTAssertTrue(seen.insert(name).inserted, "duplicate vector '\(name)'")
            let sentRaw = try XCTUnwrap(vector["sent"] as? String, "\(name): a vector has no sent status")
            let sent = try XCTUnwrap(
                DeviceAckStatus(rawValue: sentRaw), "\(name): '\(sentRaw)' is not a status this client can send"
            )
            let wantRaw = try XCTUnwrap(vector["want"] as? String, "\(name): a vector has no expectation")
            let want = try XCTUnwrap(
                Self.expected(wantRaw), "\(name): unknown expectation '\(wantRaw)'"
            )
            // An absent key and a JSON null are one shape to the host: the CONFLICT named no status.
            let current = vector["currentStatus"] as? String

            XCTAssertEqual(
                SyncService.ackConflictDisposition(sent: sent, currentStatus: current),
                want,
                "vector '\(name)' (sent \(sentRaw), currentStatus \(current ?? "<unusable>"))"
            )
        }
    }

    private static func expected(_ want: String) -> SyncService.AckConflictDisposition? {
        switch want {
        case "terminal": return .terminal
        case "superseded": return .superseded
        case "backoff": return .backoff
        case "unsupported": return .unsupportedServer
        default: return nil
        }
    }
}
