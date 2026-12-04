import Foundation
import XCTest
@testable import SmushCore

final class LiveTLSTests: XCTestCase {
    private struct Descriptor: Decodable {
        let baseURL: String
        let secondaryURL: String
        let pinA: String
        let pinB: String
    }

    private struct LoadedConfig {
        let baseURL: URL
        let secondaryURL: URL
        let pinA: String
        let pinB: String
    }

    private func loadConfig() throws -> LoadedConfig {
        guard let path = ProcessInfo.processInfo.environment["SMUSH_TLS_DESCRIPTOR"]?
            .trimmingCharacters(in: .whitespacesAndNewlines),
              !path.isEmpty else {
            throw XCTSkip(
                "SMUSH_TLS_DESCRIPTOR is not set; live TLS simulator tests require the local TLS test server (pass TEST_RUNNER_SMUSH_TLS_DESCRIPTOR to xcodebuild)."
            )
        }
        let data = try Data(contentsOf: URL(fileURLWithPath: path))
        let desc = try JSONDecoder().decode(Descriptor.self, from: data)
        guard let baseURL = URL(string: desc.baseURL),
              let secondaryURL = URL(string: desc.secondaryURL) else {
            XCTFail("Invalid URLs in SMUSH_TLS_DESCRIPTOR at \(path)")
            throw APIClientError.invalidBaseURL
        }
        return LoadedConfig(
            baseURL: baseURL,
            secondaryURL: secondaryURL,
            pinA: desc.pinA,
            pinB: desc.pinB
        )
    }

    func testMatchingPinPingAndServerInfoSucceed() async throws {
        let config = try loadConfig()
        let key = DeviceKey.ephemeralForTesting()

        let clientA = APIClient()
        try clientA.pinServerSPKI(config.pinA, for: config.baseURL)
        try await clientA.sendAuthenticatedDPoPRequest(
            method: "GET",
            path: "/ping",
            baseURL: config.baseURL,
            key: key,
            accessToken: "live-tls-test-token"
        )
        let info = try await clientA.fetchServerInfo(baseURL: config.baseURL)
        XCTAssertEqual(info.protocolVersion, 1)
        XCTAssertEqual(info.serverId, "smush-live-tls")

        let clientB = APIClient()
        try clientB.pinServerSPKI(config.pinB, for: config.secondaryURL)
        try await clientB.sendAuthenticatedDPoPRequest(
            method: "GET",
            path: "/ping",
            baseURL: config.secondaryURL,
            key: key,
            accessToken: "live-tls-test-token"
        )
    }

    func testMismatchedPinRejectedWithPinMismatchError() async throws {
        let config = try loadConfig()
        XCTAssertNotEqual(config.pinA, config.pinB)
        let key = DeviceKey.ephemeralForTesting()

        let clientA = APIClient()
        try clientA.pinServerSPKI(config.pinB, for: config.baseURL)
        do {
            try await clientA.sendAuthenticatedDPoPRequest(
                method: "GET",
                path: "/ping",
                baseURL: config.baseURL,
                key: key,
                accessToken: "live-tls-test-token"
            )
            XCTFail("Expected pin mismatch error for primary listener")
        } catch APIClientError.untrustedServerCertificate(let message) {
            XCTAssertTrue(
                message.localizedCaseInsensitiveContains("mismatch"),
                "Expected pin mismatch message, got: \(message)"
            )
        } catch {
            XCTFail("Expected APIClientError.untrustedServerCertificate, got: \(error)")
        }

        let clientB = APIClient()
        try clientB.pinServerSPKI(config.pinA, for: config.secondaryURL)
        do {
            _ = try await clientB.fetchServerInfo(baseURL: config.secondaryURL)
            XCTFail("Expected pin mismatch error for secondary listener")
        } catch APIClientError.untrustedServerCertificate(let message) {
            XCTAssertTrue(
                message.localizedCaseInsensitiveContains("mismatch"),
                "Expected pin mismatch message, got: \(message)"
            )
        } catch {
            XCTFail("Expected APIClientError.untrustedServerCertificate, got: \(error)")
        }
    }

    func testSameOriginRedirectIsFollowed() async throws {
        let config = try loadConfig()
        let key = DeviceKey.ephemeralForTesting()
        let nonce = UUID().uuidString.lowercased()

        let client = APIClient()
        try client.pinServerSPKI(config.pinA, for: config.baseURL)

        try await client.sendAuthenticatedDPoPRequest(
            method: "GET",
            path: "/case/same-origin/\(nonce)/ping",
            baseURL: config.baseURL,
            key: key,
            accessToken: "live-tls-test-token"
        )

        let info = try await client.fetchServerInfo(
            baseURL: config.baseURL.appendingPathComponent("case/same-origin/\(nonce)")
        )
        XCTAssertEqual(info.serverId, "smush-live-tls")
    }

