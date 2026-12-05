import Foundation
import XCTest
@testable import SmushCore

#if !os(watchOS)
private final class PendingAckFaultIO: ReleaseCacheIO, @unchecked Sendable {
    private let lock = NSLock()
    private var failing = true
    private var writeFailing = false

    func recover() { lock.lock(); failing = false; lock.unlock() }
    func failWrites(_ value: Bool) { lock.lock(); writeFailing = value; lock.unlock() }
    func read(from url: URL) throws -> Data {
        lock.lock()
        let shouldFail = failing && url.lastPathComponent == "pending-acks.json"
        lock.unlock()
        if shouldFail { throw NSError(domain: NSPOSIXErrorDomain, code: Int(POSIXErrorCode.EIO.rawValue)) }
        return try Data(contentsOf: url)
    }
    func write(_ data: Data, to url: URL) throws {
        lock.lock(); let fail = writeFailing; lock.unlock()
        if fail { throw NSError(domain: NSPOSIXErrorDomain, code: Int(POSIXErrorCode.EIO.rawValue)) }
        try data.write(to: url, options: .atomic)
    }
    func moveItem(at srcURL: URL, to dstURL: URL) throws { try FileManager.default.moveItem(at: srcURL, to: dstURL) }
    func removeItem(at url: URL) throws { try FileManager.default.removeItem(at: url) }
    func createDirectory(at url: URL, withIntermediateDirectories: Bool) throws {
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: withIntermediateDirectories)
    }
    func fileExists(atPath path: String) -> Bool { FileManager.default.fileExists(atPath: path) }
    func contentsOfDirectory(atPath path: String) throws -> [String] { try FileManager.default.contentsOfDirectory(atPath: path) }
    func contentsOfDirectory(at url: URL, includingPropertiesForKeys keys: [URLResourceKey]?, options: FileManager.DirectoryEnumerationOptions) throws -> [URL] {
        try FileManager.default.contentsOfDirectory(at: url, includingPropertiesForKeys: keys, options: options)
    }
}

