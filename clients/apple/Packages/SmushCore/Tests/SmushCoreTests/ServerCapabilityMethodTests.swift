import Foundation
import XCTest
@testable import SmushCore

private actor FakeServerCapabilityClient: ServerCapabilityClient {
    struct RecordedCall: Sendable, Equatable {
        let method: String
        let args: JSONValue
        let appId: String
        let appUuid: String
        let idempotencyKey: String?
    }

    private(set) var calls: [RecordedCall] = []
    private var handler: (@Sendable (RecordedCall) throws -> JSONValue)?

    func setHandler(_ handler: (@Sendable (RecordedCall) throws -> JSONValue)?) {
        self.handler = handler
    }

    func call(
        method: String,
        args: JSONValue,
        appId: String,
        appUuid: String,
        idempotencyKey: String?
    ) async throws -> JSONValue {
        let recorded = RecordedCall(
            method: method,
            args: args,
            appId: appId,
            appUuid: appUuid,
            idempotencyKey: idempotencyKey
        )
        calls.append(recorded)
        if let handler {
            return try handler(recorded)
        }
        return .object(["ok": .bool(true)])
    }
}

#if !os(watchOS)
private final class ServerCapabilityMockRouter: @unchecked Sendable {
    static let shared = ServerCapabilityMockRouter()
    private let lock = NSLock()
    private var handler: (@Sendable (URLRequest) throws -> (HTTPURLResponse, Data))?
    private var recordedRequests: [URLRequest] = []

    func setHandler(_ handler: (@Sendable (URLRequest) throws -> (HTTPURLResponse, Data))?) {
        lock.lock()
        self.handler = handler
        self.recordedRequests.removeAll()
        lock.unlock()
    }

    func handle(_ request: URLRequest) throws -> (HTTPURLResponse, Data) {
        lock.lock()
        recordedRequests.append(request)
        let fn = handler
        lock.unlock()
        guard let fn else {
            throw URLError(.cannotConnectToHost)
        }
        return try fn(request)
    }

    func takeRequests() -> [URLRequest] {
        lock.lock()
        let out = recordedRequests
        recordedRequests.removeAll()
        lock.unlock()
        return out
    }
}

private final class ServerCapabilityMockURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        var captured = request
        if captured.httpBody == nil, let stream = request.httpBodyStream {
            captured.httpBody = Self.drain(stream)
        }
        do {
            let (response, data) = try ServerCapabilityMockRouter.shared.handle(captured)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}

    private static func drain(_ stream: InputStream) -> Data {
        stream.open()
        defer { stream.close() }
        var data = Data()
        var buffer = [UInt8](repeating: 0, count: 4096)
        while stream.hasBytesAvailable {
            let read = stream.read(&buffer, maxLength: buffer.count)
            if read <= 0 { break }
            data.append(buffer, count: read)
        }
        return data
    }
}
#endif

final class ServerCapabilityMethodTests: XCTestCase {
    private let appId = "dev.smush.servercaps"
    private let appUuid = "11111111-2222-4333-8444-555555555555"
    private let sampleJobId = "3f2a1b6c-0d0e-4a5b-8c9d-000000000001"

    #if !os(watchOS)
    override func tearDown() {
        ServerCapabilityMockRouter.shared.setHandler(nil)
        super.tearDown()
    }
    #endif

    private func makeBroker(
        serverClient: (any ServerCapabilityClient)? = nil
    ) -> (CapabilityBroker, URL) {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-server-caps-\(UUID().uuidString)", isDirectory: true)
        let broker = CapabilityBroker(baseDirectory: dir, serverClient: serverClient)
        return (broker, dir)
    }

    private func allServerContext(grants: Set<String> = ["jobs.submit", "connections", "ai.chat", "backend"]) -> CapabilityBroker.AppContext {
        CapabilityBroker.AppContext(
            appId: appId,
            deviceId: "dev-1",
            generation: 1,
            grantedCapabilities: grants,
            serverId: "srv-1",
            appUuid: appUuid
        )
    }

