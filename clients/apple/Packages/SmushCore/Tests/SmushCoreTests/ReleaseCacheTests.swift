import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

final class ReleaseCacheTests: XCTestCase {
    private func makeSignedRelease(
        appId: String,
        generation: Int,
        entrySource: String,
        signer: Curve25519.Signing.PrivateKey,
        assets: [(path: String, data: Data)] = []
    ) throws -> (SignedRelease, [String: Data]) {
        let entryData = Data(entrySource.utf8)
        let entryHash = "sha256:" + entryData.sha256Hex()
        var objects: [String: Data] = [entryHash: entryData]
        var manifestAssets: [ReleaseAsset] = []
        for asset in assets {
            let hash = "sha256:" + asset.data.sha256Hex()
            objects[hash] = asset.data
            manifestAssets.append(ReleaseAsset(path: asset.path, hash: hash, bytes: Int64(asset.data.count)))
        }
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
            assets: manifestAssets,
            createdAt: "2026-01-01T00:00:00Z"
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let manifestData = try encoder.encode(manifest)
        let manifestStr = String(decoding: manifestData, as: UTF8.self)
        let sig = try signer.signature(for: manifestData)
        let signed = SignedRelease(
            manifest: manifestStr,
            signature: sig.base64EncodedString(),
            keyId: ReleaseVerifier.keyId(for: signer.publicKey),
            alg: "Ed25519"
        )
        return (signed, objects)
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

    func testSilentGuestBootWatchdogTimesOutAndRollsBackWithinThreeSeconds() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-watchdog-silent-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let cache = ReleaseCache(baseDirectory: tempDir)
        let signer = Curve25519.Signing.PrivateKey()
        let trustedKeys = [ReleaseVerifier.keyId(for: signer.publicKey): signer.publicKey]
        let appId = "dev.smush.silent"

        let goodSource = try TestResources.loadString(name: "hello", ext: "js")
        let (rel1, objs1) = try makeSignedRelease(appId: appId, generation: 1, entrySource: goodSource, signer: signer)
        try await cache.stageAndActivate(
            signedRelease: rel1,
            objects: objs1,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )

        let instance = await MainActor.run { AppInstance() }
        let boot1 = try await cache.bootWithWatchdogReport(
            appId: appId,
            into: instance,
            profile: .watch,
            trustedKeys: trustedKeys
        )
        guard case .healthy(let active1) = boot1.outcome else {
            return XCTFail("Expected healthy gen 1, got \(boot1.outcome)")
        }
        XCTAssertEqual(active1.manifest.generation, 1)

        // Silent guest: exports no ui.commit and no fatal error.
        let silentSource = "globalThis.__smushGuest = { start: function() {}, receive: function() {} };"
        let (rel2, objs2) = try makeSignedRelease(appId: appId, generation: 2, entrySource: silentSource, signer: signer)
        try await cache.stageAndActivate(
            signedRelease: rel2,
            objects: objs2,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )

        let start = Date()
        let boot2 = try await cache.bootWithWatchdogReport(
            appId: appId,
            into: instance,
            profile: .watch,
            bootTimeout: ReleaseCache.defaultBootTimeout,
            trustedKeys: trustedKeys
        )
        let elapsed = Date().timeIntervalSince(start)
        XCTAssertLessThan(elapsed, 3.0, "Silent guest watchdog rollback must finish within 3s")

        if case .rolledBack(let failedGen, _, let fallback) = boot2.outcome {
            XCTAssertEqual(failedGen, 2)
            XCTAssertEqual(fallback.manifest.generation, 1)
        } else {
            XCTFail("Expected rollback to gen 1, got \(boot2.outcome)")
        }

        let state = try await cache.state(for: appId)
        XCTAssertEqual(state.currentGeneration, 1)
        XCTAssertNotNil(state.failedGenerations[2])

        await MainActor.run { instance.stop() }
    }

    func testBootWatchdogCancellationResolvesWithoutHanging() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-watchdog-cancel-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let cache = ReleaseCache(baseDirectory: tempDir)
        let signer = Curve25519.Signing.PrivateKey()
        let trustedKeys = [ReleaseVerifier.keyId(for: signer.publicKey): signer.publicKey]
        let appId = "dev.smush.cancel"

        let silentSource = "globalThis.__smushGuest = { start: function() {}, receive: function() {} };"
        let (rel, objs) = try makeSignedRelease(appId: appId, generation: 1, entrySource: silentSource, signer: signer)
        try await cache.stageAndActivate(
            signedRelease: rel,
            objects: objs,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )

        let instance = await MainActor.run { AppInstance() }
        let start = Date()
        let task = Task {
            try await cache.bootWithWatchdogReport(
                appId: appId,
                into: instance,
                profile: .watch,
                bootTimeout: .seconds(30),
                trustedKeys: trustedKeys
            )
        }
        try await Task.sleep(for: .milliseconds(100))
        task.cancel()
        let report = try await task.value
        let elapsed = Date().timeIntervalSince(start)

