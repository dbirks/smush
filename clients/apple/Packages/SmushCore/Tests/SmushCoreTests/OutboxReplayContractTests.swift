import Foundation
import XCTest
@testable import SmushCore

private struct ReplayFixture: Decodable {
    struct Item: Decodable {
        let id, appId, serverId, accountId: String
        let targetGeneration: Int
        let operation, payload, idempotencyKey: String
        let target: String?
        let createdAt, nextAttemptAt: Int64
        let attempts: Int
        let status: OutboxStatus
        let lastError: String?

        var appleItem: OutboxItem {
            OutboxItem(id: id, appId: appId, serverId: serverId, deviceId: accountId,
                       targetGeneration: targetGeneration, operation: operation, payload: payload,
                       idempotencyKey: idempotencyKey, target: target, createdAtMs: createdAt,
                       attempts: attempts, nextAttemptAtMs: nextAttemptAt, status: status, lastError: lastError)
        }
    }
    struct Expected: Decodable {
        let method, path: String
        let query, headers: [String: String]
        let body: JSONValue
    }
    let outboxItem: Item
    let appUuid: String
    let request: Expected
}

private final class ReplayCapture: @unchecked Sendable {
    static let shared = ReplayCapture()
    private let lock = NSLock()
    private var requests: [URLRequest] = []
    func append(_ request: URLRequest) {
        lock.lock(); defer { lock.unlock() }
        requests.append(request)
    }
    func takeAll() -> [URLRequest] {
        lock.lock(); defer { lock.unlock() }
        let result = requests
        requests.removeAll()
        return result
    }
}

private final class ReplayURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        // URLSession hands a URLProtocol the body as `httpBodyStream`, not `httpBody`: keep a copy with the bytes.
        var captured = request
        if captured.httpBody == nil, let stream = request.httpBodyStream {
            captured.httpBody = Self.drain(stream)
        }
        ReplayCapture.shared.append(captured)
        let response = HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil, headerFields: nil)!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data("{}".utf8))
        client?.urlProtocolDidFinishLoading(self)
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

final class OutboxReplayContractTests: XCTestCase {
    func testReplayMatchesSharedRequests() async throws {
        let fixtures = TestResources.fixtureURLs(in: "outbox-replay")
        XCTAssertEqual(fixtures.count, 4)
        let baseURL = URL(string: "https://replay-contract.smush.invalid")!
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [ReplayURLProtocol.self]
        let apiClient = APIClient(configuration: configuration)
        try apiClient.pinServerSPKI(Data(repeating: 1, count: 32).base64EncodedString(), for: baseURL)
        let key = DeviceKey.ephemeralForTesting()
        _ = ReplayCapture.shared.takeAll()
        for url in fixtures {
            let fixture = try JSONDecoder().decode(ReplayFixture.self, from: Data(contentsOf: url))
            try await OutboxReplayHTTP.send(item: fixture.outboxItem.appleItem, appUuid: fixture.appUuid,
                                            baseURL: baseURL, accessToken: "fake-access-token",
                                            deviceKey: key, apiClient: apiClient)
            let requests = ReplayCapture.shared.takeAll()
            XCTAssertEqual(requests.count, 1, url.lastPathComponent)
            let actual = try XCTUnwrap(requests.first)
            let actualURL = try XCTUnwrap(actual.url)
            func substitute(_ value: String) -> String {
                value.replacingOccurrences(of: "{{appUuid}}", with: fixture.appUuid)
            }
            XCTAssertEqual(actual.httpMethod, fixture.request.method, url.lastPathComponent)
            XCTAssertEqual(actualURL.path, substitute(fixture.request.path), url.lastPathComponent)
            let queryItems = URLComponents(url: actualURL, resolvingAgainstBaseURL: false)?.queryItems ?? []
            XCTAssertEqual(queryItems.count, fixture.request.query.count, url.lastPathComponent)
            for (name, value) in fixture.request.query {
                XCTAssertEqual(queryItems.filter { $0.name == name }.map(\.value), [substitute(value)], url.lastPathComponent)
            }
            for (name, value) in fixture.request.headers {
                XCTAssertEqual(actual.value(forHTTPHeaderField: name), value, url.lastPathComponent)
            }
            let body = try XCTUnwrap(actual.httpBody, url.lastPathComponent)
            XCTAssertEqual(try JSONDecoder().decode(JSONValue.self, from: body), fixture.request.body, url.lastPathComponent)
        }
    }
}
