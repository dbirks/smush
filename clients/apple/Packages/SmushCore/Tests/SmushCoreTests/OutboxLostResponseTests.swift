import Foundation
import XCTest
@testable import SmushCore

private final class TestClock: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Int64

    init(_ initial: Int64) {
        self.value = initial
    }

    func now() -> Int64 {
        lock.lock()
        defer { lock.unlock() }
        return value
    }

    func set(_ newValue: Int64) {
        lock.lock()
        value = newValue
        lock.unlock()
    }
}

private final class OutboxLostResponseMockRouter: @unchecked Sendable {
    static let shared = OutboxLostResponseMockRouter()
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

private final class OutboxLostResponseMockURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        do {
            let (response, data) = try OutboxLostResponseMockRouter.shared.handle(request)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

private final class LostResponseServerState: @unchecked Sendable {
    private let lock = NSLock()
    private var storedResponses: [String: (statusCode: Int, body: Data)] = [:]
    private var dropOnceKeys: Set<String>
    private var _applyCount = 0
    private var _receivedKeys: [String] = []
    private var _receivedJTIs: [String] = []

    init(dropOnceKeys: Set<String> = []) {
        self.dropOnceKeys = dropOnceKeys
    }

    var applyCount: Int {
        lock.lock()
        defer { lock.unlock() }
        return _applyCount
    }

    var receivedKeys: [String] {
        lock.lock()
        defer { lock.unlock() }
        return _receivedKeys
    }

    var receivedJTIs: [String] {
        lock.lock()
        defer { lock.unlock() }
        return _receivedJTIs
    }

    func handleReplay(
        url: URL,
        method: String,
        idempotencyKey: String,
        jti: String
    ) throws -> (HTTPURLResponse, Data) {
        let storageKey = "\(method) \(url.path) \(idempotencyKey)"
        let (responseToSend, shouldDropResponse): ((statusCode: Int, body: Data), Bool) = try lock.withLock {
            _receivedKeys.append(idempotencyKey)
            _receivedJTIs.append(jti)
            if let existing = storedResponses[storageKey] {
                return (existing, false)
            }
            _applyCount += 1
            let jobBody = try JSONSerialization.data(withJSONObject: [
                "id": "job-applied-\(_applyCount)",
                "state": "queued"
            ])
            let created = (statusCode: 201, body: jobBody)
            storedResponses[storageKey] = created
            let drop = dropOnceKeys.remove(idempotencyKey) != nil
            return (created, drop)
        }

        if shouldDropResponse {
            throw URLError(.networkConnectionLost)
        }

        let resp = try XCTUnwrap(HTTPURLResponse(
            url: url,
            statusCode: responseToSend.statusCode,
            httpVersion: "HTTP/1.1",
            headerFields: ["Content-Type": "application/json; charset=utf-8"]
        ))
        return (resp, responseToSend.body)
    }
}

final class OutboxLostResponseTests: XCTestCase {
    private let baseURL = URL(string: "https://outbox-lost.smush.invalid:8443")!
    private let appId = "dev.smush.inbox"
    private let appUuid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
    private let pairing = OutboxPairing(serverId: "srv-lost-1", deviceId: "dev-lost-1")
    private let accessToken = "smush_dat_lost_resp_test"

    override func tearDown() {
        OutboxLostResponseMockRouter.shared.setHandler(nil)
        super.tearDown()
    }

    private func makePinnedClient() throws -> APIClient {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [OutboxLostResponseMockURLProtocol.self]
        let client = APIClient(configuration: config)
        try client.pinServerSPKI(Data(repeating: 1, count: 32).base64EncodedString(), for: baseURL)
        return client
    }

    private func installRouter(server: LostResponseServerState) {
        OutboxLostResponseMockRouter.shared.setHandler { [accessToken, appUuid] request in
            let url = try XCTUnwrap(request.url)
            let method = request.httpMethod ?? "POST"
            XCTAssertEqual(method, "POST")
            XCTAssertEqual(url.path, "/api/v1/apps/\(appUuid)/jobs")

            let idempotencyKey = try XCTUnwrap(request.value(forHTTPHeaderField: "Idempotency-Key"))
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            let verified = try DPoP.verifyProof(
                proof,
                expectedMethod: method,
                expectedURL: url,
                expectedAccessToken: accessToken
            )
            return try server.handleReplay(
                url: url,
                method: method,
                idempotencyKey: idempotencyKey,
                jti: verified.claims.jti
            )
        }
    }

