import CryptoKit
import Foundation
import Security
import XCTest
@testable import SmushCore

private final class HardeningMockRouter: @unchecked Sendable {
    static let shared = HardeningMockRouter()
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

private final class HardeningMockURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        do {
            let (response, data) = try HardeningMockRouter.shared.handle(request)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

private final class MockKeychain: KeychainAccessing, @unchecked Sendable {
    private let lock = NSLock()
    private var storage: [String: Data] = [:]
    private var _updateCalls = 0
    private var _addCalls = 0
    private var _deleteCalls = 0
    private var _forcedCopyStatus: OSStatus?
    private var _forcedAddStatus: OSStatus?
    private var _forcedUpdateStatus: OSStatus?
    private var _forcedDeleteStatus: OSStatus?

    var updateCalls: Int { lock.withLock { _updateCalls } }
    var addCalls: Int { lock.withLock { _addCalls } }
    var deleteCalls: Int { lock.withLock { _deleteCalls } }
    var forcedCopyStatus: OSStatus? {
        get { lock.withLock { _forcedCopyStatus } }
        set { lock.withLock { _forcedCopyStatus = newValue } }
    }
    var forcedAddStatus: OSStatus? {
        get { lock.withLock { _forcedAddStatus } }
        set { lock.withLock { _forcedAddStatus = newValue } }
    }
    var forcedUpdateStatus: OSStatus? {
        get { lock.withLock { _forcedUpdateStatus } }
        set { lock.withLock { _forcedUpdateStatus = newValue } }
    }
    var forcedDeleteStatus: OSStatus? {
        get { lock.withLock { _forcedDeleteStatus } }
        set { lock.withLock { _forcedDeleteStatus = newValue } }
    }

    private func storageKey(from query: [String: Any]) -> String {
        let service = query[kSecAttrService as String] as? String ?? ""
        let account = query[kSecAttrAccount as String] as? String ?? ""
        return "\(service)::\(account)"
    }

    func copyMatching(_ query: [String: Any]) -> (status: OSStatus, item: AnyObject?) {
        lock.lock()
        defer { lock.unlock() }
        if let forced = _forcedCopyStatus {
            return (forced, nil)
        }
        let key = storageKey(from: query)
        guard let data = storage[key] else {
            return (errSecItemNotFound, nil)
        }
        return (errSecSuccess, data as NSData)
    }

    func add(_ attributes: [String: Any]) -> OSStatus {
        lock.lock()
        defer { lock.unlock() }
        _addCalls += 1
        if let forced = _forcedAddStatus {
            return forced
        }
        let key = storageKey(from: attributes)
        if storage[key] != nil {
            return errSecDuplicateItem
        }
        guard let data = attributes[kSecValueData as String] as? Data else {
            return errSecParam
        }
        storage[key] = data
        return errSecSuccess
    }

    func update(_ query: [String: Any], attributesToUpdate: [String: Any]) -> OSStatus {
        lock.lock()
        defer { lock.unlock() }
        _updateCalls += 1
        if let forced = _forcedUpdateStatus {
            return forced
        }
        let key = storageKey(from: query)
        guard storage[key] != nil else {
            return errSecItemNotFound
        }
        guard let data = attributesToUpdate[kSecValueData as String] as? Data else {
            return errSecParam
        }
        storage[key] = data
        return errSecSuccess
    }

    func delete(_ query: [String: Any]) -> OSStatus {
        lock.lock()
        defer { lock.unlock() }
        _deleteCalls += 1
        if let forced = _forcedDeleteStatus {
            return forced
        }
        let key = storageKey(from: query)
        guard storage.removeValue(forKey: key) != nil else {
            return errSecItemNotFound
        }
        return errSecSuccess
    }
}

private final class SyncServerBox: @unchecked Sendable {
    private let lock = NSLock()
    var payload: DeviceSyncResponse?
    var objects: [String: Data] = [:]
    var acks: [DeviceAckRequest] = []
    var objectFetches: [String] = []
    var failAckStatuses: Set<DeviceAckStatus> = []

    func withLock<T>(_ body: (SyncServerBox) throws -> T) rethrows -> T {
        lock.lock()
        defer { lock.unlock() }
        return try body(self)
    }
}

final class SecurityHardeningTests: XCTestCase {
    override func tearDown() {
        HardeningMockRouter.shared.setHandler(nil)
        super.tearDown()
    }

    // MARK: - NATIVE-001: Grants Default Deny, Decision Filtering, Unchanged-Deployment Revocation, Rollback

    func testGrantExpirySurvivesReloadAndGrantReset() async throws {
        final class Clock: @unchecked Sendable {
            private let lock = NSLock()
            private var value = Date(timeIntervalSince1970: 1_767_225_590)
            func now() -> Date { lock.lock(); defer { lock.unlock() }; return value }
            func advance() { lock.lock(); defer { lock.unlock() }; value.addTimeInterval(20) }
        }
        let clock = Clock()
        let dir = makeTempDir("grant-expiry")
        defer { try? FileManager.default.removeItem(at: dir) }
        let cache = ReleaseCache(baseDirectory: dir)
        let appId = "dev.smush.expiry"
        let appUuid = "11111111-2222-4333-8444-111111111111"
        let policy: [JSONValue] = [
            .object(["appId": .string(appUuid), "capability": .string("storage.local"),
                     "decision": .string("allow"), "deviceId": .string("device-1"),
                     "expiresAt": .string("2026-01-01T00:00:00Z")]),
            .object(["appId": .string(appUuid), "capability": .string("outbox"),
                     "decision": .string("allow"), "deviceId": .string("other-device")])
        ]
        try await cache.setGrantPolicy(policy, appId: appId, appUuid: appUuid, deviceId: "device-1", now: clock.now())
        let broker = CapabilityBroker(baseDirectory: dir, nowProvider: { clock.now() })
        await broker.setReleaseCache(cache)
        let context = CapabilityBroker.AppContext(appId: appId, deviceId: "device-1")
        let request = BridgeRequest(requestId: "expiry", method: "storage.get", args: ["key": "k"])
        let before = await broker.handle(request, context: context)
        XCTAssertTrue(before.ok)
        let scoped = try await cache.policyGrants(for: appId, deviceId: "device-1", now: clock.now())
        XCTAssertFalse(scoped?.contains("outbox") ?? true)
        clock.advance()
        let after = await broker.handle(request, context: context)
        XCTAssertEqual(after.error?.code, .DENIED)
        let restarted = ReleaseCache(baseDirectory: dir)
        await broker.setReleaseCache(restarted)
        // Boot and rollback refresh the legacy capability set; the persisted policy still governs dispatch.
        await broker.setGrants(["storage.local"], for: appId)
        let afterReload = await broker.handle(request, context: context)
        XCTAssertEqual(afterReload.error?.code, .DENIED)
    }

