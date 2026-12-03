import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

final class DPoPTests: XCTestCase {
    func testProofVerifiesWithCryptoKitAndNormalizesClaims() throws {
        let key = DeviceKey.ephemeralForTesting()
        let requestURL = try XCTUnwrap(URL(string: "https://smush.local:8443/api/v1/device/sync?cursor=abc#frag"))
        let accessToken = "smush_dev_test_access_token_123"
        let fixedDate = Date(timeIntervalSince1970: 1_700_000_000)

        let jwt = try DPoP.makeProof(
            key: key,
            method: "get",
            url: requestURL,
            accessToken: accessToken,
            issuedAt: fixedDate,
            jti: "jti-123"
        )

        let verified = try DPoP.verifyProof(
            jwt,
            expectedMethod: "GET",
            expectedURL: requestURL,
            expectedAccessToken: accessToken,
            now: fixedDate
        )

        XCTAssertEqual(verified.header.typ, "dpop+jwt")
        XCTAssertEqual(verified.header.alg, "ES256")
        XCTAssertEqual(verified.header.jwk, key.publicJWK)
        XCTAssertEqual(verified.thumbprint, key.thumbprint)
        XCTAssertEqual(verified.claims.htm, "GET")
        XCTAssertEqual(verified.claims.htu, "https://smush.local:8443/api/v1/device/sync")
        XCTAssertEqual(verified.claims.iat, 1_700_000_000)
        XCTAssertEqual(verified.claims.jti, "jti-123")
        XCTAssertEqual(verified.claims.ath, DPoP.accessTokenHash(accessToken))
        XCTAssertEqual(key.formattedFingerprint.count, 19)

        // Direct CryptoKit verification check on the raw r||s signature bytes.
        let parts = jwt.split(separator: ".")
        XCTAssertEqual(parts.count, 3)
        let sigData = try XCTUnwrap(Data(base64URLEncoded: String(parts[2])))
        XCTAssertEqual(sigData.count, 64)
        let pub = try key.publicJWK.publicKey()
        let sig = try P256.Signing.ECDSASignature(rawRepresentation: sigData)
        XCTAssertTrue(pub.isValidSignature(sig, for: Data("\(parts[0]).\(parts[1])".utf8)))
    }

    func testRejectsBadAlgorithmsPrivateJWKAndClaimMismatches() throws {
        let key = DeviceKey.ephemeralForTesting()
        let url = try XCTUnwrap(URL(string: "https://smush.local:8443/api/v1/device/sync"))
        let now = Date(timeIntervalSince1970: 1_700_000_000)
        let validJWT = try DPoP.makeProof(
            key: key,
            method: "GET",
            url: url,
            accessToken: "tok-1",
            issuedAt: now,
            jti: "jti-ok"
        )

        // Wrong method / URL / ath / skew
        XCTAssertThrowsError(try DPoP.verifyProof(validJWT, expectedMethod: "POST", expectedURL: url, expectedAccessToken: "tok-1"))
        let otherURL = try XCTUnwrap(URL(string: "https://smush.local:8443/api/v1/device/ack"))
        XCTAssertThrowsError(try DPoP.verifyProof(validJWT, expectedMethod: "GET", expectedURL: otherURL, expectedAccessToken: "tok-1"))
        XCTAssertThrowsError(try DPoP.verifyProof(validJWT, expectedMethod: "GET", expectedURL: url, expectedAccessToken: "tok-other"))
        XCTAssertThrowsError(try DPoP.verifyProof(validJWT, expectedMethod: "GET", expectedURL: url, requireNoAccessTokenHash: true))
        XCTAssertThrowsError(try DPoP.verifyProof(validJWT, expectedMethod: "GET", expectedURL: url, expectedAccessToken: "tok-1", now: now.addingTimeInterval(120)))

        // Alg HS256 / none rejected
        let parts = validJWT.split(separator: ".")
        let hsHeader = Data("{\"alg\":\"HS256\",\"jwk\":{\"crv\":\"P-256\",\"kty\":\"EC\",\"x\":\"\(key.publicJWK.x)\",\"y\":\"\(key.publicJWK.y)\"},\"typ\":\"dpop+jwt\"}".utf8).base64URLEncodedString()
        XCTAssertThrowsError(try DPoP.verifyProof("\(hsHeader).\(parts[1]).\(parts[2])"))

        // JWK containing private key field `d` rejected
        let privHeader = Data("{\"alg\":\"ES256\",\"jwk\":{\"crv\":\"P-256\",\"d\":\"AAAA\",\"kty\":\"EC\",\"x\":\"\(key.publicJWK.x)\",\"y\":\"\(key.publicJWK.y)\"},\"typ\":\"dpop+jwt\"}".utf8).base64URLEncodedString()
        XCTAssertThrowsError(try DPoP.verifyProof("\(privHeader).\(parts[1]).\(parts[2])"))
    }

    func testDPoPFixturesFromProtocolIfPresent() throws {
        let urls = TestResources.fixtureURLs(in: "fixtures/dpop")
        if urls.isEmpty {
            throw XCTSkip("No protocol/fixtures/dpop/*.json fixtures present yet")
        }

        struct DPoPFixture: Decodable {
            let proof: String
            let method: String
            let htu: String
            let iat: Int?
            let accessToken: String?
            let expectedThumbprint: String?
            let expectCode: String?
            let serverNonce: String?
            let requireNonce: Bool?
        }

        for url in urls {
            let data = try Data(contentsOf: url)
            let fixture = try JSONDecoder().decode(DPoPFixture.self, from: data)
            let targetURL = try XCTUnwrap(URL(string: fixture.htu))
            // protocol/fixtures/dpop/README.md: fixtures with `expectCode` must be rejected.
            let isNegative = fixture.expectCode != nil
            // Nonce freshness depends on server state (`serverNonce`/`requireNonce`), which a client-side
            // verifier cannot know; those negative cases are enforced by the Go server tests.
            if isNegative && (fixture.serverNonce != nil || fixture.requireNonce == true) {
                continue
            }
            let nowDate = fixture.iat.map { Date(timeIntervalSince1970: TimeInterval($0)) }

            if isNegative {
                XCTAssertThrowsError(
                    try DPoP.verifyProof(
                        fixture.proof,
                        expectedMethod: fixture.method,
                        expectedURL: targetURL,
                        expectedAccessToken: fixture.accessToken,
                        requireNoAccessTokenHash: fixture.accessToken == nil,
                        now: nowDate
                    ),
                    "Expected DPoP fixture \(url.lastPathComponent) to fail verification"
                )
            } else {
                let verified = try DPoP.verifyProof(
                    fixture.proof,
                    expectedMethod: fixture.method,
                    expectedURL: targetURL,
                    expectedAccessToken: fixture.accessToken,
                    requireNoAccessTokenHash: fixture.accessToken == nil,
                    now: nowDate
                )
                if let expectedThumbprint = fixture.expectedThumbprint {
                    XCTAssertEqual(verified.thumbprint, expectedThumbprint)
                }
            }
        }
    }
}