    func testLostResponseReplaysSameKeyAfterSQLiteReopenAndSettlesExactlyOnce() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-outbox-lost-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }
        let dbURL = tempDir.appendingPathComponent("outbox.sqlite", isDirectory: false)

        let idempotencyKey = "lost-resp-key-0001"
        let server = LostResponseServerState(dropOnceKeys: [idempotencyKey])
        installRouter(server: server)

        let deviceKey = DeviceKey.ephemeralForTesting()
        let firstClient = try makePinnedClient()
        let clock = TestClock(10_000)

        let firstStore = try SQLiteOutboxStore(dbURL: dbURL)
        let firstBox = Outbox(store: firstStore, nowMs: { clock.now() }, jitter: { 1.0 })
        let enqueued = try await firstBox.enqueue(
            appId: appId,
            appUuid: appUuid,
            pairing: pairing,
            generation: 1,
            operation: "jobs.submit",
            payload: #"{"type":"sync","input":{"text":"lost-response"}}"#,
            idempotencyKey: idempotencyKey
        )
        XCTAssertEqual(enqueued.status, .pending)

        // First flush sends the request; the server applies it and stores the response,
        // then the network connection drops before the client records delivery.
        let firstReport = try await firstBox.flush(
            pairing: pairing,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { [baseURL, accessToken] item in
                try await OutboxReplayHTTP.send(
                    item: item,
                    baseURL: baseURL,
                    accessToken: accessToken,
                    deviceKey: deviceKey,
                    apiClient: firstClient
                )
            }
        )
        XCTAssertEqual(firstReport.attempted, 1)
        XCTAssertEqual(firstReport.delivered, 0)
        XCTAssertEqual(firstReport.failed, 1)
        XCTAssertEqual(server.applyCount, 1)

        let beforeKill = try await firstBox.status(appId: appId, id: enqueued.id).items.first
        XCTAssertEqual(beforeKill?.status, .pending)
        XCTAssertEqual(beforeKill?.attempts, 1)
        XCTAssertEqual(beforeKill?.idempotencyKey, idempotencyKey)

        // Close and reopen the real SQLite store to model app death and restart.
        firstStore.close()

        let reopenedStore = try SQLiteOutboxStore(dbURL: dbURL)
        defer { reopenedStore.close() }
        let reopenedBox = Outbox(store: reopenedStore, nowMs: { clock.now() }, jitter: { 1.0 })

        let persisted = try await reopenedBox.items(appId: appId)
        XCTAssertEqual(persisted.count, 1)
        XCTAssertEqual(persisted.first?.id, enqueued.id)
        XCTAssertEqual(persisted.first?.status, .pending)
        XCTAssertEqual(persisted.first?.idempotencyKey, idempotencyKey)

        // Advance past backoff and replay with a fresh APIClient; server must return the stored
        // response for the repeated Idempotency-Key without re-applying the mutation.
        clock.set((persisted.first?.nextAttemptAtMs ?? 0) + 1)
        let secondClient = try makePinnedClient()
        let secondReport = try await reopenedBox.flush(
            pairing: pairing,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { [baseURL, accessToken] item in
                try await OutboxReplayHTTP.send(
                    item: item,
                    baseURL: baseURL,
                    accessToken: accessToken,
                    deviceKey: deviceKey,
                    apiClient: secondClient
                )
            }
        )
        XCTAssertEqual(secondReport.attempted, 1)
        XCTAssertEqual(secondReport.delivered, 1)
        XCTAssertEqual(secondReport.failed, 0)
        XCTAssertEqual(server.applyCount, 1, "Server must apply the operation exactly once")
        XCTAssertEqual(server.receivedKeys, [idempotencyKey, idempotencyKey])
        XCTAssertEqual(Set(server.receivedJTIs).count, 2, "Each replay attempt must use a distinct DPoP jti")

        let settled = try await reopenedBox.status(appId: appId, id: enqueued.id).items.first
        XCTAssertEqual(settled?.status, .sent)
        XCTAssertEqual(settled?.bridgeStatus, "delivered")
        XCTAssertNil(settled?.lastError)

