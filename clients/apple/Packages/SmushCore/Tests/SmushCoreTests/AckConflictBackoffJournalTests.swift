import Foundation
import XCTest
@testable import SmushCore

#if !os(watchOS)

/// The host clock the ladder is measured against; every case drives it explicitly, so no test sleeps.
private final class BackoffJournalClock: @unchecked Sendable {
    private let lock = NSLock()
    private var value = Date(timeIntervalSince1970: 1_700_000_000)
    var now: Date {
        lock.lock(); defer { lock.unlock() }
        return value
    }
    func advance(_ seconds: TimeInterval) {
        lock.lock(); value.addTimeInterval(seconds); lock.unlock()
    }
}

private enum BackoffJournalServerMode {
    /// The server takes the acknowledgement.
    case accept
    /// ADR-0032 conflict reporting a usable live status; `failed` closes the sequence.
    case conflict(currentStatus: String)
    /// A conflict with no `error.details.currentStatus`: an unsupported server, so the sync fails
    /// closed, keeps the acknowledgement owed, and advances the ladder.
    case conflictWithoutStatus
    /// The row is gone (409 STALE_REVISION), so the whole sequence is dropped.
    case stale
    /// Transient failure: the acknowledgement stays owed and no window moves.
    case unavailable
}

/// Records every acknowledgement the sync layer sends and answers with the programmed mode.
private final class BackoffJournalRecorder: @unchecked Sendable {
    static let shared = BackoffJournalRecorder()
    private let lock = NSLock()
    private var attempts: [DeviceAckRequest] = []
    private var mode: BackoffJournalServerMode = .accept

    func reset(mode: BackoffJournalServerMode) {
        lock.lock(); attempts = []; self.mode = mode; lock.unlock()
    }

    func snapshot() -> [DeviceAckRequest] {
        lock.lock(); defer { lock.unlock() }; return attempts
    }

    func note(_ ack: DeviceAckRequest) {
        lock.lock(); attempts.append(ack); lock.unlock()
    }

    func attemptCount() -> Int {
        lock.lock(); defer { lock.unlock() }; return attempts.count
    }