    func testNilServerClientReturnsUnavailableAfterGrantCheck() async throws {
        let (broker, dir) = makeBroker(serverClient: nil)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ungranted = CapabilityBroker.AppContext(appId: appId, appUuid: appUuid)
        let granted = allServerContext()

        let methodsAndArgs: [(String, [String: JSONValue])] = [
            ("jobs.submit", ["type": "work.run", "input": ["a": 1], "idempotencyKey": "idem-0001"]),
            ("jobs.get", ["id": .string(sampleJobId)]),
            ("jobs.list", [:]),
            ("jobs.cancel", ["id": .string(sampleJobId)]),
            ("connections.list", [:]),
            ("connections.request", ["alias": "weather", "method": "GET", "path": "/v1/forecast"]),
            ("ai.chat", ["messages": [.object(["role": "user", "content": "hi"])]]),
            ("backend.request", ["method": "GET", "path": "/v1/items"])
        ]

        for (method, args) in methodsAndArgs {
            let deniedResp = await broker.handle(
                BridgeRequest(requestId: "d-\(method)", method: method, args: args),
                context: ungranted
            )
            XCTAssertFalse(deniedResp.ok, method)
            XCTAssertEqual(deniedResp.error?.code, .DENIED, method)

            let unavailResp = await broker.handle(
                BridgeRequest(requestId: "u-\(method)", method: method, args: args),
                context: granted
            )
            XCTAssertFalse(unavailResp.ok, method)
            XCTAssertEqual(unavailResp.error?.code, .UNAVAILABLE, method)
        }
    }

    func testFakeClientDispatchesAllEightMethodsAndValidatesGrantsAndArgs() async throws {
        let fake = FakeServerCapabilityClient()
        let (broker, dir) = makeBroker(serverClient: fake)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ctx = allServerContext()
        await fake.setHandler { call in
            switch call.method {
            case "jobs.submit":
                return .object(["id": .string("3f2a1b6c-0d0e-4a5b-8c9d-000000000001"), "state": "queued"])
            case "jobs.get":
                return .object([
                    "id": .string("3f2a1b6c-0d0e-4a5b-8c9d-000000000001"),
                    "type": "work.run",
                    "state": "succeeded",
                    "attempts": 1,
                    "createdAt": "2026-02-03T07:00:00Z",
                    "updatedAt": "2026-02-03T07:00:05Z"
                ])
            case "jobs.list":
                return .object(["jobs": []])
            case "jobs.cancel":
                return .object(["id": .string("3f2a1b6c-0d0e-4a5b-8c9d-000000000001"), "state": "cancelled"])
            case "connections.list":
                return .array([
                    .object(["alias": "weather", "methods": ["GET"], "pathPrefixes": ["/v1/forecast"]])
                ])
            case "connections.request":
                return .object(["status": 200, "headers": [:], "body": ["tempC": 4], "truncated": false])
            case "ai.chat":
                return .object(["content": "ok", "model": "fake-1", "finishReason": "stop"])
            case "backend.request":
                return .object(["status": 201, "headers": [:], "body": ["id": "1"]])
            default:
                throw SmushError(code: .UNAVAILABLE, message: "unexpected")
            }
        }

        // Dispatch all 8 methods.
        let r1 = await broker.handle(
            BridgeRequest(requestId: "1", method: "jobs.submit", args: [
                "type": "work.run",
                "input": ["day": "2026-02-03"],
                "idempotencyKey": "idem-0001"
            ]),
            context: ctx
        )
        XCTAssertTrue(r1.ok)
        XCTAssertEqual(r1.result?["state"]?.stringValue, "queued")

        let r2 = await broker.handle(
            BridgeRequest(requestId: "2", method: "jobs.get", args: ["id": .string(sampleJobId)]),
            context: ctx
        )
        XCTAssertTrue(r2.ok)
        XCTAssertEqual(r2.result?["attempts"]?.intValue, 1)

        let r3 = await broker.handle(
            BridgeRequest(requestId: "3", method: "jobs.list", args: ["state": "running", "limit": 10]),
            context: ctx
        )
        XCTAssertTrue(r3.ok)
        XCTAssertEqual(r3.result?["jobs"]?.arrayValue?.count, 0)

        let r4 = await broker.handle(
            BridgeRequest(requestId: "4", method: "jobs.cancel", args: ["id": .string(sampleJobId)]),
            context: ctx
        )
        XCTAssertTrue(r4.ok)
        XCTAssertEqual(r4.result?["state"]?.stringValue, "cancelled")

        let r5 = await broker.handle(
            BridgeRequest(requestId: "5", method: "connections.list", args: [:]),
            context: ctx
        )
        XCTAssertTrue(r5.ok)
        XCTAssertEqual(r5.result?.arrayValue?.first?["alias"]?.stringValue, "weather")

        let r6 = await broker.handle(
            BridgeRequest(requestId: "6", method: "connections.request", args: [
                "alias": "weather",
                "method": "GET",
                "path": "/v1/forecast"
            ]),
            context: ctx
        )
        XCTAssertTrue(r6.ok)
        XCTAssertEqual(r6.result?["status"]?.intValue, 200)

        let r7 = await broker.handle(
            BridgeRequest(requestId: "7", method: "ai.chat", args: [
                "messages": [.object(["role": "user", "content": "Hello"])]
            ]),
            context: ctx
        )
        XCTAssertTrue(r7.ok)
        XCTAssertEqual(r7.result?["content"]?.stringValue, "ok")

        let r8 = await broker.handle(
            BridgeRequest(requestId: "8", method: "backend.request", args: [
                "method": "POST",
                "path": "/v1/entries",
                "body": ["body": "idea"],
                "idempotencyKey": "idem-back-1"
            ]),
            context: ctx
        )
        XCTAssertTrue(r8.ok)
        XCTAssertEqual(r8.result?["status"]?.intValue, 201)

        let recorded = await fake.calls
        XCTAssertEqual(recorded.count, 8)
        XCTAssertEqual(recorded[0].appUuid, appUuid)
        XCTAssertEqual(recorded[0].idempotencyKey, "idem-0001")
        XCTAssertNil(recorded[1].idempotencyKey) // jobs.get is a query
        XCTAssertNil(recorded[2].idempotencyKey) // jobs.list is a query
        XCTAssertNotNil(recorded[3].idempotencyKey) // jobs.cancel is a mutation -> fresh UUID
        XCTAssertNil(recorded[4].idempotencyKey) // connections.list is a query
        XCTAssertNotNil(recorded[5].idempotencyKey) // connections.request is a mutation -> fresh UUID
        XCTAssertNotNil(recorded[6].idempotencyKey) // ai.chat is a mutation -> fresh UUID
        XCTAssertEqual(recorded[7].idempotencyKey, "idem-back-1")

        // ai.models remains unimplemented -> UNAVAILABLE even with ai.chat grant & serverClient
        let modelsResp = await broker.handle(
            BridgeRequest(requestId: "9", method: "ai.models", args: [:]),
            context: ctx
        )
        XCTAssertFalse(modelsResp.ok)
        XCTAssertEqual(modelsResp.error?.code, .UNAVAILABLE)

        // Setter swaps serverClient dynamically
        await broker.setServerClient(nil)
        let afterClear = await broker.handle(
            BridgeRequest(requestId: "10", method: "connections.list", args: [:]),
            context: ctx
        )
        XCTAssertFalse(afterClear.ok)
        XCTAssertEqual(afterClear.error?.code, .UNAVAILABLE)
    }

