import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

private final class DPoPRecoveryMockRouter: @unchecked Sendable {
    static let shared = DPoPRecoveryMockRouter()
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

private final class DPoPRecoveryMockURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        do {
            let (response, data) = try DPoPRecoveryMockRouter.shared.handle(request)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

private final class RecordedAttempts: @unchecked Sendable {
    struct Entry: Sendable {
        let path: String
        let idempotencyKey: String?
        let proof: String
        let jti: String
        let nonce: String?
        let iat: Int
    }

    private let lock = NSLock()
    private var entries: [Entry] = []

    @discardableResult
    func record(
        path: String,
        idempotencyKey: String?,
        proof: String,
        verified: DPoP.VerifiedProof
    ) -> Int {
        lock.lock()
        defer { lock.unlock() }
        entries.append(Entry(
            path: path,
            idempotencyKey: idempotencyKey,
            proof: proof,
            jti: verified.claims.jti,
            nonce: verified.claims.nonce,
            iat: verified.claims.iat
        ))
        return entries.count
    }

    func snapshot() -> [Entry] {
        lock.lock()
        defer { lock.unlock() }
        return entries
    }
}

final class DPoPRecoveryTests: XCTestCase {
    private let baseURL = URL(string: "https://dpop-recovery.smush.invalid:8443")!
    private let appId = "dev.smush.inbox"
    private let appUuid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
    private let pairing = OutboxPairing(serverId: "srv-dpop-1", deviceId: "dev-dpop-1")
    private let accessToken = "smush_dat_test_token"

    override func tearDown() {
        DPoPRecoveryMockRouter.shared.setHandler(nil)
        super.tearDown()
    }

    private func makePinnedClient(nowProvider: @escaping @Sendable () -> Date = { Date() }) throws -> APIClient {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [DPoPRecoveryMockURLProtocol.self]
        let client = APIClient(configuration: config, nowProvider: nowProvider)
        try client.pinServerSPKI(Data(repeating: 1, count: 32).base64EncodedString(), for: baseURL)
        return client
    }

    private func makeJobItem(
        id: String = "10000000-0000-4000-8000-000000000001",
        idempotencyKey: String = "dpop-key-0001"
    ) -> OutboxItem {
        OutboxItem(
            id: id,
            appId: appId,
            appUuid: appUuid,
            serverId: pairing.serverId,
            deviceId: pairing.deviceId,
            targetGeneration: 1,
            operation: "jobs.submit",
            payload: #"{"type":"sync","input":{"x":1}}"#,
            idempotencyKey: idempotencyKey,
            createdAtMs: 1_000
        )
    }

    private static func httpDateString(_ date: Date) -> String {
        let fmt = DateFormatter()
        fmt.locale = Locale(identifier: "en_US_POSIX")
        fmt.timeZone = TimeZone(secondsFromGMT: 0)
        fmt.dateFormat = "EEE, dd MMM yyyy HH:mm:ss zzz"
        return fmt.string(from: date)
    }