        XCTAssertLessThan(elapsed, 2.0, "Cancelled boot watchdog must exit promptly")
        if case .failed(let gen, _) = report.outcome {
            XCTAssertEqual(gen, 1)
        } else {
            XCTFail("Expected failed outcome on cancellation, got \(report.outcome)")
        }
        await MainActor.run { instance.stop() }
    }

    func testMalformedStateRecoversOnlyVerifiedGenerations() async throws {
        for valid in [true, false] {
            let dir = FileManager.default.temporaryDirectory
                .appendingPathComponent("smush-state-recovery-\(UUID().uuidString)", isDirectory: true)
            defer { try? FileManager.default.removeItem(at: dir) }
            let cache = ReleaseCache(baseDirectory: dir)
            let signer = Curve25519.Signing.PrivateKey()
            let keys = [ReleaseVerifier.keyId(for: signer.publicKey): signer.publicKey]
            let appId = "dev.smush.staterecovery"
            let source = try TestResources.loadString(name: "hello", ext: "js")
            for generation in 1...2 {
                let (release, objects) = try makeSignedRelease(
                    appId: appId, generation: generation, entrySource: source, signer: signer
                )
                try await cache.stageAndActivate(
                    signedRelease: release, objects: objects, trustedKeys: keys, expectedTarget: "watchos"
                )
            }
            let appDir = dir.appendingPathComponent("apps/\(appId)", isDirectory: true)
            try Data("tampered".utf8).write(to: appDir.appendingPathComponent("generations/2/entry.js"))
            if !valid {
                try Data("tampered".utf8).write(to: appDir.appendingPathComponent("generations/1/entry.js"))
            }
            try Data("{".utf8).write(to: appDir.appendingPathComponent("state.json"))

            let restarted = ReleaseCache(baseDirectory: dir)
            let recovered = try await restarted.beginBoot(appId: appId, trustedKeys: keys, expectedTarget: "watchos")
            XCTAssertEqual(recovered?.manifest.generation, valid ? 1 : nil)
            let files = try FileManager.default.contentsOfDirectory(atPath: appDir.path)
            XCTAssertTrue(files.contains { $0.hasPrefix("state.json.corrupt-") })
            let state = try await restarted.state(for: appId)
            XCTAssertEqual(state.currentGeneration, valid ? 1 : nil)
        }
    }

    func testCorruptCurrentBundleManifestAndAssetQuarantineAndFallback() async throws {
        let scenarios: [String] = ["bundle", "manifest", "signature", "asset"]
        for scenario in scenarios {
            let tempDir = FileManager.default.temporaryDirectory
                .appendingPathComponent("smush-corrupt-cur-\(scenario)-\(UUID().uuidString)", isDirectory: true)
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let cache = ReleaseCache(baseDirectory: tempDir)
            let signer = Curve25519.Signing.PrivateKey()
            let trustedKeys = [ReleaseVerifier.keyId(for: signer.publicKey): signer.publicKey]
            let appId = "dev.smush.corrupt.\(scenario)"
            let goodSource = try TestResources.loadString(name: "hello", ext: "js")

            let (rel1, objs1) = try makeSignedRelease(appId: appId, generation: 1, entrySource: goodSource, signer: signer)
            try await cache.stageAndActivate(
                signedRelease: rel1,
                objects: objs1,
                trustedKeys: trustedKeys,
                expectedTarget: "watchos"
            )
            let instance = await MainActor.run { AppInstance() }
            let boot1 = try await cache.bootWithWatchdogReport(appId: appId, into: instance, profile: .watch, trustedKeys: trustedKeys)
            XCTAssertEqual(boot1.activeRelease?.manifest.generation, 1)

            let assetBytes = Data("asset-payload".utf8)
            let (rel2, objs2) = try makeSignedRelease(
                appId: appId,
                generation: 2,
                entrySource: goodSource,
                signer: signer,
                assets: [("data/icon.bin", assetBytes)]
            )
            try await cache.stageAndActivate(
                signedRelease: rel2,
                objects: objs2,
                trustedKeys: trustedKeys,
                expectedTarget: "watchos"
            )

            let gen2Dir = tempDir
                .appendingPathComponent("apps/\(appId)/generations/2", isDirectory: true)
            switch scenario {
            case "bundle":
                try Data("// tampered entry".utf8).write(to: gen2Dir.appendingPathComponent("entry.js"), options: .atomic)
            case "manifest":
                try Data("{\"tampered\":true}".utf8).write(to: gen2Dir.appendingPathComponent("manifest.json"), options: .atomic)
            case "signature":
                let signedURL = gen2Dir.appendingPathComponent("signed-release.json")
                let existing = try JSONDecoder().decode(SignedRelease.self, from: Data(contentsOf: signedURL))
                let tampered = SignedRelease(
                    manifest: existing.manifest,
                    signature: Data(repeating: 0xAA, count: 64).base64EncodedString(),
                    keyId: existing.keyId,
                    alg: existing.alg
                )
                try JSONEncoder().encode(tampered).write(to: signedURL, options: .atomic)
            case "asset":
                try Data("corrupt-asset".utf8).write(to: gen2Dir.appendingPathComponent("assets/data/icon.bin"), options: .atomic)
            default:
                break
            }

            let boot2 = try await cache.bootWithWatchdogReport(
                appId: appId,
                into: instance,
                profile: .watch,
                trustedKeys: trustedKeys
            )
            if case .rolledBack(let failedGen, _, let fallback) = boot2.outcome {
                XCTAssertEqual(failedGen, 2, "Scenario \(scenario) should fail gen 2")
                XCTAssertEqual(fallback.manifest.generation, 1, "Scenario \(scenario) should roll back to gen 1")
            } else {
                XCTFail("Scenario \(scenario) expected rollback, got \(boot2.outcome)")
            }

            let quarantined = try await cache.listQuarantinedGenerations(for: appId)
            XCTAssertTrue(quarantined.contains { $0.hasPrefix("2-") }, "Scenario \(scenario) should quarantine gen 2")
            XCTAssertFalse(FileManager.default.fileExists(atPath: gen2Dir.path))
            let state = try await cache.state(for: appId)
            XCTAssertEqual(state.currentGeneration, 1)
            XCTAssertNotNil(state.failedGenerations[2])

            await MainActor.run { instance.stop() }
        }
    }

    func testCorruptPreviousBundleAndManifestQuarantineAndRefuseFallback() async throws {
        for prevCorruption in ["bundle", "manifest"] {
            let tempDir = FileManager.default.temporaryDirectory
                .appendingPathComponent("smush-corrupt-prev-\(prevCorruption)-\(UUID().uuidString)", isDirectory: true)
            defer { try? FileManager.default.removeItem(at: tempDir) }

            let cache = ReleaseCache(baseDirectory: tempDir)
            let signer = Curve25519.Signing.PrivateKey()
            let trustedKeys = [ReleaseVerifier.keyId(for: signer.publicKey): signer.publicKey]
            let appId = "dev.smush.corruptprev.\(prevCorruption)"

            let goodSource = try TestResources.loadString(name: "hello", ext: "js")
            let (rel1, objs1) = try makeSignedRelease(appId: appId, generation: 1, entrySource: goodSource, signer: signer)
            try await cache.stageAndActivate(
                signedRelease: rel1,
                objects: objs1,
                trustedKeys: trustedKeys,
                expectedTarget: "watchos"
            )
            let instance = await MainActor.run { AppInstance() }
            let boot1 = try await cache.bootWithWatchdogReport(appId: appId, into: instance, profile: .watch, trustedKeys: trustedKeys)
            XCTAssertEqual(boot1.activeRelease?.manifest.generation, 1)

            // Stage broken gen 2 that times out, forcing fallback to gen 1.
            let brokenSource = "globalThis.__smushGuest = { start: function() {}, receive: function() {} };"
            let (rel2, objs2) = try makeSignedRelease(appId: appId, generation: 2, entrySource: brokenSource, signer: signer)
            try await cache.stageAndActivate(
                signedRelease: rel2,
                objects: objs2,
                trustedKeys: trustedKeys,
                expectedTarget: "watchos"
            )

            // Corrupt previous generation 1 on disk after staging.
            let gen1Dir = tempDir.appendingPathComponent("apps/\(appId)/generations/1", isDirectory: true)
            if prevCorruption == "bundle" {
                try Data("// corrupted fallback".utf8).write(to: gen1Dir.appendingPathComponent("entry.js"), options: .atomic)
            } else {
                try Data("{\"corrupt\":1}".utf8).write(to: gen1Dir.appendingPathComponent("manifest.json"), options: .atomic)
            }

            let boot2 = try await cache.bootWithWatchdogReport(
                appId: appId,
                into: instance,
                profile: .watch,
                bootTimeout: .milliseconds(200),
                trustedKeys: trustedKeys
            )
            if case .failed(let failedGen, _) = boot2.outcome {
                XCTAssertEqual(failedGen, 2)
            } else {
                XCTFail("Expected .failed when previous fallback is corrupt (\(prevCorruption)), got \(boot2.outcome)")
            }

            let quarantined = try await cache.listQuarantinedGenerations(for: appId)
            XCTAssertTrue(quarantined.contains { $0.hasPrefix("1-") }, "Corrupt previous gen 1 must be quarantined")
            let state = try await cache.state(for: appId)
            XCTAssertNil(state.currentGeneration)
            XCTAssertNotNil(state.failedGenerations[1])
            XCTAssertNotNil(state.failedGenerations[2])

            let instanceState = await MainActor.run { instance.state }
            XCTAssertEqual(instanceState, .stopped)
        }
    }
}