    func testArgValidationRejectsMalformedInputsBeforeCallingServerClient() async throws {
        let fake = FakeServerCapabilityClient()
        let (broker, dir) = makeBroker(serverClient: fake)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ctx = allServerContext()

        let invalidRequests: [BridgeRequest] = [
            BridgeRequest(requestId: "iv-1", method: "jobs.submit", args: ["type": "BAD", "input": 1, "idempotencyKey": "idem-0001"]),
            BridgeRequest(requestId: "iv-2", method: "jobs.submit", args: ["type": "work.run", "input": 1, "idempotencyKey": "short"]),
            BridgeRequest(requestId: "iv-3", method: "jobs.submit", args: ["type": "work.run", "input": 1, "idempotencyKey": "idem-0001", "extra": true]),
            BridgeRequest(requestId: "iv-4", method: "jobs.get", args: ["id": "not-a-uuid"]),
            BridgeRequest(requestId: "iv-5", method: "jobs.list", args: ["limit": 201]),
            BridgeRequest(requestId: "iv-6", method: "jobs.list", args: ["state": "bogus"]),
            BridgeRequest(requestId: "iv-7", method: "jobs.cancel", args: ["id": "not-a-uuid"]),
            BridgeRequest(requestId: "iv-8", method: "connections.list", args: ["unexpected": 1]),
            BridgeRequest(requestId: "iv-9", method: "connections.request", args: ["alias": "weather", "method": "TRACE", "path": "/v1"]),
            BridgeRequest(requestId: "iv-10", method: "connections.request", args: ["alias": "weather", "method": "GET", "path": "no-leading-slash"]),
            BridgeRequest(requestId: "iv-11", method: "ai.chat", args: ["messages": []]),
            BridgeRequest(requestId: "iv-12", method: "ai.chat", args: ["messages": [.object(["role": "tool", "content": "hi"])]]),
            BridgeRequest(requestId: "iv-13", method: "backend.request", args: ["method": "GET", "path": "/../secret"]),
            BridgeRequest(requestId: "iv-14", method: "backend.request", args: ["method": "POST", "path": "/v1", "idempotencyKey": "bad"])
        ]

        for req in invalidRequests {
            let resp = await broker.handle(req, context: ctx)
            XCTAssertFalse(resp.ok, req.requestId)
            XCTAssertEqual(resp.error?.code, .INVALID_ARGUMENT, req.requestId)
        }

        let recordedCount = await fake.calls.count
        XCTAssertEqual(recordedCount, 0)
    }