        // Reopen once more and verify a subsequent flush does not replay the delivered item.
        reopenedStore.close()
        let thirdStore = try SQLiteOutboxStore(dbURL: dbURL)
        defer { thirdStore.close() }
        let thirdBox = Outbox(store: thirdStore, nowMs: { clock.now() }, jitter: { 1.0 })
        let thirdReport = try await thirdBox.flush(
            pairing: pairing,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { [baseURL, accessToken] item in
                try await OutboxReplayHTTP.send(
                    item: item,
                    baseURL: baseURL,
                    accessToken: accessToken,
                    deviceKey: deviceKey,
                    apiClient: secondClient
                )
            }
        )
        XCTAssertEqual(thirdReport.attempted, 0)
        XCTAssertEqual(thirdReport.delivered, 0)
        XCTAssertEqual(server.applyCount, 1)
        XCTAssertEqual(server.receivedKeys.count, 2)
    }

    func testKillMidFlightBeforeRecordingResponseReplaysSameKeyOnReopenAndSettlesOnce() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-outbox-kill-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }
        let dbURL = tempDir.appendingPathComponent("outbox.sqlite", isDirectory: false)

        let idempotencyKey = "kill-resp-key-0002"
        let server = LostResponseServerState()
        installRouter(server: server)

        let deviceKey = DeviceKey.ephemeralForTesting()
        let firstClient = try makePinnedClient()
        let clock = TestClock(20_000)

        let firstStore = try SQLiteOutboxStore(dbURL: dbURL)
        let firstBox = Outbox(store: firstStore, nowMs: { clock.now() }, jitter: { 1.0 })
        let enqueued = try await firstBox.enqueue(
            appId: appId,
            appUuid: appUuid,
            pairing: pairing,
            generation: 1,
            operation: "jobs.submit",
            payload: #"{"type":"sync","input":{"text":"midflight-kill"}}"#,
            idempotencyKey: idempotencyKey
        )

        // Simulate the app dying right after the server applies the request and responds,
        // before Outbox.flush can commit `.sent` back into SQLite (store closed mid-flight).
        do {
            _ = try await firstBox.flush(
                pairing: pairing,
                generation: { _ in 1 },
                allowed: { _, _ in true },
                send: { [baseURL, accessToken] item in
                    try await OutboxReplayHTTP.send(
                        item: item,
                        baseURL: baseURL,
                        accessToken: accessToken,
                        deviceKey: deviceKey,
                        apiClient: firstClient
                    )
                    firstStore.close()
                }
            )
            XCTFail("Expected closed-store error modeling process death before response persistence")
        } catch let err as SmushError {
            XCTAssertEqual(err.code, .INTERNAL)
        }
        XCTAssertEqual(server.applyCount, 1)

        // Reopen the SQLite file after restart: row was left in-flight (`.sending`), not settled.
        let reopenedStore = try SQLiteOutboxStore(dbURL: dbURL)
        defer { reopenedStore.close() }
        let reopenedBox = Outbox(store: reopenedStore, nowMs: { clock.now() }, jitter: { 1.0 })

        let persisted = try await reopenedBox.items(appId: appId)
        XCTAssertEqual(persisted.count, 1)
        XCTAssertEqual(persisted.first?.id, enqueued.id)
        XCTAssertEqual(persisted.first?.status, .sending)
        XCTAssertEqual(persisted.first?.idempotencyKey, idempotencyKey)

        // Immediate flush on restart replays with the same Idempotency-Key and settles via
        // the server's stored idempotent response without re-applying.
        let secondClient = try makePinnedClient()
        let report = try await reopenedBox.flush(
            pairing: pairing,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { [baseURL, accessToken] item in
                try await OutboxReplayHTTP.send(
                    item: item,
                    baseURL: baseURL,
                    accessToken: accessToken,
                    deviceKey: deviceKey,
                    apiClient: secondClient
                )
            }
        )
        XCTAssertEqual(report.attempted, 1)
        XCTAssertEqual(report.delivered, 1)
        XCTAssertEqual(report.failed, 0)
        XCTAssertEqual(server.applyCount, 1)
        XCTAssertEqual(server.receivedKeys, [idempotencyKey, idempotencyKey])

        let settled = try await reopenedBox.status(appId: appId, id: enqueued.id).items.first
        XCTAssertEqual(settled?.status, .sent)
        XCTAssertEqual(settled?.bridgeStatus, "delivered")
        XCTAssertNil(settled?.lastError)
    }
}