    @MainActor
    func testGrantsEmptyAndDeniedDecisionsDenyRequestedCapabilities() async throws {
        let appId = "dev.smush.grants.denied"
        let appUuid = "11111111-2222-4333-8444-111111111111"
        let signer = Curve25519.Signing.PrivateKey()
        let trustKey = makeTrustKey(for: signer.publicKey)
        let probeData = Data(storageProbeGuestJS().utf8)
        let probeHash = "sha256:" + probeData.sha256Hex()
        let rel1 = try makeSignedRelease(
            appId: appId,
            appUuid: appUuid,
            generation: 1,
            entryData: probeData,
            requestedCapabilities: ["storage.local", "haptics"],
            signer: signer
        )

        let box = SyncServerBox()
        box.objects[probeHash] = probeData
        box.payload = DeviceSyncResponse(
            serverId: "srv-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: appUuid,
                    appId: appId,
                    name: "Probe",
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: probeHash, bytes: Int64(probeData.count), kind: "entry")]
                )
            ],
            grants: [] // Empty grants must deny all even though manifest requests storage.local + haptics.
        )

        let tempRoot = makeTempDir("grants-empty")
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let controller = try await makePairedController(tempRoot: tempRoot, trustKey: trustKey, serverBox: box)

        let sync1 = await controller.performSync()
        XCTAssertEqual(sync1?.apps.first?.status, .activated(generation: 1))

        await controller.launchCachedApp(appId: appId)
        let instance = try XCTUnwrap(controller.activeInstance)
        let tree1 = try await waitForText(instance: instance, matching: { $0 == "ready" })
        dispatchProbeTap(instance: instance, tree: tree1)
        _ = try await waitForText(instance: instance, matching: { $0 == "err:DENIED" })

        // Now send deny / non-schema "granted" / expired "allow" / missing-decision entries; must remain DENIED.
        box.withLock { s in
            guard let existing = s.payload else { return }
            s.payload = DeviceSyncResponse(
                serverId: existing.serverId,
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: existing.trustRoot,
                apps: existing.apps,
                grants: [
                    .object(["appId": .string(appUuid), "capability": .string("storage.local"), "decision": .string("deny")]),
                    .object(["appId": .string(appUuid), "capability": .string("storage.local"), "decision": .string("granted")]),
                    .object(["appId": .string(appUuid), "capability": .string("storage.local"), "decision": .string("allow"), "expiresAt": .string("2020-01-01T00:00:00Z")]),
                    .object(["appId": .string(appUuid), "capability": .string("storage.local")])
                ]
            )
        }

        let sync2 = await controller.performSync()
        XCTAssertEqual(sync2?.apps.first?.status, .upToDate(generation: 1))
        dispatchProbeTap(instance: instance, tree: try XCTUnwrap(instance.tree))
        _ = try await waitForText(instance: instance, matching: { $0 == "err:DENIED" })

        // Verify CapabilityBroker.AppContext defaults to no grants (fail-closed) and parseGrants enforces allow/deny/expiresAt/appId UUID.
        let defaultCtx = CapabilityBroker.AppContext(appId: "dev.smush.defaultdeny")
        XCTAssertTrue(defaultCtx.grantedCapabilities.isEmpty)
        let defaultBroker = CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("default-broker", isDirectory: true))
        let deniedDefault = await defaultBroker.handle(
            BridgeRequest(requestId: "def-1", method: "storage.get", args: ["key": "k"]),
            context: defaultCtx
        )
        XCTAssertFalse(deniedDefault.ok)
        XCTAssertEqual(deniedDefault.error?.code, .DENIED)

        let fixedNow = Date(timeIntervalSince1970: 1_764_720_000) // 2025-12-03T00:00:00Z
        let parsed = SyncService.parseGrants(
            from: [
                .object(["appId": .string(appUuid), "capability": .string("storage.local"), "decision": .string("allow"), "expiresAt": .null]),
                .object(["appId": .string(appUuid), "capability": .string("ai.chat"), "decision": .string("allow"), "expiresAt": .string("2099-01-01T00:00:00Z")]),
                .object(["appId": .string(appUuid), "capability": .string("haptics"), "decision": .string("allow"), "expiresAt": .string("2025-12-03T00:00:00Z")]),
                .object(["appId": .string(appUuid), "capability": .string("outbox"), "decision": .string("allow")]),
                .object(["appId": .string(appUuid), "capability": .string("outbox"), "decision": .string("deny")])
            ],
            appId: appId,
            appUuid: appUuid,
            now: fixedNow
        )
        XCTAssertEqual(parsed, ["ai.chat", "storage.local"])

        instance.stop()
    }

    @MainActor
    func testGrantsRevokedOnUnchangedDeploymentUpdatesRunningAndFutureLaunches() async throws {
        let appId = "dev.smush.grants.revoke"
        let appUuid = "11111111-2222-4333-8444-222222222222"
        let signer = Curve25519.Signing.PrivateKey()
        let trustKey = makeTrustKey(for: signer.publicKey)
        let probeData = Data(storageProbeGuestJS().utf8)
        let probeHash = "sha256:" + probeData.sha256Hex()
        let rel1 = try makeSignedRelease(
            appId: appId,
            appUuid: appUuid,
            generation: 1,
            entryData: probeData,
            requestedCapabilities: ["storage.local"],
            signer: signer
        )

        let box = SyncServerBox()
        box.objects[probeHash] = probeData
        box.payload = DeviceSyncResponse(
            serverId: "srv-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: appUuid,
                    appId: appId,
                    name: "Probe",
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: probeHash, bytes: Int64(probeData.count), kind: "entry")]
                )
            ],
            grants: [
                .object([
                    "appId": .string(appUuid),
                    "capability": .string("storage.local"),
                    "decision": .string("allow")
                ])
            ]
        )

        let tempRoot = makeTempDir("grants-revoke")
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let controller = try await makePairedController(tempRoot: tempRoot, trustKey: trustKey, serverBox: box)

        _ = await controller.performSync()
        await controller.launchCachedApp(appId: appId)
        let instance = try XCTUnwrap(controller.activeInstance)
        let tree1 = try await waitForText(instance: instance, matching: { $0 == "ready" })
        dispatchProbeTap(instance: instance, tree: tree1)
        let okTree = try await waitForText(instance: instance, matching: { $0 == "ok" })

        // Revoke grant on unchanged deployment (sequence 1, desiredGeneration 1).
        box.withLock { s in
            guard let existing = s.payload else { return }
            s.payload = DeviceSyncResponse(
                serverId: existing.serverId,
                serverTime: "2026-12-03T00:02:00Z",
                trustRoot: existing.trustRoot,
                apps: existing.apps,
                grants: []
            )
        }
        let sync2 = await controller.performSync()
        XCTAssertEqual(sync2?.apps.first?.status, .upToDate(generation: 1))

        // Already-running AppInstance must be denied immediately on next bridge call.
        dispatchProbeTap(instance: instance, tree: okTree)
        _ = try await waitForText(instance: instance, matching: { $0 == "err:DENIED" })

        // Future launch must also be denied.
        instance.stop()
        await controller.launchCachedApp(appId: appId)
        let relaunched = try XCTUnwrap(controller.activeInstance)
        let relaunchedTree = try await waitForText(instance: relaunched, matching: { $0 == "ready" })
        dispatchProbeTap(instance: relaunched, tree: relaunchedTree)
        _ = try await waitForText(instance: relaunched, matching: { $0 == "err:DENIED" })
        relaunched.stop()
    }

    @MainActor
    func testRollbackAfterGrantRevocationUsesCurrentRevokedGrants() async throws {
        let appId = "dev.smush.grants.rollback"
        let appUuid = "11111111-2222-4333-8444-333333333333"
        let signer = Curve25519.Signing.PrivateKey()
        let trustKey = makeTrustKey(for: signer.publicKey)
        let probeData = Data(storageProbeGuestJS().utf8)
        let probeHash = "sha256:" + probeData.sha256Hex()
        let silentData = Data("globalThis.__smushGuest = { start: function() {}, receive: function() {} };".utf8)
        let silentHash = "sha256:" + silentData.sha256Hex()

        let rel1 = try makeSignedRelease(
            appId: appId,
            appUuid: appUuid,
            generation: 1,
            entryData: probeData,
            requestedCapabilities: ["storage.local"],
            signer: signer
        )
        let rel2 = try makeSignedRelease(
            appId: appId,
            appUuid: appUuid,
            generation: 2,
            entryData: silentData,
            requestedCapabilities: ["storage.local"],
            signer: signer
        )

        let box = SyncServerBox()
        box.objects[probeHash] = probeData
        box.objects[silentHash] = silentData
        box.payload = DeviceSyncResponse(
            serverId: "srv-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: appUuid,
                    appId: appId,
                    name: "Probe",
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: probeHash, bytes: Int64(probeData.count), kind: "entry")]
                )
            ],
            grants: [
                .object([
                    "appId": .string(appUuid),
                    "capability": .string("storage.local"),
                    "decision": .string("allow")
                ])
            ]
        )

        let tempRoot = makeTempDir("grants-rollback")
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let controller = try await makePairedController(
            tempRoot: tempRoot,
            trustKey: trustKey,
            serverBox: box,
            bootTimeout: .milliseconds(250)
        )
        _ = await controller.performSync()

        // Deploy silent gen 2 AND revoke storage.local in the same sync.
        box.withLock { s in
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: appUuid,
                        appId: appId,
                        name: "Probe",
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: silentHash, bytes: Int64(silentData.count), kind: "entry")]
                    )
                ],
                grants: []
            )
        }

        let report2 = await controller.performSync()
        if case .rolledBack(let failedGen, let activeGen, _) = report2?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected rollback to gen 1, got \(String(describing: report2))")
        }

        let instance = controller.instance(for: appId)
        let tree = try await waitForText(instance: instance, matching: { $0 == "ready" })
        dispatchProbeTap(instance: instance, tree: tree)
        _ = try await waitForText(instance: instance, matching: { $0 == "err:DENIED" })
        instance.stop()
    }

    @MainActor
    func testRollbackAfterGrantExpiryUsesCurrentPolicy() async throws {
        final class Clock: @unchecked Sendable {
            private let lock = NSLock()
            private var value = Date(timeIntervalSince1970: 1_767_225_590)
            func now() -> Date { lock.lock(); defer { lock.unlock() }; return value }
            func advance() { lock.lock(); defer { lock.unlock() }; value.addTimeInterval(20) }
        }
        let clock = Clock()
        let appId = "dev.smush.grants.rollback"
        let appUuid = "11111111-2222-4333-8444-333333333333"
        let signer = Curve25519.Signing.PrivateKey()
        let trustKey = makeTrustKey(for: signer.publicKey)
        let probeData = Data(storageProbeGuestJS().utf8)
        let probeHash = "sha256:" + probeData.sha256Hex()
        let silentData = Data("globalThis.__smushGuest = { start: function() {}, receive: function() {} };".utf8)
        let silentHash = "sha256:" + silentData.sha256Hex()

        let rel1 = try makeSignedRelease(
            appId: appId,
            appUuid: appUuid,
            generation: 1,
            entryData: probeData,
            requestedCapabilities: ["storage.local"],
            signer: signer
        )
        let rel2 = try makeSignedRelease(
            appId: appId,
            appUuid: appUuid,
            generation: 2,
            entryData: silentData,
            requestedCapabilities: ["storage.local"],
            signer: signer
        )

        let box = SyncServerBox()
        box.objects[probeHash] = probeData
        box.objects[silentHash] = silentData
        box.payload = DeviceSyncResponse(
            serverId: "srv-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: appUuid,
                    appId: appId,
                    name: "Probe",
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: probeHash, bytes: Int64(probeData.count), kind: "entry")]
                )
            ],
            grants: [
                .object([
                    "appId": .string(appUuid),
                    "capability": .string("storage.local"),
                    "decision": .string("allow"), "expiresAt": .string("2026-01-01T00:00:00Z")
                ])
            ]
        )

        let tempRoot = makeTempDir("grants-rollback")
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let controller = try await makePairedController(
            tempRoot: tempRoot,
            trustKey: trustKey,
            serverBox: box,
            bootTimeout: .milliseconds(250), nowProvider: { clock.now() }
        )
        let sync = SyncService(apiClient: controller.apiClient, serverStore: controller.serverStore,
            releaseCache: controller.releaseCache, deviceKey: controller.deviceKey, profile: .watch,
            bootTimeout: .milliseconds(250), nowProvider: { clock.now() })
        _ = try await sync.syncAll(instanceProvider: { controller.instance(for: $0) }, activeAppId: { nil })
        let initial = controller.instance(for: appId)
        let initialTree = try await waitForText(instance: initial, matching: { $0 == "ready" })
        dispatchProbeTap(instance: initial, tree: initialTree)
        _ = try await waitForText(instance: initial, matching: { $0 == "ok" })
        clock.advance()

        // Deploy silent gen 2 with the expired grant; its failed boot rolls back.
        box.withLock { s in
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: appUuid,
                        appId: appId,
                        name: "Probe",
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: silentHash, bytes: Int64(silentData.count), kind: "entry")]
                    )
                ],
                grants: [.object(["appId": .string(appUuid), "capability": .string("storage.local"), "decision": .string("allow"), "expiresAt": .string("2026-01-01T00:00:00Z")])]
            )
        }

        let report2 = try await sync.syncAll(instanceProvider: { controller.instance(for: $0) }, activeAppId: { nil })
        if case .rolledBack(let failedGen, let activeGen, _) = report2.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected rollback to gen 1, got \(String(describing: report2))")
        }

        let instance = controller.instance(for: appId)
        let tree = try await waitForText(instance: instance, matching: { $0 == "ready" })
        dispatchProbeTap(instance: instance, tree: tree)
        _ = try await waitForText(instance: instance, matching: { $0 == "err:DENIED" })
        instance.stop()
    }

    // MARK: - NATIVE-002: HTTPS Enforcement & SPKI Pinning

    @MainActor
    func testPairingUIAndAPIClientRejectHTTPIncludingLANHosts() async throws {
        let apiClient = APIClient()
        let key = DeviceKey.ephemeralForTesting()
        let httpURLs = [
            try XCTUnwrap(URL(string: "http://smush.local:8080")),
            try XCTUnwrap(URL(string: "http://192.168.1.42:8080")),
            try XCTUnwrap(URL(string: "http://localhost:8080"))
        ]

        for url in httpURLs {
            do {
                _ = try await apiClient.fetchServerInfo(baseURL: url)
                XCTFail("Expected http rejection for \(url)")
            } catch let err as APIClientError {
                guard case .insecureBaseURL = err else {
                    return XCTFail("Expected insecureBaseURL, got \(err)")
                }
            }

            do {
                _ = try await apiClient.syncDevice(baseURL: url, key: key, accessToken: "tok")
                XCTFail("Expected http rejection for syncDevice \(url)")
            } catch let err as APIClientError {
                guard case .insecureBaseURL = err else {
                    return XCTFail("Expected insecureBaseURL, got \(err)")
                }
            }

            let controller = SmushHostController(
                profile: .watch,
                serverStore: ServerStore(inMemoryOnly: true),
                apiClient: apiClient,
                deviceKey: key
            )
            controller.serverURLString = url.absoluteString
            let paired = await controller.performPairing()
            XCTAssertFalse(paired)
            XCTAssertTrue(controller.pairingStatus.localizedCaseInsensitiveContains("HTTPS"))
        }
    }

    func testSPKIPinningRejectsWrongCertificateAndAllowsBootstrapPinnedCertificate() throws {
        let keyA = P256.Signing.PrivateKey()
        let keyB = P256.Signing.PrivateKey()
        let certA = try makeSelfSignedTestCertificate(key: keyA, serial: 1)
        let certB = try makeSelfSignedTestCertificate(key: keyB, serial: 2)
        let pinA = try XCTUnwrap(CertificateSPKI.pin(for: certA))
        let pinB = try XCTUnwrap(CertificateSPKI.pin(for: certB))
        XCTAssertNotEqual(pinA, pinB)

        let trustA = try makeSecTrust(certificate: certA, host: "smush.local")
        let trustB = try makeSecTrust(certificate: certB, host: "smush.local")

        let baseURL = try XCTUnwrap(URL(string: "https://smush.local:8443"))

        // 1. Pairing without SPKI pin must reject an untrusted self-signed chain via platform trust evaluation.
        let defaultClient = APIClient()
        try defaultClient.beginPairingBootstrap(for: baseURL, expectedPin: nil)
        let untrustedEval = defaultClient.evaluateServerTrust(trustA, host: "smush.local", port: 8443)
        if case .reject(let reason) = untrustedEval {
            XCTAssertTrue(reason.contains("platform trust"))
        } else {
            XCTFail("Expected untrusted chain rejection without explicit SPKI pin, got \(untrustedEval)")
        }
        XCTAssertNil(defaultClient.pinnedServerSPKI(for: baseURL))

        // 2. When platform trust passes, TOFU pins the observed SPKI and rejects subsequent substituted certs.
        let trustedChainClient = APIClient(platformTrustEvaluator: { _ in nil })
        try trustedChainClient.beginPairingBootstrap(for: baseURL, expectedPin: nil)
        let firstEval = trustedChainClient.evaluateServerTrust(trustA, host: "smush.local", port: 8443)
        XCTAssertEqual(firstEval, .allow(observedPin: pinA))
        XCTAssertEqual(trustedChainClient.pinnedServerSPKI(for: baseURL), pinA)

        let wrongEval = trustedChainClient.evaluateServerTrust(trustB, host: "smush.local", port: 8443)
        if case .reject(let reason) = wrongEval {
            XCTAssertTrue(reason.contains("mismatch"))
        } else {
            XCTFail("Expected SPKI mismatch rejection, got \(wrongEval)")
        }

        // 3. Explicit pre-pinning allows a self-signed cert matching the pin and rejects wrong certificates.
        let strictClient = APIClient()
        try strictClient.pinServerSPKI(pinA, for: baseURL)
        XCTAssertEqual(strictClient.evaluateServerTrust(trustA, host: "smush.local", port: 8443), .allow(observedPin: pinA))
        if case .reject = strictClient.evaluateServerTrust(trustB, host: "smush.local", port: 8443) {
            // Expected
        } else {
            XCTFail("Expected wrong SPKI to be rejected")
        }
    }

    // MARK: - NATIVE-007 & NATIVE-008: Rotation Chain Sync, DPoP Nonce Retry, Clock Offset

    @MainActor
    func testSyncAdoptsVerifiedRotationChainAndRejectsUnauthenticatedKey() async throws {
        let appId = "dev.smush.rotation.sync"
        let appUuid = "11111111-2222-4333-8444-444444444444"
        let key1 = Curve25519.Signing.PrivateKey()
        let key2 = Curve25519.Signing.PrivateKey()
        let rogue = Curve25519.Signing.PrivateKey()
        let trust1 = makeTrustKey(for: key1.publicKey)

        let helloData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let helloHash = "sha256:" + helloData.sha256Hex()
        let rel1 = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 1, entryData: helloData, signer: key1)
        let rel2 = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 2, entryData: helloData, signer: key2)
        let relRogue = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 3, entryData: helloData, signer: rogue)

        let box = SyncServerBox()
        box.objects[helloHash] = helloData
        box.payload = DeviceSyncResponse(
            serverId: "srv-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trust1],
            apps: [
                DeviceSyncApp(
                    appUuid: appUuid,
                    appId: appId,
                    name: "Hello",
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: helloHash, bytes: Int64(helloData.count), kind: "entry")]
                )
            ]
        )

        let tempRoot = makeTempDir("sync-rotation")
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let controller = try await makePairedController(tempRoot: tempRoot, trustKey: trust1, serverBox: box)
        let r1 = await controller.performSync()
        XCTAssertEqual(r1?.apps.first?.status, .activated(generation: 1))

        // Verify schema-compliant trustRotations string-statement wire decoding.
        let rotStmt = try makeRotationStatement(oldKey: key1, newKey: key2, notBefore: "2026-12-03T00:05:00Z")
        let rotSyncWire: [String: Any] = [
            "protocol": 1,
            "serverId": "srv-1",
            "serverTime": "2026-12-03T00:06:00Z",
            "trustRoot": [
                ["keyId": trust1.keyId, "publicKey": trust1.publicKey, "status": "retired"],
                ["keyId": ReleaseVerifier.keyId(for: key2.publicKey), "publicKey": key2.publicKey.rawRepresentation.base64EncodedString(), "status": "active"]
            ],
            "trustRotations": [
                ["statement": String(decoding: rotStmt.statementBytes, as: UTF8.self), "signature": rotStmt.signature]
            ],
            "apps": [],
            "grants": [],
            "configVersion": 0
        ]
        let wireData = try JSONSerialization.data(withJSONObject: rotSyncWire)
        let decodedWireSync = try JSONDecoder().decode(DeviceSyncResponse.self, from: wireData)
        XCTAssertEqual(decodedWireSync.rotations.count, 1)

        // Rotate key1 -> key2 with valid old-key-signed statement and release signed by key2.
        box.withLock { s in
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:06:00Z",
                trustRoot: [trust1, makeTrustKey(for: key2.publicKey)],
                apps: [
                    DeviceSyncApp(
                        appUuid: appUuid,
                        appId: appId,
                        name: "Hello",
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: helloHash, bytes: Int64(helloData.count), kind: "entry")]
                    )
                ],
                rotations: [rotStmt]
            )
        }
        let r2 = await controller.performSync()
        XCTAssertEqual(r2?.apps.first?.status, .activated(generation: 2))

        // Unauthenticated rogue key in trustRoot without rotation statement must fail verification and roll back to gen 2.
        box.withLock { s in
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:07:00Z",
                trustRoot: [makeTrustKey(for: rogue.publicKey)],
                apps: [
                    DeviceSyncApp(
                        appUuid: appUuid,
                        appId: appId,
                        name: "Hello",
                        deployment: DeviceSyncDeployment(sequence: 3, desiredGeneration: 3),
                        release: relRogue,
                        objects: [DeviceSyncObject(hash: helloHash, bytes: Int64(helloData.count), kind: "entry")]
                    )
                ]
            )
        }
        let r3 = await controller.performSync()
        if case .rolledBack(let failedGen, let activeGen, _) = r3?.apps.first?.status {
            XCTAssertEqual(failedGen, 3)
            XCTAssertEqual(activeGen, 2)
        } else {
            XCTFail("Expected rogue key release to roll back to gen 2, got \(String(describing: r3))")
        }
        let cacheState = try await controller.releaseCache.state(for: appId)
        XCTAssertEqual(cacheState.currentGeneration, 2)
        XCTAssertNotNil(cacheState.failedGenerations[3])
        controller.instance(for: appId).stop()
    }

    // MARK: - NATIVE-012: SyncService Rollback, Pre-Verify / Post-Stage Failures & Lifecycle Ordering

    @MainActor
    func testPermanentStagingFailureSkipsRepeatedDownloadAndReportsFailedGeneration() async throws {
        let appId = "dev.smush.sync.skip"
        let appUuid = "11111111-2222-4333-8444-555555555555"
        let signer = Curve25519.Signing.PrivateKey()
        let trustKey = makeTrustKey(for: signer.publicKey)
        let goodData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let goodHash = "sha256:" + goodData.sha256Hex()
        let expectedGen2 = Data("globalThis.__smushGuest = { start: function() {}, receive: function() {} };".utf8)
        let expectedGen2Hash = "sha256:" + expectedGen2.sha256Hex()
        let badGen2 = Data("globalThis.__smushGuest = { start: function() {}, receive: function() {} }!".utf8)

        let rel1 = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 1, entryData: goodData, signer: signer)
        let rel2 = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 2, entryData: expectedGen2, signer: signer)

        let box = SyncServerBox()
        box.objects[goodHash] = goodData
        box.objects[expectedGen2Hash] = badGen2
        box.payload = DeviceSyncResponse(
            serverId: "srv-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: appUuid,
                    appId: appId,
                    name: "Skip",
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )
            ]
        )

        let tempRoot = makeTempDir("sync-skip-perm")
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let controller = try await makePairedController(tempRoot: tempRoot, trustKey: trustKey, serverBox: box)
        let r1 = await controller.performSync()
        XCTAssertEqual(r1?.apps.first?.status, .activated(generation: 1))

        // Sequence 2, Gen 2 fails object hash verification.
        box.withLock { s in
            s.acks.removeAll()
            s.objectFetches.removeAll()
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: appUuid,
                        appId: appId,
                        name: "Skip",
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: expectedGen2Hash, bytes: Int64(expectedGen2.count), kind: "entry")]
                    )
                ]
            )
        }

        let r2 = await controller.performSync()
        if case .rolledBack(let failedGen, let activeGen, _) = r2?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected rollback to gen 1, got \(String(describing: r2))")
        }
        let acksAfterFail = box.withLock { $0.acks }
        XCTAssertEqual(acksAfterFail.map(\.status), [.downloading, .failed, .rolledBack])
        if acksAfterFail.count == 3 {
            XCTAssertEqual(acksAfterFail[1].observedGeneration, 2)
            XCTAssertEqual(acksAfterFail[2].observedGeneration, 1)
        }
        XCTAssertEqual(box.withLock { $0.objectFetches }, [expectedGen2Hash])

        // Subsequent sync with the same (sequence: 2, desiredGeneration: 2) must skip re-download and re-ack.
        box.withLock { s in
            s.acks.removeAll()
            s.objectFetches.removeAll()
        }
        let r3 = await controller.performSync()
        if case .rolledBack(let failedGen, let activeGen, _) = r3?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected cached rolledBack status without re-download, got \(String(describing: r3))")
        }
        XCTAssertTrue(box.withLock { $0.objectFetches.isEmpty })
        XCTAssertTrue(box.withLock { $0.acks.isEmpty })
        controller.instance(for: appId).stop()
    }

    @MainActor
    func testBootRollbackAckFailureAndPostStageRestorePreserveFailedReason() async throws {
        let appId = "dev.smush.sync.ackfail"
        let appUuid = "11111111-2222-4333-8444-666666666666"
        let signer = Curve25519.Signing.PrivateKey()
        let trustKey = makeTrustKey(for: signer.publicKey)
        let goodData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let goodHash = "sha256:" + goodData.sha256Hex()
        let silentData = Data("globalThis.__smushGuest = { start: function() {}, receive: function() {} };".utf8)
        let silentHash = "sha256:" + silentData.sha256Hex()

        let rel1 = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 1, entryData: goodData, signer: signer)
        let rel2 = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 2, entryData: silentData, signer: signer)

        let box = SyncServerBox()
        box.objects[goodHash] = goodData
        box.objects[silentHash] = silentData
        box.payload = DeviceSyncResponse(
            serverId: "srv-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: appUuid,
                    appId: appId,
                    name: "AckFail",
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )
            ]
        )

        let tempRoot = makeTempDir("sync-ackfail")
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let controller = try await makePairedController(
            tempRoot: tempRoot,
            trustKey: trustKey,
            serverBox: box,
            bootTimeout: .milliseconds(200)
        )
        _ = await controller.performSync()

        // Gen 2 times out during boot, and /device/ack fails with 503 on .rolledBack.
        box.withLock { s in
            s.failAckStatuses = [.rolledBack]
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: appUuid,
                        appId: appId,
                        name: "AckFail",
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: silentHash, bytes: Int64(silentData.count), kind: "entry")]
                    )
                ]
            )
        }
        let report2 = await controller.performSync()
        if case .rolledBack(let failedGen, let activeGen, let reason) = report2?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
            XCTAssertTrue(reason.contains("timeout") || reason.contains("Boot"))
        } else {
            XCTFail("Expected rolledBack outcome despite ack failure, got \(String(describing: report2))")
        }
        let stateAfterBootRollback = try await controller.releaseCache.state(for: appId)
        XCTAssertEqual(stateAfterBootRollback.currentGeneration, 1)
        let savedReason = try XCTUnwrap(stateAfterBootRollback.failedGenerations[2])
        XCTAssertFalse(savedReason.contains("503"), "Ack failure must not overwrite failedGenerations[2]")

        // Also verify restoreActiveGenerationAfterStagingFailure rolls back even if stageAndActivate already set currentGeneration = failedGeneration.
        let rel3 = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 3, entryData: goodData, signer: signer)
        try await controller.releaseCache.stageAndActivate(
            signedRelease: rel3,
            objects: [goodHash: goodData],
            trustedKeys: [trustKey.keyId: signer.publicKey],
            expectedTarget: "watchos",
            sequence: 3,
            appUuid: appUuid
        )
        let restored = try await controller.releaseCache.restoreActiveGenerationAfterStagingFailure(
            appId: appId,
            failedGeneration: 3,
            failureReason: "post-stage boot error",
            sequence: 3,
            into: controller.instance(for: appId),
            profile: .watch,
            serverId: "srv-1",
            trustedKeys: [trustKey.keyId: signer.publicKey]
        )
        XCTAssertEqual(restored?.manifest.generation, 1)
        let finalState = try await controller.releaseCache.state(for: appId)
        XCTAssertEqual(finalState.currentGeneration, 1)
        XCTAssertEqual(finalState.failedGenerations[3], "post-stage boot error")
        controller.instance(for: appId).stop()
    }

    @MainActor
    func testAppInstanceLoadAndSuspendLifecycleDoNotRace() async throws {
        let js = """
        (function () {
          var events = [];
          function commit() {
            __smushHost.post(JSON.stringify({
              type: "ui.commit",
              protocol: 1,
              instanceId: "inst-lc",
              revision: events.length + 1,
              root: {
                id: "s1",
                type: "Screen",
                props: { title: "LC" },
                children: [
                  {
                    id: "v1",
                    type: "VStack",
                    props: {},
                    children: [
                      { id: "t1", type: "Text", props: { text: events.join(",") }, children: [] }
                    ]
                  }
                ]
              }
            }));
          }
          globalThis.__smushGuest = {
            start: function () {
              events.push("start");
              commit();
            },
            receive: function (json) {
              var msg = JSON.parse(json);
              if (msg.type === "lifecycle") {
                events.push(msg.phase);
                commit();
              }
            }
          };
        })();
        """
        let instance = AppInstance()
        instance.load(
            bundleSource: js,
            filename: "lc.js",
            context: CapabilityBroker.AppContext(appId: "dev.smush.lc"),
            profile: .watch
        )
        // Immediately suspend without sleeping; sendLifecycle must await startup completion.
        instance.sendLifecycle(.suspend)

        _ = try await waitForText(instance: instance, matching: { $0 == "start,suspend" })
        instance.stop()
    }

    @MainActor
    func testPreVerifyManifestMismatchAndFirstInstallFailureSkipOnRepeatSync() async throws {
        let appId = "dev.smush.sync.preverify"
        let appUuid = "11111111-2222-4333-8444-777777777777"
        let wrongUuid = "11111111-2222-4333-8444-888888888888"
        let signer = Curve25519.Signing.PrivateKey()
        let trustKey = makeTrustKey(for: signer.publicKey)
        let goodData = Data(try TestResources.loadString(name: "hello", ext: "js").utf8)
        let goodHash = "sha256:" + goodData.sha256Hex()

        // First-ever install with mismatched manifest appUuid must fail and skip re-ack on repeat sync.
        let relBadUuid = try makeSignedRelease(appId: appId, appUuid: wrongUuid, generation: 1, entryData: goodData, signer: signer)
        let box = SyncServerBox()
        box.objects[goodHash] = goodData
        box.payload = DeviceSyncResponse(
            serverId: "srv-1",
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: appUuid,
                    appId: appId,
                    name: "PreVerify",
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: relBadUuid,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )
            ]
        )

        let tempRoot = makeTempDir("sync-preverify")
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let controller = try await makePairedController(tempRoot: tempRoot, trustKey: trustKey, serverBox: box)

        let r1 = await controller.performSync()
        if case .failed = r1?.apps.first?.status {
            // Expected pre-verify appUuid mismatch
        } else {
            XCTFail("Expected .failed on first install appUuid mismatch, got \(String(describing: r1))")
        }
        XCTAssertEqual(box.withLock { $0.acks.map(\.status) }, [.downloading, .failed])
        XCTAssertEqual(box.withLock { $0.acks.last?.observedGeneration }, 1)

        // Repeat sync with same (sequence: 1, desiredGeneration: 1) skips re-ack.
        box.withLock { $0.acks.removeAll() }
        let r1Repeat = await controller.performSync()
        if case .failed = r1Repeat?.apps.first?.status {
            // Expected cached failure
        } else {
            XCTFail("Expected cached .failed on repeat sync, got \(String(describing: r1Repeat))")
        }
        XCTAssertTrue(box.withLock { $0.acks.isEmpty })

        // Install valid gen 1 at sequence 2, then send gen 2 with mismatched generation at sequence 3 -> must roll back to gen 1.
        let rel1 = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 1, entryData: goodData, signer: signer)
        box.withLock { s in
            s.acks.removeAll()
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: appUuid,
                        appId: appId,
                        name: "PreVerify",
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 1),
                        release: rel1,
                        objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                    )
                ]
            )
        }
        let r2 = await controller.performSync()
        XCTAssertEqual(r2?.apps.first?.status, .activated(generation: 1))

        let relWrongGen = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 99, entryData: goodData, signer: signer)
        box.withLock { s in
            s.acks.removeAll()
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:02:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: appUuid,
                        appId: appId,
                        name: "PreVerify",
                        deployment: DeviceSyncDeployment(sequence: 3, desiredGeneration: 2),
                        release: relWrongGen,
                        objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                    )
                ]
            )
        }
        let r3 = await controller.performSync()
        if case .rolledBack(let failedGen, let activeGen, _) = r3?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected rollback to gen 1 on pre-verify generation mismatch, got \(String(describing: r3))")
        }
        let r3Acks = box.withLock { $0.acks }
        XCTAssertEqual(r3Acks.map(\.status), [.downloading, .failed, .rolledBack])
        if r3Acks.count == 3 {
            XCTAssertEqual(r3Acks[1].observedGeneration, 2)
            XCTAssertEqual(r3Acks[2].observedGeneration, 1)
        }

        // Even a changed release at the same sequence must not retry the failed deployment.
        let rel2Fixed = try makeSignedRelease(appId: appId, appUuid: appUuid, generation: 2, entryData: goodData, signer: signer)
        box.withLock { s in
            s.acks.removeAll()
            s.objectFetches.removeAll()
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:02:30Z",
                trustRoot: [trustKey],
                apps: [DeviceSyncApp(
                    appUuid: appUuid,
                    appId: appId,
                    name: "PreVerify",
                    deployment: DeviceSyncDeployment(sequence: 3, desiredGeneration: 2),
                    release: rel2Fixed,
                    objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                )]
            )
        }
        let r3Repeat = await controller.performSync()
        if case .rolledBack(let failedGen, let activeGen, _) = r3Repeat?.apps.first?.status {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(activeGen, 1)
        } else {
            XCTFail("Expected cached rolledBack status without re-download, got \(String(describing: r3Repeat))")
        }
        XCTAssertTrue(box.withLock { $0.acks.isEmpty })
        XCTAssertTrue(box.withLock { $0.objectFetches.isEmpty })

        // A new sequence permits the corrected release to activate.
        box.withLock { s in
            s.acks.removeAll()
            s.payload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:03:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: appUuid,
                        appId: appId,
                        name: "PreVerify",
                        deployment: DeviceSyncDeployment(sequence: 4, desiredGeneration: 2),
                        release: rel2Fixed,
                        objects: [DeviceSyncObject(hash: goodHash, bytes: Int64(goodData.count), kind: "entry")]
                    )
                ]
            )
        }
        let r4 = await controller.performSync()
        XCTAssertEqual(r4?.apps.first?.status, .activated(generation: 2))
        controller.instance(for: appId).stop()
    }

    func testDPoPNonceChallengeRetriesOnceAndStopsAfterOneRetry() async throws {
        let baseURL = try XCTUnwrap(URL(string: "https://nonce.smush.invalid:8443"))
        let key = DeviceKey.ephemeralForTesting()
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [HardeningMockURLProtocol.self]
        let client = APIClient(configuration: config)

        final class Counter: @unchecked Sendable {
            private let lock = NSLock()
            var seenJTIs: [String] = []
            var failForever = false
            func nextAttempt(_ jti: String) -> (Int, Bool) {
                lock.lock()
                defer { lock.unlock() }
                seenJTIs.append(jti)
                return (seenJTIs.count, failForever)
            }
            func reset(failForever: Bool) {
                lock.lock()
                seenJTIs.removeAll()
                self.failForever = failForever
                lock.unlock()
            }
            func count() -> Int {
                lock.lock()
                defer { lock.unlock() }
                return seenJTIs.count
            }
            func jtis() -> [String] {
                lock.lock()
                defer { lock.unlock() }
                return seenJTIs
            }
        }
        let counter = Counter()

        HardeningMockRouter.shared.setHandler { request in
            let url = try XCTUnwrap(request.url)
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            let verified = try DPoP.verifyProof(proof, expectedMethod: "GET", expectedURL: url, expectedAccessToken: "tok-1")
            let (attempt, failForever) = counter.nextAttempt(verified.claims.jti)

            if attempt == 1 || failForever {
                let errBody = try JSONSerialization.data(withJSONObject: [
                    "error": ["code": "use_dpop_nonce", "message": "DPoP nonce required"]
                ])
                let resp = try XCTUnwrap(HTTPURLResponse(
                    url: url,
                    statusCode: 401,
                    httpVersion: "HTTP/1.1",
                    headerFields: [
                        "Content-Type": "application/json",
                        "DPoP-Nonce": "srv-nonce-\(attempt)",
                        "WWW-Authenticate": "DPoP error=\"use_dpop_nonce\""
                    ]
                ))
                return (resp, errBody)
            }

            XCTAssertEqual(verified.claims.nonce, "srv-nonce-1")
            let syncPayload = DeviceSyncResponse(
                serverId: "srv-1",
                serverTime: "2026-12-03T00:00:00Z",
                trustRoot: [],
                apps: []
            )
            let data = try JSONEncoder().encode(syncPayload)
            let resp = try XCTUnwrap(HTTPURLResponse(
                url: url,
                statusCode: 200,
                httpVersion: "HTTP/1.1",
                headerFields: ["Content-Type": "application/json"]
            ))
            return (resp, data)
        }

        let sync = try await client.syncDevice(baseURL: baseURL, key: key, accessToken: "tok-1")
        XCTAssertEqual(sync.serverId, "srv-1")
        XCTAssertEqual(counter.count(), 2)
        XCTAssertEqual(Set(counter.jtis()).count, 2, "Retry must use a fresh jti")

        // When server keeps rejecting with use_dpop_nonce, client must stop after 1 retry (2 requests total).
        counter.reset(failForever: true)
        do {
            _ = try await client.syncDevice(baseURL: baseURL, key: key, accessToken: "tok-1")
            XCTFail("Expected 401 error after one retry")
        } catch APIClientError.httpError(let statusCode, _) {
            XCTAssertEqual(statusCode, 401)
        }
        XCTAssertEqual(counter.count(), 2)
    }

    func testBoundedClockOffsetFromServerDateRecoversWithinFiveMinAndRejectsOverFiveMin() async throws {
        let baseURL = try XCTUnwrap(URL(string: "https://clock.smush.invalid:8443"))
        let key = DeviceKey.ephemeralForTesting()
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [HardeningMockURLProtocol.self]

        let serverNow = Date(timeIntervalSince1970: 1_764_720_000) // Fixed reference time
        let skewedClient = APIClient(
            configuration: config,
            nowProvider: { serverNow.addingTimeInterval(-120) } // 2 minutes behind (<= 5 min)
        )

        HardeningMockRouter.shared.setHandler { request in
            let url = try XCTUnwrap(request.url)
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            let dateHeader = Self.httpDateString(serverNow)

            do {
                _ = try DPoP.verifyProof(
                    proof,
                    expectedMethod: "GET",
                    expectedURL: url,
                    expectedAccessToken: "tok-1",
                    now: serverNow,
                    maxSkew: 60
                )
            } catch {
                let errBody = try JSONSerialization.data(withJSONObject: [
                    "error": ["code": "UNAUTHENTICATED", "message": "iat skew", "retryable": false]
                ])
                let resp = try XCTUnwrap(HTTPURLResponse(
                    url: url,
                    statusCode: 401,
                    httpVersion: "HTTP/1.1",
                    headerFields: ["Content-Type": "application/json", "Date": dateHeader]
                ))
                return (resp, errBody)
            }

            let syncPayload = DeviceSyncResponse(
                serverId: "srv-clock",
                serverTime: "2026-12-03T00:00:00Z",
                trustRoot: [],
                apps: []
            )
            let data = try JSONEncoder().encode(syncPayload)
            let resp = try XCTUnwrap(HTTPURLResponse(
                url: url,
                statusCode: 200,
                httpVersion: "HTTP/1.1",
                headerFields: ["Content-Type": "application/json", "Date": dateHeader]
            ))
            return (resp, data)
        }

        let sync = try await skewedClient.syncDevice(baseURL: baseURL, key: key, accessToken: "tok-1")
        XCTAssertEqual(sync.serverId, "srv-clock")
        XCTAssertEqual(skewedClient.currentClockOffsetSeconds, 120, accuracy: 1.0)

        // Now test > 5 minutes (305s) skew -> must throw clockSkewTooLarge.
        let wildlySkewedClient = APIClient(
            configuration: config,
            nowProvider: { serverNow.addingTimeInterval(-305) }
        )
        do {
            _ = try await wildlySkewedClient.syncDevice(baseURL: baseURL, key: key, accessToken: "tok-1")
            XCTFail("Expected clockSkewTooLarge error for >5min skew")
        } catch APIClientError.clockSkewTooLarge(let offset) {
            XCTAssertEqual(offset, 305)
        }
    }

    // MARK: - NATIVE-009: No Ephemeral Fallback & Safe Keychain Session Replace

    @MainActor
    func testDeviceKeyThrowsWithoutEphemeralFallbackAndSurfacesErrorInUI() async throws {
        let failingKeychain = MockKeychain()
        failingKeychain.forcedCopyStatus = errSecInteractionNotAllowed

        XCTAssertThrowsError(try DeviceKey.loadOrCreate(keychain: failingKeychain)) { err in
            XCTAssertEqual(err as? DeviceKeyError, .keychainError(errSecInteractionNotAllowed))
        }

        let controller = SmushHostController(
            profile: .watch,
            serverStore: ServerStore(inMemoryOnly: true),
            deviceKeyLoader: { try DeviceKey.loadOrCreate(keychain: failingKeychain) }
        )
        XCTAssertNil(controller.deviceKey)
        XCTAssertNotNil(controller.deviceKeyError)
        XCTAssertTrue(controller.pairingStatus.contains("Keychain"))

        controller.serverURLString = "https://smush.local:8443"
        let paired = await controller.performPairing()
        XCTAssertFalse(paired)
        XCTAssertTrue(controller.pairingStatus.contains("Keychain"))
    }

    func testServerStoreUpdatesViaSecItemUpdateAndChecksEveryOSStatus() async throws {
        let keychain = MockKeychain()
        let store = ServerStore(inMemoryOnly: false, keychain: keychain)

        let session1 = ServerSession(
            serverURL: "https://smush.local:8443",
            serverId: "srv-1",
            deviceId: "dev-1",
            accessToken: "tok-1",
            refreshToken: "ref-1"
        )
        try await store.save(session1)
        XCTAssertEqual(keychain.updateCalls, 1)
        XCTAssertEqual(keychain.addCalls, 1)
        XCTAssertEqual(keychain.deleteCalls, 0)

        let session2 = ServerSession(
            serverURL: "https://smush.local:8443",
            serverId: "srv-1",
            deviceId: "dev-1",
            accessToken: "tok-2",
            refreshToken: "ref-2"
        )
        try await store.save(session2)
        XCTAssertEqual(keychain.updateCalls, 2)
        XCTAssertEqual(keychain.addCalls, 1, "Replace must use SecItemUpdate, not delete+add")
        XCTAssertEqual(keychain.deleteCalls, 0)
        let loaded = try await store.load()
        XCTAssertEqual(loaded?.accessToken, "tok-2")

        // When SecItemUpdate fails, old credentials stay intact and error is thrown.
        keychain.forcedUpdateStatus = errSecInteractionNotAllowed
        let session3 = ServerSession(
            serverURL: "https://smush.local:8443",
            serverId: "srv-1",
            deviceId: "dev-1",
            accessToken: "tok-3",
            refreshToken: "ref-3"
        )
        do {
            try await store.save(session3)
            XCTFail("Expected ServerStoreError.keychainError")
        } catch let err as ServerStoreError {
            XCTAssertEqual(err, .keychainError(errSecInteractionNotAllowed))
        }
        keychain.forcedUpdateStatus = nil
        let preserved = try await store.load()
        XCTAssertEqual(preserved?.accessToken, "tok-2")

        // wipeCredentials checks OSStatus too.
        keychain.forcedDeleteStatus = errSecAuthFailed
        do {
            try await store.wipeCredentials()
            XCTFail("Expected ServerStoreError.keychainError on delete failure")
        } catch let err as ServerStoreError {
            XCTAssertEqual(err, .keychainError(errSecAuthFailed))
        }
    }

    // MARK: - Helpers

    private func makeTempDir(_ suffix: String) -> URL {
        FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-hardening-\(suffix)-\(UUID().uuidString)", isDirectory: true)
    }

    private func makeTrustKey(for pub: Curve25519.Signing.PublicKey) -> TrustKey {
        TrustKey(
            keyId: ReleaseVerifier.keyId(for: pub),
            publicKey: pub.rawRepresentation.base64EncodedString(),
            status: "active"
        )
    }

    private func makeSignedRelease(
        appId: String,
        appUuid: String,
        generation: Int,
        entryData: Data,
        requestedCapabilities: [String] = [],
        signer: Curve25519.Signing.PrivateKey
    ) throws -> SignedRelease {
        let entryHash = "sha256:" + entryData.sha256Hex()
        let manifest = ReleaseManifest(
            appId: appId,
            appUuid: appUuid,
            displayName: "Probe",
            generation: generation,
            parentGeneration: generation > 1 ? generation - 1 : nil,
            runtimeRange: ">=1.0.0",
            sdkVersion: "1.0.0",
            targets: ["watchos", "ios"],
            entryKind: "script",
            entryObject: entryHash,
            entryBytes: Int64(entryData.count),
            requestedCapabilities: requestedCapabilities,
            createdAt: "2026-12-03T00:00:00Z"
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let manifestData = try encoder.encode(manifest)
        let sig = try signer.signature(for: manifestData)
        return SignedRelease(
            manifest: String(decoding: manifestData, as: UTF8.self),
            signature: sig.base64EncodedString(),
            keyId: ReleaseVerifier.keyId(for: signer.publicKey),
            alg: "Ed25519"
        )
    }

    private func makeRotationStatement(
        oldKey: Curve25519.Signing.PrivateKey,
        newKey: Curve25519.Signing.PrivateKey,
        notBefore: String
    ) throws -> RotationStatement {
        let payload = RotationPayload(
            type: ReleaseVerifier.rotationStatementType,
            newKeyId: ReleaseVerifier.keyId(for: newKey.publicKey),
            newPublicKey: newKey.publicKey.rawRepresentation.base64EncodedString(),
            previousKeyId: ReleaseVerifier.keyId(for: oldKey.publicKey),
            notBefore: notBefore
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let canonical = try encoder.encode(payload)
        let sig = try oldKey.signature(for: canonical)
        return RotationStatement(statementBytes: canonical, signature: sig.base64EncodedString())
    }

    @MainActor
    private func makePairedController(
        tempRoot: URL,
        trustKey: TrustKey,
        serverBox: SyncServerBox,
        bootTimeout: Duration = .seconds(2),
        nowProvider: @escaping @Sendable () -> Date = { Date() }
    ) async throws -> SmushHostController {
        HardeningMockRouter.shared.setHandler { request in
            let url = try XCTUnwrap(request.url)
            let method = request.httpMethod ?? "GET"
            let path = url.path

            if method == "GET", path == "/api/v1/device/sync" {
                let payload = try XCTUnwrap(serverBox.withLock { $0.payload })
                let data = try JSONEncoder().encode(payload)
                let resp = try XCTUnwrap(HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/json"]))
                return (resp, data)
            }
            if method == "POST", path == "/api/v1/device/ack" {
                let ack = try JSONDecoder().decode(DeviceAckRequest.self, from: Self.readBody(from: request))
                let shouldFail = serverBox.withLock { s -> Bool in
                    s.acks.append(ack)
                    return s.failAckStatuses.contains(ack.status)
                }
                if shouldFail {
                    let errData = try JSONSerialization.data(withJSONObject: [
                        "error": ["code": "UNAVAILABLE", "message": "ack unavailable", "retryable": true]
                    ])
                    let resp = try XCTUnwrap(HTTPURLResponse(url: url, statusCode: 503, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/json"]))
                    return (resp, errData)
                }
                let data = try JSONSerialization.data(withJSONObject: ["status": ack.status.rawValue])
                let resp = try XCTUnwrap(HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/json"]))
                return (resp, data)
            }
            if method == "GET", path.hasPrefix("/api/v1/objects/") {
                let rawHash = String(path.dropFirst("/api/v1/objects/".count))
                let hash = rawHash.removingPercentEncoding ?? rawHash
                serverBox.withLock { $0.objectFetches.append(hash) }
                if let obj = serverBox.withLock({ $0.objects[hash] }) {
                    let resp = try XCTUnwrap(HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/octet-stream"]))
                    return (resp, obj)
                }
            }
            let data = try JSONSerialization.data(withJSONObject: ["error": ["code": "NOT_FOUND", "message": "not found", "retryable": false]])
            let resp = try XCTUnwrap(HTTPURLResponse(url: url, statusCode: 404, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/json"]))
            return (resp, data)
        }

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [HardeningMockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        let serverStore = ServerStore(inMemoryOnly: true)
        try await serverStore.save(
            ServerSession(
                serverURL: "https://mock.smush.invalid:8443",
                serverId: "srv-1",
                deviceId: "dev-1",
                accessToken: "smush_dat_1",
                refreshToken: "smush_drt_1",
                trustKeys: [trustKey]
            )
        )
        let releaseCache = ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true))
        let broker = CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch, nowProvider: nowProvider)
        return SmushHostController(
            profile: .watch,
            broker: broker,
            releaseCache: releaseCache,
            serverStore: serverStore,
            apiClient: apiClient,
            deviceKey: DeviceKey.ephemeralForTesting(),
            bootTimeout: bootTimeout
        )
    }

    private func storageProbeGuestJS() -> String {
        """
        (function () {
          var instanceId = "probe-inst";
          var revision = 0;
          var reqSeq = 0;
          var statusText = "ready";

          function commit() {
            revision += 1;
            __smushHost.post(JSON.stringify({
              type: "ui.commit",
              protocol: 1,
              instanceId: instanceId,
              revision: revision,
              root: {
                id: "screen-1",
                type: "Screen",
                props: { title: "Probe" },
                children: [
                  {
                    id: "stack-1",
                    type: "VStack",
                    props: { spacing: 4 },
                    children: [
                      { id: "status-label", type: "Text", props: { text: statusText }, children: [] },
                      { id: "probe-btn", type: "Button", props: { label: "Probe", onPress: "h1" }, children: [] }
                    ]
                  }
                ]
              }
            }));
          }

          globalThis.__smushGuest = {
            start: function () {
              __smushHost.post(JSON.stringify({ type: "ready", entryKind: "script" }));
              commit();
            },
            receive: function (json) {
              var msg = JSON.parse(json);
              if (msg.type === "ui.event" && msg.handlerId === "h1") {
                reqSeq += 1;
                __smushHost.post(JSON.stringify({
                  type: "bridge.request",
                  v: 1,
                  requestId: "req-" + reqSeq,
                  method: "storage.set",
                  methodVersion: 1,
                  args: { key: "probe_key", value: "val" }
                }));
              } else if (msg.type === "bridge.response") {
                statusText = msg.ok ? "ok" : ("err:" + (msg.error && msg.error.code ? msg.error.code : "UNKNOWN"));
                commit();
              }
            }
          };
        })();
        """
    }

    @MainActor
    private func dispatchProbeTap(instance: AppInstance, tree: UiTree) {
        instance.dispatch(
            UiEvent(
                instanceId: tree.instanceId,
                revision: tree.revision,
                nodeId: "probe-btn",
                eventType: .press,
                handlerId: "h1"
            )
        )
    }

    @MainActor
    private func waitForText(instance: AppInstance, matching predicate: (String) -> Bool) async throws -> UiTree {
        let deadline = Date().addingTimeInterval(3)
        while Date() < deadline {
            if let tree = instance.tree,
               let text = tree.root.children.first?.children.first?.props["text"]?.stringValue,
               predicate(text) {
                return tree
            }
            try await Task.sleep(for: .milliseconds(25))
        }
        let actual = instance.tree?.root.children.first?.children.first?.props["text"]?.stringValue ?? "<nil>"
        XCTFail("Timed out waiting for expected UiTree text (last seen: \(actual))")
        throw CancellationError()
    }

    private func makeSelfSignedTestCertificate(key: P256.Signing.PrivateKey, serial: UInt8) throws -> SecCertificate {
        let sigAlg = Data([0x30, 0x0A, 0x06, 0x08, 0x2A, 0x86, 0x48, 0xCE, 0x3D, 0x04, 0x03, 0x02])
        let version = Data([0xA0, 0x03, 0x02, 0x01, 0x02])
        let serialDER = Data([0x02, 0x01, serial])
        let cnName = Data([0x30, 0x0F, 0x31, 0x0D, 0x30, 0x0B, 0x06, 0x03, 0x55, 0x04, 0x03, 0x0C, 0x04, 0x74, 0x65, 0x73, 0x74])
        let validity = Data([
            0x30, 0x1E,
            0x17, 0x0D, 0x32, 0x36, 0x30, 0x31, 0x30, 0x31, 0x30, 0x30, 0x30, 0x30, 0x30, 0x30, 0x5A,
            0x17, 0x0D, 0x33, 0x36, 0x30, 0x31, 0x30, 0x31, 0x30, 0x30, 0x30, 0x30, 0x30, 0x30, 0x5A
        ])
        let spkiPrefix = Data([
            0x30, 0x59, 0x30, 0x13, 0x06, 0x07, 0x2A, 0x86, 0x48, 0xCE, 0x3D, 0x02, 0x01,
            0x06, 0x08, 0x2A, 0x86, 0x48, 0xCE, 0x3D, 0x03, 0x01, 0x07, 0x03, 0x42, 0x00
        ])
        let spki = spkiPrefix + key.publicKey.x963Representation

        var tbsBody = Data()
        tbsBody.append(version)
        tbsBody.append(serialDER)
        tbsBody.append(sigAlg)
        tbsBody.append(cnName)
        tbsBody.append(validity)
        tbsBody.append(cnName)
        tbsBody.append(spki)
        let tbs = derTLV(tag: 0x30, content: tbsBody)

        let sigDER = try key.signature(for: tbs).derRepresentation
        var sigBits = Data([0x00])
        sigBits.append(sigDER)
        let sigBitString = derTLV(tag: 0x03, content: sigBits)

        var certBody = Data()
        certBody.append(tbs)
        certBody.append(sigAlg)
        certBody.append(sigBitString)
        let certDER = derTLV(tag: 0x30, content: certBody)

        guard let cert = SecCertificateCreateWithData(nil, certDER as CFData) else {
            throw NSError(domain: "SecurityHardeningTests", code: 1, userInfo: [NSLocalizedDescriptionKey: "Failed to build SecCertificate"])
        }
        return cert
    }

    private func makeSecTrust(certificate: SecCertificate, host: String) throws -> SecTrust {
        let policy = SecPolicyCreateSSL(true, host as CFString)
        var trust: SecTrust?
        let status = SecTrustCreateWithCertificates([certificate] as CFArray, policy, &trust)
        guard status == errSecSuccess, let created = trust else {
            throw NSError(domain: "SecurityHardeningTests", code: Int(status), userInfo: [NSLocalizedDescriptionKey: "SecTrustCreateWithCertificates failed"])
        }
        return created
    }

    private func derTLV(tag: UInt8, content: Data) -> Data {
        var out = Data([tag])
        let count = content.count
        if count < 0x80 {
            out.append(UInt8(count))
        } else if count <= 0xFF {
            out.append(0x81)
            out.append(UInt8(count))
        } else {
            out.append(0x82)
            out.append(UInt8((count >> 8) & 0xFF))
            out.append(UInt8(count & 0xFF))
        }
        out.append(content)
        return out
    }

    private static func httpDateString(_ date: Date) -> String {
        let fmt = DateFormatter()
        fmt.locale = Locale(identifier: "en_US_POSIX")
        fmt.timeZone = TimeZone(secondsFromGMT: 0)
        fmt.dateFormat = "EEE, dd MMM yyyy HH:mm:ss 'GMT'"
        return fmt.string(from: date)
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
}