    func testOutboxReplayRetriesOnceOnUseDPoPNonceChallengeAndReusesCachedNonce() async throws {
        let serverNow = Date(timeIntervalSince1970: 1_764_720_000)
        let apiClient = try makePinnedClient(nowProvider: { serverNow })
        let deviceKey = DeviceKey.ephemeralForTesting()
        let attempts = RecordedAttempts()

        // Mirrors internal/devices/dpop.go nonceChallenge + SetNonceHeader:
        // 401 UNAUTHENTICATED with DPoP-Nonce, WWW-Authenticate: DPoP error="use_dpop_nonce",
        // and details: {"error": "use_dpop_nonce", "dpopNonce": ...}.
        DPoPRecoveryMockRouter.shared.setHandler { [accessToken] request in
            let url = try XCTUnwrap(request.url)
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            let verified = try DPoP.verifyProof(
                proof,
                expectedMethod: request.httpMethod ?? "POST",
                expectedURL: url,
                expectedAccessToken: accessToken,
                now: serverNow,
                maxSkew: 60
            )
            let attempt = attempts.record(
                path: url.path,
                idempotencyKey: request.value(forHTTPHeaderField: "Idempotency-Key"),
                proof: proof,
                verified: verified
            )
            if verified.claims.nonce != "srv-replay-nonce-1" {
                let errBody = try JSONSerialization.data(withJSONObject: [
                    "error": [
                        "code": "UNAUTHENTICATED",
                        "message": "DPoP proof missing server nonce",
                        "retryable": false,
                        "details": [
                            "error": "use_dpop_nonce",
                            "dpopNonce": "srv-replay-nonce-1"
                        ]
                    ],
                    "requestId": "req-\(attempt)"
                ])
                let resp = try XCTUnwrap(HTTPURLResponse(
                    url: url,
                    statusCode: 401,
                    httpVersion: "HTTP/1.1",
                    headerFields: [
                        "Content-Type": "application/json; charset=utf-8",
                        "Date": Self.httpDateString(serverNow),
                        "DPoP-Nonce": "srv-replay-nonce-1",
                        "WWW-Authenticate": "DPoP error=\"use_dpop_nonce\""
                    ]
                ))
                return (resp, errBody)
            }
            let okBody = try JSONSerialization.data(withJSONObject: ["id": "job-nonce-1", "state": "queued"])
            let resp = try XCTUnwrap(HTTPURLResponse(
                url: url,
                statusCode: 201,
                httpVersion: "HTTP/1.1",
                headerFields: [
                    "Content-Type": "application/json; charset=utf-8",
                    "Date": Self.httpDateString(serverNow)
                ]
            ))
            return (resp, okBody)
        }

        let box = Outbox(store: InMemoryOutboxStore(), nowMs: { 1_000 }, jitter: { 1.0 })
        let item1 = try await box.enqueue(
            appId: appId,
            appUuid: appUuid,
            pairing: pairing,
            generation: 1,
            operation: "jobs.submit",
            payload: #"{"type":"sync","input":{"x":1}}"#,
            idempotencyKey: "nonce-key-0001"
        )

        let report1 = try await box.flush(
            pairing: pairing,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { [baseURL, accessToken] item in
                try await OutboxReplayHTTP.send(
                    item: item,
                    baseURL: baseURL,
                    accessToken: accessToken,
                    deviceKey: deviceKey,
                    apiClient: apiClient
                )
            }
        )
        XCTAssertEqual(report1.attempted, 1)
        XCTAssertEqual(report1.delivered, 1)
        XCTAssertEqual(report1.failed, 0)
        let item1Status = try await box.status(appId: appId, id: item1.id).items.first?.status
        XCTAssertEqual(item1Status, .sent)

        // Enqueue a second item: cached nonce must be sent on the first attempt without another 401.
        _ = try await box.enqueue(
            appId: appId,
            appUuid: appUuid,
            pairing: pairing,
            generation: 1,
            operation: "jobs.submit",
            payload: #"{"type":"sync","input":{"x":2}}"#,
            idempotencyKey: "nonce-key-0002"
        )
        let report2 = try await box.flush(
            pairing: pairing,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { [baseURL, accessToken] item in
                try await OutboxReplayHTTP.send(
                    item: item,
                    baseURL: baseURL,
                    accessToken: accessToken,
                    deviceKey: deviceKey,
                    apiClient: apiClient
                )
            }
        )
        XCTAssertEqual(report2.delivered, 1)

        let recorded = attempts.snapshot()
        XCTAssertEqual(recorded.count, 3)
        XCTAssertNil(recorded[0].nonce)
        XCTAssertEqual(recorded[1].nonce, "srv-replay-nonce-1")
        XCTAssertEqual(recorded[0].idempotencyKey, "nonce-key-0001")
        XCTAssertEqual(recorded[1].idempotencyKey, "nonce-key-0001")
        XCTAssertNotEqual(recorded[0].jti, recorded[1].jti, "Retry must mint a fresh jti")
        XCTAssertEqual(recorded[2].nonce, "srv-replay-nonce-1")
        XCTAssertEqual(recorded[2].idempotencyKey, "nonce-key-0002")
    }

