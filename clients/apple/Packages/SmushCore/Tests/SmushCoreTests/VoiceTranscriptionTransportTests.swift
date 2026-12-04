import Foundation
import XCTest
@testable import SmushCore

#if !os(watchOS)
private final class VoiceTransportProtocol: URLProtocol, @unchecked Sendable {
    private static let lock = NSLock()
    nonisolated(unsafe) private static var captured: URLRequest?

    static func takeRequest() -> URLRequest? {
        lock.lock()
        defer { lock.unlock() }
        let request = captured
        captured = nil
        return request
    }

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        var captured = request
        if captured.httpBody == nil, let stream = request.httpBodyStream {
            stream.open()
            defer { stream.close() }
            var bytes = Data()
            var buffer = [UInt8](repeating: 0, count: 4096)
            while stream.hasBytesAvailable {
                let count = stream.read(&buffer, maxLength: buffer.count)
                if count <= 0 { break }
                bytes.append(buffer, count: count)
            }
            captured.httpBody = bytes
        }
        Self.lock.lock()
        Self.captured = captured
        Self.lock.unlock()
        let response = HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil, headerFields: nil)!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data("{\"text\":\"hello\",\"durationMs\":23}".utf8))
        client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}

final class VoiceTranscriptionTransportTests: XCTestCase {
    func testMultipartTranscriptionRequest() async throws {
        let baseURL = URL(string: "https://voice.smush.invalid")!
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [VoiceTransportProtocol.self]
        let api = APIClient(configuration: configuration)
        try api.pinServerSPKI(Data(repeating: 7, count: 32).base64EncodedString(), for: baseURL)
        let client = DPoPServerCapabilityClient(baseURL: baseURL, accessTokenProvider: { "fake-token" },
                                                deviceKey: .ephemeralForTesting(), apiClient: api)
        let result = try await client.transcribe(audio: Data("fake-audio".utf8), provider: "default",
                                                 appUuid: "11111111-2222-4333-8444-555555555555")
        XCTAssertEqual(result, ["text": "hello", "durationMs": 23])
        let request = try XCTUnwrap(VoiceTransportProtocol.takeRequest())
        XCTAssertEqual(request.url?.path, "/api/v1/providers/default/transcribe")
        XCTAssertEqual(request.url?.query, "app=11111111-2222-4333-8444-555555555555")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Authorization"), "DPoP fake-token")
        XCTAssertTrue(request.value(forHTTPHeaderField: "Content-Type")?.hasPrefix("multipart/form-data; boundary=") == true)
        let body = try XCTUnwrap(request.httpBody)
        let bodyString = try XCTUnwrap(String(data: body, encoding: .utf8))
        XCTAssertTrue(bodyString.contains("name=\"file\"; filename=\"recording.m4a\""))
        XCTAssertTrue(bodyString.contains("fake-audio"))
    }
}
#endif
