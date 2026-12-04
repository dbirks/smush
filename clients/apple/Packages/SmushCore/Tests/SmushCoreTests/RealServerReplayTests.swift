import Foundation
import Security
import XCTest
@testable import SmushCore

private final class ReplayServerTrust: NSObject, URLSessionDelegate, @unchecked Sendable {
    private let certificate: Data

    init(certificate: Data) { self.certificate = certificate }

    func urlSession(
        _ session: URLSession,
        didReceive challenge: URLAuthenticationChallenge,
        completionHandler: @escaping @Sendable (URLSession.AuthChallengeDisposition, URLCredential?) -> Void
    ) {
        guard challenge.protectionSpace.authenticationMethod == NSURLAuthenticationMethodServerTrust,
              let trust = challenge.protectionSpace.serverTrust,
              let chain = SecTrustCopyCertificateChain(trust) as? [SecCertificate],
              let leaf = chain.first,
              SecCertificateCopyData(leaf) as Data == certificate else {
            completionHandler(.cancelAuthenticationChallenge, nil)
            return
        }
        completionHandler(.useCredential, URLCredential(trust: trust))
    }
}

private final class ReplayClock: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Int64 = 10_000
    func now() -> Int64 { lock.withLock { value } }
    func set(_ newValue: Int64) { lock.withLock { value = newValue } }
}

/// Shared descriptor state plus a fresh enrolled, deployed, healthy device.
private final class ReplayEnv: @unchecked Sendable {
    let desc: RealServerReplayTests.Descriptor
    let baseURL: URL
    let session: URLSession
    let apiClient: APIClient
    let deviceKey: DeviceKey
    let deviceId: String
    let accessToken: String

    init(
        desc: RealServerReplayTests.Descriptor,
        baseURL: URL,
        session: URLSession,
        apiClient: APIClient,
        deviceKey: DeviceKey,
        deviceId: String,
        accessToken: String
    ) {
        self.desc = desc
        self.baseURL = baseURL
        self.session = session
        self.apiClient = apiClient
        self.deviceKey = deviceKey
        self.deviceId = deviceId
        self.accessToken = accessToken
    }