/// The host clock the conflict retry ladder is measured against.
private final class PendingAckClock: @unchecked Sendable {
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

private final class PendingAckRecorder: @unchecked Sendable {
    static let shared = PendingAckRecorder()
    private let lock = NSLock()
    private var values: [DeviceAckRequest] = []
    private var baseline = 0
    private var state: DeviceAckStatus = .queued
    private var failStatus: DeviceAckStatus?
    private var stale = false
    private var enforceTransitions = false
    private var includeConflictStatus = true
    private var conflictStatusOverride: String?
    private var gate: DispatchSemaphore?
    private var entered = false
    private var gateStatus: DeviceAckStatus?
    func reset() { lock.lock(); values = []; baseline = 0; state = .queued; failStatus = nil; stale = false; enforceTransitions = false; includeConflictStatus = true; conflictStatusOverride = nil; gate = nil; gateStatus = nil; entered = false; lock.unlock() }
    func configure(fail: DeviceAckStatus? = nil, enforce: Bool = false, gate: DispatchSemaphore? = nil, initialState: DeviceAckStatus? = nil, stale: Bool = false, gateStatus: DeviceAckStatus? = nil, includeConflictStatus: Bool = true, conflictStatus: String? = nil) {
        lock.lock(); failStatus = fail; enforceTransitions = enforce; self.gate = gate; self.stale = stale; self.gateStatus = gateStatus
        self.includeConflictStatus = includeConflictStatus; self.conflictStatusOverride = conflictStatus
        if let initialState { state = initialState }
        lock.unlock()
    }
    func respond(_ value: DeviceAckRequest) -> Int {
        lock.lock()
        let wait = gateStatus == nil || gateStatus == value.status ? gate : nil
        if wait != nil { gate = nil; entered = true }
        lock.unlock()
        wait?.wait()
        lock.lock(); defer { lock.unlock() }
        values.append(value)
        if stale { return 409 }
        if value.status == failStatus { return 503 }
        let allowed: [DeviceAckStatus: [DeviceAckStatus]] = [
            .queued: [.downloading, .blocked, .failed],
            .downloading: [.activating, .blocked, .failed],
            .activating: [.healthy, .failed, .blocked],
            .blocked: [.downloading, .failed, .rolledBack],
            .healthy: [.rolledBack], .failed: [.rolledBack], .rolledBack: []
        ]
        if enforceTransitions && value.status != state && !(allowed[state] ?? []).contains(value.status) { return 409 }
        state = value.status
        return 200
    }
    func currentState() -> DeviceAckStatus { lock.lock(); defer { lock.unlock() }; return state }
    func problemCode() -> String { lock.lock(); defer { lock.unlock() }; return stale ? "STALE_REVISION" : "CONFLICT" }
    /// The `, "details": { … }` fragment of the CONFLICT problem. A supported server reports the
    /// live row status in `error.details.currentStatus` (rereview-28); an older one reports nothing
    /// (ADR-0032 unsupported); a broken one reports a string that is no deployment status.
    func conflictDetailsJSON() -> String {
        lock.lock(); defer { lock.unlock() }
        guard includeConflictStatus else { return "" }
        return ",\"details\":{\"currentStatus\":\"\(conflictStatusOverride ?? state.rawValue)\"}"
    }
    /// Marks the current attempt count so a later leg can assert nothing was sent.
    func markBaseline() { lock.lock(); baseline = values.count; lock.unlock() }
    func attemptsSinceBaseline() -> [DeviceAckRequest] {
        lock.lock(); defer { lock.unlock() }
        return Array(values.dropFirst(baseline))
    }
    func hasEntered() -> Bool { lock.lock(); defer { lock.unlock() }; return entered }
    func snapshot() -> [DeviceAckRequest] { lock.lock(); defer { lock.unlock() }; return values }
}

private final class PendingAckURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        do {
            let data: Data
            if let body = request.httpBody { data = body }
            else if let stream = request.httpBodyStream {
                stream.open(); defer { stream.close() }
                var bytes = [UInt8](repeating: 0, count: 1024)
                var collected = Data()
                while stream.hasBytesAvailable {
                    let count = stream.read(&bytes, maxLength: bytes.count)
                    if count <= 0 { break }
                    collected.append(contentsOf: bytes.prefix(count))
                }
                data = collected
            } else { data = Data() }
            let status = PendingAckRecorder.shared.respond(try JSONDecoder().decode(DeviceAckRequest.self, from: data))
            let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: "HTTP/1.1", headerFields: nil)!
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            var problemBody = "{}"
            if status == 409 {
                let details = PendingAckRecorder.shared.conflictDetailsJSON()
                problemBody = "{\"error\":{\"code\":\"\(PendingAckRecorder.shared.problemCode())\",\"message\":\"rejected\",\"retryable\":false\(details)}}"
            }
            client?.urlProtocol(self, didLoad: Data(problemBody.utf8))
            client?.urlProtocolDidFinishLoading(self)
        } catch { client?.urlProtocol(self, didFailWithError: error) }
    }
    override func stopLoading() {}
}

final class SyncServicePendingAckReadErrorTests: XCTestCase {
    private let appId = "dev.smush.pending"
    private let appUuid = "11111111-2222-4333-8444-555555555555"

    private func makeService(root: URL, io: PendingAckFaultIO, clock: PendingAckClock = PendingAckClock()) async throws -> (SyncService, DeviceKey) {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [PendingAckURLProtocol.self]
        let store = ServerStore(inMemoryOnly: true)
        try await store.save(ServerSession(serverURL: "https://mock.smush.invalid:8443", serverId: "fake-server", deviceId: "fake-device", accessToken: "fake-access", refreshToken: "fake-refresh", trustKeys: []))
        let key = DeviceKey.ephemeralForTesting()
        return (SyncService(apiClient: APIClient(configuration: config), serverStore: store, releaseCache: ReleaseCache(baseDirectory: root, io: io), deviceKey: key, profile: .watch, nowProvider: { clock.now }), key)
    }

    /// Drains the owed queue expecting the ADR-0032 fail-closed surface instead of a report.
    private func flushExpectingUnsupportedServer(_ service: SyncService, sequence: Int, deviceKey: DeviceKey) async throws {
        do {
            try await service.flushPendingAcks(forAppId: appId, currentSequence: sequence, deviceKey: deviceKey)
            XCTFail("Expected the unsupported-server acknowledgement error")
        } catch is SyncService.AckConflictUnsupportedServerError {
        } catch {
            XCTFail("Unexpected error: \(error)")
        }
    }

