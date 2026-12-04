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
    var rejectedAckAttempts: [DeviceAckRequest] = []
    var failTerminalAcks = false
    var objects: [String: Data] = [:]
    var syncPayload: DeviceSyncResponse?

    func withLock<T>(_ body: (AckBoundsMockState) throws -> T) rethrows -> T {
        lock.lock()
        defer { lock.unlock() }
        return try body(self)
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
                if let detail = ack.detail, detail.unicodeScalars.count > 512 {
                    state.withLock { $0.rejectedAckAttempts.append(ack) }
                    return try jsonResponse(422, [
                        "error": ["code": "INVALID_ARGUMENT", "message": "detail exceeds 512 characters", "retryable": false]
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
