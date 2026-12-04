import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

#if !os(watchOS)
private final class AckBoundsMockRouter: @unchecked Sendable {
    static let shared = AckBoundsMockRouter()
    private let lock = NSLock()
    private var handler: (@Sendable (URLRequest) throws -> (HTTPURLResponse, Data))?

    func setHandler(_ handler: (@Sendable (URLRequest) throws -> (HTTPURLResponse, Data))?) {
        lock.lock()
        self.handler = handler
        lock.unlock()
    }

    func handle(_ request: URLRequest) throws -> (HTTPURLResponse, Data) {
        lock.lock()
        let fn = handler
        lock.unlock()
        guard let fn else {
            throw URLError(.cannotConnectToHost)
        }
        return try fn(request)
    }
}

private final class AckBoundsMockURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        do {
            let (response, data) = try AckBoundsMockRouter.shared.handle(request)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

private final class AckBoundsMockState: @unchecked Sendable {
    private let lock = NSLock()
    let signer = Curve25519.Signing.PrivateKey()
    let baseURL = URL(string: "https://mock.smush.invalid:8443")!
    let appUuid = "11111111-2222-4333-8444-555555555555"
    let appId = "dev.smush.ackbounds"

    let currentAccessToken = "smush_dat_ackbounds"
    var acks: [DeviceAckRequest] = []
    var attemptedAcks: [DeviceAckRequest] = []
    var rejectedAckAttempts: [DeviceAckRequest] = []
    var failTerminalAcks = false
    var ackErrorOverride: (@Sendable (DeviceAckRequest) -> (status: Int, code: String, message: String, retryable: Bool)?)?
    var objectStatusOverride: [String: Int] = [:]
    var objects: [String: Data] = [:]
    var syncPayload: DeviceSyncResponse?

    func withLock<T>(_ body: (AckBoundsMockState) throws -> T) rethrows -> T {
        lock.lock()
        defer { lock.unlock() }
        return try body(self)
    }
}

private final class AckFaultIO: ReleaseCacheIO, @unchecked Sendable {
    private let lock = NSLock()
    private var pendingAckWriteFailures = 0
    private var readErrorsBySuffix: [String: (error: Error, remaining: Int)] = [:]

    static func eioError() -> NSError {
        NSError(
            domain: NSPOSIXErrorDomain,
            code: Int(POSIXErrorCode.EIO.rawValue),
            userInfo: [NSLocalizedDescriptionKey: "Input/output error"]
        )
    }

    func setReadError(_ error: Error?, forSuffix suffix: String, remainingFailures: Int = Int.max) {
        lock.lock()
        defer { lock.unlock() }
        if let error, remainingFailures > 0 {
            readErrorsBySuffix[suffix] = (error, remainingFailures)
        } else {
            readErrorsBySuffix.removeValue(forKey: suffix)
        }
    }

    func read(from url: URL) throws -> Data {
        let errorToThrow: Error? = {
            lock.lock()
            defer { lock.unlock() }
            for (suffix, entry) in readErrorsBySuffix where url.path.hasSuffix(suffix) {
                if entry.remaining != Int.max {
                    let next = entry.remaining - 1
                    if next <= 0 {
                        readErrorsBySuffix.removeValue(forKey: suffix)
                    } else {
                        readErrorsBySuffix[suffix] = (entry.error, next)
                    }
                }
                return entry.error
            }
            return nil
        }()
        if let errorToThrow {
            throw errorToThrow
        }
        return try Data(contentsOf: url)
    }

    func failNextPendingAckWrite() {
        lock.lock()
        defer { lock.unlock() }
        pendingAckWriteFailures = 1
    }

    func write(_ data: Data, to url: URL) throws {
        let shouldFail: Bool = {
            lock.lock()
            defer { lock.unlock() }
            guard url.lastPathComponent == "pending-acks.json", pendingAckWriteFailures > 0 else { return false }
            pendingAckWriteFailures -= 1
            return true
        }()
        if shouldFail { throw Self.eioError() }
        try data.write(to: url, options: .atomic)
    }

    func moveItem(at srcURL: URL, to dstURL: URL) throws {
        try FileManager.default.moveItem(at: srcURL, to: dstURL)
    }

    func removeItem(at url: URL) throws {
        try FileManager.default.removeItem(at: url)
    }

    func createDirectory(at url: URL, withIntermediateDirectories createIntermediates: Bool) throws {
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: createIntermediates)
    }

    func fileExists(atPath path: String) -> Bool {
        FileManager.default.fileExists(atPath: path)
    }

    func contentsOfDirectory(atPath path: String) throws -> [String] {
        try FileManager.default.contentsOfDirectory(atPath: path)
    }

    func contentsOfDirectory(
        at url: URL,
        includingPropertiesForKeys keys: [URLResourceKey]?,
        options mask: FileManager.DirectoryEnumerationOptions
    ) throws -> [URL] {
        try FileManager.default.contentsOfDirectory(
            at: url,
            includingPropertiesForKeys: keys,
            options: mask
        )
    }
}
#endif

final class AckDetailBoundsTests: XCTestCase {
    #if !os(watchOS)
    override func tearDown() {
        AckBoundsMockRouter.shared.setHandler(nil)
        super.tearDown()
    }
    #endif

