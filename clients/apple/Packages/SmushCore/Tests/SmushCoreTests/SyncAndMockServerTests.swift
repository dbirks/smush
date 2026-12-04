import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

private final class MockServerRouter: @unchecked Sendable {
    static let shared = MockServerRouter()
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

private final class MockURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        do {
            let (response, data) = try MockServerRouter.shared.handle(request)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

private final class MockServerState: @unchecked Sendable {
    private let lock = NSLock()
    let signer = Curve25519.Signing.PrivateKey()
    let baseURL = URL(string: "https://mock.smush.invalid:8443")!
    let appUuid = "11111111-2222-4333-8444-555555555555"
    let appId = "dev.smush.counter"

    var enrolledThumbprint: String?
    var pollCount = 0
    var currentAccessToken = "smush_dat_initial"
    var currentRefreshToken = "smush_drt_initial"
    var didForceRefresh = false
    var acks: [DeviceAckRequest] = []
    var objects: [String: Data] = [:]
    var syncPayload: DeviceSyncResponse?
    var liveStatus: String?
    var objectRequests = 0

    func withLock<T>(_ body: (MockServerState) throws -> T) rethrows -> T {
        lock.lock()
        defer { lock.unlock() }
        return try body(self)
    }
}

final class SyncAndMockServerTests: XCTestCase {
    override func tearDown() {
        MockServerRouter.shared.setHandler(nil)
        super.tearDown()
    }

    func testDecodesSyncFixtureFromSchema() throws {
        let data = try TestResources.loadResource(name: "device-sync-valid", ext: "json")
        let sync = try JSONDecoder().decode(DeviceSyncResponse.self, from: data)
        XCTAssertEqual(sync.protocolVersion, 1)
        XCTAssertEqual(sync.serverId, "srv-fixture-01")
        XCTAssertEqual(sync.trustRoot.count, 1)
        XCTAssertEqual(sync.apps.count, 1)
        let app = try XCTUnwrap(sync.apps.first)
        XCTAssertEqual(app.appId, "com.example.idea-inbox")
        XCTAssertEqual(app.deployment.sequence, 7)
        XCTAssertEqual(app.deployment.desiredGeneration, 12)
        XCTAssertFalse(app.deployment.isRollback)
        XCTAssertNil(app.deployment.status)
        XCTAssertTrue(app.isLauncher)
        XCTAssertEqual(app.objects.count, 4)

        let seedHex = try TestResources.loadString(name: "test-signing-key", ext: "txt", subdirectory: "fixtures/releases")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        let seedData = try XCTUnwrap(Data(hexString: seedHex))
        let signingKey = try Curve25519.Signing.PrivateKey(rawRepresentation: seedData)
        let keyMap = [
            ReleaseVerifier.keyId(for: signingKey.publicKey): signingKey.publicKey
        ]
        let release = try XCTUnwrap(app.release)
        let manifest = try ReleaseVerifier.verify(
            signedRelease: release,
            trustedKeys: keyMap,
            expectedTarget: "watchos"
        )
        XCTAssertEqual(manifest.generation, 12)
    }

    @MainActor
    func testEndToEndPairingRefreshSyncActivationAndTap() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-e2e-mock-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = MockServerState()
        let counterSource = try TestResources.loadString(name: "counter", ext: "js")
        let counterData = Data(counterSource.utf8)
        let counterHash = "sha256:" + counterData.sha256Hex()
        state.objects[counterHash] = counterData