    func testOutboxReplayDoesNotLoopOnPersistentUseDPoPNonceChallenge() async throws {
        let serverNow = Date(timeIntervalSince1970: 1_764_720_000)
        let apiClient = try makePinnedClient(nowProvider: { serverNow })
        let deviceKey = DeviceKey.ephemeralForTesting()
        let attempts = RecordedAttempts()

        DPoPRecoveryMockRouter.shared.setHandler { [accessToken] request in
            let url = try XCTUnwrap(request.url)
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            let verified = try DPoP.verifyProof(
                proof,
                expectedMethod: "POST",
                expectedURL: url,
                expectedAccessToken: accessToken,
                now: serverNow,
                maxSkew: 60
            )
            let attempt = attempts.record(
                path: url.path,
                idempotencyKey: request.value(forHTTPHeaderField: "Idempotency-Key"),
                proof: proof,
                verified: verified
            )
            let nextNonce = "srv-rotating-\(attempt)"
            let errBody = try JSONSerialization.data(withJSONObject: [
                "error": [
                    "code": "UNAUTHENTICATED",
                    "message": "DPoP proof server nonce is stale or invalid",
                    "retryable": false,
                    "details": [
                        "error": "use_dpop_nonce",
                        "dpopNonce": nextNonce
                    ]
                ]
            ])
            let resp = try XCTUnwrap(HTTPURLResponse(
                url: url,
                statusCode: 401,
                httpVersion: "HTTP/1.1",
                headerFields: [
                    "Content-Type": "application/json; charset=utf-8",
                    "Date": Self.httpDateString(serverNow),
                    "DPoP-Nonce": nextNonce,
                    "WWW-Authenticate": "DPoP error=\"use_dpop_nonce\""
                ]
            ))
            return (resp, errBody)
        }

        do {
            try await OutboxReplayHTTP.send(
                item: makeJobItem(idempotencyKey: "nonce-loop-guard"),
                baseURL: baseURL,
                accessToken: accessToken,
                deviceKey: deviceKey,
                apiClient: apiClient
            )
            XCTFail("Expected HTTP 401 after single retry")
        } catch APIClientError.httpError(let statusCode, _) {
            XCTAssertEqual(statusCode, 401)
        }

        let recorded = attempts.snapshot()
        XCTAssertEqual(recorded.count, 2, "Client must retry once and never loop")
        XCTAssertNil(recorded[0].nonce)
        XCTAssertEqual(recorded[1].nonce, "srv-rotating-1")
        XCTAssertNotEqual(recorded[0].jti, recorded[1].jti)
    }