    func testCrossOriginPortRedirectRefusedAndNeverContacted() async throws {
        let config = try loadConfig()
        let key = DeviceKey.ephemeralForTesting()
        let nonce = UUID().uuidString.lowercased()

        let client = APIClient()
        try client.pinServerSPKI(config.pinA, for: config.baseURL)
        try client.pinServerSPKI(config.pinB, for: config.secondaryURL)

        do {
            try await client.sendAuthenticatedDPoPRequest(
                method: "GET",
                path: "/case/cross-origin-port/\(nonce)/ping",
                baseURL: config.baseURL,
                key: key,
                accessToken: "live-tls-test-token"
            )
            XCTFail("Expected cross-origin port redirect to be refused")
        } catch APIClientError.httpError(let statusCode, _) {
            XCTAssertEqual(statusCode, 302)
        } catch {
            XCTFail("Expected APIClientError.httpError(statusCode: 302), got: \(error)")
        }

        try await client.sendAuthenticatedDPoPRequest(
            method: "GET",
            path: "/journal",
            queryItems: [
                URLQueryItem(name: "path", value: "/evil/\(nonce)"),
                URLQueryItem(name: "expect", value: "0")
            ],
            baseURL: config.baseURL,
            key: key,
            accessToken: "live-tls-test-token"
        )
    }

    func testCrossOriginHostRedirectRefused() async throws {
        let config = try loadConfig()
        let nonce = UUID().uuidString.lowercased()

        let client = APIClient()
        try client.pinServerSPKI(config.pinA, for: config.baseURL)

        do {
            _ = try await client.fetchServerInfo(
                baseURL: config.baseURL.appendingPathComponent("case/cross-origin-host/\(nonce)")
            )
            XCTFail("Expected cross-origin host redirect to be refused")
        } catch APIClientError.httpError(let statusCode, _) {
            XCTAssertEqual(statusCode, 302)
        } catch {
            XCTFail("Expected APIClientError.httpError(statusCode: 302), got: \(error)")
        }
    }

    func testHTTPDowngradeRedirectRefusedAndNeverContacted() async throws {
        let config = try loadConfig()
        let key = DeviceKey.ephemeralForTesting()
        let nonce = UUID().uuidString.lowercased()

        let client = APIClient()
        try client.pinServerSPKI(config.pinA, for: config.baseURL)

        do {
            try await client.sendAuthenticatedDPoPRequest(
                method: "GET",
                path: "/case/http-downgrade/\(nonce)/ping",
                baseURL: config.baseURL,
                key: key,
                accessToken: "live-tls-test-token"
            )
            XCTFail("Expected HTTP downgrade redirect to be refused")
        } catch APIClientError.httpError(let statusCode, _) {
            XCTAssertEqual(statusCode, 302)
        } catch {
            XCTFail("Expected APIClientError.httpError(statusCode: 302), got: \(error)")
        }

        try await client.sendAuthenticatedDPoPRequest(
            method: "GET",
            path: "/journal",
            queryItems: [
                URLQueryItem(name: "path", value: "/downgraded/\(nonce)"),
                URLQueryItem(name: "expect", value: "0")
            ],
            baseURL: config.baseURL,
            key: key,
            accessToken: "live-tls-test-token"
        )
    }

    func testPlainHTTPToNonLoopbackHostRefused() async throws {
        _ = try loadConfig()
        let key = DeviceKey.ephemeralForTesting()
        let nonLoopbackHTTPURLs = [
            try XCTUnwrap(URL(string: "http://smush.example:8443")),
            try XCTUnwrap(URL(string: "http://192.0.2.10:8443"))
        ]

        let client = APIClient()
        for url in nonLoopbackHTTPURLs {
            do {
                _ = try await client.fetchServerInfo(baseURL: url)
                XCTFail("Expected insecureBaseURL rejection for \(url)")
            } catch APIClientError.insecureBaseURL {
                // Expected policy: APIClient refuses all non-HTTPS endpoints.
            } catch {
                XCTFail("Expected APIClientError.insecureBaseURL for \(url), got: \(error)")
            }

            do {
                try await client.sendAuthenticatedDPoPRequest(
                    method: "GET",
                    path: "/ping",
                    baseURL: url,
                    key: key,
                    accessToken: "live-tls-test-token"
                )
                XCTFail("Expected insecureBaseURL rejection for /ping to \(url)")
            } catch APIClientError.insecureBaseURL {
                // Expected.
            } catch {
                XCTFail("Expected APIClientError.insecureBaseURL for /ping to \(url), got: \(error)")
            }
        }
    }

    func testPairingBootstrapRejectsPlatformUntrustedSelfSignedCert() async throws {
        let config = try loadConfig()
        let client = APIClient()
        try client.beginPairingBootstrap(for: config.baseURL, expectedPin: nil)

        do {
            _ = try await client.fetchServerInfo(baseURL: config.baseURL)
            XCTFail("Expected platform-untrusted self-signed leaf to be rejected in TOFU bootstrap")
        } catch APIClientError.untrustedServerCertificate(let message) {
            XCTAssertTrue(
                message.localizedCaseInsensitiveContains("platform trust"),
                "Expected platform trust error, got: \(message)"
            )
        } catch {
            XCTFail("Expected APIClientError.untrustedServerCertificate, got: \(error)")
        }

        XCTAssertNil(client.pinnedServerSPKI(for: config.baseURL))
    }
}
