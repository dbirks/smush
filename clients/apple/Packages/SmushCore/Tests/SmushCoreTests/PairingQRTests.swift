import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

final class PairingQRTests: XCTestCase {
    private let sampleDigest = Data(SHA256.hash(data: Data("smush-test-spki-5".utf8)))

    private func makeValidLink(
        version: String = "1",
        url: String = "https://smush.example.com:8443",
        spki: String? = nil,
        extraParams: [(String, String)] = []
    ) -> String {
        let encodedSPKI = spki ?? sampleDigest.base64URLEncodedString()
        var items = [
            URLQueryItem(name: "v", value: version),
            URLQueryItem(name: "url", value: url),
            URLQueryItem(name: "spki", value: encodedSPKI)
        ]
        for (name, value) in extraParams {
            items.append(URLQueryItem(name: name, value: value))
        }
        var comps = URLComponents()
        comps.scheme = "smush"
        comps.host = "pair"
        comps.queryItems = items
        return comps.string ?? ""
    }

    func testValidPairingQRParsesURLAndSPKIPin() throws {
        let link = makeValidLink(url: "https://smush.example.com:8443/")
        let parsed = try PairingQR.parse("  \(link)\n")

        XCTAssertEqual(parsed.url, URL(string: "https://smush.example.com:8443"))
        XCTAssertEqual(parsed.spkiPin, CertificateSPKI.formatPin(digest: sampleDigest))
        XCTAssertEqual(CertificateSPKI.digest(fromPin: parsed.spkiPin), sampleDigest)

        let client = APIClient()
        try client.pinServerSPKI(parsed.spkiPin, for: parsed.url)
        XCTAssertEqual(client.pinnedServerSPKI(for: parsed.url), parsed.spkiPin)
    }

    func testValidPairingQRPreservesPathPrefix() throws {
        let link = makeValidLink(url: "HTTPS://smush.example.com/smush")
        let parsed = try PairingQR.parse(link)

        XCTAssertEqual(parsed.url.absoluteString, "https://smush.example.com/smush")
        XCTAssertEqual(parsed.spkiPin, CertificateSPKI.formatPin(digest: sampleDigest))
    }

    func testRejectsHTTPAndNonHTTPSURLs() {
        for badURL in ["http://smush.local:8080", "http://192.168.1.25:8443", "ftp://smush.local"] {
            let link = makeValidLink(url: badURL)
            XCTAssertThrowsError(try PairingQR.parse(link)) { error in
                guard case PairingQRError.insecureURL = error else {
                    return XCTFail("Expected insecureURL for \(badURL), got \(error)")
                }
            }
        }
    }

    func testRejectsMissingOrEmptySPKI() {
        let missingSPKI = "smush://pair?v=1&url=https%3A%2F%2Fsmush.example.com%3A8443"
        XCTAssertThrowsError(try PairingQR.parse(missingSPKI)) { error in
            XCTAssertEqual(error as? PairingQRError, .missingSPKI)
        }

        let emptySPKI = makeValidLink(spki: "")
        XCTAssertThrowsError(try PairingQR.parse(emptySPKI)) { error in
            XCTAssertEqual(error as? PairingQRError, .missingSPKI)
        }
    }

    func testRejectsBadBase64URLSPKI() {
        // Standard base64 ('+', '/'), padding ('='), invalid char ('!'), and non-canonical trailing bits.
        let standardB64 = sampleDigest.base64EncodedString() // includes '+' '/' '='
        let paddedB64URL = sampleDigest.base64URLEncodedString() + "="
        let invalidChars = String(repeating: "A", count: 42) + "!"
        let whitespace = "AAAA AAAA"
        // For 32 bytes (43 chars), last char encodes 4 data bits + 2 zero padding bits.
        // 'B' has lowest bit set (0b000001), which is non-canonical.
        let nonCanonical = String(repeating: "A", count: 42) + "B"

        for bad in [standardB64, paddedB64URL, invalidChars, whitespace, nonCanonical] {
            let link = makeValidLink(spki: bad)
            XCTAssertThrowsError(try PairingQR.parse(link), "Expected invalidSPKI for \(bad)") { error in
                XCTAssertEqual(error as? PairingQRError, .invalidSPKI)
            }
        }
    }

    func testRejectsWrongLengthSPKI() {
        for byteCount in [1, 16, 31, 33, 64] {
            let wrongBytes = Data(repeating: 0xAB, count: byteCount)
            let link = makeValidLink(spki: wrongBytes.base64URLEncodedString())
            XCTAssertThrowsError(try PairingQR.parse(link), "Expected invalidSPKI for \(byteCount) bytes") { error in
                XCTAssertEqual(error as? PairingQRError, .invalidSPKI)
            }
        }
    }

    func testRejectsUnknownOrMissingVersion() {
        for badVersion in ["0", "2", "1.0", "v1", "abc"] {
            let link = makeValidLink(version: badVersion)
            XCTAssertThrowsError(try PairingQR.parse(link)) { error in
                XCTAssertEqual(error as? PairingQRError, .unsupportedVersion(badVersion))
            }
        }

        let missingVersion = "smush://pair?url=https%3A%2F%2Fsmush.example.com&spki=\(sampleDigest.base64URLEncodedString())"
        XCTAssertThrowsError(try PairingQR.parse(missingVersion)) { error in
            XCTAssertEqual(error as? PairingQRError, .unsupportedVersion(nil))
        }
    }