    func admin(_ method: String, _ path: String, body: Data? = nil) async throws -> Data {
        let url = try XCTUnwrap(URL(string: baseURL.absoluteString + "/api/v1" + path))
        var request = URLRequest(url: url)
        request.httpMethod = method
        request.setValue("Bearer \(desc.adminToken)", forHTTPHeaderField: "Authorization")
        if let body {
            request.httpBody = body
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        let (responseData, response) = try await session.data(for: request)
        let http = try XCTUnwrap(response as? HTTPURLResponse)
        guard (200...299).contains(http.statusCode) else {
            throw NSError(domain: "ReplayAdmin", code: http.statusCode, userInfo: [NSLocalizedDescriptionKey: String(decoding: responseData, as: UTF8.self)])
        }
        return responseData
    }

    /// Upstream hit counters seeded by scripts/testserver (GET /__testserver/counters).
    func counter(_ key: String) async throws -> Int {
        let url = try XCTUnwrap(URL(string: baseURL.absoluteString + "/__testserver/counters"))
        let (data, response) = try await session.data(for: URLRequest(url: url))
        let http = try XCTUnwrap(response as? HTTPURLResponse)
        guard (200...299).contains(http.statusCode) else {
            throw NSError(domain: "ReplayCounters", code: http.statusCode, userInfo: [NSLocalizedDescriptionKey: String(decoding: data, as: UTF8.self)])
        }
        struct Counters: Decodable {
            let total: Int
            let paths: [String: Int]
        }
        return try JSONDecoder().decode(Counters.self, from: data).paths[key] ?? 0
    }

    func close() { session.invalidateAndCancel() }
}

private func makeReplayEnv() async throws -> ReplayEnv {
    guard let path = ProcessInfo.processInfo.environment["SMUSH_TESTSERVER_DESCRIPTOR"]?
        .trimmingCharacters(in: .whitespacesAndNewlines), !path.isEmpty else {
        throw XCTSkip("SMUSH_TESTSERVER_DESCRIPTOR is unset; pass TEST_RUNNER_SMUSH_TESTSERVER_DESCRIPTOR to xcodebuild")
    }
    let data = try Data(contentsOf: URL(fileURLWithPath: path))
    let desc = try JSONDecoder().decode(RealServerReplayTests.Descriptor.self, from: data)
    let pairingCode = try PairingQR.parse(desc.pairingCode)
    let baseURL = pairingCode.url
    XCTAssertEqual(baseURL.absoluteString, desc.baseURL)
    let pem = desc.certificate
        .replacingOccurrences(of: "-----BEGIN CERTIFICATE-----", with: "")
        .replacingOccurrences(of: "-----END CERTIFICATE-----", with: "")
    let certificate = try XCTUnwrap(Data(base64Encoded: pem, options: .ignoreUnknownCharacters))
    let session = URLSession(configuration: .ephemeral, delegate: ReplayServerTrust(certificate: certificate), delegateQueue: nil)
    func admin(_ method: String, _ path: String, body: Data? = nil) async throws -> Data {
        let url = try XCTUnwrap(URL(string: baseURL.absoluteString + "/api/v1" + path))
        var request = URLRequest(url: url)
        request.httpMethod = method
        request.setValue("Bearer \(desc.adminToken)", forHTTPHeaderField: "Authorization")
        if let body {
            request.httpBody = body
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        let (responseData, response) = try await session.data(for: request)
        let http = try XCTUnwrap(response as? HTTPURLResponse)
        guard (200...299).contains(http.statusCode) else {
            throw NSError(domain: "ReplayAdmin", code: http.statusCode, userInfo: [NSLocalizedDescriptionKey: String(decoding: responseData, as: UTF8.self)])
        }
        return responseData
    }
    do {
        let client = APIClient()
        try client.pinServerSPKI(pairingCode.spkiPin, for: baseURL)
        let key = DeviceKey.ephemeralForTesting()
        let enrollment = try await client.startEnrollment(baseURL: baseURL, key: key, label: "replay test", platform: "ios")
        let approval = try JSONSerialization.data(withJSONObject: ["phrase": enrollment.userPhrase])
        _ = try await admin("POST", "/admin/enrollments/approve-phrase", body: approval)
        let result = try await client.pollEnrollment(baseURL: baseURL, key: key, deviceCode: enrollment.deviceCode)
        guard case .approved(let device) = result else {
            session.invalidateAndCancel()
            XCTFail("Expected approved enrollment, got \(result)")
            throw NSError(domain: "ReplayEnv", code: 1)
        }
        let deploymentBody = try JSONSerialization.data(withJSONObject: ["deviceId": device.deviceId, "generation": 1])
        let deploymentData = try await admin("POST", "/apps/\(desc.appUuid)/deployments", body: deploymentBody)
        struct Deployment: Decodable { let sequence: Int }
        let deployment = try JSONDecoder().decode(Deployment.self, from: deploymentData)
        for status in [DeviceAckStatus.downloading, .activating, .healthy] {
            try await client.ackDevice(baseURL: baseURL, key: key, accessToken: device.accessToken,
                ack: DeviceAckRequest(appUuid: desc.appUuid, sequence: deployment.sequence, status: status,
                    observedGeneration: status == .healthy ? 1 : nil))
        }
        return ReplayEnv(desc: desc, baseURL: baseURL, session: session, apiClient: client, deviceKey: key,
            deviceId: device.deviceId, accessToken: device.accessToken)
    } catch {
        session.invalidateAndCancel()
        throw error
    }
}

final class RealServerReplayTests: XCTestCase {
    struct Descriptor: Decodable {
        let baseURL: String
        let pairingCode: String
        let appId: String
        let appUuid: String
        let adminToken: String
        let certificate: String
        let providerAlias: String
        let connectionAlias: String
    }

    private func sendLost(_ box: Outbox, env: ReplayEnv, pairing: OutboxPairing) async throws -> OutboxFlushReport {
        try await box.flush(pairing: pairing, generation: { _ in 1 }, allowed: { _, _ in true }) { item in
            do {
                try await OutboxReplayHTTP.send(item: item, appUuid: env.desc.appUuid, baseURL: env.baseURL,
                    accessToken: env.accessToken, deviceKey: env.deviceKey, apiClient: env.apiClient)
            } catch {
                XCTFail("First request did not succeed before simulated response loss: \(error)")
                throw error
            }
            throw URLError(.networkConnectionLost)
        }
    }

    private func sendDelivered(_ box: Outbox, env: ReplayEnv, pairing: OutboxPairing) async throws -> OutboxFlushReport {
        try await box.flush(pairing: pairing, generation: { _ in 1 }, allowed: { _, _ in true }) { item in
            try await OutboxReplayHTTP.send(item: item, appUuid: env.desc.appUuid, baseURL: env.baseURL,
                accessToken: env.accessToken, deviceKey: env.deviceKey, apiClient: env.apiClient)
        }
    }

    private func advancePastBackoff(_ box: Outbox, clock: ReplayClock, appId: String) async throws {
        let item = try await box.items(appId: appId).first
        clock.set((try XCTUnwrap(item)).nextAttemptAtMs + 1)
    }

    private func assertChangedBodyConflict(
        env: ReplayEnv, pairing: OutboxPairing, dir: URL, operation: String, payload: String, key: String
    ) async throws {
        let store = try SQLiteOutboxStore(dbURL: dir.appendingPathComponent("conflict.sqlite"))
        defer { store.close() }
        let box = Outbox(store: store)
        try await box.enqueue(appId: env.desc.appId, appUuid: env.desc.appUuid, pairing: pairing, generation: 1,
            operation: operation, payload: payload, idempotencyKey: key)
        let report = try await box.flush(pairing: pairing, generation: { _ in 1 }, allowed: { _, _ in true }) { item in
            do {
                try await OutboxReplayHTTP.send(item: item, appUuid: env.desc.appUuid, baseURL: env.baseURL,
                    accessToken: env.accessToken, deviceKey: env.deviceKey, apiClient: env.apiClient)
                XCTFail("Expected HTTP 409")
            } catch let error as APIClientError {
                guard case .httpError(let status, let problem) = error else {
                    XCTFail("Expected HTTP error: \(error)")
                    throw error
                }
                XCTAssertEqual(status, 409)
                XCTAssertEqual(problem?.code, .CONFLICT)
                throw error
            }
        }
        XCTAssertEqual(report.attempted, 1)
        XCTAssertEqual(report.delivered, 0)
        XCTAssertEqual(report.failed, 1)
        let items = try await box.items(appId: env.desc.appId)
        XCTAssertEqual(items.first?.status, .failed)
        XCTAssertEqual(items.first?.lastError, "CONFLICT")
    }

    func testPersistedOutboxReplaysAgainstRealServer() async throws {
        let env = try await makeReplayEnv()
        defer { env.close() }
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("smush-real-replay-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }
        let dbURL = dir.appendingPathComponent("outbox.sqlite")
        let pairing = OutboxPairing(serverId: env.baseURL.absoluteString, deviceId: env.deviceId)
        let clock = ReplayClock()
        let store = try SQLiteOutboxStore(dbURL: dbURL)
        defer { store.close() }
        let box = Outbox(store: store, nowMs: { clock.now() }, jitter: { 1.0 })
        let item = try await box.enqueue(appId: env.desc.appId, appUuid: env.desc.appUuid, pairing: pairing, generation: 1,
            operation: "jobs.submit", payload: #"{"type":"research","input":{"text":"fake"}}"#,
            idempotencyKey: "fake-replay-key-001")
        let first = try await sendLost(box, env: env, pairing: pairing)
        XCTAssertEqual(first.attempted, 1)
        XCTAssertEqual(first.failed, 1)
        store.close()
        let reopenedStore = try SQLiteOutboxStore(dbURL: dbURL)
        defer { reopenedStore.close() }
        let reopened = Outbox(store: reopenedStore, nowMs: { clock.now() }, jitter: { 1.0 })
        let persisted = try await reopened.items(appId: env.desc.appId)
        XCTAssertEqual(persisted.count, 1)
        XCTAssertEqual(persisted.first?.id, item.id)
        XCTAssertEqual(persisted.first?.status, .pending)
        XCTAssertEqual(persisted.first?.idempotencyKey, "fake-replay-key-001")
        try await advancePastBackoff(reopened, clock: clock, appId: env.desc.appId)
        let second = try await sendDelivered(reopened, env: env, pairing: pairing)
        XCTAssertEqual(second.attempted, 1)
        XCTAssertEqual(second.delivered, 1)
        let settled = try await reopened.items(appId: env.desc.appId)
        XCTAssertEqual(settled.first?.status, .sent)
        try await assertChangedBodyConflict(env: env, pairing: pairing, dir: dir, operation: "jobs.submit",
            payload: #"{"type":"research","input":{"text":"changed"}}"#, key: "fake-replay-key-001")
        let jobsData = try await env.admin("GET", "/apps/\(env.desc.appUuid)/jobs")
        let jobs = try JSONDecoder().decode(JobList.self, from: jobsData)
        XCTAssertEqual(jobs.items.count, 1)
        XCTAssertEqual(jobs.items.first?.type, "research")
    }

    func testConnectionsRequestReplaysWithoutDuplicateEffect() async throws {
        let env = try await makeReplayEnv()
        defer { env.close() }
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("smush-real-replay-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }
        let dbURL = dir.appendingPathComponent("outbox.sqlite")
        let pairing = OutboxPairing(serverId: env.baseURL.absoluteString, deviceId: env.deviceId)
        let clock = ReplayClock()
        let store = try SQLiteOutboxStore(dbURL: dbURL)
        defer { store.close() }
        let box = Outbox(store: store, nowMs: { clock.now() }, jitter: { 1.0 })
        let payload = """
        {"alias":"\(env.desc.connectionAlias)","method":"POST","path":"/api/echo","body":{"text":"fake"}}
        """
        try await box.enqueue(appId: env.desc.appId, appUuid: env.desc.appUuid, pairing: pairing, generation: 1,
            operation: "connections.request", payload: payload, idempotencyKey: "fake-rr11-conn-0001")
        let before = try await env.counter("POST /api/echo")
        let first = try await sendLost(box, env: env, pairing: pairing)
        XCTAssertEqual(first.attempted, 1)
        XCTAssertEqual(first.failed, 1)
        try await advancePastBackoff(box, clock: clock, appId: env.desc.appId)
        let second = try await sendDelivered(box, env: env, pairing: pairing)
        XCTAssertEqual(second.attempted, 1)
        XCTAssertEqual(second.delivered, 1)
        let settled = try await box.items(appId: env.desc.appId)
        XCTAssertEqual(settled.first?.status, .sent)
        try await assertChangedBodyConflict(env: env, pairing: pairing, dir: dir, operation: "connections.request",
            payload: payload.replacingOccurrences(of: "fake", with: "changed"), key: "fake-rr11-conn-0001")
        // Without the Idempotency-Key the device route would answer 400, so delivery proves the
        // key was sent; the upstream gained exactly one hit across both attempts, so the
        // lost-response retry was answered from the idempotency receipt, not re-executed.
        let after = try await env.counter("POST /api/echo")
        XCTAssertEqual(after, before + 1)
    }

    func testAiChatReplaysWithAppQuery() async throws {
        let env = try await makeReplayEnv()
        defer { env.close() }
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("smush-real-replay-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }
        let dbURL = dir.appendingPathComponent("outbox.sqlite")
        let pairing = OutboxPairing(serverId: env.baseURL.absoluteString, deviceId: env.deviceId)
        let clock = ReplayClock()
        let store = try SQLiteOutboxStore(dbURL: dbURL)
        defer { store.close() }
        let box = Outbox(store: store, nowMs: { clock.now() }, jitter: { 1.0 })
        let payload = """
        {"provider":"\(env.desc.providerAlias)","messages":[{"role":"user","content":"fake"}]}
        """
        try await box.enqueue(appId: env.desc.appId, appUuid: env.desc.appUuid, pairing: pairing, generation: 1,
            operation: "ai.chat", payload: payload, idempotencyKey: "fake-rr11-ai-0001")
        let first = try await sendLost(box, env: env, pairing: pairing)
        XCTAssertEqual(first.attempted, 1)
        XCTAssertEqual(first.failed, 1)
        try await advancePastBackoff(box, clock: clock, appId: env.desc.appId)
        let second = try await sendDelivered(box, env: env, pairing: pairing)
        XCTAssertEqual(second.attempted, 1)
        XCTAssertEqual(second.delivered, 1)
        let settled = try await box.items(appId: env.desc.appId)
        XCTAssertEqual(settled.first?.status, .sent)
        try await assertChangedBodyConflict(env: env, pairing: pairing, dir: dir, operation: "ai.chat",
            payload: payload.replacingOccurrences(of: "fake", with: "changed"), key: "fake-rr11-ai-0001")
        // The chat route requires ?app= (400 without it) and authorizes it against the device's
        // deployment, so a delivered retry proves ?app=<appUuid> and the Idempotency-Key were sent
        // and the second attempt replayed the stored receipt (the fake driver has no side effect).
    }

    func testBackendRequestReplaysWithoutDuplicateEffect() async throws {
        let env = try await makeReplayEnv()
        defer { env.close() }
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("smush-real-replay-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }
        let dbURL = dir.appendingPathComponent("outbox.sqlite")
        let pairing = OutboxPairing(serverId: env.baseURL.absoluteString, deviceId: env.deviceId)
        let clock = ReplayClock()
        let store = try SQLiteOutboxStore(dbURL: dbURL)
        defer { store.close() }
        let box = Outbox(store: store, nowMs: { clock.now() }, jitter: { 1.0 })
        // Warm the wasm-js backend (the first execution compiles the module, which can exceed the device
        // request timeout on a slow CI runner) and take the invocation counter as a baseline.
        let baseline = try await backendCount(env, text: "warm-up")
        let payload = """
        {"method":"POST","path":"/echo","body":{"text":"fake"}}
        """
        try await box.enqueue(appId: env.desc.appId, appUuid: env.desc.appUuid, pairing: pairing, generation: 1,
            operation: "backend.request", payload: payload, idempotencyKey: "fake-rr11-be-0001")
        let first = try await sendLost(box, env: env, pairing: pairing)
        XCTAssertEqual(first.attempted, 1)
        XCTAssertEqual(first.failed, 1)
        try await advancePastBackoff(box, clock: clock, appId: env.desc.appId)
        let second = try await sendDelivered(box, env: env, pairing: pairing)
        XCTAssertEqual(second.attempted, 1)
        XCTAssertEqual(second.delivered, 1)
        let settled = try await box.items(appId: env.desc.appId)
        XCTAssertEqual(settled.first?.status, .sent)
        try await assertChangedBodyConflict(env: env, pairing: pairing, dir: dir, operation: "backend.request",
            payload: payload.replacingOccurrences(of: "fake", with: "changed"), key: "fake-rr11-be-0001")
        // The seeded handle route counts invocations in the app DB. A fresh admin call re-runs it,
        // so baseline + 2 means the device effect happened exactly once (the lost-response retry was
        // answered from the idempotency receipt, not re-executed).
        let after = try await backendCount(env, text: "probe")
        XCTAssertEqual(after, baseline + 2, "expected backend counter baseline+2")
    }

    /// Runs the seeded backend route once through the admin API and returns its invocation counter.
    private func backendCount(_ env: ReplayEnv, text: String) async throws -> Int {
        let body = try JSONSerialization.data(withJSONObject: ["text": text])
        let data = try await env.admin("POST", "/apps/\(env.desc.appUuid)/backend/echo", body: body)
        let object = try JSONSerialization.jsonObject(with: data) as? [String: Any]
        let inner = object?["body"] as? [String: Any]
        guard let count = (inner?["count"] as? NSNumber)?.intValue else {
            XCTFail("backend response has no count: \(String(decoding: data, as: UTF8.self))")
            return -1
        }
        return count
    }
}

private struct JobList: Decodable {
    struct Job: Decodable { let type: String }
    let items: [Job]
}
