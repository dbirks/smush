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

    func testCounterBundleFixtureSignatureAndEntryHash() throws {
        let bundleData: Data
        let signedData: Data
        do {
            bundleData = try TestResources.loadResource(
                name: "bundle",
                ext: "js",
                subdirectory: "fixtures/bundles/counter"
            )
            signedData = try TestResources.loadResource(
                name: "release.signed",
                ext: "json",
                subdirectory: "fixtures/bundles/counter"
            )
        } catch {
            throw XCTSkip("Shared counter bundle fixture not present in test resources yet: \(error.localizedDescription)")
        }

        let seedHex = try TestResources.loadString(name: "test-signing-key", ext: "txt", subdirectory: "fixtures/releases")
            .trimmingCharacters(in: .whitespacesAndNewlines)
        let seedData = try XCTUnwrap(Data(hexString: seedHex))
        let signingKey = try Curve25519.Signing.PrivateKey(rawRepresentation: seedData)
        let pubKey = signingKey.publicKey
        XCTAssertEqual(ReleaseVerifier.keyId(for: pubKey), SmushHostController.demoTestOnlyTrustKey.keyId)
        XCTAssertEqual(pubKey.rawRepresentation.base64EncodedString(), SmushHostController.demoTestOnlyTrustKey.publicKey)

        let trustedKeys = try ReleaseVerifier.pinnedKeyMap(pinned: [SmushHostController.demoTestOnlyTrustKey])
        let signedRelease = try JSONDecoder().decode(SignedRelease.self, from: signedData)
        let manifest = try ReleaseVerifier.verify(
            signedRelease: signedRelease,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )
        _ = try ReleaseVerifier.verify(
            signedRelease: signedRelease,
            trustedKeys: trustedKeys,
            expectedTarget: "ios"
        )
        XCTAssertEqual(manifest.appId, "dev.smush.demo.counter")
        XCTAssertEqual(manifest.generation, 1)
        XCTAssertEqual(manifest.entryKind, "script")

        try ReleaseVerifier.verifyObject(
            data: bundleData,
            expectedHash: manifest.entryObject,
            expectedBytes: manifest.entryBytes
        )

        var tampered = bundleData
        tampered.append(0x20)
        XCTAssertThrowsError(
            try ReleaseVerifier.verifyObject(
                data: tampered,
                expectedHash: manifest.entryObject,
                expectedBytes: manifest.entryBytes
            )
        )
    }

    @MainActor
    func testCounterDemoLaunchVerifiesAndCounts() async throws {
        do {
            _ = try SmushHostController.loadVerifiedCounterDemo(
                from: TestResources.bundle,
                expectedTarget: "watchos"
            )
        } catch {
            throw XCTSkip("Shared counter bundle fixture not present in test resources yet: \(error.localizedDescription)")
        }

        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-counter-demo-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let controller = SmushHostController(
            profile: .watch,
            broker: CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch),
            releaseCache: ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true)),
            serverStore: ServerStore(inMemoryOnly: true),
            deviceKey: DeviceKey.ephemeralForTesting()
        )
        controller.launchDemo(name: "counter", from: TestResources.bundle)

        let instance = try XCTUnwrap(controller.activeInstance)
        let firstTree = try await waitForCounterTree(instance: instance, expectedCount: "0")
        XCTAssertEqual(firstTree.revision, 0)

        instance.dispatch(
            UiEvent(
                instanceId: firstTree.instanceId,
                revision: firstTree.revision,
                nodeId: "inc-btn",
                eventType: .press,
                handlerId: "h1"
            )
        )
        let secondTree = try await waitForCounterTree(instance: instance, expectedCount: "1")
        XCTAssertEqual(secondTree.revision, 1)
        instance.stop()
    }

    @MainActor
    private func waitForCounterTree(instance: AppInstance, expectedCount: String) async throws -> UiTree {
        let deadline = Date().addingTimeInterval(10)
        while Date() < deadline {
            if let tree = instance.tree,
               tree.root.children.first?.children.first?.props["text"]?.stringValue == expectedCount {
                return tree
            }
            try await Task.sleep(for: .milliseconds(25))
        }
        XCTFail("Timed out waiting for counter text '\(expectedCount)'")
        throw CancellationError()
    }

    func testRotationChainVerifiesAndPinsNewKeys() throws {
        let key1 = Curve25519.Signing.PrivateKey()
        let key2 = Curve25519.Signing.PrivateKey()
        let key3 = Curve25519.Signing.PrivateKey()

        let id1 = ReleaseVerifier.keyId(for: key1.publicKey)
        let id2 = ReleaseVerifier.keyId(for: key2.publicKey)
        let id3 = ReleaseVerifier.keyId(for: key3.publicKey)

        let pinnedInitial = [
            TrustKey(keyId: id1, publicKey: key1.publicKey.rawRepresentation.base64EncodedString(), status: "active")
        ]

        let stmt1 = try makeRotationStatement(oldKey: key1, newKey: key2, notBefore: "2026-12-03T01:00:00Z")
        let stmt2 = try makeRotationStatement(oldKey: key2, newKey: key3, notBefore: "2026-12-03T02:00:00Z")

        // Also verify decoding from Go's raw-JSON-object wire format (`json.RawMessage`).
        let wireJSON = """
        [
          {"statement": \(String(decoding: stmt1.statementBytes, as: UTF8.self)), "signature": "\(stmt1.signature)"},
          {"statement": \(String(decoding: stmt2.statementBytes, as: UTF8.self)), "signature": "\(stmt2.signature)"}
        ]
        """
        let decodedChain = try JSONDecoder().decode([RotationStatement].self, from: Data(wireJSON.utf8))

        let updatedTrustKeys = try ReleaseVerifier.applyRotationChain(decodedChain, to: pinnedInitial)
        XCTAssertEqual(updatedTrustKeys.count, 3)
        XCTAssertEqual(updatedTrustKeys.first { $0.keyId == id1 }?.status, "retired")
        XCTAssertEqual(updatedTrustKeys.first { $0.keyId == id2 }?.status, "retired")
        XCTAssertEqual(updatedTrustKeys.first { $0.keyId == id3 }?.status, "active")

        let keyMap = try ReleaseVerifier.pinnedKeyMap(pinned: updatedTrustKeys)
        XCTAssertNotNil(keyMap[id1])
        XCTAssertNotNil(keyMap[id2])
        XCTAssertNotNil(keyMap[id3])
    }

    func testTamperedOrUntrustedRotationChainIsRejectedAtomically() throws {
        let key1 = Curve25519.Signing.PrivateKey()
        let key2 = Curve25519.Signing.PrivateKey()
        let key3 = Curve25519.Signing.PrivateKey()
        let rogueKey = Curve25519.Signing.PrivateKey()

        let id1 = ReleaseVerifier.keyId(for: key1.publicKey)
        let id2 = ReleaseVerifier.keyId(for: key2.publicKey)
        let id3 = ReleaseVerifier.keyId(for: key3.publicKey)

        let pinnedInitial = [
            TrustKey(keyId: id1, publicKey: key1.publicKey.rawRepresentation.base64EncodedString(), status: "active")
        ]

        let validStmt1 = try makeRotationStatement(oldKey: key1, newKey: key2, notBefore: "2026-12-03T01:00:00Z")
        let rogueStmt = try makeRotationStatement(oldKey: rogueKey, newKey: key3, notBefore: "2026-12-03T02:00:00Z")

        XCTAssertThrowsError(try ReleaseVerifier.applyRotationChain([validStmt1, rogueStmt], to: pinnedInitial)) { err in
            XCTAssertEqual(err as? ReleaseVerificationError, .untrustedKey(keyId: ReleaseVerifier.keyId(for: rogueKey.publicKey)))
        }

        // Tampered payload signed with invalid signature
        let tamperedPayload = RotationPayload(
            newKeyId: id3,
            newPublicKey: key3.publicKey.rawRepresentation.base64EncodedString(),
            previousKeyId: id1,
            notBefore: "2026-12-03T02:00:00Z"
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let tamperedBytes = try encoder.encode(tamperedPayload)
        let badSigStmt = RotationStatement(statementBytes: tamperedBytes, signature: validStmt1.signature)
        XCTAssertThrowsError(try ReleaseVerifier.applyRotationChain([badSigStmt], to: pinnedInitial)) { err in
            XCTAssertEqual(err as? ReleaseVerificationError, .invalidSignature)
        }

        // Mismatched newKeyId
        let mismatchedPayload = RotationPayload(
            newKeyId: "wrong-key-id",
            newPublicKey: key2.publicKey.rawRepresentation.base64EncodedString(),
            previousKeyId: id1,
            notBefore: "2026-12-03T01:00:00Z"
        )
        let mismatchedBytes = try encoder.encode(mismatchedPayload)
        let mismatchedSig = try key1.signature(for: mismatchedBytes).base64EncodedString()
        let mismatchedStmt = RotationStatement(statementBytes: mismatchedBytes, signature: mismatchedSig)
        XCTAssertThrowsError(try ReleaseVerifier.applyRotationChain([mismatchedStmt], to: pinnedInitial))

        // Future notBefore timestamp must be rejected.
        let futureStmt = try makeRotationStatement(oldKey: key1, newKey: key2, notBefore: "2099-01-01T00:00:00Z")
        XCTAssertThrowsError(try ReleaseVerifier.applyRotationChain([futureStmt], to: pinnedInitial)) { err in
            if case ReleaseVerificationError.invalidRotationStatement(let msg) = err {
                XCTAssertTrue(msg.contains("future"))
            } else {
                XCTFail("Expected invalidRotationStatement for future notBefore, got \(err)")
            }
        }
        _ = id2
    }

    private func makeRotationStatement(
        oldKey: Curve25519.Signing.PrivateKey,
        newKey: Curve25519.Signing.PrivateKey,
        notBefore: String
    ) throws -> RotationStatement {
        let payload = RotationPayload(
            type: ReleaseVerifier.rotationStatementType,
            newKeyId: ReleaseVerifier.keyId(for: newKey.publicKey),
            newPublicKey: newKey.publicKey.rawRepresentation.base64EncodedString(),
            previousKeyId: ReleaseVerifier.keyId(for: oldKey.publicKey),
            notBefore: notBefore
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let canonical = try encoder.encode(payload)
        let sig = try oldKey.signature(for: canonical)
        return RotationStatement(statementBytes: canonical, signature: sig.base64EncodedString())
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
