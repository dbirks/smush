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

final class RealServerReplayTests: XCTestCase {
    private struct Descriptor: Decodable {
        let baseURL: String
        let pairingCode: String
        let appId: String
        let appUuid: String
        let adminToken: String
        let certificate: String
    }
    private struct Deployment: Decodable { let sequence: Int }
    private struct JobList: Decodable {
        struct Job: Decodable { let type: String }
        let items: [Job]
    }

    func testPersistedOutboxReplaysAgainstRealServer() async throws {
        guard let path = ProcessInfo.processInfo.environment["SMUSH_TESTSERVER_DESCRIPTOR"]?
            .trimmingCharacters(in: .whitespacesAndNewlines), !path.isEmpty else {
            throw XCTSkip("SMUSH_TESTSERVER_DESCRIPTOR is unset; pass TEST_RUNNER_SMUSH_TESTSERVER_DESCRIPTOR to xcodebuild")
        }
        let data = try Data(contentsOf: URL(fileURLWithPath: path))
        let desc = try JSONDecoder().decode(Descriptor.self, from: data)
        let pairingCode = try PairingQR.parse(desc.pairingCode)
        let baseURL = pairingCode.url
        XCTAssertEqual(baseURL.absoluteString, desc.baseURL)
        let pem = desc.certificate
            .replacingOccurrences(of: "-----BEGIN CERTIFICATE-----", with: "")
            .replacingOccurrences(of: "-----END CERTIFICATE-----", with: "")
        let certificate = try XCTUnwrap(Data(base64Encoded: pem, options: .ignoreUnknownCharacters))
        let session = URLSession(configuration: .ephemeral, delegate: ReplayServerTrust(certificate: certificate), delegateQueue: nil)
        defer { session.invalidateAndCancel() }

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

        let client = APIClient()
        try client.pinServerSPKI(pairingCode.spkiPin, for: baseURL)
        let key = DeviceKey.ephemeralForTesting()
        let enrollment = try await client.startEnrollment(baseURL: baseURL, key: key, label: "replay test", platform: "ios")
        let approval = try JSONSerialization.data(withJSONObject: ["phrase": enrollment.userPhrase])
        _ = try await admin("POST", "/admin/enrollments/approve-phrase", body: approval)
        let result = try await client.pollEnrollment(baseURL: baseURL, key: key, deviceCode: enrollment.deviceCode)
        guard case .approved(let device) = result else {
            XCTFail("Expected approved enrollment, got \(result)")
            return
        }
        let deploymentBody = try JSONSerialization.data(withJSONObject: ["deviceId": device.deviceId, "generation": 1])
        let deploymentData = try await admin("POST", "/apps/\(desc.appUuid)/deployments", body: deploymentBody)
        let deployment = try JSONDecoder().decode(Deployment.self, from: deploymentData)
        for status in [DeviceAckStatus.downloading, .activating, .healthy] {
            try await client.ackDevice(baseURL: baseURL, key: key, accessToken: device.accessToken,
                ack: DeviceAckRequest(appUuid: desc.appUuid, sequence: deployment.sequence, status: status,
                    observedGeneration: status == .healthy ? 1 : nil))
        }

        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("smush-real-replay-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }
        let dbURL = dir.appendingPathComponent("outbox.sqlite")
        let pairing = OutboxPairing(serverId: baseURL.absoluteString, deviceId: device.deviceId)
        let clock = ReplayClock()
        let store = try SQLiteOutboxStore(dbURL: dbURL)
        defer { store.close() }
        let box = Outbox(store: store, nowMs: { clock.now() }, jitter: { 1.0 })
        let item = try await box.enqueue(appId: desc.appId, appUuid: desc.appUuid, pairing: pairing, generation: 1,
            operation: "jobs.submit", payload: #"{"type":"research","input":{"text":"fake"}}"#,
            idempotencyKey: "fake-replay-key-001")
        let first = try await box.flush(pairing: pairing, generation: { _ in 1 }, allowed: { _, _ in true }) { item in
            try await OutboxReplayHTTP.send(item: item, baseURL: baseURL, accessToken: device.accessToken, deviceKey: key, apiClient: client)
            throw URLError(.networkConnectionLost)
        }
        XCTAssertEqual(first.attempted, 1)
        XCTAssertEqual(first.failed, 1)
        store.close()
        let reopenedStore = try SQLiteOutboxStore(dbURL: dbURL)
        defer { reopenedStore.close() }
        let reopened = Outbox(store: reopenedStore, nowMs: { clock.now() }, jitter: { 1.0 })
        let persisted = try await reopened.items(appId: desc.appId)
        XCTAssertEqual(persisted.count, 1)
        XCTAssertEqual(persisted.first?.id, item.id)
        XCTAssertEqual(persisted.first?.status, .pending)
        XCTAssertEqual(persisted.first?.idempotencyKey, "fake-replay-key-001")
        clock.set((try XCTUnwrap(persisted.first)).nextAttemptAtMs + 1)
        let second = try await reopened.flush(pairing: pairing, generation: { _ in 1 }, allowed: { _, _ in true }) { item in
            try await OutboxReplayHTTP.send(item: item, baseURL: baseURL, accessToken: device.accessToken, deviceKey: key, apiClient: client)
        }
        XCTAssertEqual(second.attempted, 1)
        XCTAssertEqual(second.delivered, 1)
        let settled = try await reopened.items(appId: desc.appId)
        XCTAssertEqual(settled.first?.status, .sent)
        let jobsData = try await admin("GET", "/apps/\(desc.appUuid)/jobs")
        let jobs = try JSONDecoder().decode(JobList.self, from: jobsData)
        XCTAssertEqual(jobs.items.count, 1)
        XCTAssertEqual(jobs.items.first?.type, "research")
    }
}
