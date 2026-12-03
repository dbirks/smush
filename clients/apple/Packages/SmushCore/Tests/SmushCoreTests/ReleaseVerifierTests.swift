import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

final class ReleaseVerifierTests: XCTestCase {
    func testAcceptsValidSignatureAndRejectsTamperedManifest() throws {
        let signingKey = Curve25519.Signing.PrivateKey()
        let pubKey = signingKey.publicKey
        let keyId = ReleaseVerifier.keyId(for: pubKey)
        let trustedKeys = [keyId: pubKey]

        let entryBytes = Data("console.log('ok');".utf8)
        let entryHash = "sha256:" + entryBytes.sha256Hex()

        let manifestJSON = """
        {"appId":"dev.smush.test","appUuid":"00000000-0000-4000-8000-000000000001","assets":[],"createdAt":"2026-01-01T00:00:00Z","entryBytes":\(entryBytes.count),"entryKind":"script","entryObject":"\(entryHash)","generation":1,"parentGeneration":null,"requestedCapabilities":[],"runtimeRange":">=1.0.0","schemaVersion":1,"sdkVersion":"1.0.0","storageSchemaVersion":0,"targets":["watchos","ios"],"uiProtocolVersion":1}
        """

        let sig = try signingKey.signature(for: Data(manifestJSON.utf8))
        let signed = SignedRelease(
            manifest: manifestJSON,
            signature: sig.base64EncodedString(),
            keyId: keyId,
            alg: "Ed25519"
        )

        let decoded = try ReleaseVerifier.verify(
            signedRelease: signed,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )
        XCTAssertEqual(decoded.appId, "dev.smush.test")
        XCTAssertEqual(decoded.generation, 1)
        try ReleaseVerifier.verifyObject(data: entryBytes, expectedHash: entryHash, expectedBytes: decoded.entryBytes)

        let tamperedManifest = manifestJSON.replacingOccurrences(of: "\"generation\":1", with: "\"generation\":99")
        let tampered = SignedRelease(
            manifest: tamperedManifest,
            signature: signed.signature,
            keyId: keyId,
            alg: "Ed25519"
        )
        XCTAssertThrowsError(try ReleaseVerifier.verify(signedRelease: tampered, trustedKeys: trustedKeys))
    }

    func testReleaseFixturesFromProtocol() throws {
        let releaseURLs = TestResources.fixtureURLs(in: "fixtures/releases")
        guard let validURL = releaseURLs.first(where: { $0.lastPathComponent == "manifest-valid.signed.json" }),
              let tamperedURL = releaseURLs.first(where: { $0.lastPathComponent == "manifest-tampered.signed.json" }) else {
            throw XCTSkip("Release fixtures manifest-valid.signed.json / manifest-tampered.signed.json not present yet")
        }

        let seedHex = try TestResources.loadString(name: "test-signing-key", ext: "txt", subdirectory: "fixtures/releases")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        let seedData = try XCTUnwrap(Data(hexString: seedHex))
        let signingKey = try Curve25519.Signing.PrivateKey(rawRepresentation: seedData)
        let pubKey = signingKey.publicKey
        let keyId = ReleaseVerifier.keyId(for: pubKey)
        XCTAssertEqual(keyId, "SOf2RF7Qf0uxhi0DAzDVzQ")

        let trustKey = TrustKey(
            keyId: keyId,
            publicKey: pubKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        let trustedKeys = try ReleaseVerifier.pinnedKeyMap(pinned: [trustKey])

        let validSigned = try JSONDecoder().decode(SignedRelease.self, from: Data(contentsOf: validURL))
        let manifest = try ReleaseVerifier.verify(
            signedRelease: validSigned,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )
        XCTAssertEqual(manifest.schemaVersion, 1)
        XCTAssertEqual(manifest.appId, "com.example.idea-inbox")
        XCTAssertEqual(manifest.generation, 12)

        let tamperedSigned = try JSONDecoder().decode(SignedRelease.self, from: Data(contentsOf: tamperedURL))
        XCTAssertThrowsError(try ReleaseVerifier.verify(signedRelease: tamperedSigned, trustedKeys: trustedKeys)) { err in
            XCTAssertEqual(err as? ReleaseVerificationError, .invalidSignature)
        }

        if let badPathURL = releaseURLs.first(where: { $0.lastPathComponent == "manifest-bad-path.json" }) {
            let badManifest = try JSONDecoder().decode(ReleaseManifest.self, from: Data(contentsOf: badPathURL))
            XCTAssertThrowsError(try ReleaseVerifier.validateManifest(badManifest, expectedTarget: "watchos"))
        }
    }
}

private extension Data {
    init?(hexString: String) {
        let chars = Array(hexString)
        guard chars.count % 2 == 0 else { return nil }
        var bytes = Data()
        bytes.reserveCapacity(chars.count / 2)
        var idx = 0
        while idx < chars.count {
            let pair = String(chars[idx..<(idx + 2)])
            guard let byte = UInt8(pair, radix: 16) else { return nil }
            bytes.append(byte)
            idx += 2
        }
        self = bytes
    }
}