    private func ack(_ status: DeviceAckStatus, generation: Int? = nil) -> DeviceAckRequest {
        DeviceAckRequest(appUuid: appUuid, sequence: 1, status: status, observedGeneration: generation)
    }

    func testReplayConflictDropsOnlyEntryAndReachesHealthy() async throws {
        for persisted in [true, false] {
            let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
            defer { try? FileManager.default.removeItem(at: root) }
            let batch = [ack(.downloading), ack(.activating), ack(.healthy, generation: 1)]
            if persisted { try await ReleaseCache(baseDirectory: root).setPendingAcks(batch, for: appId) }
            let io = PendingAckFaultIO(); io.recover()
            let (service, key) = try await makeService(root: root, io: io)
            PendingAckRecorder.shared.reset()
            PendingAckRecorder.shared.configure(enforce: true, initialState: .activating)
            if persisted {
                try await service.flushPendingAcks(forAppId: appId, currentSequence: 1, deviceKey: key)
            } else {
                try await service.deliverOrQueueAcks(batch, forAppId: appId, deviceKey: key)
            }
            XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), [.downloading, .activating, .healthy])
            XCTAssertEqual(PendingAckRecorder.shared.currentState(), .healthy)
            let remaining = await service.pendingAcks(forAppId: appId)
            XCTAssertTrue(remaining.isEmpty)
        }
    }

    func testStaleRevisionDropsWholeSequence() async throws {
        for persisted in [true, false] {
            let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
            defer { try? FileManager.default.removeItem(at: root) }
            let batch = [ack(.downloading), ack(.activating), ack(.healthy, generation: 1)]
            if persisted { try await ReleaseCache(baseDirectory: root).setPendingAcks(batch, for: appId) }
            let io = PendingAckFaultIO(); io.recover()
            let (service, key) = try await makeService(root: root, io: io)
            PendingAckRecorder.shared.reset(); PendingAckRecorder.shared.configure(stale: true)
            if persisted {
                try await service.flushPendingAcks(forAppId: appId, currentSequence: 1, deviceKey: key)
            } else {
                try await service.deliverOrQueueAcks(batch, forAppId: appId, deviceKey: key)
            }
            XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), [.downloading])
            let remaining = await service.pendingAcks(forAppId: appId)
            XCTAssertTrue(remaining.isEmpty)
        }
    }

    func testTransientRollbackFailureQueuesTerminalAcks() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let io = PendingAckFaultIO(); io.recover()
        let (service, key) = try await makeService(root: root, io: io)
        let batch = [ack(.failed), ack(.rolledBack, generation: 1)]
        PendingAckRecorder.shared.reset(); PendingAckRecorder.shared.configure(fail: .failed, enforce: true, initialState: .activating)
        // This batch follows the formerly retryOnFailure=false rollback path.
        try await service.deliverOrQueueAcks(batch, forAppId: appId, deviceKey: key)
        let queued = try await ReleaseCache(baseDirectory: root).pendingAcks(for: appId)
        XCTAssertEqual(queued, batch)
        PendingAckRecorder.shared.configure(enforce: true)
        try await service.flushPendingAcks(forAppId: appId, currentSequence: 1, deviceKey: key)
        XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), [.failed, .failed, .rolledBack])
        XCTAssertEqual(PendingAckRecorder.shared.currentState(), .rolledBack)
        let remaining = await service.pendingAcks(forAppId: appId)
        XCTAssertTrue(remaining.isEmpty)
    }

    func testWriteAheadSurvivesInterruptedRollbackDelivery() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let io = PendingAckFaultIO(); io.recover()
        let (service, key) = try await makeService(root: root, io: io)
        let gate = DispatchSemaphore(value: 0)
        PendingAckRecorder.shared.reset()
        PendingAckRecorder.shared.configure(enforce: true, gate: gate, initialState: .activating, gateStatus: .rolledBack)
        let batch = [ack(.failed), ack(.rolledBack, generation: 1)]
        let testAppId = appId
        let delivery = Task { try await service.deliverOrQueueAcks(batch, forAppId: testAppId, deviceKey: key) }
        defer { gate.signal() }
        for _ in 0..<500 {
            if PendingAckRecorder.shared.hasEntered() { break }
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        guard PendingAckRecorder.shared.hasEntered() else {
            XCTFail("Rollback request did not start")
            return
        }
        XCTAssertEqual(PendingAckRecorder.shared.currentState(), .failed)
        // Capture the disk image while the rollback request is in flight, as if the
        // process stopped here. Release the URLProtocol before issuing another request.
        let durable = try await ReleaseCache(baseDirectory: root).pendingAcks(for: appId)
        XCTAssertEqual(durable, batch)
        let restartRoot = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: restartRoot) }
        try await ReleaseCache(baseDirectory: restartRoot).setPendingAcks(durable, for: appId)
        gate.signal()
        try await delivery.value
        PendingAckRecorder.shared.reset()
        PendingAckRecorder.shared.configure(enforce: true, initialState: .failed)
        let (restarted, restartKey) = try await makeService(root: restartRoot, io: io)
        try await restarted.flushPendingAcks(forAppId: appId, currentSequence: 1, deviceKey: restartKey)
        XCTAssertEqual(PendingAckRecorder.shared.currentState(), .rolledBack)
        XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), [.failed, .rolledBack])
    }

    func testWriteAheadFailureDoesNotPreventSuccessfulDelivery() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let io = PendingAckFaultIO(); io.recover(); io.failWrites(true)
        let (service, key) = try await makeService(root: root, io: io)
        PendingAckRecorder.shared.reset()
        try await service.deliverOrQueueAcks([ack(.failed)], forAppId: appId, deviceKey: key)
        XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), [.failed])
        let remaining = await service.pendingAcks(forAppId: appId)
        XCTAssertTrue(remaining.isEmpty)
    }

    func testLoopErasurePreservesValidPathsAndGeneration() async throws {
        let cases: [([DeviceAckStatus], [DeviceAckStatus])] = [
            ([.downloading, .blocked, .downloading, .activating, .healthy], [.downloading, .activating, .healthy]),
            ([.downloading, .blocked, .downloading, .blocked, .downloading, .activating, .healthy], [.downloading, .activating, .healthy]),
            ([.queued, .downloading, .blocked, .failed], [.queued, .downloading, .blocked, .failed])
        ]
        for (input, expected) in cases {
            let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
            defer { try? FileManager.default.removeItem(at: root) }
            let cache = ReleaseCache(baseDirectory: root)
            try await cache.setPendingAcks(input.enumerated().map { ack($0.element, generation: $0.offset == 0 ? 7 : nil) }, for: appId)
            let io = PendingAckFaultIO(); io.recover()
            let (service, key) = try await makeService(root: root, io: io)
            let normalized = await service.pendingAcks(forAppId: appId)
            XCTAssertEqual(normalized.map(\.status), expected)
            XCTAssertEqual(normalized.first?.observedGeneration, 7)
            PendingAckRecorder.shared.reset()
            PendingAckRecorder.shared.configure(enforce: true)
            try await service.flushPendingAcks(forAppId: appId, currentSequence: nil, deviceKey: key)
            XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), expected)
            XCTAssertEqual(PendingAckRecorder.shared.currentState(), expected.last)
        }
    }

    func testPartialDeliveryWriteFailureRetainsOnlyUndeliveredAck() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let io = PendingAckFaultIO(); io.recover(); io.failWrites(true)
        let (service, key) = try await makeService(root: root, io: io)
        PendingAckRecorder.shared.reset(); PendingAckRecorder.shared.configure(fail: .activating)
        do {
            try await service.deliverOrQueueAcks([ack(.downloading), ack(.activating)], forAppId: appId, deviceKey: key)
            XCTFail("Expected persistence failure")
        } catch { XCTAssertEqual((error as NSError).code, Int(POSIXErrorCode.EIO.rawValue)) }
        let queued = await service.pendingAcks(forAppId: appId)
        XCTAssertEqual(queued.map(\.status), [.activating])
        io.failWrites(false); PendingAckRecorder.shared.configure()
        try await service.flushPendingAcks(forAppId: appId, currentSequence: nil, deviceKey: key)
        XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), [.downloading, .activating, .activating])
    }

    func testConcurrentAckWaitersDeliverInArrivalOrder() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let io = PendingAckFaultIO(); io.recover()
        let (service, key) = try await makeService(root: root, io: io)
        let gate = DispatchSemaphore(value: 0)
        PendingAckRecorder.shared.reset(); PendingAckRecorder.shared.configure(gate: gate)
        let testAppId = appId
        let firstAck = ack(.queued)
        let first = Task { try await service.deliverOrQueueAcks([firstAck], forAppId: testAppId, deviceKey: key) }
        defer { gate.signal() }
        while !PendingAckRecorder.shared.hasEntered() { try await Task.sleep(nanoseconds: 10_000_000) }
        var waiters: [Task<Void, Error>] = []
        for sequence in 1...257 {
            let next = DeviceAckRequest(appUuid: appUuid, sequence: sequence, status: .downloading, observedGeneration: sequence)
            waiters.append(Task { try await service.deliverOrQueueAcks([next], forAppId: testAppId, deviceKey: key) })
            for _ in 0..<500 {
                if await service.ackWaiterCount(forAppId: appId) >= sequence { break }
                try await Task.sleep(nanoseconds: 10_000_000)
            }
            let count = await service.ackWaiterCount(forAppId: appId)
            XCTAssertEqual(count, sequence)
            guard count == sequence else { return }
        }
        gate.signal()
        try await first.value
        for waiter in waiters { try await waiter.value }
        let delivered = PendingAckRecorder.shared.snapshot()
        XCTAssertEqual(delivered.first?.status, .queued)
        XCTAssertEqual(delivered.dropFirst().map(\.sequence), Array(1...257))
    }

    func testLoopErasureKeepsGenerationFromMatchingStatus() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let cache = ReleaseCache(baseDirectory: root)
        try await cache.setPendingAcks([ack(.downloading, generation: 7), ack(.blocked, generation: 9), ack(.downloading)], for: appId)
        let io = PendingAckFaultIO(); io.recover()
        let (service, _) = try await makeService(root: root, io: io)
        let normalized = await service.pendingAcks(forAppId: appId)
        XCTAssertEqual(normalized.map(\.status), [.downloading])
        XCTAssertEqual(normalized.first?.observedGeneration, 7)
    }

    func testUnreadQueueDefersNewAckEvenWhenNetworkWouldSucceed() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        PendingAckRecorder.shared.reset()
        let appId = "dev.smush.pending"
        let appUuid = "11111111-2222-4333-8444-555555555555"
        let older = DeviceAckRequest(appUuid: appUuid, sequence: 1, status: .failed, observedGeneration: 1, detail: "older")
        let newer = DeviceAckRequest(appUuid: appUuid, sequence: 1, status: .rolledBack, observedGeneration: 1, detail: "newer")
        let clean = ReleaseCache(baseDirectory: root)
        try await clean.setPendingAcks([older], for: appId)
        let io = PendingAckFaultIO()
        let cache = ReleaseCache(baseDirectory: root, io: io)
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [PendingAckURLProtocol.self]
        let store = ServerStore(inMemoryOnly: true)
        try await store.save(ServerSession(serverURL: "https://mock.smush.invalid:8443", serverId: "fake-server", deviceId: "fake-device", accessToken: "fake-access", refreshToken: "fake-refresh", trustKeys: []))
        let key = DeviceKey.ephemeralForTesting()
        let service = SyncService(apiClient: APIClient(configuration: config), serverStore: store, releaseCache: cache, deviceKey: key, profile: .watch)
        do {
            try await service.deliverOrQueueAcks([newer], forAppId: appId, deviceKey: key)
            XCTFail("Expected the disk read error")
        } catch {
            XCTAssertEqual((error as NSError).code, Int(POSIXErrorCode.EIO.rawValue))
        }
        XCTAssertEqual(PendingAckRecorder.shared.snapshot(), [])
        let disk = try await clean.pendingAcks(for: appId)
        XCTAssertEqual(disk, [older])
        io.recover()
        try await service.flushPendingAcks(forAppId: appId, currentSequence: nil, deviceKey: key)
        XCTAssertEqual(PendingAckRecorder.shared.snapshot(), [older, newer])
        let remaining = try await clean.pendingAcks(for: appId)
        XCTAssertEqual(remaining, [])
    }

    /// RR29 residual / ADR-0032, mirroring Android `AckRobustnessTest.noStatusConflictAgainstFailed
    /// ServerDoesNotInstall`: a CONFLICT from a server that reports no `error.details.currentStatus`
    /// is neither terminal nor superseded, so the owed ack is kept, the sync is told the server is
    /// unsupported, and the conflict ladder (1 s, then doubled) suppresses the next attempt.
    func testConflictWithoutCurrentStatusAgainstFailedRowFailsClosed() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = PendingAckClock()
        let io = PendingAckFaultIO(); io.recover()
        let (service, key) = try await makeService(root: root, io: io, clock: clock)
        let batch = [ack(.downloading), ack(.activating), ack(.healthy, generation: 1)]
        try await ReleaseCache(baseDirectory: root).setPendingAcks(batch, for: appId)
        PendingAckRecorder.shared.reset()
        PendingAckRecorder.shared.configure(enforce: true, initialState: .failed, includeConflictStatus: false)

        try await flushExpectingUnsupportedServer(service, sequence: 1, deviceKey: key)
        // Only the conflicting transition was attempted; the server's live row did not move.
        XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), [.downloading])
        XCTAssertEqual(PendingAckRecorder.shared.currentState(), .failed)
        // The whole owed queue survives in memory and on disk, and is not journalled as delivered.
        let retained = await service.pendingAcks(forAppId: appId)
        XCTAssertEqual(retained.map(\.status), [.downloading, .activating, .healthy])
        let durable = try await ReleaseCache(baseDirectory: root).pendingAcks(for: appId)
        XCTAssertEqual(durable.map(\.status), [.downloading, .activating, .healthy])

        // Inside the armed window nothing is sent and the sequence is still owed.
        PendingAckRecorder.shared.markBaseline()
        try await flushExpectingUnsupportedServer(service, sequence: 1, deviceKey: key)
        XCTAssertTrue(PendingAckRecorder.shared.attemptsSinceBaseline().isEmpty)
        let held = try await ReleaseCache(baseDirectory: root).pendingAcks(for: appId)
        XCTAssertEqual(held.map(\.status), [.downloading, .activating, .healthy])

        // Past the 1 s window the same transition is attempted again and conflicts again.
        clock.advance(1)
        try await flushExpectingUnsupportedServer(service, sequence: 1, deviceKey: key)
        XCTAssertEqual(PendingAckRecorder.shared.attemptsSinceBaseline().map(\.status), [.downloading])

        // The ladder doubled to 2 s: one second on it is still suppressed, two seconds on it runs.
        // Re-baseline first: the attempt the expired 1 s window legitimately made above must not be
        // counted against these two legs (Android's AckBackoffJournalTest measures each window from
        // the conflict that armed it).
        PendingAckRecorder.shared.markBaseline()
        clock.advance(1)
        try await flushExpectingUnsupportedServer(service, sequence: 1, deviceKey: key)
        XCTAssertTrue(PendingAckRecorder.shared.attemptsSinceBaseline().isEmpty)
        clock.advance(1)
        try await flushExpectingUnsupportedServer(service, sequence: 1, deviceKey: key)
        XCTAssertEqual(PendingAckRecorder.shared.attemptsSinceBaseline().map(\.status), [.downloading])
    }

    /// The same fail-closed shape against a live `activating` row, mirroring Android
    /// `AckRobustnessTest.noStatusConflictAgainstActivatingServerStopsWithoutTerminal`: the batch
    /// stays blocked behind the ambiguous conflict instead of draining as superseded.
    func testConflictWithoutCurrentStatusAgainstActivatingRowKeepsWholeBatch() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = PendingAckClock()
        let io = PendingAckFaultIO(); io.recover()
        let (service, key) = try await makeService(root: root, io: io, clock: clock)
        PendingAckRecorder.shared.reset()
        PendingAckRecorder.shared.configure(enforce: true, initialState: .activating, includeConflictStatus: false)

        do {
            try await service.deliverOrQueueAcks([ack(.downloading), ack(.activating), ack(.healthy, generation: 1)], forAppId: appId, deviceKey: key)
            XCTFail("Expected the unsupported-server acknowledgement error")
        } catch is SyncService.AckConflictUnsupportedServerError {
        } catch {
            XCTFail("Unexpected error: \(error)")
        }
        // Nothing behind the ambiguous conflict is sent and the live row never moved.
        XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), [.downloading])
        XCTAssertEqual(PendingAckRecorder.shared.currentState(), .activating)
        let retained = await service.pendingAcks(forAppId: appId)
        XCTAssertEqual(retained.map(\.status), [.downloading, .activating, .healthy])
        let durable = try await ReleaseCache(baseDirectory: root).pendingAcks(for: appId)
        XCTAssertEqual(durable.map(\.status), [.downloading, .activating, .healthy])

        // The next sync stays inside the window: nothing is sent and the error repeats.
        PendingAckRecorder.shared.markBaseline()
        try await flushExpectingUnsupportedServer(service, sequence: 1, deviceKey: key)
        XCTAssertTrue(PendingAckRecorder.shared.attemptsSinceBaseline().isEmpty)
        let held = try await ReleaseCache(baseDirectory: root).pendingAcks(for: appId)
        XCTAssertEqual(held.map(\.status), [.downloading, .activating, .healthy])
    }

    /// The direct-delivery call site the installer uses must not swallow the ambiguous conflict: the
    /// ack survives for a later retry and the caller learns the server is unsupported (ADR-0032).
    func testConflictWithUnrecognizedCurrentStatusOnDirectDeliveryRetainsAck() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let clock = PendingAckClock()
        let io = PendingAckFaultIO(); io.recover()
        let (service, key) = try await makeService(root: root, io: io, clock: clock)
        PendingAckRecorder.shared.reset()
        PendingAckRecorder.shared.configure(enforce: true, initialState: .activating, conflictStatus: "shutting_down")

        do {
            try await service.deliverOrQueueAcks([ack(.downloading)], forAppId: appId, deviceKey: key)
            XCTFail("Expected the unsupported-server acknowledgement error")
        } catch is SyncService.AckConflictUnsupportedServerError {
        } catch {
            XCTFail("Unexpected error: \(error)")
        }
        XCTAssertEqual(PendingAckRecorder.shared.snapshot().map(\.status), [.downloading])
        let retained = await service.pendingAcks(forAppId: appId)
        XCTAssertEqual(retained.map(\.status), [.downloading])
        let durable = try await ReleaseCache(baseDirectory: root).pendingAcks(for: appId)
        XCTAssertEqual(durable.map(\.status), [.downloading])

        // The armed window suppresses the retry …
        PendingAckRecorder.shared.markBaseline()
        do {
            try await service.deliverOrQueueAcks([ack(.downloading)], forAppId: appId, deviceKey: key)
            XCTFail("Expected the unsupported-server acknowledgement error")
        } catch is SyncService.AckConflictUnsupportedServerError {
        } catch {
            XCTFail("Unexpected error: \(error)")
        }
        XCTAssertTrue(PendingAckRecorder.shared.attemptsSinceBaseline().isEmpty)

        // … and the next sync's flush sends it again once the window has passed.
        clock.advance(1)
        try await flushExpectingUnsupportedServer(service, sequence: 1, deviceKey: key)
        XCTAssertEqual(PendingAckRecorder.shared.attemptsSinceBaseline().map(\.status), [.downloading])
    }

    /// Known statuses keep their existing paths untouched: a CONFLICT reporting the live terminal
    /// `failed` row still closes the sequence without an error (rereview-28 as closed by rereview-32).
    func testConflictWithKnownTerminalCurrentStatusStillClosesWithoutError() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-pending-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let io = PendingAckFaultIO(); io.recover()
        let (service, key) = try await makeService(root: root, io: io)
        try await ReleaseCache(baseDirectory: root).setPendingAcks([ack(.downloading)], for: appId)
        PendingAckRecorder.shared.reset()
        PendingAckRecorder.shared.configure(enforce: true, initialState: .failed, conflictStatus: "failed")

        let closed = try await service.flushPendingAcks(forAppId: appId, currentSequence: 1, deviceKey: key)
        XCTAssertEqual(closed.map(\.status), [.downloading])
        let retained = await service.pendingAcks(forAppId: appId)
        XCTAssertTrue(retained.isEmpty)
        let durable = try await ReleaseCache(baseDirectory: root).pendingAcks(for: appId)
        XCTAssertTrue(durable.isEmpty)
    }
}
#endif
