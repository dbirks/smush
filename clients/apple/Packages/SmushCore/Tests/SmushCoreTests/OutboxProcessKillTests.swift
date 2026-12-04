import Darwin
import Foundation
import Security
import XCTest
@testable import SmushCore

// Simulator test hosts can lack Keychain entitlements. Keep the software key in
// the shared kill-test directory so the restarted process uses the same identity.
private struct FileKeychainAccess: KeychainAccessing {
    let directory: URL

    private func itemURL(_ attributes: [String: Any]) -> URL? {
        guard let service = attributes[kSecAttrService as String] as? String,
              let account = attributes[kSecAttrAccount as String] as? String else { return nil }
        let name = Data("\(service):\(account)".utf8).map { String(format: "%02x", $0) }.joined()
        return directory.appendingPathComponent("keychain-\(name)")
    }

    func copyMatching(_ query: [String: Any]) -> (status: OSStatus, item: AnyObject?) {
        guard let url = itemURL(query) else { return (errSecParam, nil) }
        guard FileManager.default.fileExists(atPath: url.path) else { return (errSecItemNotFound, nil) }
        guard let data = try? Data(contentsOf: url) else { return (errSecIO, nil) }
        return (errSecSuccess, data as AnyObject)
    }

    func add(_ attributes: [String: Any]) -> OSStatus {
        guard let url = itemURL(attributes), let data = attributes[kSecValueData as String] as? Data else {
            return errSecParam
        }
        guard !FileManager.default.fileExists(atPath: url.path) else { return errSecDuplicateItem }
        do {
            try data.write(to: url, options: .atomic)
            return errSecSuccess
        } catch { return errSecIO }
    }

    func update(_ query: [String: Any], attributesToUpdate: [String: Any]) -> OSStatus {
        guard let url = itemURL(query), let data = attributesToUpdate[kSecValueData as String] as? Data else {
            return errSecParam
        }
        guard FileManager.default.fileExists(atPath: url.path) else { return errSecItemNotFound }
        do {
            try data.write(to: url, options: .atomic)
            return errSecSuccess
        } catch { return errSecIO }
    }

    func delete(_ query: [String: Any]) -> OSStatus {
        guard let url = itemURL(query) else { return errSecParam }
        guard FileManager.default.fileExists(atPath: url.path) else { return errSecItemNotFound }
        do {
            try FileManager.default.removeItem(at: url)
            return errSecSuccess
        } catch { return errSecIO }
    }
}

private final class KillServerTrust: NSObject, URLSessionDelegate, @unchecked Sendable {
    let certificate: Data
    init(_ certificate: Data) { self.certificate = certificate }
    func urlSession(_ session: URLSession, didReceive challenge: URLAuthenticationChallenge,
                    completionHandler: @escaping @Sendable (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        guard challenge.protectionSpace.authenticationMethod == NSURLAuthenticationMethodServerTrust,
              let trust = challenge.protectionSpace.serverTrust,
              let chain = SecTrustCopyCertificateChain(trust) as? [SecCertificate],
              let leaf = chain.first, SecCertificateCopyData(leaf) as Data == certificate else {
            completionHandler(.cancelAuthenticationChallenge, nil)
            return
        }
        completionHandler(.useCredential, URLCredential(trust: trust))
    }
}

private struct KillState: Codable {
    let deviceId: String
    let accessToken: String
    let keyTag: String
    let keyThumbprint: String
    let itemId: String
    let baseline: Int
}

private struct KillJobs: Decodable {
    struct Job: Decodable { let id: String }
    let items: [Job]
}

private final class KillEnv: @unchecked Sendable {
    let desc: RealServerReplayTests.Descriptor
    let baseURL: URL
    let client: APIClient
    let session: URLSession

    init() throws {
        guard let path = ProcessInfo.processInfo.environment["SMUSH_TESTSERVER_DESCRIPTOR"], !path.isEmpty else {
            throw XCTSkip("SMUSH_TESTSERVER_DESCRIPTOR is unset")
        }
        desc = try JSONDecoder().decode(RealServerReplayTests.Descriptor.self, from: Data(contentsOf: URL(fileURLWithPath: path)))
        let pairing = try PairingQR.parse(desc.pairingCode)
        baseURL = pairing.url
        client = APIClient()
        try client.pinServerSPKI(pairing.spkiPin, for: baseURL)
        let pem = desc.certificate.replacingOccurrences(of: "-----BEGIN CERTIFICATE-----", with: "")
            .replacingOccurrences(of: "-----END CERTIFICATE-----", with: "")
        let certificate = try XCTUnwrap(Data(base64Encoded: pem, options: .ignoreUnknownCharacters))
        session = URLSession(configuration: .ephemeral, delegate: KillServerTrust(certificate), delegateQueue: nil)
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
        let (data, response) = try await session.data(for: request)
        let http = try XCTUnwrap(response as? HTTPURLResponse)
        guard (200...299).contains(http.statusCode) else {
            throw NSError(domain: "KillAdmin", code: http.statusCode, userInfo: [NSLocalizedDescriptionKey: String(decoding: data, as: UTF8.self)])
        }
        return data
    }

    func jobs() async throws -> KillJobs {
        try JSONDecoder().decode(KillJobs.self, from: await admin("GET", "/apps/\(desc.appUuid)/jobs"))
    }
}

final class OutboxProcessKillTests: XCTestCase {
    private let key = "fake-process-kill-job-key"

    private func directory() throws -> URL {
        guard let path = ProcessInfo.processInfo.environment["SMUSH_PROCESS_KILL_DIR"], !path.isEmpty else {
            throw XCTSkip("SMUSH_PROCESS_KILL_DIR is unset")
        }
        return URL(fileURLWithPath: path, isDirectory: true)
    }