    func testOutboxReplayRecoversFromGoDPoPIatSkew400BehindAndAheadWithoutLooping() async throws {
        let serverNow = Date(timeIntervalSince1970: 1_764_720_000)

        for skewSeconds in [-120.0, 120.0] {
            let apiClient = try makePinnedClient(nowProvider: { serverNow.addingTimeInterval(skewSeconds) })
            let deviceKey = DeviceKey.ephemeralForTesting()
            let attempts = RecordedAttempts()

            // Mirrors internal/devices/dpop.go verifyProofCore line 442:
            // httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof iat outside allowed skew") -> HTTP 400.
            DPoPRecoveryMockRouter.shared.setHandler { [accessToken] request in
                let url = try XCTUnwrap(request.url)
                let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
                let unverified = try DPoP.verifyProof(
                    proof,
                    expectedMethod: "POST",
                    expectedURL: url,
                    expectedAccessToken: accessToken
                )
                let attempt = attempts.record(
                    path: url.path,
                    idempotencyKey: request.value(forHTTPHeaderField: "Idempotency-Key"),
                    proof: proof,
                    verified: unverified
                )
                do {
                    _ = try DPoP.verifyProof(
                        proof,
                        expectedMethod: "POST",
                        expectedURL: url,
                        expectedAccessToken: accessToken,
                        now: serverNow,
                        maxSkew: 60
                    )
                } catch {
                    let errBody = try JSONSerialization.data(withJSONObject: [
                        "error": [
                            "code": "INVALID_ARGUMENT",
                            "message": "DPoP proof iat outside allowed skew",
                            "retryable": false
                        ],
                        "requestId": "req-iat-\(attempt)"
                    ])
                    let resp = try XCTUnwrap(HTTPURLResponse(
                        url: url,
                        statusCode: 400,
                        httpVersion: "HTTP/1.1",
                        headerFields: [
                            "Content-Type": "application/json; charset=utf-8",
                            "Date": Self.httpDateString(serverNow)
                        ]
                    ))
                    return (resp, errBody)
                }

                let okBody = try JSONSerialization.data(withJSONObject: ["id": "job-iat-ok", "state": "queued"])
                let resp = try XCTUnwrap(HTTPURLResponse(
                    url: url,
                    statusCode: 201,
                    httpVersion: "HTTP/1.1",
                    headerFields: [
                        "Content-Type": "application/json; charset=utf-8",
                        "Date": Self.httpDateString(serverNow)
                    ]
                ))
                return (resp, okBody)
            }

            let box = Outbox(store: InMemoryOutboxStore(), nowMs: { 1_000 }, jitter: { 1.0 })
            let direction = skewSeconds < 0 ? "behind" : "ahead"
            let item = try await box.enqueue(
                appId: appId,
                appUuid: appUuid,
                pairing: pairing,
                generation: 1,
                operation: "jobs.submit",
                payload: #"{"type":"sync","input":{"x":1}}"#,
                idempotencyKey: "iat-400-key-\(direction)"
            )

            let report = try await box.flush(
                pairing: pairing,
                generation: { _ in 1 },
                allowed: { _, _ in true },
                send: { [baseURL, accessToken] queued in
                    try await OutboxReplayHTTP.send(
                        item: queued,
                        baseURL: baseURL,
                        accessToken: accessToken,
                        deviceKey: deviceKey,
                        apiClient: apiClient
                    )
                }
            )

            XCTAssertEqual(report.delivered, 1)
            let itemStatus = try await box.status(appId: appId, id: item.id).items.first?.status
            XCTAssertEqual(itemStatus, .sent)
            XCTAssertEqual(apiClient.currentClockOffsetSeconds, -skewSeconds, accuracy: 1.0)

            let recorded = attempts.snapshot()
            XCTAssertEqual(recorded.count, 2)
            XCTAssertEqual(recorded[0].idempotencyKey, recorded[1].idempotencyKey)
            XCTAssertNotEqual(recorded[0].jti, recorded[1].jti)
            XCTAssertEqual(abs(Double(recorded[1].iat) - serverNow.timeIntervalSince1970), 0, accuracy: 1.0)
        }
    }