    func answer() -> (status: Int, body: Data) {
        lock.lock(); let mode = self.mode; lock.unlock()
        switch mode {
        case .accept:
            return (200, Data("{}".utf8))
        case .unavailable:
            return (503, Data("{}".utf8))
        case .stale:
            return (409, Data(#"{"error":{"code":"STALE_REVISION","message":"gone","retryable":false}}"#.utf8))
        case .conflict(let currentStatus):
            return (409, Data(#"{"error":{"code":"CONFLICT","message":"rejected","retryable":false,"details":{"currentStatus":"\#(currentStatus)"}}}"#.utf8))
        case .conflictWithoutStatus:
            return (409, Data(#"{"error":{"code":"CONFLICT","message":"rejected","retryable":false}}"#.utf8))
        }
    }
}

private final class BackoffJournalURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        do {
            let body: Data
            if let httpBody = request.httpBody {
                body = httpBody
            } else if let stream = request.httpBodyStream {
                stream.open(); defer { stream.close() }
                var buffer = [UInt8](repeating: 0, count: 1024)
                var collected = Data()
                while stream.hasBytesAvailable {
                    let count = stream.read(&buffer, maxLength: buffer.count)
                    if count <= 0 { break }
                    collected.append(contentsOf: buffer.prefix(count))
                }
                body = collected
            } else {
                body = Data()
            }
            let ack = try JSONDecoder().decode(DeviceAckRequest.self, from: body)
            BackoffJournalRecorder.shared.note(ack)
            let answer = BackoffJournalRecorder.shared.answer()
            let response = HTTPURLResponse(url: request.url!, statusCode: answer.status, httpVersion: "HTTP/1.1", headerFields: nil)!
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: answer.body)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }
    override func stopLoading() {}
}

/// RR32-002/RR34-004 parity pin for the journaled conflict ladder itself. The behavioural ADR-0032
/// tests only ever observe the first in-memory window, so nothing pinned that a relaunch keeps the
/// window and the doubling — the Android side has `AckBackoffJournalTest` for exactly that, and this
/// is its sibling: the ladder is driven through `SyncService`'s own consult/record/clear entry points
/// against a temp release-cache directory and the journal bytes are asserted literally.
final class AckConflictBackoffJournalTests: XCTestCase {
    private let appId = "dev.smush.backoff"
    private let appUuid = "11111111-2222-4333-8444-555555555555"

    /// A fresh release-cache root, i.e. what a new process on the same device would reopen.
    private func newRoot() -> URL {
        FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-backoff-\(UUID().uuidString)", isDirectory: true)
    }

    private func journalURL(_ root: URL) -> URL {
        root.appendingPathComponent("apps", isDirectory: true)
            .appendingPathComponent(appId, isDirectory: true)
            .appendingPathComponent("ack-backoff.json")
    }

    private func appDirectory(_ root: URL) -> URL { journalURL(root).deletingLastPathComponent() }

    private func makeService(root: URL, clock: BackoffJournalClock) async throws -> (SyncService, DeviceKey) {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [BackoffJournalURLProtocol.self]
        let store = ServerStore(inMemoryOnly: true)
        try await store.save(ServerSession(
            serverURL: "https://mock.smush.invalid:8443",
            serverId: "fake-server",
            deviceId: "fake-device",
            accessToken: "fake-access",
            refreshToken: "fake-refresh",
            trustKeys: []
        ))
        let key = DeviceKey.ephemeralForTesting()
        return (SyncService(
            apiClient: APIClient(configuration: config),
            serverStore: store,
            releaseCache: ReleaseCache(baseDirectory: root),
            deviceKey: key,
            profile: .watch,
            nowProvider: { clock.now }
        ), key)
    }

    private func key(sequence: Int) -> SyncService.AckSequenceKey {
        SyncService.AckSequenceKey(appUuid: appUuid, sequence: sequence)
    }

    private func ack(sequence: Int, status: DeviceAckStatus = .downloading) -> DeviceAckRequest {
        DeviceAckRequest(appUuid: appUuid, sequence: sequence, status: status)
    }

    /// The journaled entries, as the next launch will read them.
    private func readJournal(_ root: URL) throws -> [AckConflictBackoffEntry] {
        try JSONDecoder().decode([AckConflictBackoffEntry].self, from: Data(contentsOf: journalURL(root)))
    }

    private func journalExists(_ root: URL) -> Bool {
        FileManager.default.fileExists(atPath: journalURL(root).path)
    }

    private func quarantinedJournals(_ root: URL) throws -> [String] {
        try FileManager.default.contentsOfDirectory(atPath: appDirectory(root).path)
            .filter { $0.hasPrefix("ack-backoff.json.corrupt-") }
    }

    /// Plant a journal the way a previous launch — or a corrupt writer — would have left it.
    private func plantJournal(_ root: URL, _ text: String) throws {
        try FileManager.default.createDirectory(at: appDirectory(root), withIntermediateDirectories: true)
        try Data(text.utf8).write(to: journalURL(root))
    }

    private func journalText(_ entries: [(sequence: Int, stampedAt: Double, delay: Double)]) -> String {
        "[" + entries.map {
            "{\"appUuid\":\"\(appUuid)\",\"sequence\":\($0.sequence),\"stampedAt\":\($0.stampedAt),\"delay\":\($0.delay)}"
        }.joined(separator: ",") + "]"
    }

    // MARK: - The ladder survives a relaunch

    func testFirstConflictJournalsAOneSecondWindowAtTheGivenTime() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        let service = try await makeService(root: root, clock: clock).0
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
        let entries = try readJournal(root)
        XCTAssertEqual(entries.count, 1)
        XCTAssertEqual(entries[0].sequence, 7)
        XCTAssertEqual(entries[0].appUuid, appUuid)
        XCTAssertEqual(entries[0].stampedAt, clock.now.timeIntervalSince1970, accuracy: 0.001)
        XCTAssertEqual(entries[0].delay, 1)
        let active = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: clock.now)
        XCTAssertTrue(active)
        let other = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 8), now: clock.now)
        XCTAssertFalse(other, "an unconflicted sequence never backs off")
    }