        let signedRelease = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 1,
            entryData: counterData,
            signer: state.signer
        )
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
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Counter",
                    isLauncher: true,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false),
                    release: signedRelease,
                    objects: [DeviceSyncObject(hash: counterHash, bytes: Int64(counterData.count), kind: "entry")]
                )
            ]
        )

        installMockRouter(state: state)

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [MockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        let serverStore = ServerStore(inMemoryOnly: true)
        let releaseCache = ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true))
        let broker = CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch)
        let controller = SmushHostController(
            profile: .watch,
            broker: broker,
            releaseCache: releaseCache,
            serverStore: serverStore,
            apiClient: apiClient,
            deviceKey: DeviceKey.ephemeralForTesting(),
            bootTimeout: .seconds(5)
        )
        controller.serverURLString = state.baseURL.absoluteString

        // 1. Pairing end-to-end (handles authorization_pending + slow_down -> approved)
        let paired = await controller.performPairing()
        XCTAssertTrue(paired)
        XCTAssertNotNil(controller.pairingPhrase)
        let session = try await serverStore.load()
        XCTAssertEqual(session?.deviceId, "dev-mock-1")
        XCTAssertEqual(session?.trustKeys, [trustKey])

        // 2. Sync (hits 401 -> refreshes token -> downloads object -> stages -> 2s watchdog -> acks)
        let syncReport = await controller.performSync()
        XCTAssertEqual(syncReport?.apps.count, 1)
        XCTAssertEqual(syncReport?.apps.first?.status, .activated(generation: 1))

        let ackStatuses = state.withLock { $0.acks.map(\.status) }
        XCTAssertEqual(ackStatuses, [.downloading, .activating, .healthy])
        let finalSession = try await serverStore.load()
        XCTAssertEqual(finalSession?.accessToken, "smush_dat_rotated")
        XCTAssertEqual(finalSession?.refreshToken, "smush_drt_rotated")

        // 3. Open app and tap increment button
        await controller.launchCachedApp(appId: state.appId)
        let instance = try XCTUnwrap(controller.activeInstance)
        let firstTree = try await waitForTree(instance: instance, expectedText: "0")
        XCTAssertEqual(firstTree.revision, 1)

        instance.dispatch(
            UiEvent(
                instanceId: firstTree.instanceId,
                revision: firstTree.revision,
                nodeId: "inc-btn",
                eventType: .press,
                handlerId: "h1"
            )
        )
        let updatedTree = try await waitForTree(instance: instance, expectedText: "1")
        XCTAssertEqual(updatedTree.revision, 2)
        instance.stop()
    }

    @MainActor
    func testDeploymentServerStatuses() async throws {
        for serverStatus in ["failed", "rolled_back", "activating", "healthy"] {
            try await assertDeploymentStatus(serverStatus)
        }
    }

    @MainActor
    private func assertDeploymentStatus(_ serverStatus: String) async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-e2e-mock-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = MockServerState()
        let counterSource = try TestResources.loadString(name: "counter", ext: "js")
        let counterData = Data(counterSource.utf8)
        let counterHash = "sha256:" + counterData.sha256Hex()
        state.objects[counterHash] = counterData

        let signedRelease = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 1,
            entryData: counterData,
            signer: state.signer
        )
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
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Counter",
                    isLauncher: true,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false, status: serverStatus),
                    release: signedRelease,
                    objects: [DeviceSyncObject(hash: counterHash, bytes: Int64(counterData.count), kind: "entry")]
                )
            ]
        )

        installMockRouter(state: state)

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [MockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        let serverStore = ServerStore(inMemoryOnly: true)
        let releaseCache = ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true))
        let broker = CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch)
        let controller = SmushHostController(
            profile: .watch,
            broker: broker,
            releaseCache: releaseCache,
            serverStore: serverStore,
            apiClient: apiClient,
            deviceKey: DeviceKey.ephemeralForTesting(),
            bootTimeout: .seconds(5)
        )
        controller.serverURLString = state.baseURL.absoluteString

        // 1. Pairing end-to-end (handles authorization_pending + slow_down -> approved)
        let paired = await controller.performPairing()
        XCTAssertTrue(paired)
        XCTAssertNotNil(controller.pairingPhrase)
        let session = try await serverStore.load()
        XCTAssertEqual(session?.deviceId, "dev-mock-1")
        XCTAssertEqual(session?.trustKeys, [trustKey])

        let report = await controller.performSync()
        XCTAssertNotNil(report)
        let acks = state.withLock { $0.acks.map(\.status) }
        switch serverStatus {
        case "failed", "rolled_back":
            XCTAssertTrue(report?.apps.isEmpty == true)
            XCTAssertTrue(acks.isEmpty)
            let cacheState = try? await releaseCache.state(for: state.appId)
            XCTAssertNil(cacheState?.currentGeneration)
        case "activating":
            XCTAssertEqual(report?.apps.first?.status, .activated(generation: 1))
            XCTAssertEqual(acks, [.activating, .healthy])
        case "healthy":
            XCTAssertEqual(report?.apps.first?.status, .activated(generation: 1))
            XCTAssertEqual(acks, [.healthy])
        default:
            XCTFail("Unexpected status")
        }
    }

    @MainActor
    func testMockServerLocalRollbackAcksFailedThenRolledBack() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-e2e-rb-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = MockServerState()
        let goodData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let goodHash = "sha256:" + goodData.sha256Hex()
        let brokenData = Data("globalThis.__smushGuest = { start: function() {}, receive: function() {} };".utf8)
        let brokenHash = "sha256:" + brokenData.sha256Hex()
        state.objects[goodHash] = goodData
        state.objects[brokenHash] = brokenData

        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        let rel1 = try makeSignedRelease(appId: state.appId, appUuid: state.appUuid, generation: 1, entryData: goodData, signer: state.signer)
        let rel2 = try makeSignedRelease(appId: state.appId, appUuid: state.appUuid, generation: 2, entryData: brokenData, signer: state.signer)

        state.syncPayload = DeviceSyncResponse(
            protocolVersion: 1,
            serverId: "srv-mock-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Hello",
                    isLauncher: false,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )
            ]
        )

        installMockRouter(state: state)

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [MockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        let serverStore = ServerStore(inMemoryOnly: true)
        try await serverStore.save(
            ServerSession(
                serverURL: state.baseURL.absoluteString,
                serverId: "srv-mock-1",
                deviceId: "dev-mock-1",
                accessToken: "smush_dat_initial",
                refreshToken: "smush_drt_initial",
                trustKeys: [trustKey]
            )
        )
        state.didForceRefresh = true

        let releaseCache = ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true))
        let controller = SmushHostController(
            profile: .watch,
            broker: CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch),
            releaseCache: releaseCache,
            serverStore: serverStore,
            apiClient: apiClient,
            deviceKey: DeviceKey.ephemeralForTesting(),
            bootTimeout: .seconds(5)
        )

        let report1 = await controller.performSync()
        XCTAssertEqual(report1?.apps.first?.status, .activated(generation: 1))

        // Deploy broken gen 2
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
                        name: "Hello",
                        isLauncher: false,
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2, isRollback: false),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: brokenHash, bytes: Int64(brokenData.count), kind: "entry")]
                    )
                ]
            )
        }

        let report2 = await controller.performSync(bootTimeout: .milliseconds(250))
        if case .rolledBack(let failedGen, let activeGen, _) = report2?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected local rollback report, got \(String(describing: report2))")
        }

        let acks = state.withLock { $0.acks }
        XCTAssertEqual(acks.map(\.status), [.downloading, .activating, .failed, .rolledBack])
        XCTAssertEqual(acks.last?.observedGeneration, 1)
        controller.instance(for: state.appId).stop()
    }

    @MainActor
    func testMockServerObjectHashMismatchRejectsBeforeActivationAndRollsBack() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-e2e-hash-rb-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = MockServerState()
        let goodData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let goodHash = "sha256:" + goodData.sha256Hex()
        let expectedGen2Data = Data("globalThis.__smushGuest = { start: function() {}, receive: function() {} };".utf8)
        let expectedGen2Hash = "sha256:" + expectedGen2Data.sha256Hex()
        let tamperedGen2Data = Data("globalThis.__smushGuest = { start: function() {}, receive: function() {} }!".utf8)
        XCTAssertEqual(tamperedGen2Data.count, expectedGen2Data.count)
        XCTAssertNotEqual("sha256:" + tamperedGen2Data.sha256Hex(), expectedGen2Hash)

        state.objects[goodHash] = goodData
        state.objects[expectedGen2Hash] = tamperedGen2Data

        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        let rel1 = try makeSignedRelease(appId: state.appId, appUuid: state.appUuid, generation: 1, entryData: goodData, signer: state.signer)
        let rel2 = try makeSignedRelease(appId: state.appId, appUuid: state.appUuid, generation: 2, entryData: expectedGen2Data, signer: state.signer)

        state.syncPayload = DeviceSyncResponse(
            protocolVersion: 1,
            serverId: "srv-mock-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Hello",
                    isLauncher: false,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )
            ]
        )

        installMockRouter(state: state)

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [MockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        let serverStore = ServerStore(inMemoryOnly: true)
        try await serverStore.save(
            ServerSession(
                serverURL: state.baseURL.absoluteString,
                serverId: "srv-mock-1",
                deviceId: "dev-mock-1",
                accessToken: "smush_dat_initial",
                refreshToken: "smush_drt_initial",
                trustKeys: [trustKey]
            )
        )
        state.didForceRefresh = true

        let releaseCache = ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true))
        let controller = SmushHostController(
            profile: .watch,
            broker: CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch),
            releaseCache: releaseCache,
            serverStore: serverStore,
            apiClient: apiClient,
            deviceKey: DeviceKey.ephemeralForTesting(),
            bootTimeout: .seconds(5)
        )

        let report1 = await controller.performSync()
        XCTAssertEqual(report1?.apps.first?.status, .activated(generation: 1))

        // Deploy gen 2 whose downloaded object fails SHA-256 verification before activation/boot.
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
                        name: "Hello",
                        isLauncher: false,
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2, isRollback: false),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: expectedGen2Hash, bytes: Int64(expectedGen2Data.count), kind: "entry")]
                    )
                ]
            )
        }

        let report2 = await controller.performSync()
        if case .rolledBack(let failedGen, let activeGen, _) = report2?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected local rollback report on object hash mismatch, got \(String(describing: report2))")
        }

        let acks = state.withLock { $0.acks }
        XCTAssertEqual(acks.map(\.status), [.downloading, .failed, .rolledBack])
        XCTAssertEqual(acks.last?.observedGeneration, 1)

        let cacheState = try await releaseCache.state(for: state.appId)
        XCTAssertEqual(cacheState.currentGeneration, 1)
        XCTAssertNotNil(cacheState.failedGenerations[2])
        XCTAssertEqual(controller.instance(for: state.appId).currentGeneration, 1)
        controller.instance(for: state.appId).stop()
    }

    @MainActor
    func testLiveConflictStatusReconcilesStaleSnapshotAndPendingRollback() async throws {
        for (live, pending) in [("failed", false), ("activating", false), ("failed", true)] {
            let root = FileManager.default.temporaryDirectory.appendingPathComponent("smush-live-\(UUID().uuidString)")
            defer { try? FileManager.default.removeItem(at: root) }
            let state = MockServerState()
            let bundle = Data(try TestResources.loadString(name: "counter", ext: "js").utf8)
            let hash = "sha256:" + bundle.sha256Hex()
            state.objects[hash] = bundle
            let release = try makeSignedRelease(appId: state.appId, appUuid: state.appUuid, generation: 1, entryData: bundle, signer: state.signer)
            let trust = TrustKey(keyId: ReleaseVerifier.keyId(for: state.signer.publicKey), publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(), status: "active")
            state.syncPayload = DeviceSyncResponse(protocolVersion: 1, serverId: "srv-mock-1", serverTime: "2026-12-03T00:00:00Z", trustRoot: [trust], apps: [
                DeviceSyncApp(appUuid: state.appUuid, appId: state.appId, name: "Counter", isLauncher: false,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false, status: "queued"),
                    release: release, objects: [DeviceSyncObject(hash: hash, bytes: Int64(bundle.count), kind: "entry")])
            ])
            state.liveStatus = live
            state.didForceRefresh = true
            installMockRouter(state: state)
            let config = URLSessionConfiguration.ephemeral
            config.protocolClasses = [MockURLProtocol.self]
            let api = APIClient(configuration: config)
            let store = ServerStore(inMemoryOnly: true)
            try await store.save(ServerSession(serverURL: state.baseURL.absoluteString, serverId: "srv-mock-1", deviceId: "dev-mock-1", accessToken: state.currentAccessToken, refreshToken: state.currentRefreshToken, trustKeys: [trust]))
            let cache = ReleaseCache(baseDirectory: root.appendingPathComponent("releases"))
            if pending {
                try await cache.setPendingAcks([
                    DeviceAckRequest(appUuid: state.appUuid, sequence: 1, status: .failed),
                    DeviceAckRequest(appUuid: state.appUuid, sequence: 1, status: .rolledBack, observedGeneration: 1, detail: "Retained previous release")
                ], for: state.appId)
            }
            let controller = SmushHostController(profile: .watch, broker: CapabilityBroker(baseDirectory: root.appendingPathComponent("storage"), profile: .watch), releaseCache: cache, serverStore: store, apiClient: api, deviceKey: DeviceKey.ephemeralForTesting(), bootTimeout: .seconds(5))
            let report = await controller.performSync()
            let (status, requests, acks) = state.withLock { ($0.liveStatus, $0.objectRequests, $0.acks.map(\.status)) }
            if live == "activating" {
                XCTAssertEqual(status, "healthy")
                XCTAssertEqual(report?.apps.first?.status, .activated(generation: 1))
                XCTAssertEqual(acks, [.downloading, .activating, .healthy])
            } else {
                XCTAssertEqual(requests, 0)
                XCTAssertNil(report?.apps.first)
                XCTAssertEqual(status, pending ? "rolled_back" : "failed")
                XCTAssertEqual(acks, pending ? [.failed, .rolledBack] : [.downloading])
            }
            controller.instance(for: state.appId).stop()
        }
    }

    private func installMockRouter(state: MockServerState) {
        MockServerRouter.shared.setHandler { request in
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

            if method == "POST", path == "/api/v1/enrollments" {
                let decoded = try JSONDecoder().decode(EnrollmentStartRequest.self, from: bodyData)
                state.withLock { $0.enrolledThumbprint = decoded.publicJwk.thumbprint() }
                return try jsonResponse(201, [
                    "enrollmentId": "enr-1",
                    "deviceCode": "devcode-secret",
                    "userPhrase": "apple-watch-river-stone",
                    "expiresAt": "2026-12-03T01:00:00Z",
                    "interval": 1,
                    "serverId": "srv-mock-1",
                    "verificationHint": "Run: smush pair apple-watch-river-stone"
                ])
            }

            if method == "POST", path == "/api/v1/enrollments/poll" {
                let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
                let verified = try DPoP.verifyProof(
                    proof,
                    expectedMethod: "POST",
                    expectedURL: url,
                    requireNoAccessTokenHash: true
                )
                let expectedTP = state.withLock { $0.enrolledThumbprint }
                XCTAssertEqual(verified.thumbprint, expectedTP)

                let count = state.withLock { s -> Int in
                    s.pollCount += 1
                    return s.pollCount
                }
                if count == 1 {
                    return try jsonResponse(400, [
                        "error": [
                            "code": "CONFLICT",
                            "message": "pending",
                            "retryable": true,
                            "details": ["state": "authorization_pending"]
                        ]
                    ])
                } else if count == 2 {
                    return try jsonResponse(400, [
                        "error": [
                            "code": "CONFLICT",
                            "message": "slow down",
                            "retryable": true,
                            "details": ["state": "slow_down"]
                        ]
                    ])
                } else {
                    let trustKey = TrustKey(
                        keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
                        publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
                        status: "active"
                    )
                    let (tok, ref) = state.withLock { ($0.currentAccessToken, $0.currentRefreshToken) }
                    return try jsonResponse(200, [
                        "deviceId": "dev-mock-1",
                        "accessToken": tok,
                        "refreshToken": ref,
                        "tokenType": "DPoP",
                        "expiresIn": 900,
                        "serverId": "srv-mock-1",
                        "trustRoot": [
                            [
                                "keyId": trustKey.keyId,
                                "publicKey": trustKey.publicKey,
                                "status": trustKey.status
                            ]
                        ]
                    ])
                }
            }

            if method == "POST", path == "/api/v1/auth/refresh" {
                let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
                _ = try DPoP.verifyProof(
                    proof,
                    expectedMethod: "POST",
                    expectedURL: url,
                    requireNoAccessTokenHash: true
                )
                let req = try JSONDecoder().decode(TokenRefreshRequest.self, from: bodyData)
                let valid = state.withLock { s -> Bool in
                    guard req.refreshToken == s.currentRefreshToken else { return false }
                    s.currentAccessToken = "smush_dat_rotated"
                    s.currentRefreshToken = "smush_drt_rotated"
                    return true
                }
                guard valid else {
                    return try jsonResponse(401, ["error": ["code": "UNAUTHENTICATED", "message": "stale refresh", "retryable": false]])
                }
                return try jsonResponse(200, [
                    "accessToken": "smush_dat_rotated",
                    "refreshToken": "smush_drt_rotated",
                    "tokenType": "DPoP",
                    "expiresIn": 900
                ])
            }

            // Authenticated device endpoints require Authorization: DPoP <tok> + DPoP proof with ath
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

            let shouldForce401 = state.withLock { s -> Bool in
                if !s.didForceRefresh {
                    s.didForceRefresh = true
                    return true
                }
                return false
            }
            if shouldForce401 {
                return try jsonResponse(401, ["error": ["code": "UNAUTHENTICATED", "message": "expired", "retryable": false]])
            }

            let expectedTok = state.withLock { $0.currentAccessToken }
            guard presentedToken == expectedTok else {
                return try jsonResponse(401, ["error": ["code": "UNAUTHENTICATED", "message": "bad token", "retryable": false]])
            }

            if method == "GET", path == "/api/v1/device/sync" {
                let payload = try XCTUnwrap(state.withLock { $0.syncPayload })
                let data = try JSONEncoder().encode(payload)
                let resp = HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/json"])!
                return (resp, data)
            }

            if method == "POST", path == "/api/v1/device/ack" {
                let ack = try JSONDecoder().decode(DeviceAckRequest.self, from: bodyData)
                let conflict = state.withLock { s -> String? in
                    s.acks.append(ack)
                    guard let live = s.liveStatus else { return nil }
                    let allowed: [String: [String]] = [
                        "queued": ["downloading", "failed"],
                        "downloading": ["downloading", "activating", "failed"],
                        "activating": ["activating", "healthy", "failed"],
                        "failed": ["failed", "rolled_back"],
                        "healthy": ["healthy", "rolled_back"],
                        "rolled_back": ["rolled_back"]
                    ]
                    guard allowed[live]?.contains(ack.status.rawValue) == true else { return live }
                    s.liveStatus = ack.status.rawValue
                    return nil
                }
                if let conflict {
                    return try jsonResponse(409, ["error": ["code": "CONFLICT", "message": "invalid transition", "retryable": false, "details": ["currentStatus": conflict]]])
                }
                return try jsonResponse(200, ["status": ack.status.rawValue])
            }

            if method == "GET", path.hasPrefix("/api/v1/objects/") {
                state.withLock { $0.objectRequests += 1 }
                let rawHash = String(path.dropFirst("/api/v1/objects/".count))
                let hash = rawHash.removingPercentEncoding ?? rawHash
                if let objData = state.withLock({ $0.objects[hash] }) {
                    let resp = HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/octet-stream"])!
                    return (resp, objData)
                }
                return try jsonResponse(404, ["error": ["code": "NOT_FOUND", "message": "missing object", "retryable": false]])
            }

            return try jsonResponse(404, ["error": ["code": "NOT_FOUND", "message": "unknown route", "retryable": false]])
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
            displayName: "Counter",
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

    @MainActor
    private func waitForTree(instance: AppInstance, expectedText: String) async throws -> UiTree {
        let deadline = Date().addingTimeInterval(10)
        while Date() < deadline {
            if let tree = instance.tree,
               tree.root.children.first?.children.first?.props["text"]?.stringValue == expectedText {
                return tree
            }
            try await Task.sleep(for: .milliseconds(25))
        }
        XCTFail("Timed out waiting for UiTree text '\(expectedText)'")
        throw CancellationError()
    }
}

private extension Data {
    init?(hexString: String) {
        let chars = Array(hexString)
        guard chars.count % 2 == 0 else { return nil }
        var bytes = Data()
        bytes.reserveCapacity(chars.count / 2)
        var idx = 0
        while idx < chars.count {
            let pair = String(chars[idx..<(idx + 2)])
            guard let byte = UInt8(pair, radix: 16) else { return nil }
            bytes.append(byte)
            idx += 2
        }
        self = bytes
    }
}
