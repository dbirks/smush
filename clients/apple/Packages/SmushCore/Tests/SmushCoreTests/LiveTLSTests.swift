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

    // MARK: - Cold-start TLS warm-up (docs/research/watchos-livetls-flake.md)
    //
    // A freshly launched test-host process pays its first-touch network cost on the very
    // first TLS handshake. On the watchOS simulator that handshake can sit in the cold
    // simulator network path for longer than the live test server's 5 s TLS handshake budget
    // (net/http derives the handshake budget from ReadHeaderTimeout in
    // scripts/livetls/main.go), so the server drops the connection without a TLS
    // close_notify and URLSession reports NSURLError -1200 with stream error -9816
    // (errSSLClosedNoNotify) some 18-27 s later. Only the first TLS-using test in the
    // process pays it, which is why exactly one case flakes on the watch lane.
    //
    // So every test that needs a working pinned connection first proves one round trip on a
    // throwaway client with a bounded retry budget, then runs its security assertions
    // unchanged. Nothing is hidden: a wrong pin, a broken pin validator, a refused self-signed
    // leaf or a dead server all still fail the test - only the cold-start transient codes
    // below are retried, and only inside this helper, and exhausting the budget is a failure.
    //
    // RR36-005 sharpens the failure text: -1200 is also the shape a *rejected pin* takes when the
    // task is cancelled before the trust error is promoted, so a pin regression must not be able to
    // report itself as "cold start exhausted the budget". The exhausted-budget message therefore
    // quotes the last underlying error and, whenever that error was -1200, says explicitly that this
    // may be a pin/trust rejection and prints the pin in force. See the note in
    // `warmedPinnedClient` for why the helper cannot simply read the recorded trust error.

    /// Per-attempt request timeout: roomy for a cold first handshake, bounded well inside the
    /// 300 s per-test execution allowance instead of URLSession's 60 s default.
    private static let warmUpRequestTimeout: TimeInterval = 45

    /// Overall budget for the warm-up round trip, measured on a monotonic clock.
    private static let warmUpBudget: Duration = .seconds(150)

    /// URLSession resource timeout, sized to cover the whole warm-up budget.
    private static let warmUpResourceTimeout: TimeInterval = 180

    private static let warmUpRetryDelay: Duration = .seconds(2)

    private struct TLSWarmUpFailed: LocalizedError {
        let message: String
        var errorDescription: String? { message }
    }

    /// The `NSURLErrorDomain` code of `error`, whether it arrives as a `URLError` or as a bridged
    /// `NSError` from the same domain. Shared by the two predicates below.
    private static func coldStartURLErrorCode(_ error: Error) -> URLError.Code? {
        if let urlError = error as? URLError {
            return urlError.code
        }
        let bridge = error as NSError
        return bridge.domain == NSURLErrorDomain ? URLError.Code(rawValue: bridge.code) : nil
    }

    /// Cold-start transients retried by `warmedPinnedClient(baseURL:pin:)`, and nothing else.
    private static func isColdStartTransient(_ error: Error) -> Bool {
        guard let code = coldStartURLErrorCode(error) else { return false }
        switch code {
        case .timedOut, .cannotFindHost, .cannotConnectToHost, .networkConnectionLost,
             .dnsLookupFailed, .notConnectedToInternet, .dataNotAllowed, .secureConnectionFailed:
            return true
        default:
            return false
        }
    }

    /// `NSURLError -1200` specifically. RR36-005: unlike the other transients above, -1200 is also what
    /// a *rejected pin* looks like when the task is torn down before `APIClient.performRequest`
    /// (APIClient.swift, the `performRequest` catch) can promote the recorded trust error, so the
    /// failure text has to say so instead of blaming the cold start.
    private static func isSecureConnectionFailure(_ error: Error) -> Bool {
        coldStartURLErrorCode(error) == .secureConnectionFailed
    }

    /// Returns a client pinned to `pin` for `baseURL`, and returns it only after one
    /// successful pinned HTTPS round trip has proven the TLS path warm and live.
    private func warmedPinnedClient(baseURL: URL, pin: String) async throws -> APIClient {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.timeoutIntervalForRequest = Self.warmUpRequestTimeout
        configuration.timeoutIntervalForResource = Self.warmUpResourceTimeout
        configuration.waitsForConnectivity = false

        let client = APIClient(configuration: configuration)
        try client.pinServerSPKI(pin, for: baseURL)

        let clock = ContinuousClock()
        let startedAt = clock.now
        var attempts = 0
        var lastError: Error?
        // Bound the loop by the budget minus one request timeout, so the wall clock is capped by
        // construction instead of overshooting by a whole attempt (RR36-005).
        let lastStartAllowed = Swift.max(
            Duration.zero,
            Self.warmUpBudget - Duration.seconds(Self.warmUpRequestTimeout)
        )
        while clock.now - startedAt < lastStartAllowed {
            attempts += 1
            do {
                let info = try await client.fetchServerInfo(baseURL: baseURL)
                XCTAssertEqual(info.protocolVersion, 1)
                XCTAssertEqual(info.serverId, "smush-live-tls")
                return client
            } catch {
                guard Self.isColdStartTransient(error) else { throw error }
                lastError = error
                try await Task.sleep(for: Self.warmUpRetryDelay)
            }
        }
        let detail = lastError.map { String(describing: $0) } ?? "none recorded"
        var message = "TLS warm-up to \(baseURL.absoluteString) made \(attempts) attempt(s) in "
            + "\(Self.warmUpBudget.components.seconds)s without a successful pinned request; "
            + "last error: \(detail)"
        if let lastError, Self.isSecureConnectionFailure(lastError) {
            // RR36-005: the product code promotes a recorded trust error into
            // `APIClientError.untrustedServerCertificate` only when the request finishes (APIClient.swift,
            // the `performRequest` catch), and a trust rejection that cancels the task first arrives here
            // as -1200 / stream error -9816 — the same shape as the cold-start transient this loop retries.
            // `APIClient` exposes no accessor for the recorded trust error (`takeTrustError(for:)` lives on
            // the private `APIClientState`, and `performRequest` already drains it), so this helper cannot
            // tell the two apart; the least it can do is name both readings and show the pin in force
            // (the only public window onto the trust configuration) rather than a bare "warm-up failed".
            let pinDescription = client.pinnedServerSPKI(for: baseURL) ?? "<none recorded>"
            message += " — the last error was NSURLError -1200 (Secure Connection Failed), which is also "
                + "how a rejected pin or an untrusted leaf surfaces when the task is cancelled before the "
                + "trust error is promoted. This may be a pin/trust rejection, not a cold start: the client "
                + "is pinned to \(pinDescription) for this origin, compare it with the descriptor."
        }
        throw TLSWarmUpFailed(message: message)
    }

    func testMatchingPinPingAndServerInfoSucceed() async throws {
        let config = try loadConfig()
        let key = DeviceKey.ephemeralForTesting()

        let clientA = try await warmedPinnedClient(baseURL: config.baseURL, pin: config.pinA)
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

        // Warm the process with a correctly pinned request first, so a mismatch error here is
        // a policy decision and not a cold-start handshake failure.
        _ = try await warmedPinnedClient(baseURL: config.baseURL, pin: config.pinA)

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

        let client = try await warmedPinnedClient(baseURL: config.baseURL, pin: config.pinA)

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

        let client = try await warmedPinnedClient(baseURL: config.baseURL, pin: config.pinA)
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

        let client = try await warmedPinnedClient(baseURL: config.baseURL, pin: config.pinA)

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

        let client = try await warmedPinnedClient(baseURL: config.baseURL, pin: config.pinA)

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

        // Warm the process first: the expected rejection below is a trust decision taken
        // inside the challenge callback, which a cold-start handshake abort never reaches.
        _ = try await warmedPinnedClient(baseURL: config.baseURL, pin: config.pinA)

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