    func testMissingAppUuidReturnsUnavailable() async throws {
        let fake = FakeServerCapabilityClient()
        let (broker, dir) = makeBroker(serverClient: fake)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ctxNoUuid = CapabilityBroker.AppContext(
            appId: appId,
            deviceId: "dev-1",
            generation: 1,
            grantedCapabilities: ["connections"],
            serverId: "srv-1",
            appUuid: nil
        )
        let resp = await broker.handle(
            BridgeRequest(requestId: "no-uuid", method: "connections.list", args: [:]),
            context: ctxNoUuid
        )
        XCTAssertFalse(resp.ok)
        XCTAssertEqual(resp.error?.code, .UNAVAILABLE)

        let recordedCount = await fake.calls.count
        XCTAssertEqual(recordedCount, 0)
    }

    func testCapabilitiesStatusReflectsServerClientAndAppUuid() async throws {
        let fake = FakeServerCapabilityClient()
        let (broker, dir) = makeBroker(serverClient: nil)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ctx = allServerContext()
        let beforeClient = await broker.handle(
            BridgeRequest(requestId: "st-1", method: "capabilities.status", args: ["method": "ai.chat"]),
            context: ctx
        )
        XCTAssertTrue(beforeClient.ok)
        XCTAssertEqual(beforeClient.result?["supported"]?.boolValue, true)
        XCTAssertEqual(beforeClient.result?["configured"]?.boolValue, false)
        XCTAssertEqual(beforeClient.result?["available"]?.boolValue, false)
        XCTAssertEqual(beforeClient.result?["reason"]?.stringValue, "not_configured")

        await broker.setServerClient(fake)
        let afterClient = await broker.handle(
            BridgeRequest(requestId: "st-2", method: "capabilities.status", args: ["method": "ai.chat"]),
            context: ctx
        )
        XCTAssertTrue(afterClient.ok)
        XCTAssertEqual(afterClient.result?["supported"]?.boolValue, true)
        XCTAssertEqual(afterClient.result?["configured"]?.boolValue, true)
        XCTAssertEqual(afterClient.result?["available"]?.boolValue, true)
        XCTAssertNil(afterClient.result?["reason"])
    }

    func testBrokerMapsThrownErrorsFromServerClient() async throws {
        let fake = FakeServerCapabilityClient()
        let (broker, dir) = makeBroker(serverClient: fake)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ctx = allServerContext()
        let errorCases: [(Error, SmushErrorCode)] = [
            (APIClientError.httpError(statusCode: 401, problem: SmushError(code: .UNAUTHENTICATED, message: "unauth")), .DENIED),
            (APIClientError.httpError(statusCode: 403, problem: SmushError(code: .FORBIDDEN, message: "forbidden")), .DENIED),
            (APIClientError.httpError(statusCode: 404, problem: SmushError(code: .NOT_FOUND, message: "missing")), .NOT_FOUND),
            (APIClientError.httpError(statusCode: 409, problem: SmushError(code: .CONFLICT, message: "conflict")), .CONFLICT),
            (APIClientError.httpError(statusCode: 413, problem: nil), .QUOTA),
            (APIClientError.httpError(statusCode: 429, problem: SmushError(code: .QUOTA, message: "rate limit")), .QUOTA),
            (URLError(.timedOut), .TIMEOUT),
            (URLError(.notConnectedToInternet), .OFFLINE),
            (APIClientError.httpError(statusCode: 500, problem: nil), .INTERNAL)
        ]

        for (idx, pair) in errorCases.enumerated() {
            await fake.setHandler { _ in throw pair.0 }
            let resp = await broker.handle(
                BridgeRequest(requestId: "err-\(idx)", method: "jobs.get", args: ["id": .string(sampleJobId)]),
                context: ctx
            )
            XCTAssertFalse(resp.ok)
            XCTAssertEqual(resp.error?.code, pair.1, "Case \(idx)")
        }
    }