    func testOutboxReplayRecoversFromAuthenticateRequest401IatSkewAndStopsAfterOneRetry() async throws {
        let serverNow = Date(timeIntervalSince1970: 1_764_720_000)
        let apiClient = try makePinnedClient(nowProvider: { serverNow.addingTimeInterval(-120) })
        let deviceKey = DeviceKey.ephemeralForTesting()
        let attempts = RecordedAttempts()

        // Mirrors internal/devices/devices.go AuthenticateRequest line 125:
        // wraps verifyProof iat skew error as 401 UNAUTHENTICATED "invalid DPoP proof".
        DPoPRecoveryMockRouter.shared.setHandler { [accessToken] request in
            let url = try XCTUnwrap(request.url)
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            let unverified = try DPoP.verifyProof(
                proof,
                expectedMethod: "POST",
                expectedURL: url,
                expectedAccessToken: accessToken
            )
            _ = attempts.record(
                path: url.path,
                idempotencyKey: request.value(forHTTPHeaderField: "Idempotency-Key"),
                proof: proof,
                verified: unverified
            )
            do {
                _ = try DPoP.verifyProof(
                    proof,
                    expectedMethod: "POST",
                    expectedURL: url,
                    expectedAccessToken: accessToken,
                    now: serverNow,
                    maxSkew: 60
                )
            } catch {
                let errBody = try JSONSerialization.data(withJSONObject: [
                    "error": [
                        "code": "UNAUTHENTICATED",
                        "message": "invalid DPoP proof",
                        "retryable": false
                    ]
                ])
                let resp = try XCTUnwrap(HTTPURLResponse(
                    url: url,
                    statusCode: 401,
                    httpVersion: "HTTP/1.1",
                    headerFields: [
                        "Content-Type": "application/json; charset=utf-8",
                        "Date": Self.httpDateString(serverNow)
                    ]
                ))
                return (resp, errBody)
            }

            let okBody = try JSONSerialization.data(withJSONObject: ["id": "job-401-ok", "state": "queued"])
            let resp = try XCTUnwrap(HTTPURLResponse(
                url: url,
                statusCode: 201,
                httpVersion: "HTTP/1.1",
                headerFields: [
                    "Content-Type": "application/json; charset=utf-8",
                    "Date": Self.httpDateString(serverNow)
                ]
            ))
            return (resp, okBody)
        }

        try await OutboxReplayHTTP.send(
            item: makeJobItem(idempotencyKey: "iat-401-key"),
            baseURL: baseURL,
            accessToken: accessToken,
            deviceKey: deviceKey,
            apiClient: apiClient
        )
        XCTAssertEqual(attempts.snapshot().count, 2)

        // Persistent 400 "DPoP proof iat outside allowed skew" must also stop after 1 retry (2 requests total).
        let failingClient = try makePinnedClient(nowProvider: { serverNow.addingTimeInterval(-120) })
        let loopAttempts = RecordedAttempts()
        DPoPRecoveryMockRouter.shared.setHandler { [accessToken] request in
            let url = try XCTUnwrap(request.url)
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            let unverified = try DPoP.verifyProof(
                proof,
                expectedMethod: "POST",
                expectedURL: url,
                expectedAccessToken: accessToken
            )
            _ = loopAttempts.record(
                path: url.path,
                idempotencyKey: request.value(forHTTPHeaderField: "Idempotency-Key"),
                proof: proof,
                verified: unverified
            )
            let errBody = try JSONSerialization.data(withJSONObject: [
                "error": [
                    "code": "INVALID_ARGUMENT",
                    "message": "DPoP proof iat outside allowed skew",
                    "retryable": false
                ]
            ])
            let resp = try XCTUnwrap(HTTPURLResponse(
                url: url,
                statusCode: 400,
                httpVersion: "HTTP/1.1",
                headerFields: [
                    "Content-Type": "application/json; charset=utf-8",
                    "Date": Self.httpDateString(serverNow)
                ]
            ))
            return (resp, errBody)
        }

        do {
            try await OutboxReplayHTTP.send(
                item: makeJobItem(idempotencyKey: "iat-400-loop-guard"),
                baseURL: baseURL,
                accessToken: accessToken,
                deviceKey: deviceKey,
                apiClient: failingClient
            )
            XCTFail("Expected HTTP 400 after single retry")
        } catch APIClientError.httpError(let statusCode, let problem) {
            XCTAssertEqual(statusCode, 400)
            XCTAssertEqual(problem?.code, .INVALID_ARGUMENT)
        }
        XCTAssertEqual(loopAttempts.snapshot().count, 2, "Must retry at most once on iat skew")
    }