    func testBoundedAckDetailRespects512UnicodeScalarLimit() {
        let short = "short failure"
        XCTAssertEqual(SyncService.boundedAckDetail(short), short)

        let exact = String(repeating: "a", count: 512)
        let boundedExact = SyncService.boundedAckDetail(exact)
        XCTAssertEqual(boundedExact, exact)
        XCTAssertEqual(boundedExact.unicodeScalars.count, 512)

        // Multi-scalar combining sequence ("e" + U+0301 = 2 scalars per Character).
        // Prefixing by Character(512) would yield 1024 scalars; bounding by unicodeScalars must stay <= 512.
        let combining = String(repeating: "e\u{0301}", count: 400)
        let boundedCombining = SyncService.boundedAckDetail(combining)
        XCTAssertEqual(boundedCombining.unicodeScalars.count, 512)
        XCTAssertLessThanOrEqual(boundedCombining.unicodeScalars.count, SyncService.maxAckDetailScalars)
    }

    #if !os(watchOS)
    @MainActor
    func testOverlongBootFailureReasonBoundsFailedAndRolledBackAckDetails() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-ack-bounds-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = AckBoundsMockState()
        let goodData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let goodHash = "sha256:" + goodData.sha256Hex()
        let brokenJS = """
        globalThis.__smushGuest = {
          start: function() { throw new Error("e\\u0301".repeat(600)); },
          receive: function() {}
        };
        """
        let brokenData = Data(brokenJS.utf8)
        let brokenHash = "sha256:" + brokenData.sha256Hex()
        state.objects[goodHash] = goodData
        state.objects[brokenHash] = brokenData

        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        let rel1 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 1,
            entryData: goodData,
            signer: state.signer
        )
        let rel2 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 2,
            entryData: brokenData,
            signer: state.signer
        )

        state.syncPayload = DeviceSyncResponse(
            protocolVersion: 1,
            serverId: "srv-mock-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Ack Bounds",
                    isLauncher: false,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )
            ]
        )

        let controller = try await makeController(state: state, tempRoot: tempRoot, trustKey: trustKey)

        let report1 = await controller.performSync()
        XCTAssertEqual(report1?.apps.first?.status, .activated(generation: 1))

        state.withLock { s in
            s.acks.removeAll()
            s.syncPayload = DeviceSyncResponse(
                protocolVersion: 1,
                serverId: "srv-mock-1",
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: state.appUuid,
                        appId: state.appId,
                        name: "Ack Bounds",
                        isLauncher: false,
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2, isRollback: false),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: brokenHash, bytes: Int64(brokenData.count), kind: "entry")]
                    )
                ]
            )
        }

        let report2 = await controller.performSync(bootTimeout: .seconds(5))
        if case .rolledBack(let failedGen, let activeGen, _) = report2?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected local rollback report, got \(String(describing: report2))")
        }

        let acks = state.withLock { $0.acks }
        let rejected = state.withLock { $0.rejectedAckAttempts }
        XCTAssertTrue(rejected.isEmpty, "No ack should exceed the 512-scalar schema limit")
        XCTAssertEqual(acks.map(\.status), [.downloading, .activating, .failed, .rolledBack])

        let failedAck = try XCTUnwrap(acks.first { $0.status == .failed })
        let failedDetail = try XCTUnwrap(failedAck.detail)
        XCTAssertFalse(failedDetail.isEmpty)
        XCTAssertLessThanOrEqual(failedDetail.unicodeScalars.count, 512)

        let rolledBackAck = try XCTUnwrap(acks.first { $0.status == .rolledBack })
        let rolledBackDetail = try XCTUnwrap(rolledBackAck.detail)
        XCTAssertFalse(rolledBackDetail.isEmpty)
        XCTAssertLessThanOrEqual(rolledBackDetail.unicodeScalars.count, 512)
        XCTAssertEqual(rolledBackAck.observedGeneration, 1)

        controller.instance(for: state.appId).stop()
    }

    @MainActor
    func testFailedAndRolledBackAckSendFailureIsRetriedOnNextSync() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-ack-retry-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = AckBoundsMockState()
        let goodData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let goodHash = "sha256:" + goodData.sha256Hex()
        let brokenJS = """
        globalThis.__smushGuest = {
          start: function() { throw new Error("x".repeat(900)); },
          receive: function() {}
        };
        """
        let brokenData = Data(brokenJS.utf8)
        let brokenHash = "sha256:" + brokenData.sha256Hex()
        state.objects[goodHash] = goodData
        state.objects[brokenHash] = brokenData

        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        let rel1 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 1,
            entryData: goodData,
            signer: state.signer
        )
        let rel2 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 2,
            entryData: brokenData,
            signer: state.signer
        )

        state.syncPayload = DeviceSyncResponse(
            protocolVersion: 1,
            serverId: "srv-mock-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Ack Retry",
                    isLauncher: false,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )
            ]
        )

        let controller = try await makeController(state: state, tempRoot: tempRoot, trustKey: trustKey)

        let report1 = await controller.performSync()
        XCTAssertEqual(report1?.apps.first?.status, .activated(generation: 1))

        // Simulate transient server error (503) when receiving failed / rolled_back acks during sync 2.
        state.withLock { s in
            s.acks.removeAll()
            s.rejectedAckAttempts.removeAll()
            s.failTerminalAcks = true
            s.syncPayload = DeviceSyncResponse(
                protocolVersion: 1,
                serverId: "srv-mock-1",
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: state.appUuid,
                        appId: state.appId,
                        name: "Ack Retry",
                        isLauncher: false,
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2, isRollback: false),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: brokenHash, bytes: Int64(brokenData.count), kind: "entry")]
                    )
                ]
            )
        }

        let report2 = await controller.performSync(bootTimeout: .seconds(5))
        if case .rolledBack(let failedGen, let activeGen, _) = report2?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected local rollback report, got \(String(describing: report2))")
        }

        let acksAfterFailure = state.withLock { $0.acks }
        XCTAssertEqual(acksAfterFailure.map(\.status), [.downloading, .activating])

        // Next sync succeeds: SyncService must flush the queued failed + rolled_back acks in order.
        state.withLock { s in
            s.failTerminalAcks = false
        }

        let report3 = await controller.performSync(bootTimeout: .seconds(5))
        if case .rolledBack(let failedGen, let activeGen, _) = report3?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected cached rollback report on retry sync, got \(String(describing: report3))")
        }

        let allAcks = state.withLock { $0.acks }
        XCTAssertEqual(allAcks.map(\.status), [.downloading, .activating, .failed, .rolledBack])

        let retriedFailed = try XCTUnwrap(allAcks.first { $0.status == .failed })
        let retriedFailedDetail = try XCTUnwrap(retriedFailed.detail)
        XCTAssertLessThanOrEqual(retriedFailedDetail.unicodeScalars.count, 512)
        XCTAssertEqual(retriedFailed.sequence, 2)

        let retriedRolledBack = try XCTUnwrap(allAcks.first { $0.status == .rolledBack })
        let retriedRolledBackDetail = try XCTUnwrap(retriedRolledBack.detail)
        XCTAssertLessThanOrEqual(retriedRolledBackDetail.unicodeScalars.count, 512)
        XCTAssertEqual(retriedRolledBack.sequence, 2)
        XCTAssertEqual(retriedRolledBack.observedGeneration, 1)

        controller.instance(for: state.appId).stop()
    }

    @MainActor
    func testPendingAckSurvivesNewSyncServiceInstance() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-ack-persist-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = AckBoundsMockState()
        let goodData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let goodHash = "sha256:" + goodData.sha256Hex()
        let brokenJS = """
        globalThis.__smushGuest = {
          start: function() { throw new Error("boom on gen 2"); },
          receive: function() {}
        };
        """
        let brokenData = Data(brokenJS.utf8)
        let brokenHash = "sha256:" + brokenData.sha256Hex()
        state.objects[goodHash] = goodData
        state.objects[brokenHash] = brokenData

        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        let rel1 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 1,
            entryData: goodData,
            signer: state.signer
        )
        let rel2 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 2,
            entryData: brokenData,
            signer: state.signer
        )
        let rel3 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 3,
            entryData: goodData,
            signer: state.signer
        )

        state.syncPayload = DeviceSyncResponse(
            protocolVersion: 1,
            serverId: "srv-mock-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Ack Persist",
                    isLauncher: false,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )
            ]
        )

        let controller1 = try await makeController(state: state, tempRoot: tempRoot, trustKey: trustKey)
        let report1 = await controller1.performSync()
        XCTAssertEqual(report1?.apps.first?.status, .activated(generation: 1))

        state.withLock { s in
            s.acks.removeAll()
            s.attemptedAcks.removeAll()
            s.failTerminalAcks = true
            s.syncPayload = DeviceSyncResponse(
                protocolVersion: 1,
                serverId: "srv-mock-1",
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: state.appUuid,
                        appId: state.appId,
                        name: "Ack Persist",
                        isLauncher: false,
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2, isRollback: false),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: brokenHash, bytes: Int64(brokenData.count), kind: "entry")]
                    )
                ]
            )
        }

        let report2 = await controller1.performSync(bootTimeout: .seconds(5))
        if case .rolledBack(let failedGen, let activeGen, _) = report2?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected local rollback report, got \(String(describing: report2))")
        }
        controller1.instance(for: state.appId).stop()

        let releasesDir = tempRoot.appendingPathComponent("releases", isDirectory: true)
        let reopenedCache = ReleaseCache(baseDirectory: releasesDir)
        let persistedBeforeRestart = try await reopenedCache.pendingAcks(for: state.appId)
        XCTAssertEqual(persistedBeforeRestart.map(\.status), [.failed, .rolledBack])
        XCTAssertEqual(persistedBeforeRestart.map(\.sequence), [2, 2])

        // Recreate SmushHostController + SyncService (simulating app restart) and allow acks to succeed.
        state.withLock { s in
            s.acks.removeAll()
            s.attemptedAcks.removeAll()
            s.failTerminalAcks = false
        }

        let controller2 = try await makeController(state: state, tempRoot: tempRoot, trustKey: trustKey)
        let report3 = await controller2.performSync(bootTimeout: .seconds(5))
        if case .rolledBack(let failedGen, let activeGen, _) = report3?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected cached rollback report after restart, got \(String(describing: report3))")
        }
        controller2.instance(for: state.appId).stop()

        let replayedAcks = state.withLock { $0.acks }
        XCTAssertEqual(replayedAcks.map(\.status), [.failed, .rolledBack])
        XCTAssertEqual(replayedAcks.map(\.sequence), [2, 2])
        XCTAssertEqual(replayedAcks.last?.observedGeneration, 1)

        let remainingAfterReplay = try await reopenedCache.pendingAcks(for: state.appId)
        XCTAssertTrue(remainingAfterReplay.isEmpty)

        // Superseding sequence drops persisted older-sequence acks without replaying them.
        try await reopenedCache.setPendingAcks(
            [
                DeviceAckRequest(
                    appUuid: state.appUuid,
                    sequence: 2,
                    status: .failed,
                    observedGeneration: 2,
                    detail: "stale sequence 2"
                )
            ],
            for: state.appId
        )
        state.withLock { s in
            s.acks.removeAll()
            s.attemptedAcks.removeAll()
            s.syncPayload = DeviceSyncResponse(
                protocolVersion: 1,
                serverId: "srv-mock-1",
                serverTime: "2026-12-03T00:02:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: state.appUuid,
                        appId: state.appId,
                        name: "Ack Persist",
                        isLauncher: false,
                        deployment: DeviceSyncDeployment(sequence: 3, desiredGeneration: 3, isRollback: false),
                        release: rel3,
                        objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                    )
                ]
            )
        }

        let controller3 = try await makeController(state: state, tempRoot: tempRoot, trustKey: trustKey)
        let report4 = await controller3.performSync(bootTimeout: .seconds(5))
        XCTAssertEqual(report4?.apps.first?.status, .activated(generation: 3))
        controller3.instance(for: state.appId).stop()

        let attemptedAfterSupersede = state.withLock { $0.attemptedAcks }
        XCTAssertFalse(attemptedAfterSupersede.contains { $0.sequence == 2 })
        let remainingAfterSupersede = try await reopenedCache.pendingAcks(for: state.appId)
        XCTAssertTrue(remainingAfterSupersede.isEmpty)
    }

    @MainActor
    func testNonRetryable4xxClassificationAndStaleSequenceBatchDrop() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-ack-4xx-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = AckBoundsMockState()
        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        state.syncPayload = DeviceSyncResponse(
            protocolVersion: 1,
            serverId: "srv-mock-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: []
        )

        let (syncService, cache, deviceKey, broker) = try await makeSyncService(
            state: state,
            tempRoot: tempRoot,
            trustKey: trustKey
        )

        // 400, 403, 422 must be treated as non-retryable and must not block later acks even when app is omitted from sync.apps.
        try await cache.setPendingAcks(
            [
                DeviceAckRequest(appUuid: state.appUuid, sequence: 1, status: .failed, observedGeneration: 1, detail: "bad"),
                DeviceAckRequest(appUuid: state.appUuid, sequence: 2, status: .failed, observedGeneration: 2, detail: "forbidden"),
                DeviceAckRequest(appUuid: state.appUuid, sequence: 3, status: .failed, observedGeneration: 3, detail: "incompatible"),
                DeviceAckRequest(appUuid: state.appUuid, sequence: 4, status: .healthy, observedGeneration: 4, detail: "ok")
            ],
            for: state.appId
        )

        state.withLock { s in
            s.ackErrorOverride = { ack in
                switch ack.sequence {
                case 1: return (400, "INVALID_ARGUMENT", "bad ack", false)
                case 2: return (403, "FORBIDDEN", "denied", false)
                case 3: return (422, "INCOMPATIBLE", "wrong generation", false)
                default: return nil
                }
            }
        }

        _ = try await syncService.syncAll(
            instanceProvider: { _ in AppInstance(broker: broker) },
            activeAppId: { nil }
        )

        let attemptedPermanent = state.withLock { $0.attemptedAcks }
        let acceptedPermanent = state.withLock { $0.acks }
        XCTAssertEqual(attemptedPermanent.map(\.sequence), [1, 2, 3, 4])
        XCTAssertEqual(acceptedPermanent.map(\.sequence), [4])
        let pendingAfterPermanent = await syncService.pendingAcks(forAppId: state.appId)
        XCTAssertTrue(pendingAfterPermanent.isEmpty)

        // 429 and 408 remain retryable and preserve FIFO ordering.
        state.withLock { s in
            s.acks.removeAll()
            s.attemptedAcks.removeAll()
            s.ackErrorOverride = { ack in
                if ack.sequence == 5 {
                    return (429, "QUOTA", "rate limited", true)
                }
                return nil
            }
        }
        try await cache.setPendingAcks(
            [
                DeviceAckRequest(appUuid: state.appUuid, sequence: 5, status: .failed, observedGeneration: 5, detail: "rate limit"),
                DeviceAckRequest(appUuid: state.appUuid, sequence: 6, status: .healthy, observedGeneration: 6, detail: "later")
            ],
            for: state.appId
        )

        let (syncRetry, _, _, brokerRetry) = try await makeSyncService(
            state: state,
            tempRoot: tempRoot,
            trustKey: trustKey
        )
        _ = try await syncRetry.syncAll(
            instanceProvider: { _ in AppInstance(broker: brokerRetry) },
            activeAppId: { nil }
        )
        let pendingAfter429 = await syncRetry.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(pendingAfter429.map(\.sequence), [5, 6])

        state.withLock { s in
            s.ackErrorOverride = { ack in
                if ack.sequence == 5 {
                    return (408, "TIMEOUT", "request timeout", true)
                }
                return nil
            }
        }
        _ = try await syncRetry.syncAll(
            instanceProvider: { _ in AppInstance(broker: brokerRetry) },
            activeAppId: { nil }
        )
        let pendingAfter408 = await syncRetry.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(pendingAfter408.map(\.sequence), [5, 6])

        state.withLock { $0.ackErrorOverride = nil }
        _ = try await syncRetry.syncAll(
            instanceProvider: { _ in AppInstance(broker: brokerRetry) },
            activeAppId: { nil }
        )
        let acceptedAfterRetry = state.withLock { $0.acks }
        XCTAssertEqual(acceptedAfterRetry.map(\.sequence), [5, 6])
        let pendingAfterRecovery = await syncRetry.pendingAcks(forAppId: state.appId)
        XCTAssertTrue(pendingAfterRecovery.isEmpty)

        // STALE_REVISION / 409 / 404 drops remaining queued acks for that same (appUuid, sequence).
        state.withLock { s in
            s.acks.removeAll()
            s.attemptedAcks.removeAll()
            s.ackErrorOverride = { ack in
                if ack.sequence == 10 {
                    return (409, "STALE_REVISION", "stale sequence", false)
                }
                if ack.sequence == 12 {
                    return (404, "NOT_FOUND", "missing deployment", false)
                }
                return nil
            }
        }
        try await cache.setPendingAcks(
            [
                DeviceAckRequest(appUuid: state.appUuid, sequence: 10, status: .failed, observedGeneration: 10, detail: "failed 10"),
                DeviceAckRequest(appUuid: state.appUuid, sequence: 10, status: .rolledBack, observedGeneration: 9, detail: "rb 10"),
                DeviceAckRequest(appUuid: state.appUuid, sequence: 11, status: .healthy, observedGeneration: 11, detail: "ok 11")
            ],
            for: state.appId
        )

        let (syncStale, _, _, brokerStale) = try await makeSyncService(
            state: state,
            tempRoot: tempRoot,
            trustKey: trustKey
        )
        _ = try await syncStale.syncAll(
            instanceProvider: { _ in AppInstance(broker: brokerStale) },
            activeAppId: { nil }
        )

        let attemptedAfter409 = state.withLock { $0.attemptedAcks }
        let acceptedAfter409 = state.withLock { $0.acks }
        XCTAssertEqual(attemptedAfter409.map { "\($0.sequence):\($0.status.rawValue)" }, ["10:failed", "11:healthy"])
        XCTAssertEqual(acceptedAfter409.map(\.sequence), [11])
        let pendingAfter409 = await syncStale.pendingAcks(forAppId: state.appId)
        XCTAssertTrue(pendingAfter409.isEmpty)

        state.withLock { $0.attemptedAcks.removeAll() }
        try await syncStale.deliverOrQueueAcks(
            [
                DeviceAckRequest(appUuid: state.appUuid, sequence: 12, status: .failed, observedGeneration: 12, detail: "failed 12"),
                DeviceAckRequest(appUuid: state.appUuid, sequence: 12, status: .rolledBack, observedGeneration: 11, detail: "rb 12")
            ],
            forAppId: state.appId,
            deviceKey: deviceKey
        )
        let attemptedAfter404 = state.withLock { $0.attemptedAcks }
        XCTAssertEqual(attemptedAfter404.map(\.status), [.failed])
        let pendingAfter404 = await syncStale.pendingAcks(forAppId: state.appId)
        XCTAssertTrue(pendingAfter404.isEmpty)
    }

    @MainActor
    func testPendingAckQueueDeduplicatesAndCapsNewest16() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-ack-cap-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = AckBoundsMockState()
        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        state.withLock { s in
            s.ackErrorOverride = { _ in
                (503, "UNAVAILABLE", "server down", true)
            }
        }

        let (syncService, _, deviceKey, _) = try await makeSyncService(
            state: state,
            tempRoot: tempRoot,
            trustKey: trustKey
        )

        try await syncService.deliverOrQueueAcks(
            [
                DeviceAckRequest(appUuid: state.appUuid, sequence: 1, status: .failed, observedGeneration: 1, detail: "first")
            ],
            forAppId: state.appId,
            deviceKey: deviceKey
        )
        try await syncService.deliverOrQueueAcks(
            [
                DeviceAckRequest(appUuid: state.appUuid, sequence: 1, status: .failed, observedGeneration: 1, detail: "second"),
                DeviceAckRequest(appUuid: state.appUuid, sequence: 1, status: .rolledBack, observedGeneration: 0, detail: "rb")
            ],
            forAppId: state.appId,
            deviceKey: deviceKey
        )
        try await syncService.deliverOrQueueAcks(
            [
                DeviceAckRequest(appUuid: state.appUuid, sequence: 1, status: .failed, observedGeneration: 1, detail: "latest")
            ],
            forAppId: state.appId,
            deviceKey: deviceKey
        )

        let deduped = await syncService.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(deduped.count, 2)
        XCTAssertEqual(deduped.map(\.status), [.failed, .rolledBack])
        XCTAssertEqual(deduped.first?.detail, "latest")

        for seq in 2...21 {
            try await syncService.deliverOrQueueAcks(
                [
                    DeviceAckRequest(
                        appUuid: state.appUuid,
                        sequence: seq,
                        status: .failed,
                        observedGeneration: seq,
                        detail: "failure \(seq)"
                    )
                ],
                forAppId: state.appId,
                deviceKey: deviceKey
            )
        }

        let capped = await syncService.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(capped.count, 16)
        XCTAssertEqual(capped.map(\.sequence), Array(6...21))

        let (reopenedSync, _, _, _) = try await makeSyncService(
            state: state,
            tempRoot: tempRoot,
            trustKey: trustKey
        )
        let persisted = await reopenedSync.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(persisted.map(\.sequence), Array(6...21))
    }

    @MainActor
    func testIntermediateAckFailuresAreNonFatalAndRetryFalseAttemptsSendWhenBlocked() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-ack-besteffort-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = AckBoundsMockState()
        let goodData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let goodHash = "sha256:" + goodData.sha256Hex()
        state.objects[goodHash] = goodData

        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        let rel1 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 1,
            entryData: goodData,
            signer: state.signer
        )
        let rel2 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 2,
            entryData: goodData,
            signer: state.signer
        )

        state.syncPayload = DeviceSyncResponse(
            protocolVersion: 1,
            serverId: "srv-mock-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Best Effort",
                    isLauncher: false,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )
            ]
        )

        // Intermediate downloading/activating 503s must not abort activation and must not be queued.
        state.withLock { s in
            s.ackErrorOverride = { ack in
                if ack.status == .downloading || ack.status == .activating {
                    return (503, "UNAVAILABLE", "transient intermediate ack failure", true)
                }
                return nil
            }
        }

        let controller1 = try await makeController(state: state, tempRoot: tempRoot, trustKey: trustKey)
        let report1 = await controller1.performSync()
        XCTAssertEqual(report1?.apps.first?.status, .activated(generation: 1))
        controller1.instance(for: state.appId).stop()

        let attempted1 = state.withLock { $0.attemptedAcks }
        let accepted1 = state.withLock { $0.acks }
        XCTAssertEqual(attempted1.map(\.status), [.downloading, .activating, .healthy])
        XCTAssertEqual(accepted1.map(\.status), [.healthy])

        let releasesDir = tempRoot.appendingPathComponent("releases", isDirectory: true)
        let cache = ReleaseCache(baseDirectory: releasesDir)
        let pendingAfterIntermediate = try await cache.pendingAcks(for: state.appId)
        XCTAssertTrue(pendingAfterIntermediate.isEmpty)

        // With a blocked queue at sequence 2, a transient object download failure (retryOnFailure: false)
        // must still attempt one send for the new failed ack instead of silently dropping it.
        let blockedPrior = DeviceAckRequest(
            appUuid: state.appUuid,
            sequence: 2,
            status: .failed,
            observedGeneration: 2,
            detail: "blocked-prior"
        )
        try await cache.setPendingAcks([blockedPrior], for: state.appId)

        state.withLock { s in
            s.acks.removeAll()
            s.attemptedAcks.removeAll()
            s.objectStatusOverride[goodHash] = 503
            s.ackErrorOverride = { ack in
                if ack.detail == "blocked-prior" {
                    return (503, "UNAVAILABLE", "still blocked", true)
                }
                return nil
            }
            s.syncPayload = DeviceSyncResponse(
                protocolVersion: 1,
                serverId: "srv-mock-1",
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: state.appUuid,
                        appId: state.appId,
                        name: "Best Effort",
                        isLauncher: false,
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2, isRollback: false),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                    )
                ]
            )
        }

        let controller2 = try await makeController(state: state, tempRoot: tempRoot, trustKey: trustKey)
        let report2 = await controller2.performSync()
        if case .failed = report2?.apps.first?.status {
            // Expected transient download failure
        } else {
            XCTFail("Expected failed outcome for 503 object download, got \(String(describing: report2))")
        }
        controller2.instance(for: state.appId).stop()

        let accepted2 = state.withLock { $0.acks }
        XCTAssertTrue(accepted2.contains { $0.sequence == 2 && $0.status == .failed && $0.detail != "blocked-prior" })
        let pendingAfterRetryFalse = try await cache.pendingAcks(for: state.appId)
        XCTAssertEqual(pendingAfterRetryFalse, [blockedPrior])
    }

    @MainActor
    func testTransientReadErrorLeavesAppUnloadedAndRetriesOnNextLoad() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-ack-eio-retry-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = AckBoundsMockState()
        let otherAppId = "dev.smush.ackbounds.other"
        let otherAppUuid = "22222222-3333-4444-8555-666666666666"
        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )

        let releaseRoot = tempRoot.appendingPathComponent("releases", isDirectory: true)
        let seedCache = ReleaseCache(baseDirectory: releaseRoot)
        let ackA = DeviceAckRequest(
            appUuid: state.appUuid,
            sequence: 1,
            status: .failed,
            observedGeneration: 1,
            detail: "persisted-a"
        )
        let ackB = DeviceAckRequest(
            appUuid: otherAppUuid,
            sequence: 1,
            status: .failed,
            observedGeneration: 1,
            detail: "persisted-b"
        )
        try await seedCache.setPendingAcks([ackA], for: state.appId)
        try await seedCache.setPendingAcks([ackB], for: otherAppId)

        let faultIO = AckFaultIO()
        faultIO.setReadError(AckFaultIO.eioError(), forSuffix: "apps/\(state.appId)/pending-acks.json")

        let (syncService, _, _, _) = try await makeSyncService(
            state: state,
            tempRoot: tempRoot,
            trustKey: trustKey,
            releaseCacheIO: faultIO
        )

        let loadedB = await syncService.pendingAcks(forAppId: otherAppId)
        XCTAssertEqual(loadedB, [ackB])

        let loadedAWhileFaulted = await syncService.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(loadedAWhileFaulted, [])

        faultIO.setReadError(nil, forSuffix: "apps/\(state.appId)/pending-acks.json")
        let loadedAAfterRecovery = await syncService.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(loadedAAfterRecovery, [ackA])
    }

    @MainActor
    func testUpdatePendingAcksDoesNotOverwriteUnreadOnDiskQueue() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-ack-unread-merge-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = AckBoundsMockState()
        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        state.withLock { s in
            s.ackErrorOverride = { _ in
                (503, "UNAVAILABLE", "server down", true)
            }
        }

        let ack1 = DeviceAckRequest(
            appUuid: state.appUuid,
            sequence: 1,
            status: .failed,
            observedGeneration: 1,
            detail: "on-disk-prior"
        )
        let ack2 = DeviceAckRequest(
            appUuid: state.appUuid,
            sequence: 2,
            status: .failed,
            observedGeneration: 2,
            detail: "new-while-faulted"
        )

        // Sub-case A: read error persists across both initial load and updatePendingAcks;
        // on-disk queue must stay intact and merge once reads recover.
        let subRootA = tempRoot.appendingPathComponent("sub-a", isDirectory: true)
        let cleanCacheA = ReleaseCache(baseDirectory: subRootA.appendingPathComponent("releases", isDirectory: true))
        try await cleanCacheA.setPendingAcks([ack1], for: state.appId)

        let faultIOA = AckFaultIO()
        faultIOA.setReadError(AckFaultIO.eioError(), forSuffix: "apps/\(state.appId)/pending-acks.json")
        let (syncA, _, deviceKeyA, _) = try await makeSyncService(
            state: state,
            tempRoot: subRootA,
            trustKey: trustKey,
            releaseCacheIO: faultIOA
        )

        do {
            try await syncA.deliverOrQueueAcks([ack2], forAppId: state.appId, deviceKey: deviceKeyA)
            XCTFail("Expected the unread pending ack queue to prevent persistence")
        } catch {
            XCTAssertEqual((error as NSError).code, Int(POSIXErrorCode.EIO.rawValue))
        }
        let diskWhileFaulted = try await cleanCacheA.pendingAcks(for: state.appId)
        XCTAssertEqual(diskWhileFaulted, [ack1])

        faultIOA.setReadError(nil, forSuffix: "apps/\(state.appId)/pending-acks.json")
        let mergedAfterRecovery = await syncA.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(mergedAfterRecovery, [ack1, ack2])

        // Sub-case B: one-shot read error fails initial load, then clears before updatePendingAcks;
        // updatePendingAcks must merge with the unread on-disk queue before writing.
        let subRootB = tempRoot.appendingPathComponent("sub-b", isDirectory: true)
        let cleanCacheB = ReleaseCache(baseDirectory: subRootB.appendingPathComponent("releases", isDirectory: true))
        try await cleanCacheB.setPendingAcks([ack1], for: state.appId)

        let faultIOB = AckFaultIO()
        faultIOB.setReadError(
            AckFaultIO.eioError(),
            forSuffix: "apps/\(state.appId)/pending-acks.json",
            remainingFailures: 1
        )
        let (syncB, _, deviceKeyB, _) = try await makeSyncService(
            state: state,
            tempRoot: subRootB,
            trustKey: trustKey,
            releaseCacheIO: faultIOB
        )

        try await syncB.deliverOrQueueAcks([ack2], forAppId: state.appId, deviceKey: deviceKeyB)
        let diskMerged = try await cleanCacheB.pendingAcks(for: state.appId)
        XCTAssertEqual(diskMerged, [ack1, ack2])
        let inMemoryMerged = await syncB.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(inMemoryMerged, [ack1, ack2])
    }

    @MainActor
    func testPendingAckWriteFailureIsRetriedAndSurvivesRestart() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-ack-write-failure-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let state = AckBoundsMockState()
        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        state.withLock { s in
            s.ackErrorOverride = { _ in (503, "UNAVAILABLE", "server down", true) }
        }
        let faultIO = AckFaultIO()
        faultIO.failNextPendingAckWrite()
        let (sync, _, deviceKey, _) = try await makeSyncService(
            state: state, tempRoot: tempRoot, trustKey: trustKey, releaseCacheIO: faultIO
        )
        let ack = DeviceAckRequest(
            appUuid: state.appUuid, sequence: 1, status: .failed,
            observedGeneration: 1, detail: "pending"
        )
        do {
            try await sync.deliverOrQueueAcks([ack], forAppId: state.appId, deviceKey: deviceKey)
            XCTFail("Expected the pending ack write to fail")
        } catch {
            XCTAssertEqual((error as NSError).code, Int(POSIXErrorCode.EIO.rawValue))
        }
        let inMemory = await sync.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(inMemory, [ack])
        try await sync.deliverOrQueueAcks([], forAppId: state.appId, deviceKey: deviceKey)
        let (reopened, _, _, _) = try await makeSyncService(
            state: state, tempRoot: tempRoot, trustKey: trustKey
        )
        let afterRestart = await reopened.pendingAcks(forAppId: state.appId)
        XCTAssertEqual(afterRestart, [ack])
    }

    @MainActor
    private func makeSyncService(
        state: AckBoundsMockState,
        tempRoot: URL,
        trustKey: TrustKey,
        releaseCacheIO: (any ReleaseCacheIO)? = nil
    ) async throws -> (syncService: SyncService, releaseCache: ReleaseCache, deviceKey: DeviceKey, broker: CapabilityBroker) {
        installMockRouter(state: state)

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [AckBoundsMockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        let serverStore = ServerStore(inMemoryOnly: true)
        try await serverStore.save(
            ServerSession(
                serverURL: state.baseURL.absoluteString,
                serverId: "srv-mock-1",
                deviceId: "dev-mock-1",
                accessToken: state.currentAccessToken,
                refreshToken: "smush_drt_ackbounds",
                trustKeys: [trustKey]
            )
        )

        let releaseBase = tempRoot.appendingPathComponent("releases", isDirectory: true)
        let releaseCache = releaseCacheIO.map { ReleaseCache(baseDirectory: releaseBase, io: $0) }
            ?? ReleaseCache(baseDirectory: releaseBase)
        let deviceKey = DeviceKey.ephemeralForTesting()
        let syncService = SyncService(
            apiClient: apiClient,
            serverStore: serverStore,
            releaseCache: releaseCache,
            deviceKey: deviceKey,
            profile: .watch,
            bootTimeout: .seconds(5)
        )
        let broker = CapabilityBroker(
            baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true),
            profile: .watch
        )
        return (syncService, releaseCache, deviceKey, broker)
    }

    @MainActor
    private func makeController(
        state: AckBoundsMockState,
        tempRoot: URL,
        trustKey: TrustKey
    ) async throws -> SmushHostController {
        installMockRouter(state: state)

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [AckBoundsMockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        let serverStore = ServerStore(inMemoryOnly: true)
        try await serverStore.save(
            ServerSession(
                serverURL: state.baseURL.absoluteString,
                serverId: "srv-mock-1",
                deviceId: "dev-mock-1",
                accessToken: state.currentAccessToken,
                refreshToken: "smush_drt_ackbounds",
                trustKeys: [trustKey]
            )
        )

        let releaseCache = ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true))
        return SmushHostController(
            profile: .watch,
            broker: CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch),
            releaseCache: releaseCache,
            serverStore: serverStore,
            apiClient: apiClient,
            deviceKey: DeviceKey.ephemeralForTesting(),
            bootTimeout: .seconds(5)
        )
    }

    private func installMockRouter(state: AckBoundsMockState) {
        AckBoundsMockRouter.shared.setHandler { request in
            let url = try XCTUnwrap(request.url)
            let method = request.httpMethod ?? "GET"
            let path = url.path
            let bodyData = Self.readBody(from: request)

            func jsonResponse(_ status: Int, _ obj: Any) throws -> (HTTPURLResponse, Data) {
                let data = try JSONSerialization.data(withJSONObject: obj)
                let resp = HTTPURLResponse(
                    url: url,
                    statusCode: status,
                    httpVersion: "HTTP/1.1",
                    headerFields: ["Content-Type": "application/json"]
                )!
                return (resp, data)
            }

            let authHeader = try XCTUnwrap(request.value(forHTTPHeaderField: "Authorization"))
            XCTAssertTrue(authHeader.hasPrefix("DPoP "))
            let presentedToken = String(authHeader.dropFirst("DPoP ".count))
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            _ = try DPoP.verifyProof(
                proof,
                expectedMethod: method,
                expectedURL: url,
                expectedAccessToken: presentedToken
            )

            if method == "GET", path == "/api/v1/device/sync" {
                let payload = try XCTUnwrap(state.withLock { $0.syncPayload })
                let data = try JSONEncoder().encode(payload)
                let resp = HTTPURLResponse(
                    url: url,
                    statusCode: 200,
                    httpVersion: "HTTP/1.1",
                    headerFields: ["Content-Type": "application/json"]
                )!
                return (resp, data)
            }

            if method == "POST", path == "/api/v1/device/ack" {
                let ack = try JSONDecoder().decode(DeviceAckRequest.self, from: bodyData)
                state.withLock { $0.attemptedAcks.append(ack) }
                if let detail = ack.detail, detail.unicodeScalars.count > 512 {
                    state.withLock { $0.rejectedAckAttempts.append(ack) }
                    return try jsonResponse(422, [
                        "error": ["code": "INVALID_ARGUMENT", "message": "detail exceeds 512 characters", "retryable": false]
                    ])
                }
                let override = state.withLock { $0.ackErrorOverride }
                if let errSpec = override?(ack) {
                    state.withLock { $0.rejectedAckAttempts.append(ack) }
                    return try jsonResponse(errSpec.status, [
                        "error": ["code": errSpec.code, "message": errSpec.message, "retryable": errSpec.retryable]
                    ])
                }
                let shouldFail = state.withLock { s -> Bool in
                    if s.failTerminalAcks && (ack.status == .failed || ack.status == .rolledBack) {
                        s.rejectedAckAttempts.append(ack)
                        return true
                    }
                    s.acks.append(ack)
                    return false
                }
                if shouldFail {
                    return try jsonResponse(503, [
                        "error": ["code": "UNAVAILABLE", "message": "temporary ack failure", "retryable": true]
                    ])
                }
                return try jsonResponse(200, ["status": ack.status.rawValue])
            }

            if method == "GET", path.hasPrefix("/api/v1/objects/") {
                let rawHash = String(path.dropFirst("/api/v1/objects/".count))
                let hash = rawHash.removingPercentEncoding ?? rawHash
                if let overrideStatus = state.withLock({ $0.objectStatusOverride[hash] }) {
                    return try jsonResponse(overrideStatus, [
                        "error": ["code": "UNAVAILABLE", "message": "object download unavailable", "retryable": overrideStatus >= 500]
                    ])
                }
                if let objData = state.withLock({ $0.objects[hash] }) {
                    let resp = HTTPURLResponse(
                        url: url,
                        statusCode: 200,
                        httpVersion: "HTTP/1.1",
                        headerFields: ["Content-Type": "application/octet-stream"]
                    )!
                    return (resp, objData)
                }
                return try jsonResponse(404, [
                    "error": ["code": "NOT_FOUND", "message": "missing object", "retryable": false]
                ])
            }

            return try jsonResponse(404, [
                "error": ["code": "NOT_FOUND", "message": "unknown route", "retryable": false]
            ])
        }
    }

    private static func readBody(from request: URLRequest) -> Data {
        if let body = request.httpBody {
            return body
        }
        guard let stream = request.httpBodyStream else {
            return Data()
        }
        stream.open()
        defer { stream.close() }
        var data = Data()
        let bufferSize = 4096
        let buffer = UnsafeMutablePointer<UInt8>.allocate(capacity: bufferSize)
        defer { buffer.deallocate() }
        while stream.hasBytesAvailable {
            let read = stream.read(buffer, maxLength: bufferSize)
            if read > 0 {
                data.append(buffer, count: read)
            } else {
                break
            }
        }
        return data
    }

    private func makeSignedRelease(
        appId: String,
        appUuid: String,
        generation: Int,
        entryData: Data,
        signer: Curve25519.Signing.PrivateKey
    ) throws -> SignedRelease {
        let entryHash = "sha256:" + entryData.sha256Hex()
        let manifest = ReleaseManifest(
            appId: appId,
            appUuid: appUuid,
            displayName: "Ack Bounds",
            generation: generation,
            parentGeneration: generation > 1 ? generation - 1 : nil,
            runtimeRange: ">=1.0.0",
            sdkVersion: "1.0.0",
            targets: ["watchos", "ios"],
            entryKind: "script",
            entryObject: entryHash,
            entryBytes: Int64(entryData.count),
            createdAt: "2026-12-03T00:00:00Z"
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        let manifestData = try encoder.encode(manifest)
        let sig = try signer.signature(for: manifestData)
        return SignedRelease(
            manifest: String(decoding: manifestData, as: UTF8.self),
            signature: sig.base64EncodedString(),
            keyId: ReleaseVerifier.keyId(for: signer.publicKey),
            alg: "Ed25519"
        )
    }
    #endif
}