    #if !os(watchOS)
    private func makeMockClient(
        baseURL: URL = URL(string: "https://server-caps.smush.invalid")!
    ) throws -> (DPoPServerCapabilityClient, URL) {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [ServerCapabilityMockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        try apiClient.pinServerSPKI(Data(repeating: 7, count: 32).base64EncodedString(), for: baseURL)
        let key = DeviceKey.ephemeralForTesting()
        let client = DPoPServerCapabilityClient(
            baseURL: baseURL,
            accessTokenProvider: { "fake-access-token" },
            deviceKey: key,
            apiClient: apiClient
        )
        return (client, baseURL)
    }

    func testDPoPServerCapabilityClientRoutesHeadersAndMappings() async throws {
        let (client, baseURL) = try makeMockClient()
        let targetUuid = appUuid
        let jobId = sampleJobId

        // 1. jobs.submit
        ServerCapabilityMockRouter.shared.setHandler { req in
            let response = HTTPURLResponse(url: req.url ?? baseURL, statusCode: 201, httpVersion: nil, headerFields: nil)!
            let payload = """
            {"id":"\(jobId)","appId":"\(targetUuid)","type":"entries.summarize","state":"queued","attempt":0,"maxAttempts":3,"createdAt":"2026-02-03T07:00:00Z","updatedAt":"2026-02-03T07:00:00Z","finishedAt":null,"result":null,"error":null}
            """
            return (response, Data(payload.utf8))
        }
        let submitResult = try await client.call(
            method: "jobs.submit",
            args: ["type": "entries.summarize", "input": ["day": "2026-02-03"], "idempotencyKey": "idem-0002"],
            appId: appId,
            appUuid: targetUuid,
            idempotencyKey: "idem-0002"
        )
        XCTAssertEqual(submitResult, .object(["id": .string(jobId), "state": "queued"]))
        let submitReqs = ServerCapabilityMockRouter.shared.takeRequests()
        XCTAssertEqual(submitReqs.count, 1)
        let submitReq = try XCTUnwrap(submitReqs.first)
        XCTAssertEqual(submitReq.httpMethod, "POST")
        XCTAssertEqual(submitReq.url?.path, "/api/v1/apps/\(targetUuid)/jobs")
        XCTAssertNil(submitReq.url?.query)
        XCTAssertEqual(submitReq.value(forHTTPHeaderField: "Authorization"), "DPoP fake-access-token")
        XCTAssertFalse((submitReq.value(forHTTPHeaderField: "DPoP") ?? "").isEmpty)
        XCTAssertEqual(submitReq.value(forHTTPHeaderField: "Idempotency-Key"), "idem-0002")
        let submitBody = try JSONDecoder().decode(JSONValue.self, from: try XCTUnwrap(submitReq.httpBody))
        XCTAssertEqual(submitBody, .object([
            "type": "entries.summarize",
            "payload": ["day": "2026-02-03"],
            "idempotencyKey": "idem-0002"
        ]))

        // 2. jobs.get (GET /api/v1/jobs/{jobId}?app={uuid})
        ServerCapabilityMockRouter.shared.setHandler { req in
            let response = HTTPURLResponse(url: req.url ?? baseURL, statusCode: 200, httpVersion: nil, headerFields: nil)!
            let payload = """
            {"id":"\(jobId)","appId":"\(targetUuid)","type":"entries.summarize","state":"failed","attempt":2,"maxAttempts":3,"createdAt":"2026-02-03T07:00:00Z","updatedAt":"2026-02-03T07:00:12Z","finishedAt":"2026-02-03T07:00:12Z","result":null,"error":{"code":"INTERNAL","message":"boom","retryable":false}}
            """
            return (response, Data(payload.utf8))
        }
        let getResult = try await client.call(
            method: "jobs.get",
            args: ["id": .string(jobId)],
            appId: appId,
            appUuid: targetUuid,
            idempotencyKey: nil
        )
        XCTAssertEqual(getResult, .object([
            "id": .string(jobId),
            "type": "entries.summarize",
            "state": "failed",
            "attempts": 2,
            "createdAt": "2026-02-03T07:00:00Z",
            "updatedAt": "2026-02-03T07:00:12Z",
            "error": "INTERNAL: boom"
        ]))
        let getReq = try XCTUnwrap(ServerCapabilityMockRouter.shared.takeRequests().first)
        XCTAssertEqual(getReq.httpMethod, "GET")
        XCTAssertEqual(getReq.url?.path, "/api/v1/jobs/\(jobId)")
        XCTAssertEqual(URLComponents(url: try XCTUnwrap(getReq.url), resolvingAgainstBaseURL: false)?.queryItems, [
            URLQueryItem(name: "app", value: targetUuid)
        ])
        XCTAssertEqual(getReq.value(forHTTPHeaderField: "Authorization"), "DPoP fake-access-token")
        XCTAssertFalse((getReq.value(forHTTPHeaderField: "DPoP") ?? "").isEmpty)
        XCTAssertNil(getReq.value(forHTTPHeaderField: "Idempotency-Key"))

        // 3. jobs.list (GET /api/v1/apps/{uuid}/jobs?state=running&limit=10)
        ServerCapabilityMockRouter.shared.setHandler { req in
            let response = HTTPURLResponse(url: req.url ?? baseURL, statusCode: 200, httpVersion: nil, headerFields: nil)!
            let payload = """
            {"items":[{"id":"\(jobId)","appId":"\(targetUuid)","type":"entries.summarize","state":"running","attempt":1,"maxAttempts":3,"createdAt":"2026-02-03T07:00:00Z","updatedAt":"2026-02-03T07:00:02Z","finishedAt":null,"result":null,"error":null}],"nextCursor":null}
            """
            return (response, Data(payload.utf8))
        }
        let listResult = try await client.call(
            method: "jobs.list",
            args: ["state": "running", "limit": 10],
            appId: appId,
            appUuid: targetUuid,
            idempotencyKey: nil
        )
        XCTAssertEqual(listResult, .object([
            "jobs": [
                .object([
                    "id": .string(jobId),
                    "type": "entries.summarize",
                    "state": "running",
                    "attempts": 1,
                    "createdAt": "2026-02-03T07:00:00Z",
                    "updatedAt": "2026-02-03T07:00:02Z"
                ])
            ]
        ]))
        let listReq = try XCTUnwrap(ServerCapabilityMockRouter.shared.takeRequests().first)
        XCTAssertEqual(listReq.httpMethod, "GET")
        XCTAssertEqual(listReq.url?.path, "/api/v1/apps/\(targetUuid)/jobs")
        XCTAssertEqual(URLComponents(url: try XCTUnwrap(listReq.url), resolvingAgainstBaseURL: false)?.queryItems, [
            URLQueryItem(name: "state", value: "running"),
            URLQueryItem(name: "limit", value: "10")
        ])
        XCTAssertNil(listReq.value(forHTTPHeaderField: "Idempotency-Key"))

        // 4. jobs.cancel (POST /api/v1/jobs/{jobId}/cancel?app={uuid})
        ServerCapabilityMockRouter.shared.setHandler { req in
            let response = HTTPURLResponse(url: req.url ?? baseURL, statusCode: 200, httpVersion: nil, headerFields: nil)!
            let payload = """
            {"id":"\(jobId)","appId":"\(targetUuid)","type":"entries.summarize","state":"cancel_requested","attempt":1,"maxAttempts":3,"createdAt":"2026-02-03T07:00:00Z","updatedAt":"2026-02-03T07:00:05Z","finishedAt":null,"result":null,"error":null}
            """
            return (response, Data(payload.utf8))
        }
        let cancelResult = try await client.call(
            method: "jobs.cancel",
            args: ["id": .string(jobId)],
            appId: appId,
            appUuid: targetUuid,
            idempotencyKey: nil
        )
        XCTAssertEqual(cancelResult, .object(["id": .string(jobId), "state": "running"]))
        let cancelReq = try XCTUnwrap(ServerCapabilityMockRouter.shared.takeRequests().first)
        XCTAssertEqual(cancelReq.httpMethod, "POST")
        XCTAssertEqual(cancelReq.url?.path, "/api/v1/jobs/\(jobId)/cancel")
        XCTAssertEqual(URLComponents(url: try XCTUnwrap(cancelReq.url), resolvingAgainstBaseURL: false)?.queryItems, [
            URLQueryItem(name: "app", value: targetUuid)
        ])
        XCTAssertEqual(cancelReq.value(forHTTPHeaderField: "Authorization"), "DPoP fake-access-token")
        XCTAssertFalse((cancelReq.value(forHTTPHeaderField: "DPoP") ?? "").isEmpty)
        XCTAssertFalse((cancelReq.value(forHTTPHeaderField: "Idempotency-Key") ?? "").isEmpty)

        // 5. connections.list (GET /api/v1/apps/{uuid}/connections)
        ServerCapabilityMockRouter.shared.setHandler { req in
            let response = HTTPURLResponse(url: req.url ?? baseURL, statusCode: 200, httpVersion: nil, headerFields: nil)!
            let payload = """
            {"items":[{"alias":"weather","methods":["GET"],"pathPrefixes":["/v1/forecast"]}],"nextCursor":null}
            """
            return (response, Data(payload.utf8))
        }
        let connListResult = try await client.call(
            method: "connections.list",
            args: [:],
            appId: appId,
            appUuid: targetUuid,
            idempotencyKey: nil
        )
        XCTAssertEqual(connListResult, .array([
            .object(["alias": "weather", "methods": ["GET"], "pathPrefixes": ["/v1/forecast"]])
        ]))
        let connListReq = try XCTUnwrap(ServerCapabilityMockRouter.shared.takeRequests().first)
        XCTAssertEqual(connListReq.httpMethod, "GET")
        XCTAssertEqual(connListReq.url?.path, "/api/v1/apps/\(targetUuid)/connections")
        XCTAssertNil(connListReq.value(forHTTPHeaderField: "Idempotency-Key"))

        // 6. connections.request (POST /api/v1/apps/{uuid}/connections/{alias}/request)
        ServerCapabilityMockRouter.shared.setHandler { req in
            let response = HTTPURLResponse(url: req.url ?? baseURL, statusCode: 200, httpVersion: nil, headerFields: nil)!
            let payload = """
            {"status":200,"headers":{"content-type":"application/json"},"body":{"tempC":4},"truncated":false}
            """
            return (response, Data(payload.utf8))
        }
        let connReqResult = try await client.call(
            method: "connections.request",
            args: [
                "alias": "weather",
                "method": "GET",
                "path": "/v1/forecast",
                "query": ["city": "Boston"]
            ],
            appId: appId,
            appUuid: targetUuid,
            idempotencyKey: nil
        )
        XCTAssertEqual(connReqResult, .object([
            "status": 200,
            "headers": ["content-type": "application/json"],
            "body": ["tempC": 4],
            "truncated": false
        ]))
        let connReq = try XCTUnwrap(ServerCapabilityMockRouter.shared.takeRequests().first)
        XCTAssertEqual(connReq.httpMethod, "POST")
        XCTAssertEqual(connReq.url?.path, "/api/v1/apps/\(targetUuid)/connections/weather/request")
        XCTAssertEqual(connReq.value(forHTTPHeaderField: "Authorization"), "DPoP fake-access-token")
        XCTAssertFalse((connReq.value(forHTTPHeaderField: "Idempotency-Key") ?? "").isEmpty)
        let connBody = try JSONDecoder().decode(JSONValue.self, from: try XCTUnwrap(connReq.httpBody))
        XCTAssertEqual(connBody, .object([
            "method": "GET",
            "path": "/v1/forecast",
            "query": ["city": "Boston"]
        ]))

        // 7. ai.chat (POST /api/v1/providers/{alias}/chat?app={uuid}, default alias when omitted)
        ServerCapabilityMockRouter.shared.setHandler { req in
            let response = HTTPURLResponse(url: req.url ?? baseURL, statusCode: 200, httpVersion: nil, headerFields: nil)!
            let payload = """
            {"content":"Hello back","model":"fake-chat-1","finishReason":"stop","usage":{"totalTokens":12}}
            """
            return (response, Data(payload.utf8))
        }
        let chatResult = try await client.call(
            method: "ai.chat",
            args: [
                "messages": [.object(["role": "user", "content": "Hello"])],
                "maxTokens": 100
            ],
            appId: appId,
            appUuid: targetUuid,
            idempotencyKey: nil
        )
        XCTAssertEqual(chatResult, .object([
            "content": "Hello back",
            "model": "fake-chat-1",
            "finishReason": "stop"
        ]))
        let chatReq = try XCTUnwrap(ServerCapabilityMockRouter.shared.takeRequests().first)
        XCTAssertEqual(chatReq.httpMethod, "POST")
        XCTAssertEqual(chatReq.url?.path, "/api/v1/providers/default/chat")
        XCTAssertEqual(URLComponents(url: try XCTUnwrap(chatReq.url), resolvingAgainstBaseURL: false)?.queryItems, [
            URLQueryItem(name: "app", value: targetUuid)
        ])
        XCTAssertFalse((chatReq.value(forHTTPHeaderField: "Idempotency-Key") ?? "").isEmpty)
        let chatBody = try JSONDecoder().decode(JSONValue.self, from: try XCTUnwrap(chatReq.httpBody))
        XCTAssertEqual(chatBody, .object([
            "messages": [.object(["role": "user", "content": "Hello"])],
            "maxTokens": 100
        ]))

        // 8. backend.request POST (with caller idempotencyKey) and GET (no body, no Idempotency-Key)
        ServerCapabilityMockRouter.shared.setHandler { req in
            let response = HTTPURLResponse(url: req.url ?? baseURL, statusCode: 200, httpVersion: nil, headerFields: nil)!
            let payload = """
            {"status":204}
            """
            return (response, Data(payload.utf8))
        }
        let backendPost = try await client.call(
            method: "backend.request",
            args: [
                "method": "POST",
                "path": "/v1/entries",
                "body": ["text": "idea"],
                "idempotencyKey": "idem-be-01"
            ],
            appId: appId,
            appUuid: targetUuid,
            idempotencyKey: "idem-be-01"
        )
        XCTAssertEqual(backendPost, .object(["status": 204, "headers": [:], "body": .null]))
        let bePostReq = try XCTUnwrap(ServerCapabilityMockRouter.shared.takeRequests().first)
        XCTAssertEqual(bePostReq.httpMethod, "POST")
        XCTAssertEqual(bePostReq.url?.path, "/api/v1/apps/\(targetUuid)/backend/v1/entries")
        XCTAssertEqual(bePostReq.value(forHTTPHeaderField: "Idempotency-Key"), "idem-be-01")
        let bePostBody = try JSONDecoder().decode(JSONValue.self, from: try XCTUnwrap(bePostReq.httpBody))
        XCTAssertEqual(bePostBody, .object(["text": "idea"]))

        _ = try await client.call(
            method: "backend.request",
            args: ["method": "GET", "path": "/v1/entries"],
            appId: appId,
            appUuid: targetUuid,
            idempotencyKey: nil
        )
        let beGetReq = try XCTUnwrap(ServerCapabilityMockRouter.shared.takeRequests().first)
        XCTAssertEqual(beGetReq.httpMethod, "GET")
        XCTAssertEqual(beGetReq.url?.path, "/api/v1/apps/\(targetUuid)/backend/v1/entries")
        XCTAssertNil(beGetReq.httpBody)
        XCTAssertNil(beGetReq.value(forHTTPHeaderField: "Idempotency-Key"))
    }

    func testDPoPServerCapabilityClientMapsHTTPAndTransportErrors() async throws {
        let (client, baseURL) = try makeMockClient()

        let httpStatusCases: [(Int, String, SmushErrorCode)] = [
            (401, #"{"error":{"code":"UNAUTHENTICATED","message":"unauthorized","retryable":false}}"#, .DENIED),
            (403, #"{"error":{"code":"FORBIDDEN","message":"forbidden","retryable":false}}"#, .DENIED),
            (404, #"{"error":{"code":"NOT_FOUND","message":"not found","retryable":false}}"#, .NOT_FOUND),
            (409, #"{"error":{"code":"CONFLICT","message":"conflict","retryable":false}}"#, .CONFLICT),
            (413, "", .QUOTA),
            (429, #"{"error":{"code":"QUOTA","message":"rate limited","retryable":true}}"#, .QUOTA),
            (500, "", .INTERNAL),
            (502, "", .INTERNAL),
            (503, "", .INTERNAL)
        ]

        for (status, body, expected) in httpStatusCases {
            ServerCapabilityMockRouter.shared.setHandler { req in
                let response = HTTPURLResponse(url: req.url ?? baseURL, statusCode: status, httpVersion: nil, headerFields: nil)!
                return (response, Data(body.utf8))
            }
            do {
                _ = try await client.call(
                    method: "connections.list",
                    args: [:],
                    appId: appId,
                    appUuid: appUuid,
                    idempotencyKey: nil
                )
                XCTFail("Expected error for HTTP \(status)")
            } catch let err as SmushError {
                XCTAssertEqual(err.code, expected, "HTTP \(status)")
            }
        }

        let transportCases: [(URLError.Code, SmushErrorCode)] = [
            (.timedOut, .TIMEOUT),
            (.notConnectedToInternet, .OFFLINE),
            (.cannotConnectToHost, .OFFLINE)
        ]

        for (urlCode, expected) in transportCases {
            ServerCapabilityMockRouter.shared.setHandler { _ in
                throw URLError(urlCode)
            }
            do {
                _ = try await client.call(
                    method: "connections.list",
                    args: [:],
                    appId: appId,
                    appUuid: appUuid,
                    idempotencyKey: nil
                )
                XCTFail("Expected error for URLError \(urlCode)")
            } catch let err as SmushError {
                XCTAssertEqual(err.code, expected, "URLError \(urlCode)")
            }
        }
    }
    #endif
}