    func testRejectsExtraCredentialAndUnknownParameters() {
        for (name, value) in [
            ("token", "smush_secret_tok"),
            ("phrase", "alpha-bravo-charlie"),
            ("key", "private-key-material"),
            ("secret", "12345"),
            ("extra", "value")
        ] {
            let link = makeValidLink(extraParams: [(name, value)])
            XCTAssertThrowsError(try PairingQR.parse(link), "Expected rejection for param \(name)") { error in
                XCTAssertEqual(error as? PairingQRError, .unexpectedQueryParameter(name))
            }
        }

        let duplicateSPKI = makeValidLink(extraParams: [("spki", sampleDigest.base64URLEncodedString())])
        XCTAssertThrowsError(try PairingQR.parse(duplicateSPKI)) { error in
            XCTAssertEqual(error as? PairingQRError, .duplicateQueryParameter("spki"))
        }
    }

    func testRejectsUserInfoAndInvalidOuterStructure() {
        let innerUserInfo = makeValidLink(url: "https://user:pass@smush.example.com:8443")
        XCTAssertThrowsError(try PairingQR.parse(innerUserInfo)) { error in
            XCTAssertEqual(error as? PairingQRError, .unexpectedUserInfo)
        }

        let outerUserInfo = "smush://user:pass@pair?v=1&url=https%3A%2F%2Fsmush.example.com&spki=\(sampleDigest.base64URLEncodedString())"
        XCTAssertThrowsError(try PairingQR.parse(outerUserInfo)) { error in
            XCTAssertEqual(error as? PairingQRError, .unexpectedUserInfo)
        }

        let wrongScheme = "https://pair?v=1&url=https%3A%2F%2Fsmush.example.com&spki=\(sampleDigest.base64URLEncodedString())"
        XCTAssertThrowsError(try PairingQR.parse(wrongScheme)) { error in
            XCTAssertEqual(error as? PairingQRError, .invalidScheme)
        }

        let wrongHost = "smush://other?v=1&url=https%3A%2F%2Fsmush.example.com&spki=\(sampleDigest.base64URLEncodedString())"
        XCTAssertThrowsError(try PairingQR.parse(wrongHost)) { error in
            XCTAssertEqual(error as? PairingQRError, .invalidHost)
        }

        let withPath = "smush://pair/extra?v=1&url=https%3A%2F%2Fsmush.example.com&spki=\(sampleDigest.base64URLEncodedString())"
        XCTAssertThrowsError(try PairingQR.parse(withPath)) { error in
            XCTAssertEqual(error as? PairingQRError, .invalidPath)
        }

        let withFragment = makeValidLink() + "#frag"
        XCTAssertThrowsError(try PairingQR.parse(withFragment)) { error in
            XCTAssertEqual(error as? PairingQRError, .unexpectedFragment)
        }
    }

    func testRejectsOverlyLongInputOver2KiB() throws {
        let prefix = "smush://pair?v=1&url=https%3A%2F%2Fsmush.example.com%2F"
        let suffix = "&spki=\(sampleDigest.base64URLEncodedString())"
        let exactPadCount = PairingQR.maxInputBytes - prefix.utf8.count - suffix.utf8.count
        XCTAssertGreaterThan(exactPadCount, 0)

        let exactLimitLink = prefix + String(repeating: "a", count: exactPadCount) + suffix
        XCTAssertEqual(exactLimitLink.utf8.count, PairingQR.maxInputBytes)
        let parsed = try PairingQR.parse(exactLimitLink)
        XCTAssertTrue(parsed.url.absoluteString.hasPrefix("https://smush.example.com/"))

        let overLimitLink = prefix + String(repeating: "a", count: exactPadCount + 1) + suffix
        XCTAssertEqual(overLimitLink.utf8.count, PairingQR.maxInputBytes + 1)
        XCTAssertThrowsError(try PairingQR.parse(overLimitLink)) { error in
            XCTAssertEqual(error as? PairingQRError, .inputTooLong(maxBytes: PairingQR.maxInputBytes))
        }
    }

    @MainActor
    func testHostControllerApplyPairingQRPrefillsAndSurfacesErrors() {
        let controller = SmushHostController(
            profile: .phone,
            serverStore: ServerStore(inMemoryOnly: true),
            deviceKey: DeviceKey.ephemeralForTesting()
        )
        let validLink = makeValidLink(url: "https://qr.smush.example:8443")

        XCTAssertTrue(controller.applyPairingQR(validLink))
        XCTAssertEqual(controller.serverURLString, "https://qr.smush.example:8443")
        XCTAssertEqual(controller.expectedServerSPKIPin, CertificateSPKI.formatPin(digest: sampleDigest))
        XCTAssertNil(controller.pairingLinkError)

        XCTAssertFalse(controller.applyPairingQR(makeValidLink(url: "http://insecure.local:8080")))
        XCTAssertNotNil(controller.pairingLinkError)
        XCTAssertEqual(controller.serverURLString, "https://qr.smush.example:8443")
        XCTAssertEqual(controller.expectedServerSPKIPin, CertificateSPKI.formatPin(digest: sampleDigest))
    }
}
