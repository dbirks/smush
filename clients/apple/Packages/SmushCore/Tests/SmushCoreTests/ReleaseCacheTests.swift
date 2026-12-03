import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

final class ReleaseCacheTests: XCTestCase {
    private func makeSignedRelease(
        appId: String,
        generation: Int,
        entrySource: String,
        signer: Curve25519.Signing.PrivateKey
    ) throws -> (SignedRelease, [String: Data]) {
        let entryData = Data(entrySource.utf8)
        let entryHash = "sha256:" + entryData.sha256Hex()
        let manifest = ReleaseManifest(
            appId: appId,
            appUuid: "00000000-0000-4000-8000-000000000002",
            generation: generation,
            parentGeneration: generation > 1 ? generation - 1 : nil,
            runtimeRange: ">=1.0.0",
            sdkVersion: "1.0.0",
            targets: ["watchos", "ios"],
            entryKind: "script",
            entryObject: entryHash,
            entryBytes: Int64(entryData.count),
            createdAt: "2026-01-01T00:00:00Z"
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        let manifestData = try encoder.encode(manifest)
        let manifestStr = String(decoding: manifestData, as: UTF8.self)
        let sig = try signer.signature(for: manifestData)
        let signed = SignedRelease(
            manifest: manifestStr,
            signature: sig.base64EncodedString(),
            keyId: ReleaseVerifier.keyId(for: signer.publicKey),
            alg: "Ed25519"
        )
        return (signed, [entryHash: entryData])
    }

    func testFallsBackToPreviousGoodReleaseWhenCandidateCrashesOrTimesOut() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-cache-test-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let cache = ReleaseCache(baseDirectory: tempDir)
        let signer = Curve25519.Signing.PrivateKey()
        let trustedKeys = [ReleaseVerifier.keyId(for: signer.publicKey): signer.publicKey]
        let appId = "dev.smush.recovery"

        let goodSource = try TestResources.loadString(name: "hello", ext: "js")
        let (rel1, objs1) = try makeSignedRelease(
            appId: appId,
            generation: 1,
            entrySource: goodSource,
            signer: signer
        )
        try await cache.stageAndActivate(
            signedRelease: rel1,
            objects: objs1,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )

        let instance = await MainActor.run { AppInstance() }
        let booted1 = try await cache.bootWithWatchdog(
            appId: appId,
            into: instance,
            profile: .watch,
            bootTimeout: .seconds(2)
        )
        XCTAssertEqual(booted1?.manifest.generation, 1)

        // Stage gen 2 that never posts ui.commit (simulating broken bundle / hang).
        let brokenSource = "globalThis.__smushGuest = { start: function() {}, receive: function() {} };"
        let (rel2, objs2) = try makeSignedRelease(
            appId: appId,
            generation: 2,
            entrySource: brokenSource,
            signer: signer
        )
        try await cache.stageAndActivate(
            signedRelease: rel2,
            objects: objs2,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )

        let bootedAfterFail = try await cache.bootWithWatchdog(
            appId: appId,
            into: instance,
            profile: .watch,
            bootTimeout: .milliseconds(250)
        )
        XCTAssertEqual(bootedAfterFail?.manifest.generation, 1)

        let state = try await cache.state(for: appId)
        XCTAssertEqual(state.currentGeneration, 1)
        XCTAssertNotNil(state.failedGenerations[2])

        await MainActor.run {
            instance.stop()
        }
    }
}