    func testPhase1EnqueueSendThenDie() async throws {
        guard ProcessInfo.processInfo.environment["SMUSH_PROCESS_KILL_PHASE"] == "1" else {
            throw XCTSkip("process kill test is opt-in")
        }
        let dir = try directory()
        let env = try KillEnv()
        defer { env.session.invalidateAndCancel() }
        let tag = "dev.smush.process-kill.\(UUID().uuidString)"
        let deviceKey = try DeviceKey.loadOrCreate(tag: tag, keychain: FileKeychainAccess(directory: dir))
        XCTAssertEqual(deviceKey.storageKind, .keychainSoftware)
        let enrollment = try await env.client.startEnrollment(baseURL: env.baseURL, key: deviceKey, label: "kill test", platform: "ios")
        let approval = try JSONSerialization.data(withJSONObject: ["phrase": enrollment.userPhrase])
        _ = try await env.admin("POST", "/admin/enrollments/approve-phrase", body: approval)
        let result = try await env.client.pollEnrollment(baseURL: env.baseURL, key: deviceKey, deviceCode: enrollment.deviceCode)
        guard case .approved(let device) = result else { throw NSError(domain: "KillEnrollment", code: 1) }
        let body = try JSONSerialization.data(withJSONObject: ["deviceId": device.deviceId, "generation": 1])
        let deploymentData = try await env.admin("POST", "/apps/\(env.desc.appUuid)/deployments", body: body)
        struct Deployment: Decodable { let sequence: Int }
        let deployment = try JSONDecoder().decode(Deployment.self, from: deploymentData)
        for status in [DeviceAckStatus.downloading, .activating, .healthy] {
            try await env.client.ackDevice(baseURL: env.baseURL, key: deviceKey, accessToken: device.accessToken,
                ack: DeviceAckRequest(appUuid: env.desc.appUuid, sequence: deployment.sequence, status: status,
                                      observedGeneration: status == .healthy ? 1 : nil))
        }
        let baseline = try await env.jobs().items.count
        let store = try SQLiteOutboxStore(dbURL: dir.appendingPathComponent("outbox.sqlite"))
        let box = Outbox(store: store)
        let pairing = OutboxPairing(serverId: env.baseURL.absoluteString, deviceId: device.deviceId)
        let item = try await box.enqueue(appId: env.desc.appId, appUuid: env.desc.appUuid, pairing: pairing, generation: 1,
            operation: "jobs.submit", payload: #"{"type":"research","input":{"text":"fake"}}"#, idempotencyKey: key)
        let state = KillState(deviceId: device.deviceId, accessToken: device.accessToken, keyTag: tag,
                              keyThumbprint: deviceKey.thumbprint, itemId: item.id, baseline: baseline)
        try JSONEncoder().encode(state).write(to: dir.appendingPathComponent("state.json"), options: .atomic)
        _ = try await box.flush(pairing: pairing, generation: { _ in 1 }, allowed: { _, _ in true }) { item in
            // Wait for the real server's committed response, but kill before flush can mark it sent.
            try await OutboxReplayHTTP.send(item: item, appUuid: env.desc.appUuid, baseURL: env.baseURL,
                accessToken: device.accessToken, deviceKey: deviceKey, apiClient: env.client)
            let jobs = try await env.jobs()
            guard jobs.items.count == baseline + 1 else { throw NSError(domain: "KillJobCount", code: jobs.items.count) }
            // The workflow kills this exact test host while the outbox is still flushing.
            try Data("\(getpid())".utf8).write(to: dir.appendingPathComponent("killed.marker"), options: .atomic)
            sleep(120)
            throw NSError(domain: "KillFailed", code: 1)
        }
        XCTFail("Expected SIGKILL")
    }

    func testPhase2RecoverAfterKill() async throws {
        let dir = try directory()
        guard FileManager.default.fileExists(atPath: dir.appendingPathComponent("killed.marker").path) else {
            throw XCTSkip("phase 1 marker is absent")
        }
        let state = try JSONDecoder().decode(KillState.self, from: Data(contentsOf: dir.appendingPathComponent("state.json")))
        let env = try KillEnv()
        defer { env.session.invalidateAndCancel() }
        let deviceKey = try DeviceKey.loadOrCreate(tag: state.keyTag, keychain: FileKeychainAccess(directory: dir))
        XCTAssertEqual(deviceKey.storageKind, .keychainSoftware)
        XCTAssertEqual(deviceKey.thumbprint, state.keyThumbprint)
        let store = try SQLiteOutboxStore(dbURL: dir.appendingPathComponent("outbox.sqlite"))
        defer { store.close() }
        let box = Outbox(store: store)
        let pairing = OutboxPairing(serverId: env.baseURL.absoluteString, deviceId: state.deviceId)
        let before = try await box.items(appId: env.desc.appId)
        XCTAssertEqual(before.count, 1)
        let item = try XCTUnwrap(before.first)
        XCTAssertEqual(item.id, state.itemId)
        XCTAssertEqual(item.idempotencyKey, key)
        XCTAssertTrue(item.status == .pending || item.status == .sending)
        let report = try await box.flush(pairing: pairing, generation: { _ in 1 }, allowed: { _, _ in true }) { item in
            try await OutboxReplayHTTP.send(item: item, appUuid: env.desc.appUuid, baseURL: env.baseURL,
                accessToken: state.accessToken, deviceKey: deviceKey, apiClient: env.client)
        }
        XCTAssertEqual(report.attempted, 1)
        XCTAssertEqual(report.delivered, 1)
        let after = try await box.items(appId: env.desc.appId)
        XCTAssertEqual(after.first?.status, .sent)
        let jobs = try await env.jobs()
        XCTAssertEqual(jobs.items.count, state.baseline + 1)
    }
}