    func testWindowSurvivesANewSyncServiceOnTheSameDirectory() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        let stamped = clock.now
        let first = try await makeService(root: root, clock: clock).0
        await first.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: stamped)
        let firstActive = await first.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: stamped)
        XCTAssertTrue(firstActive)

        // A new process: a new SyncService over a new ReleaseCache on the same directory.
        let second = try await makeService(root: root, clock: clock).0
        let revived = await second.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: stamped)
        XCTAssertTrue(revived, "the window must survive the relaunch")

        // The window is half-open: at the deadline the sequence is retried again.
        let atDeadline = await second.ackConflictBackoffActive(
            appId: appId, for: key(sequence: 7), now: stamped.addingTimeInterval(1)
        )
        XCTAssertFalse(atDeadline)

        // …and the ladder continues from the journaled delay rather than the 1 s bottom.
        clock.advance(2)
        await second.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
        let entries = try readJournal(root)
        XCTAssertEqual(entries.map(\.delay), [2])
        let doubled = await second.ackConflictBackoffActive(
            appId: appId, for: key(sequence: 7), now: clock.now.addingTimeInterval(1)
        )
        XCTAssertTrue(doubled)
    }

    func testRepeatedConflictsDoubleTheJournaledWindowAndCapAtOneHour() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        let service = try await makeService(root: root, clock: clock).0
        let expected: [TimeInterval] = [
            1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 2048, 3600, 3600,
        ]
        for (index, delay) in expected.enumerated() {
            clock.advance(10)
            await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
            let entries = try readJournal(root)
            XCTAssertEqual(entries.count, 1, "conflict \(index)")
            XCTAssertEqual(entries[0].delay, delay, "conflict \(index)")
            XCTAssertEqual(entries[0].stampedAt, clock.now.timeIntervalSince1970, accuracy: 0.001)
            // The window runs from this conflict's own stamp, not from the first one.
            let inside = await service.ackConflictBackoffActive(
                appId: appId, for: key(sequence: 7), now: clock.now.addingTimeInterval(delay - 1)
            )
            XCTAssertTrue(inside, "conflict \(index) is still inside its window")
            let expired = await service.ackConflictBackoffActive(
                appId: appId, for: key(sequence: 7), now: clock.now.addingTimeInterval(delay)
            )
            XCTAssertFalse(expired, "conflict \(index) expires on its deadline")
        }
    }

    func testEachDeploymentSequenceHasItsOwnJournalEntry() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        let service = try await makeService(root: root, clock: clock).0
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 8), now: clock.now)
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 8), now: clock.now)
        let entries = try readJournal(root)
        XCTAssertEqual(entries.map(\.sequence), [7, 8], "the journal is written in sequence order")
        XCTAssertEqual(entries.map(\.delay), [1, 2])
        let seven = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: clock.now)
        XCTAssertTrue(seven)
        let nine = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 9), now: clock.now)
        XCTAssertFalse(nine, "sequence 8's doubling must not leak into sequence 9")
    }

    // MARK: - Corruption costs one window, never a hot loop or a parked sequence

    func testCorruptJournalYieldsOneWindowAndIsQuarantined() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        try plantJournal(root, "not-a-journal")
        let service = try await makeService(root: root, clock: clock).0
        let active = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: clock.now)
        XCTAssertFalse(active, "an unreadable journal must not suppress the retry")
        let quarantined = try quarantinedJournals(root)
        XCTAssertEqual(quarantined.count, 1, "the unreadable journal is not trusted again")
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
        let entries = try readJournal(root)
        XCTAssertEqual(entries.map(\.delay), [1], "a discarded window re-arms at the bottom of the ladder")
        let rearmed = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: clock.now)
        XCTAssertTrue(rearmed)
    }

    /// RR32-005: the stamp is host wall-clock time, so a clock that was briefly ahead and later
    /// corrected must not park the deployment behind a window it can never reach.
    func testFutureStampedEntryIsDiscardedAndReArmsAtOneSecond() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        try plantJournal(root, journalText([(sequence: 7, stampedAt: clock.now.timeIntervalSince1970 + 2_592_000, delay: 1024)]))
        let service = try await makeService(root: root, clock: clock).0
        let active = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: clock.now)
        XCTAssertFalse(active, "the corrected clock must not be held back by a future window")
        XCTAssertFalse(journalExists(root), "the unusable journal is discarded")
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
        let entries = try readJournal(root)
        XCTAssertEqual(entries.count, 1)
        XCTAssertEqual(entries[0].delay, 1, "a discarded window re-arms from the bottom, not from the stale delay")
        let inside = await service.ackConflictBackoffActive(
            appId: appId, for: key(sequence: 7), now: clock.now.addingTimeInterval(0.5)
        )
        XCTAssertTrue(inside)
    }

    /// RR34-004: the writer only ever journals `1...3600` seconds, so the reader must not believe a
    /// delay outside that ladder — a huge one would park the sequence for centuries, a zero or
    /// negative one is not a window at all.
    func testDelayOutsideTheLadderIsDiscardedRatherThanParkingTheSequence() async throws {
        for delay in [0.0, 0.5, 3_601.0, 1e30, -1.0, -9_000.0] {
            let root = newRoot()
            defer { try? FileManager.default.removeItem(at: root) }
            let clock = BackoffJournalClock()
            try plantJournal(root, journalText([(sequence: 7, stampedAt: clock.now.timeIntervalSince1970, delay: delay)]))
            let service = try await makeService(root: root, clock: clock).0
            let active = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: clock.now)
            XCTAssertFalse(active, "a journaled \(delay) s must not suppress the retry")
            XCTAssertFalse(journalExists(root), "the unusable journal is discarded")
            await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
            let entries = try readJournal(root)
            XCTAssertEqual(entries.map(\.delay), [1], "a discarded \(delay) s window re-arms at the bottom")
        }
    }

    /// A pre-epoch stamp is the same corruption from the other end of the line.
    func testJournalStampedBeforeTheEpochIsDiscarded() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        try plantJournal(root, journalText([(sequence: 7, stampedAt: -9_000_000_000, delay: 1000)]))
        let service = try await makeService(root: root, clock: clock).0
        let active = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: clock.now)
        XCTAssertFalse(active)
        XCTAssertFalse(journalExists(root), "the unusable journal is discarded")
    }

    /// The edges of the ladder are legal: only what lies outside `1...3600` is corruption, and a
    /// usable entry survives being read.
    func testTheEdgesOfTheJournaledLadderAreHonoured() async throws {
        for delay in [1.0, 3_600.0] {
            let root = newRoot()
            defer { try? FileManager.default.removeItem(at: root) }
            let clock = BackoffJournalClock()
            try plantJournal(root, journalText([(sequence: 7, stampedAt: clock.now.timeIntervalSince1970, delay: delay)]))
            let service = try await makeService(root: root, clock: clock).0
            let active = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: clock.now)
            XCTAssertTrue(active, "\(delay) s is a real window")
            let lastMoment = await service.ackConflictBackoffActive(
                appId: appId, for: key(sequence: 7), now: clock.now.addingTimeInterval(delay - 1)
            )
            XCTAssertTrue(lastMoment)
            let expired = await service.ackConflictBackoffActive(
                appId: appId, for: key(sequence: 7), now: clock.now.addingTimeInterval(delay)
            )
            XCTAssertFalse(expired)
            XCTAssertTrue(journalExists(root), "a usable journal survives reading")
            // And the ladder continues from the journaled window.
            clock.advance(delay)
            await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
            let entries = try readJournal(root)
            XCTAssertEqual(entries.map(\.delay), [min(delay * 2, 3_600)])
        }
    }

    // MARK: - Clearing follows the server's answer

    func testDeliveredAcknowledgementClearsTheJournal() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        try await ReleaseCache(baseDirectory: root).setPendingAcks([ack(sequence: 7, status: .healthy)], for: appId)
        let (service, deviceKey) = try await makeService(root: root, clock: clock)
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
        XCTAssertTrue(journalExists(root))
        clock.advance(2)  // the window expires, so the owed acknowledgement is sent again
        BackoffJournalRecorder.shared.reset(mode: .accept)
        let closed = try await service.flushPendingAcks(forAppId: appId, currentSequence: 7, deviceKey: deviceKey)
        XCTAssertEqual(closed, [])
        XCTAssertEqual(BackoffJournalRecorder.shared.snapshot().map(\.sequence), [7])
        XCTAssertFalse(journalExists(root), "the ladder is gone once the server accepted the ack")
        let remaining = await service.pendingAcks(forAppId: appId)
        XCTAssertTrue(remaining.isEmpty)
        let active = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 7), now: clock.now)
        XCTAssertFalse(active)
    }

    func testTerminalConflictClearsTheJournal() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        try await ReleaseCache(baseDirectory: root).setPendingAcks([ack(sequence: 7, status: .healthy)], for: appId)
        let (service, deviceKey) = try await makeService(root: root, clock: clock)
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
        clock.advance(2)
        BackoffJournalRecorder.shared.reset(mode: .conflict(currentStatus: "failed"))
        let closed = try await service.flushPendingAcks(forAppId: appId, currentSequence: 7, deviceKey: deviceKey)
        XCTAssertEqual(closed.map(\.status), [.healthy])
        XCTAssertFalse(journalExists(root), "a sequence the server closed owes nothing, so it backs off nothing")
        let remaining = await service.pendingAcks(forAppId: appId)
        XCTAssertTrue(remaining.isEmpty)
    }

    func testStaleRevisionClearsTheJournal() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        try await ReleaseCache(baseDirectory: root).setPendingAcks([ack(sequence: 7, status: .healthy)], for: appId)
        let (service, deviceKey) = try await makeService(root: root, clock: clock)
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
        clock.advance(2)
        BackoffJournalRecorder.shared.reset(mode: .stale)
        _ = try await service.flushPendingAcks(forAppId: appId, currentSequence: 7, deviceKey: deviceKey)
        XCTAssertFalse(journalExists(root), "the whole sequence is dropped, and its window with it")
        let remaining = await service.pendingAcks(forAppId: appId)
        XCTAssertTrue(remaining.isEmpty)
    }

    /// The fail-closed case: an unsupported server leaves the acknowledgement owed and the journaled
    /// window doubles — which is exactly what a relaunch used to reset to 1 s.
    func testUnsupportedServerConflictDoublesTheJournaledWindowAcrossRelaunches() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        try await ReleaseCache(baseDirectory: root).setPendingAcks([ack(sequence: 7)], for: appId)
        BackoffJournalRecorder.shared.reset(mode: .conflictWithoutStatus)
        let (service, deviceKey) = try await makeService(root: root, clock: clock)
        do {
            _ = try await service.flushPendingAcks(forAppId: appId, currentSequence: 7, deviceKey: deviceKey)
            XCTFail("Expected the unsupported-server acknowledgement error")
        } catch is SyncService.AckConflictUnsupportedServerError {
        }
        var entries = try readJournal(root)
        XCTAssertEqual(entries.map(\.delay), [1])
        let queued = await service.pendingAcks(forAppId: appId)
        XCTAssertEqual(queued.map(\.sequence), [7], "the acknowledgement stays owed")

        clock.advance(2)
        let relaunched = try await makeService(root: root, clock: clock).0
        do {
            _ = try await relaunched.flushPendingAcks(forAppId: appId, currentSequence: 7, deviceKey: deviceKey)
            XCTFail("Expected the unsupported-server acknowledgement error")
        } catch is SyncService.AckConflictUnsupportedServerError {
        }
        entries = try readJournal(root)
        XCTAssertEqual(entries.map(\.delay), [2], "the relaunched service doubles the journaled window instead of re-arming")
    }

    // MARK: - Bounded

    func testJournalIsCappedWithThePendingAckSequenceCap() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        let service = try await makeService(root: root, clock: clock).0
        for sequence in 1...70 {
            clock.advance(1)
            await service.recordAckConflictBackoff(appId: appId, for: key(sequence: sequence), now: clock.now)
        }
        let entries = try readJournal(root)
        XCTAssertEqual(entries.count, 64, "the journal cannot outgrow the queue it guards")
        XCTAssertEqual(entries.first?.sequence, 7, "the oldest sequences are dropped first")
        XCTAssertEqual(entries.last?.sequence, 70)
        let earliest = await service.ackConflictBackoffActive(appId: appId, for: key(sequence: 1), now: clock.now)
        XCTAssertFalse(earliest, "an evicted window is gone from memory too")
    }

    /// Android's `sweep()` of `ack-backoff-<n>`: a sequence the queue evicted (or never owed) must not
    /// leave a window behind for a recycled sequence number to inherit.
    func testPruneFollowsPendingAckQueueEviction() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        let stamped = clock.now.timeIntervalSince1970
        try plantJournal(root, journalText((1...70).map { (sequence: $0, stampedAt: stamped, delay: 1) }))
        try await ReleaseCache(baseDirectory: root).setPendingAcks((1...70).map { ack(sequence: $0) }, for: appId)
        let (service, deviceKey) = try await makeService(root: root, clock: clock)
        clock.advance(5)  // every planted window has expired, so none of them suppresses a send
        BackoffJournalRecorder.shared.reset(mode: .unavailable)
        try? await service.flushPendingAcks(forAppId: appId, currentSequence: 70, deviceKey: deviceKey)
        let entries = try readJournal(root)
        let queued = await service.pendingAcks(forAppId: appId)
        XCTAssertEqual(entries.map(\.sequence), queued.map(\.sequence).sorted(), "the journal mirrors the queue's sequences")
        XCTAssertEqual(entries.count, 64)
        XCTAssertEqual(entries.first?.sequence, 7)
        XCTAssertEqual(BackoffJournalRecorder.shared.attemptCount(), 1, "one send, then the queue blocks behind it")
    }

    func testJournalWithoutAnOwedAcknowledgementIsDropped() async throws {
        let root = newRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = BackoffJournalClock()
        let service = try await makeService(root: root, clock: clock).0
        await service.recordAckConflictBackoff(appId: appId, for: key(sequence: 7), now: clock.now)
        XCTAssertTrue(journalExists(root))
        // Nothing is owed for the app, so the window is dead state: the next flush drops it.
        BackoffJournalRecorder.shared.reset(mode: .accept)
        let closed = try await service.flushPendingAcks(
            forAppId: appId, currentSequence: 7, deviceKey: DeviceKey.ephemeralForTesting()
        )
        XCTAssertEqual(closed, [])
        XCTAssertFalse(journalExists(root), "an unowed sequence keeps no window")
    }
}
#endif
