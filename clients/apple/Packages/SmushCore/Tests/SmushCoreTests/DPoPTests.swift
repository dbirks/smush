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
            expectedAccessToken: accessToken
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

        // Direct CryptoKit verification check on the raw r||s signature bytes.
        let parts = jwt.split(separator: ".")
        XCTAssertEqual(parts.count, 3)
        let sigData = try XCTUnwrap(Data(base64URLEncoded: String(parts[2])))
        XCTAssertEqual(sigData.count, 64)
        let pub = try key.publicJWK.publicKey()
        let sig = try P256.Signing.ECDSASignature(rawRepresentation: sigData)
        XCTAssertTrue(pub.isValidSignature(sig, for: Data("\(parts[0]).\(parts[1])".utf8)))
    }
}