    func testOutboxReplayRecoversFromCombinedNonceAndClockSkewInSingleRetry() async throws {
        let serverNow = Date(timeIntervalSince1970: 1_764_720_000)
        let apiClient = try makePinnedClient(nowProvider: { serverNow.addingTimeInterval(-150) })
        let deviceKey = DeviceKey.ephemeralForTesting()
        let attempts = RecordedAttempts()

        DPoPRecoveryMockRouter.shared.setHandler { [accessToken] request in
            let url = try XCTUnwrap(request.url)
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            let unverified = try DPoP.verifyProof(
                proof,
                expectedMethod: "POST",
                expectedURL: url,
                expectedAccessToken: accessToken
            )
            _ = attempts.record(
                path: url.path,
                idempotencyKey: request.value(forHTTPHeaderField: "Idempotency-Key"),
                proof: proof,
                verified: unverified
            )

            do {
                _ = try DPoP.verifyProof(
                    proof,
                    expectedMethod: "POST",
                    expectedURL: url,
                    expectedAccessToken: accessToken,
                    now: serverNow,
                    maxSkew: 60,
                    expectedNonce: "combined-nonce-1"
                )
            } catch {
                let errBody = try JSONSerialization.data(withJSONObject: [
                    "error": [
                        "code": "UNAUTHENTICATED",
                        "message": "DPoP proof missing server nonce",
                        "retryable": false,
                        "details": [
                            "error": "use_dpop_nonce",
                            "dpopNonce": "combined-nonce-1"
                        ]
                    ]
                ])
                let resp = try XCTUnwrap(HTTPURLResponse(
                    url: url,
                    statusCode: 401,
                    httpVersion: "HTTP/1.1",
                    headerFields: [
                        "Content-Type": "application/json; charset=utf-8",
                        "Date": Self.httpDateString(serverNow),
                        "DPoP-Nonce": "combined-nonce-1",
                        "WWW-Authenticate": "DPoP error=\"use_dpop_nonce\""
                    ]
                ))
                return (resp, errBody)
            }

            let okBody = try JSONSerialization.data(withJSONObject: ["id": "job-combined", "state": "queued"])
            let resp = try XCTUnwrap(HTTPURLResponse(
                url: url,
                statusCode: 201,
                httpVersion: "HTTP/1.1",
                headerFields: [
                    "Content-Type": "application/json; charset=utf-8",
                    "Date": Self.httpDateString(serverNow)
                ]
            ))
            return (resp, okBody)
        }

        try await OutboxReplayHTTP.send(
            item: makeJobItem(idempotencyKey: "fake-idem-combined-1"),
            baseURL: baseURL,
            accessToken: accessToken,
            deviceKey: deviceKey,
            apiClient: apiClient
        )

        let recorded = attempts.snapshot()
        XCTAssertEqual(recorded.count, 2)
        XCTAssertEqual(recorded[1].nonce, "combined-nonce-1")
        XCTAssertEqual(abs(Double(recorded[1].iat) - serverNow.timeIntervalSince1970), 0, accuracy: 1.0)
    }

    func testOutboxReplayRejectsClockSkewBeyondFiveMinuteBoundWithoutRetry() async throws {
        let serverNow = Date(timeIntervalSince1970: 1_764_720_000)
        let apiClient = try makePinnedClient(nowProvider: { serverNow.addingTimeInterval(-305) })
        let deviceKey = DeviceKey.ephemeralForTesting()
        let attempts = RecordedAttempts()

        DPoPRecoveryMockRouter.shared.setHandler { [accessToken] request in
            let url = try XCTUnwrap(request.url)
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            let unverified = try DPoP.verifyProof(
                proof,
                expectedMethod: "POST",
                expectedURL: url,
                expectedAccessToken: accessToken
            )
            _ = attempts.record(
                path: url.path,
                idempotencyKey: request.value(forHTTPHeaderField: "Idempotency-Key"),
                proof: proof,
                verified: unverified
            )
            let errBody = try JSONSerialization.data(withJSONObject: [
                "error": [
                    "code": "INVALID_ARGUMENT",
                    "message": "DPoP proof iat outside allowed skew",
                    "retryable": false
                ]
            ])
            let resp = try XCTUnwrap(HTTPURLResponse(
                url: url,
                statusCode: 400,
                httpVersion: "HTTP/1.1",
                headerFields: [
                    "Content-Type": "application/json; charset=utf-8",
                    "Date": Self.httpDateString(serverNow)
                ]
            ))
            return (resp, errBody)
        }

        do {
            try await OutboxReplayHTTP.send(
                item: makeJobItem(idempotencyKey: "skew-too-large"),
                baseURL: baseURL,
                accessToken: accessToken,
                deviceKey: deviceKey,
                apiClient: apiClient
            )
            XCTFail("Expected clockSkewTooLarge")
        } catch APIClientError.clockSkewTooLarge(let offset) {
            XCTAssertEqual(offset, 305)
        }
        XCTAssertEqual(attempts.snapshot().count, 1)
    }
}
