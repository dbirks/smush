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

private final class PendingAckRecorder: @unchecked Sendable {
    static let shared = PendingAckRecorder()
    private let lock = NSLock()
    private var values: [DeviceAckRequest] = []
    private var state: DeviceAckStatus = .queued
    private var failStatus: DeviceAckStatus?
    private var stale = false
    private var enforceTransitions = false
    private var gate: DispatchSemaphore?
    private var entered = false
    private var gateStatus: DeviceAckStatus?
    func reset() { lock.lock(); values = []; state = .queued; failStatus = nil; stale = false; enforceTransitions = false; gate = nil; gateStatus = nil; entered = false; lock.unlock() }
    func configure(fail: DeviceAckStatus? = nil, enforce: Bool = false, gate: DispatchSemaphore? = nil, initialState: DeviceAckStatus? = nil, stale: Bool = false, gateStatus: DeviceAckStatus? = nil) {
        lock.lock(); failStatus = fail; enforceTransitions = enforce; self.gate = gate; self.stale = stale; self.gateStatus = gateStatus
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
            let body = status == 409
                ? "{\"error\":{\"code\":\"\(PendingAckRecorder.shared.problemCode())\",\"message\":\"rejected\",\"retryable\":false}}"
                : "{}"
            client?.urlProtocol(self, didLoad: Data(body.utf8))
            client?.urlProtocolDidFinishLoading(self)
        } catch { client?.urlProtocol(self, didFailWithError: error) }
    }
    override func stopLoading() {}
}

final class SyncServicePendingAckReadErrorTests: XCTestCase {
    private let appId = "dev.smush.pending"
    private let appUuid = "11111111-2222-4333-8444-555555555555"

    private func makeService(root: URL, io: PendingAckFaultIO) async throws -> (SyncService, DeviceKey) {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [PendingAckURLProtocol.self]
        let store = ServerStore(inMemoryOnly: true)
        try await store.save(ServerSession(serverURL: "https://mock.smush.invalid:8443", serverId: "fake-server", deviceId: "fake-device", accessToken: "fake-access", refreshToken: "fake-refresh", trustKeys: []))
        let key = DeviceKey.ephemeralForTesting()
        return (SyncService(apiClient: APIClient(configuration: config), serverStore: store, releaseCache: ReleaseCache(baseDirectory: root, io: io), deviceKey: key, profile: .watch), key)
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
}
#endif
