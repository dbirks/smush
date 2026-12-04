import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

final class ReleaseCacheCrashTests: XCTestCase {
    private final class FaultIO: ReleaseCacheIO, @unchecked Sendable {
        private let lock = NSLock()
        private var _count = 0
        private var _failAt = Int.max
        private var _stepError: NSError
        private var _readErrorsBySuffix: [String: Error] = [:]
        private var _writeErrorsBySuffix: [String: Error] = [:]
        private var _moveErrorsByDestinationSuffix: [String: Error] = [:]
        private var _moveErrorsByDestinationNameFragment: [String: Error] = [:]
        private var _oneShotMoveSuffixes: Set<String> = []

        init(stepError: NSError = FaultIO.enospcError()) {
            self._stepError = stepError
        }

        static func enospcError() -> NSError {
            NSError(
                domain: NSPOSIXErrorDomain,
                code: Int(POSIXErrorCode.ENOSPC.rawValue),
                userInfo: [NSLocalizedDescriptionKey: "No space left on device"]
            )
        }

        static func eioError() -> NSError {
            NSError(
                domain: NSPOSIXErrorDomain,
                code: Int(POSIXErrorCode.EIO.rawValue),
                userInfo: [NSLocalizedDescriptionKey: "Input/output error"]
            )
        }

        var count: Int {
            lock.lock()
            defer { lock.unlock() }
            return _count
        }

        func reset(failAt: Int = Int.max, stepError: NSError? = nil) {
            lock.lock()
            defer { lock.unlock() }
            _count = 0
            _failAt = failAt
            if let stepError {
                _stepError = stepError
            }
        }

        func setReadError(_ error: Error?, forSuffix suffix: String) {
            lock.lock()
            defer { lock.unlock() }
            _readErrorsBySuffix[suffix] = error
        }

        func setWriteError(_ error: Error?, forSuffix suffix: String) {
            lock.lock()
            defer { lock.unlock() }
            _writeErrorsBySuffix[suffix] = error
        }

        /// With `once`, the error fires on the first matching move only (a rename that failed for lack of
        /// space does not keep failing for the rollback rename that follows it).
        func setMoveError(_ error: Error?, forDestinationSuffix suffix: String, once: Bool = false) {
            lock.lock()
            defer { lock.unlock() }
            _moveErrorsByDestinationSuffix[suffix] = error
            if once { _oneShotMoveSuffixes.insert(suffix) } else { _oneShotMoveSuffixes.remove(suffix) }
        }

        /// Quarantine names end in a timestamp and UUID, so match a fragment of the last path component.
        func setMoveError(_ error: Error?, forDestinationNameContaining fragment: String) {
            lock.lock()
            defer { lock.unlock() }
            _moveErrorsByDestinationNameFragment[fragment] = error
        }

        private func step(readSuffixURL: URL? = nil, writeSuffixURL: URL? = nil, moveDestURL: URL? = nil) throws {
            let errorToThrow: Error? = {
                lock.lock()
                defer { lock.unlock() }
                if let url = readSuffixURL {
                    for (suffix, err) in _readErrorsBySuffix where url.path.hasSuffix(suffix) {
                        return err
                    }
                }
                if let url = writeSuffixURL {
                    for (suffix, err) in _writeErrorsBySuffix where url.path.hasSuffix(suffix) {
                        return err
                    }
                }
                if let url = moveDestURL {
                    for (suffix, err) in _moveErrorsByDestinationSuffix where url.path.hasSuffix(suffix) {
                        if _oneShotMoveSuffixes.remove(suffix) != nil {
                            _moveErrorsByDestinationSuffix[suffix] = nil
                        }
                        return err
                    }
                    for (fragment, err) in _moveErrorsByDestinationNameFragment where url.lastPathComponent.contains(fragment) {
                        return err
                    }
                }
                _count += 1
                if _count == _failAt {
                    return _stepError
                }
                return nil
            }()
            if let errorToThrow {
                throw errorToThrow
            }
        }

        func read(from url: URL) throws -> Data {
            try step(readSuffixURL: url)
            return try Data(contentsOf: url)
        }

        func write(_ data: Data, to url: URL) throws {
            try step(writeSuffixURL: url)
            try data.write(to: url, options: .atomic)
        }

        func moveItem(at srcURL: URL, to dstURL: URL) throws {
            try step(moveDestURL: dstURL)
            try FileManager.default.moveItem(at: srcURL, to: dstURL)
        }

        func removeItem(at url: URL) throws {
            try step()
            try FileManager.default.removeItem(at: url)
        }

        func createDirectory(at url: URL, withIntermediateDirectories createIntermediates: Bool) throws {
            try step()
            try FileManager.default.createDirectory(at: url, withIntermediateDirectories: createIntermediates)
        }

        func fileExists(atPath path: String) -> Bool {
            FileManager.default.fileExists(atPath: path)
        }

        func contentsOfDirectory(atPath path: String) throws -> [String] {
            try FileManager.default.contentsOfDirectory(atPath: path)
        }

        func contentsOfDirectory(
            at url: URL,
            includingPropertiesForKeys keys: [URLResourceKey]?,
            options mask: FileManager.DirectoryEnumerationOptions
        ) throws -> [URL] {
            try FileManager.default.contentsOfDirectory(
                at: url,
                includingPropertiesForKeys: keys,
                options: mask
            )
        }
    }

    private let appId = "dev.smush.crashtest"
    private let appUuid = "00000000-0000-4000-8000-000000000009"

    private func makeSignerAndKeys() -> (Curve25519.Signing.PrivateKey, [String: Curve25519.Signing.PublicKey]) {
        let signer = Curve25519.Signing.PrivateKey()
        let keys = [ReleaseVerifier.keyId(for: signer.publicKey): signer.publicKey]
        return (signer, keys)
    }

    private func entrySource(generation: Int) -> String {
        "// bundle-\(generation)\nglobalThis.__smushGuest = { start: function() {}, receive: function() {} };"
    }

    private func assetBytes(generation: Int) -> Data {
        Data("asset-\(generation)".utf8)
    }

    private func makeRelease(
        generation: Int,
        signer: Curve25519.Signing.PrivateKey
    ) throws -> (SignedRelease, [String: Data]) {
        let entryData = Data(entrySource(generation: generation).utf8)
        let entryHash = "sha256:" + entryData.sha256Hex()
        let assetData = assetBytes(generation: generation)
        let assetHash = "sha256:" + assetData.sha256Hex()
        let objects: [String: Data] = [
            entryHash: entryData,
            assetHash: assetData
        ]
        let manifest = ReleaseManifest(
            appId: appId,
            appUuid: appUuid,
            displayName: "Crash Test App",
            generation: generation,
            parentGeneration: generation > 1 ? generation - 1 : nil,
            runtimeRange: ">=1.0.0",
            sdkVersion: "1.0.0",
            targets: ["watchos", "ios"],
            entryKind: "script",
            entryObject: entryHash,
            entryBytes: Int64(entryData.count),
            assets: [ReleaseAsset(path: "img/a", hash: assetHash, bytes: Int64(assetData.count))],
            createdAt: "2026-01-01T00:00:00Z"
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let manifestData = try encoder.encode(manifest)
        let sig = try signer.signature(for: manifestData)
        let signed = SignedRelease(
            manifest: String(decoding: manifestData, as: UTF8.self),
            signature: sig.base64EncodedString(),
            keyId: ReleaseVerifier.keyId(for: signer.publicKey),
            alg: "Ed25519"
        )
        return (signed, objects)
    }

    private func stageAndActivate(
        _ cache: ReleaseCache,
        generation: Int,
        sequence: Int,
        signer: Curve25519.Signing.PrivateKey,
        trustedKeys: [String: Curve25519.Signing.PublicKey],
        allowSameOrLower: Bool = false,
        isRollback: Bool = false
    ) async throws {
        let (signed, objects) = try makeRelease(generation: generation, signer: signer)
        try await cache.stageAndActivate(
            signedRelease: signed,
            objects: objects,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos",
            allowSameOrLowerGeneration: allowSameOrLower,
            sequence: sequence,
            isRollback: isRollback
        )
    }

    private func activateHealthy(
        _ cache: ReleaseCache,
        generation: Int,
        sequence: Int,
        signer: Curve25519.Signing.PrivateKey,
        trustedKeys: [String: Curve25519.Signing.PublicKey],
        allowSameOrLower: Bool = false,
        isRollback: Bool = false
    ) async throws {
        try await stageAndActivate(
            cache,
            generation: generation,
            sequence: sequence,
            signer: signer,
            trustedKeys: trustedKeys,
            allowSameOrLower: allowSameOrLower,
            isRollback: isRollback
        )
        let candidate = try await cache.beginBoot(
            appId: appId,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )
        XCTAssertEqual(candidate?.manifest.generation, generation)
        try await cache.markCommitSucceeded(appId: appId, generation: generation)
    }

    @discardableResult
    private func verifyWholeGenerationAndJournal(
        root: URL,
        allowed: Set<Int>,
        trustedKeys: [String: Curve25519.Signing.PublicKey],
        commitIfBooted: Bool = true
    ) async throws -> Int {
        let fresh = ReleaseCache(baseDirectory: root)
        let release = try await fresh.beginBoot(
            appId: appId,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )
        let loaded = try XCTUnwrap(release, "Expected one whole verified generation in \(allowed)")
        let gen = loaded.manifest.generation
        XCTAssertTrue(allowed.contains(gen), "Unexpected generation \(gen); allowed \(allowed)")
        XCTAssertEqual(loaded.entrySource, entrySource(generation: gen))
        let diskAsset = try Data(contentsOf: loaded.assetsDir.appendingPathComponent("img/a"))
        XCTAssertEqual(diskAsset, assetBytes(generation: gen))
        let signedData = try Data(contentsOf: loaded.generationDir.appendingPathComponent("signed-release.json"))
        let signed = try JSONDecoder().decode(SignedRelease.self, from: signedData)
        let verifiedManifest = try ReleaseVerifier.verify(
            signedRelease: signed,
            trustedKeys: trustedKeys,
            expectedTarget: "watchos"
        )
        XCTAssertEqual(verifiedManifest.generation, gen)

        if commitIfBooted {
            try await fresh.markCommitSucceeded(appId: appId, generation: gen)
        }

        let stateURL = root.appendingPathComponent("apps/\(appId)/state.json")
        let stateData = try Data(contentsOf: stateURL)
        _ = try JSONDecoder().decode(ReleaseCache.AppReleaseState.self, from: stateData)
        let state = try await fresh.state(for: appId)
        XCTAssertEqual(state.currentGeneration, gen)
        return gen
    }

    private func exercise(
        setup: (URL) async throws -> Void,
        operation: (ReleaseCache) async throws -> Void,
        verifyAfterFault: (URL) async throws -> Void,
        converge: (URL) async throws -> Void
    ) async throws {
        func attempt(failAt: Int) async throws -> Int {
            let root = FileManager.default.temporaryDirectory
                .appendingPathComponent("smush-crash-\(UUID().uuidString)", isDirectory: true)
            defer { try? FileManager.default.removeItem(at: root) }
            try await setup(root)

            let io = FaultIO(stepError: FaultIO.enospcError())
            io.reset(failAt: failAt)
            let subject = ReleaseCache(baseDirectory: root, io: io)
            do {
                try await operation(subject)
            } catch {
                // Expected on fault-injected runs; baseline run (Int.max) must succeed.
                if failAt == Int.max {
                    throw error
                }
            }
            let stepCount = io.count
            try await verifyAfterFault(root)
            try await converge(root)
            return stepCount
        }

        let totalSteps = try await attempt(failAt: Int.max)
        XCTAssertGreaterThan(totalSteps, 0)
        for stepIndex in 1...totalSteps {
            _ = try await attempt(failAt: stepIndex)
        }
    }

    func testStageSurvivesEveryIoFailure() async throws {
        let (signer, keys) = makeSignerAndKeys()
        try await exercise(
            setup: { root in
                try await self.activateHealthy(
                    ReleaseCache(baseDirectory: root),
                    generation: 1,
                    sequence: 1,
                    signer: signer,
                    trustedKeys: keys
                )
            },
            operation: { cache in
                try await self.stageAndActivate(
                    cache,
                    generation: 2,
                    sequence: 2,
                    signer: signer,
                    trustedKeys: keys
                )
            },
            verifyAfterFault: { root in
                _ = try await self.verifyWholeGenerationAndJournal(
                    root: root,
                    allowed: [1, 2],
                    trustedKeys: keys
                )
            },
            converge: { root in
                let fresh = ReleaseCache(baseDirectory: root)
                let state = try await fresh.state(for: self.appId)
                if (state.activeDeploymentSequence ?? 0) < 2 || state.currentGeneration != 2 {
                    try await self.activateHealthy(
                        fresh,
                        generation: 2,
                        sequence: 2,
                        signer: signer,
                        trustedKeys: keys
                    )
                }
                let finalGen = try await self.verifyWholeGenerationAndJournal(
                    root: root,
                    allowed: [2],
                    trustedKeys: keys
                )
                XCTAssertEqual(finalGen, 2)
                let finalState = try await ReleaseCache(baseDirectory: root).state(for: self.appId)
                XCTAssertEqual(finalState.activeDeploymentSequence, 2)
            }
        )
    }

    func testActivateSurvivesEveryIoFailure() async throws {
        let (signer, keys) = makeSignerAndKeys()
        try await exercise(
            setup: { root in
                let cache = ReleaseCache(baseDirectory: root)
                try await self.activateHealthy(cache, generation: 1, sequence: 1, signer: signer, trustedKeys: keys)
                try await self.stageAndActivate(cache, generation: 2, sequence: 2, signer: signer, trustedKeys: keys)
            },
            operation: { cache in
                let candidate = try await cache.beginBoot(
                    appId: self.appId,
                    trustedKeys: keys,
                    expectedTarget: "watchos"
                )
                if let gen = candidate?.manifest.generation {
                    try await cache.markCommitSucceeded(appId: self.appId, generation: gen)
                }
            },
            verifyAfterFault: { root in
                _ = try await self.verifyWholeGenerationAndJournal(
                    root: root,
                    allowed: [1, 2],
                    trustedKeys: keys
                )
            },
            converge: { root in
                let fresh = ReleaseCache(baseDirectory: root)
                let state = try await fresh.state(for: self.appId)
                if state.failedGenerations[2] != nil {
                    // A fault after beginBoot persisted `.pending` simulates a crash before ui.commit,
                    // so the watchdog rolls back to gen 1 and a subsequent deployment (gen 3) converges.
                    XCTAssertEqual(state.currentGeneration, 1)
                    try await self.activateHealthy(fresh, generation: 3, sequence: 3, signer: signer, trustedKeys: keys)
                    let finalGen = try await self.verifyWholeGenerationAndJournal(
                        root: root,
                        allowed: [3],
                        trustedKeys: keys
                    )
                    XCTAssertEqual(finalGen, 3)
                } else {
                    if state.bootAttempt?.status != .healthy || state.currentGeneration != 2 {
                        let booted = try await fresh.beginBoot(
                            appId: self.appId,
                            trustedKeys: keys,
                            expectedTarget: "watchos"
                        )
                        XCTAssertEqual(booted?.manifest.generation, 2)
                        try await fresh.markCommitSucceeded(appId: self.appId, generation: 2)
                    }
                    let finalGen = try await self.verifyWholeGenerationAndJournal(
                        root: root,
                        allowed: [2],
                        trustedKeys: keys
                    )
                    XCTAssertEqual(finalGen, 2)
                }
            }
        )
    }

    func testServerRollbackSurvivesEveryIoFailure() async throws {
        let (signer, keys) = makeSignerAndKeys()
        try await exercise(
            setup: { root in
                let cache = ReleaseCache(baseDirectory: root)
                try await self.activateHealthy(cache, generation: 1, sequence: 1, signer: signer, trustedKeys: keys)
                try await self.activateHealthy(cache, generation: 2, sequence: 2, signer: signer, trustedKeys: keys)
            },
            operation: { cache in
                try await self.stageAndActivate(
                    cache,
                    generation: 1,
                    sequence: 3,
                    signer: signer,
                    trustedKeys: keys,
                    allowSameOrLower: true,
                    isRollback: true
                )
            },
            verifyAfterFault: { root in
                _ = try await self.verifyWholeGenerationAndJournal(
                    root: root,
                    allowed: [1, 2],
                    trustedKeys: keys
                )
            },
            converge: { root in
                let fresh = ReleaseCache(baseDirectory: root)
                let state = try await fresh.state(for: self.appId)
                if (state.activeDeploymentSequence ?? 0) < 3 || state.currentGeneration != 1 {
                    try await self.activateHealthy(
                        fresh,
                        generation: 1,
                        sequence: 3,
                        signer: signer,
                        trustedKeys: keys,
                        allowSameOrLower: true,
                        isRollback: true
                    )
                }
                let finalGen = try await self.verifyWholeGenerationAndJournal(
                    root: root,
                    allowed: [1],
                    trustedKeys: keys
                )
                XCTAssertEqual(finalGen, 1)
                let finalState = try await ReleaseCache(baseDirectory: root).state(for: self.appId)
                XCTAssertEqual(finalState.activeDeploymentSequence, 3)
            }
        )
    }

    func testRollbackToPreviousSurvivesEveryIoFailure() async throws {
        let (signer, keys) = makeSignerAndKeys()
        try await exercise(
            setup: { root in
                let cache = ReleaseCache(baseDirectory: root)
                try await self.activateHealthy(cache, generation: 1, sequence: 1, signer: signer, trustedKeys: keys)
                try await self.activateHealthy(cache, generation: 2, sequence: 2, signer: signer, trustedKeys: keys)
            },
            operation: { cache in
                _ = try await cache.rollbackToPrevious(
                    appId: self.appId,
                    trustedKeys: keys,
                    expectedTarget: "watchos"
                )
            },
            verifyAfterFault: { root in
                _ = try await self.verifyWholeGenerationAndJournal(
                    root: root,
                    allowed: [1, 2],
                    trustedKeys: keys
                )
            },
            converge: { root in
                let fresh = ReleaseCache(baseDirectory: root)
                let state = try await fresh.state(for: self.appId)
                if state.currentGeneration != 1 {
                    let rolled = try await fresh.rollbackToPrevious(
                        appId: self.appId,
                        trustedKeys: keys,
                        expectedTarget: "watchos"
                    )
                    XCTAssertEqual(rolled?.manifest.generation, 1)
                }
                let finalGen = try await self.verifyWholeGenerationAndJournal(
                    root: root,
                    allowed: [1],
                    trustedKeys: keys
                )
                XCTAssertEqual(finalGen, 1)
            }
        )
    }

    func testReStagingSameGenerationPreservesExistingCopyOnMoveFailure() async throws {
        let root = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-restage-backup-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: root) }

        let (signer, keys) = makeSignerAndKeys()
        try await activateHealthy(
            ReleaseCache(baseDirectory: root),
            generation: 1,
            sequence: 1,
            signer: signer,
            trustedKeys: keys
        )

        let io = FaultIO(stepError: FaultIO.enospcError())
        io.setMoveError(FaultIO.enospcError(), forDestinationSuffix: "generations/1", once: true)
        let faultCache = ReleaseCache(baseDirectory: root, io: io)
        do {
            try await stageAndActivate(
                faultCache,
                generation: 1,
                sequence: 2,
                signer: signer,
                trustedKeys: keys,
                allowSameOrLower: true
            )
            XCTFail("Expected ENOSPC error when moving staged release into generations/1")
        } catch let err as NSError {
            XCTAssertEqual(err.domain, NSPOSIXErrorDomain)
            XCTAssertEqual(err.code, Int(POSIXErrorCode.ENOSPC.rawValue))
        }

        let gen = try await verifyWholeGenerationAndJournal(root: root, allowed: [1], trustedKeys: keys)
        XCTAssertEqual(gen, 1)
        let stateBeforeRetry = try await ReleaseCache(baseDirectory: root).state(for: appId)
        XCTAssertEqual(stateBeforeRetry.activeDeploymentSequence, 1)

        try await activateHealthy(
            ReleaseCache(baseDirectory: root),
            generation: 1,
            sequence: 2,
            signer: signer,
            trustedKeys: keys,
            allowSameOrLower: true
        )
        let stateAfterRetry = try await ReleaseCache(baseDirectory: root).state(for: appId)
        XCTAssertEqual(stateAfterRetry.activeDeploymentSequence, 2)
    }

    func testQuarantineSurvivesEveryIoFailure() async throws {
        let (signer, keys) = makeSignerAndKeys()
        try await exercise(
            setup: { root in
                let cache = ReleaseCache(baseDirectory: root)
                try await self.activateHealthy(cache, generation: 1, sequence: 1, signer: signer, trustedKeys: keys)
                try await self.activateHealthy(cache, generation: 2, sequence: 2, signer: signer, trustedKeys: keys)
                let entryURL = root.appendingPathComponent("apps/\(self.appId)/generations/2/entry.js")
                try Data("tampered".utf8).write(to: entryURL, options: .atomic)
            },
            operation: { cache in
                if let candidate = try await cache.beginBoot(
                    appId: self.appId,
                    trustedKeys: keys,
                    expectedTarget: "watchos"
                ) {
                    try await cache.markCommitSucceeded(
                        appId: self.appId,
                        generation: candidate.manifest.generation
                    )
                }
            },
            verifyAfterFault: { root in
                let fresh = ReleaseCache(baseDirectory: root)
                let preBootState = try await fresh.state(for: self.appId)
                if preBootState.bootAttempt?.status == .pending {
                    // Fault occurred inside markCommitSucceeded after beginBoot persisted `.pending`,
                    // so reopening enforces the boot-attempt watchdog on gen 1 while gen 2 is quarantined.
                    let boot = try await fresh.beginBoot(appId: self.appId, trustedKeys: keys, expectedTarget: "watchos")
                    XCTAssertNil(boot)
                    let state = try await fresh.state(for: self.appId)
                    XCTAssertNotNil(state.failedGenerations[1])
                    XCTAssertNotNil(state.failedGenerations[2])
                } else {
                    let gen = try await self.verifyWholeGenerationAndJournal(
                        root: root,
                        allowed: [1],
                        trustedKeys: keys
                    )
                    XCTAssertEqual(gen, 1)
                }
                let quarantined = try await fresh.listQuarantinedGenerations(for: self.appId)
                XCTAssertTrue(quarantined.contains { $0.hasPrefix("2-") })
                let state = try await fresh.state(for: self.appId)
                XCTAssertNotNil(state.failedGenerations[2])
            },
            converge: { root in
                let fresh = ReleaseCache(baseDirectory: root)
                try await self.activateHealthy(fresh, generation: 3, sequence: 3, signer: signer, trustedKeys: keys)
                let finalGen = try await self.verifyWholeGenerationAndJournal(
                    root: root,
                    allowed: [3],
                    trustedKeys: keys
                )
                XCTAssertEqual(finalGen, 3)
                let finalState = try await ReleaseCache(baseDirectory: root).state(for: self.appId)
                XCTAssertEqual(finalState.activeDeploymentSequence, 3)
            }
        )
    }

    func testMarkBootFailedQuarantiningCorruptFallbackSurvivesEveryIoFailure() async throws {
        let (signer, keys) = makeSignerAndKeys()
        try await exercise(
            setup: { root in
                let cache = ReleaseCache(baseDirectory: root)
                try await self.activateHealthy(cache, generation: 1, sequence: 1, signer: signer, trustedKeys: keys)
                try await self.activateHealthy(cache, generation: 2, sequence: 2, signer: signer, trustedKeys: keys)
                let prevEntry = root.appendingPathComponent("apps/\(self.appId)/generations/1/entry.js")
                try Data("tampered-fallback".utf8).write(to: prevEntry, options: .atomic)
            },
            operation: { cache in
                _ = try await cache.markBootFailed(
                    appId: self.appId,
                    generation: 2,
                    reason: "fatal",
                    trustedKeys: keys,
                    expectedTarget: "watchos"
                )
            },
            verifyAfterFault: { root in
                let fresh = ReleaseCache(baseDirectory: root)
                let stateBeforeBoot = try await fresh.state(for: self.appId)
                if stateBeforeBoot.failedGenerations[2] == nil {
                    // Fault occurred before markBootFailed persisted gen 2's failure; gen 2 remains whole
                    // and retrying markBootFailed quarantines corrupt gen 1.
                    let gen = try await self.verifyWholeGenerationAndJournal(
                        root: root,
                        allowed: [2],
                        trustedKeys: keys
                    )
                    XCTAssertEqual(gen, 2)
                    let fallback = try await fresh.markBootFailed(
                        appId: self.appId,
                        generation: 2,
                        reason: "fatal",
                        trustedKeys: keys,
                        expectedTarget: "watchos"
                    )
                    XCTAssertNil(fallback)
                } else {
                    let recovered = try await fresh.beginBoot(
                        appId: self.appId,
                        trustedKeys: keys,
                        expectedTarget: "watchos"
                    )
                    XCTAssertNil(recovered)
                }
                let stateURL = root.appendingPathComponent("apps/\(self.appId)/state.json")
                let stateData = try Data(contentsOf: stateURL)
                let decoded = try JSONDecoder().decode(ReleaseCache.AppReleaseState.self, from: stateData)
                XCTAssertNil(decoded.currentGeneration)
                XCTAssertNotNil(decoded.failedGenerations[1])
                XCTAssertNotNil(decoded.failedGenerations[2])
                let quarantined = try await fresh.listQuarantinedGenerations(for: self.appId)
                XCTAssertTrue(quarantined.contains { $0.hasPrefix("1-") })
            },
            converge: { root in
                let fresh = ReleaseCache(baseDirectory: root)
                try await self.activateHealthy(fresh, generation: 3, sequence: 3, signer: signer, trustedKeys: keys)
                let finalGen = try await self.verifyWholeGenerationAndJournal(
                    root: root,
                    allowed: [3],
                    trustedKeys: keys
                )
                XCTAssertEqual(finalGen, 3)
            }
        )
    }

    func testFullDiskEnospcOnEntryWriteLeavesPreviousReleaseIntact() async throws {
        let root = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-enospc-entry-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: root) }

        let (signer, keys) = makeSignerAndKeys()
        try await activateHealthy(
            ReleaseCache(baseDirectory: root),
            generation: 1,
            sequence: 1,
            signer: signer,
            trustedKeys: keys
        )

        let io = FaultIO()
        io.setWriteError(FaultIO.enospcError(), forSuffix: "entry.js")
        let fullDiskCache = ReleaseCache(baseDirectory: root, io: io)

        do {
            try await stageAndActivate(fullDiskCache, generation: 2, sequence: 2, signer: signer, trustedKeys: keys)
            XCTFail("Expected ENOSPC error on entry.js write")
        } catch let err as NSError {
            XCTAssertEqual(err.domain, NSPOSIXErrorDomain)
            XCTAssertEqual(err.code, Int(POSIXErrorCode.ENOSPC.rawValue))
            XCTAssertEqual(err.localizedDescription, "No space left on device")
        }

        let activeGen = try await verifyWholeGenerationAndJournal(root: root, allowed: [1], trustedKeys: keys)
        XCTAssertEqual(activeGen, 1)
        let state = try await ReleaseCache(baseDirectory: root).state(for: appId)
        XCTAssertEqual(state.activeDeploymentSequence, 1)
    }

    func testLoadStateTruncatedAndInvalidJsonQuarantinesAndRecoversVerifiedGenerations() async throws {
        let corruptPayloads: [(label: String, data: Data)] = [
            ("truncated-field", Data("{\"currentGeneration\":".utf8)),
            ("open-brace", Data("{".utf8)),
            ("empty", Data()),
            ("wrong-top-level-type", Data("[]".utf8)),
            ("invalid-utf8", Data([0xFF, 0xFE, 0x00, 0x01]))
        ]
        let (signer, keys) = makeSignerAndKeys()

        for item in corruptPayloads {
            let root = FileManager.default.temporaryDirectory
                .appendingPathComponent("smush-loadstate-\(item.label)-\(UUID().uuidString)", isDirectory: true)
            defer { try? FileManager.default.removeItem(at: root) }

            let setupCache = ReleaseCache(baseDirectory: root)
            try await activateHealthy(setupCache, generation: 1, sequence: 1, signer: signer, trustedKeys: keys)
            try await activateHealthy(setupCache, generation: 2, sequence: 2, signer: signer, trustedKeys: keys)

            let appDir = root.appendingPathComponent("apps/\(appId)", isDirectory: true)
            let stateURL = appDir.appendingPathComponent("state.json")
            try item.data.write(to: stateURL, options: .atomic)

            // If moving state.json to quarantine fails with ENOSPC, beginBoot throws and leaves state.json
            // intact so a subsequent boot attempt still quarantines and recovers.
            let failQuarantineIO = FaultIO()
            failQuarantineIO.setMoveError(FaultIO.enospcError(), forDestinationNameContaining: "state.json.corrupt-")
            do {
                _ = try await ReleaseCache(baseDirectory: root, io: failQuarantineIO).beginBoot(
                    appId: appId,
                    trustedKeys: keys,
                    expectedTarget: "watchos"
                )
                XCTFail("Expected ENOSPC while moving corrupt state.json (\(item.label))")
            } catch let err as NSError {
                XCTAssertEqual(err.domain, NSPOSIXErrorDomain)
                XCTAssertEqual(err.code, Int(POSIXErrorCode.ENOSPC.rawValue))
            }

            let recoveredGen = try await verifyWholeGenerationAndJournal(
                root: root,
                allowed: [2],
                trustedKeys: keys
            )
            XCTAssertEqual(recoveredGen, 2, "Scenario \(item.label) should recover highest verified generation")
            let files = try FileManager.default.contentsOfDirectory(atPath: appDir.path)
            XCTAssertTrue(
                files.contains { $0.hasPrefix("state.json.corrupt-") },
                "Scenario \(item.label) should quarantine corrupt state.json"
            )
        }
    }

    func testJournalPointingAtMissingGenerationQuarantinesAndFallsBack() async throws {
        let (signer, keys) = makeSignerAndKeys()

        // Case A: currentGeneration directory deleted while previousGeneration exists.
        do {
            let root = FileManager.default.temporaryDirectory
                .appendingPathComponent("smush-missing-cur-with-prev-\(UUID().uuidString)", isDirectory: true)
            defer { try? FileManager.default.removeItem(at: root) }

            let cache = ReleaseCache(baseDirectory: root)
            try await activateHealthy(cache, generation: 1, sequence: 1, signer: signer, trustedKeys: keys)
            try await activateHealthy(cache, generation: 2, sequence: 2, signer: signer, trustedKeys: keys)

            let gen2Dir = root.appendingPathComponent("apps/\(appId)/generations/2", isDirectory: true)
            try FileManager.default.removeItem(at: gen2Dir)

            let recoveredGen = try await verifyWholeGenerationAndJournal(
                root: root,
                allowed: [1],
                trustedKeys: keys
            )
            XCTAssertEqual(recoveredGen, 1)
            let state = try await ReleaseCache(baseDirectory: root).state(for: appId)
            XCTAssertEqual(state.currentGeneration, 1)
            XCTAssertNil(state.previousGeneration)
            XCTAssertNotNil(state.failedGenerations[2])
        }

        // Case B: journal points at nonexistent generation 99 with no previous fallback.
        do {
            let root = FileManager.default.temporaryDirectory
                .appendingPathComponent("smush-missing-cur-no-prev-\(UUID().uuidString)", isDirectory: true)
            defer { try? FileManager.default.removeItem(at: root) }

            let cache = ReleaseCache(baseDirectory: root)
            try await activateHealthy(cache, generation: 1, sequence: 1, signer: signer, trustedKeys: keys)

            let stateURL = root.appendingPathComponent("apps/\(appId)/state.json")
            var state = try JSONDecoder().decode(ReleaseCache.AppReleaseState.self, from: Data(contentsOf: stateURL))
            state.currentGeneration = 99
            state.previousGeneration = nil
            try JSONEncoder().encode(state).write(to: stateURL, options: .atomic)

            let fresh = ReleaseCache(baseDirectory: root)
            let candidate = try await fresh.beginBoot(appId: appId, trustedKeys: keys, expectedTarget: "watchos")
            XCTAssertNil(candidate)
            let updated = try await fresh.state(for: appId)
            XCTAssertNil(updated.currentGeneration)
            XCTAssertNotNil(updated.failedGenerations[99])
        }

        // Case C: generation directory exists, but entry.js was deleted -> directory is quarantined and fallback boots.
        do {
            let root = FileManager.default.temporaryDirectory
                .appendingPathComponent("smush-missing-entry-\(UUID().uuidString)", isDirectory: true)
            defer { try? FileManager.default.removeItem(at: root) }

            let cache = ReleaseCache(baseDirectory: root)
            try await activateHealthy(cache, generation: 1, sequence: 1, signer: signer, trustedKeys: keys)
            try await activateHealthy(cache, generation: 2, sequence: 2, signer: signer, trustedKeys: keys)

            let entryURL = root.appendingPathComponent("apps/\(appId)/generations/2/entry.js")
            try FileManager.default.removeItem(at: entryURL)

            let recoveredGen = try await verifyWholeGenerationAndJournal(
                root: root,
                allowed: [1],
                trustedKeys: keys
            )
            XCTAssertEqual(recoveredGen, 1)
            let quarantined = try await ReleaseCache(baseDirectory: root).listQuarantinedGenerations(for: appId)
            XCTAssertTrue(quarantined.contains { $0.hasPrefix("2-") })
        }
    }

    func testLoadStateNonDecodingReadErrorsDoNotQuarantineStateOrGenerations() async throws {
        let root = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-read-error-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: root) }

        let (signer, keys) = makeSignerAndKeys()
        try await activateHealthy(
            ReleaseCache(baseDirectory: root),
            generation: 1,
            sequence: 1,
            signer: signer,
            trustedKeys: keys
        )

        let appDir = root.appendingPathComponent("apps/\(appId)", isDirectory: true)
        let readErrors: [Error] = [
            FaultIO.eioError(),
            CocoaError(.fileReadNoPermission)
        ]

        for readError in readErrors {
            let io = FaultIO()
            io.setReadError(readError, forSuffix: "state.json")
            let cache = ReleaseCache(baseDirectory: root, io: io)

            do {
                _ = try await cache.state(for: appId)
                XCTFail("Expected non-DecodingError read failure from state(for:)")
            } catch {
                XCTAssertFalse(error is DecodingError)
            }

            do {
                _ = try await cache.beginBoot(appId: appId, trustedKeys: keys, expectedTarget: "watchos")
                XCTFail("Expected non-DecodingError read failure from beginBoot")
            } catch {
                XCTAssertFalse(error is DecodingError)
            }

            let files = try FileManager.default.contentsOfDirectory(atPath: appDir.path)
            XCTAssertTrue(files.contains("state.json"), "Valid state.json must not be deleted on read error")
            XCTAssertFalse(
                files.contains { $0.hasPrefix("state.json.corrupt-") },
                "Non-DecodingError read failure must not quarantine state.json"
            )
        }

        // Transient IO read error on entry.js during beginBoot must also rethrow without quarantining gen 1.
        let entryReadFaultIO = FaultIO()
        entryReadFaultIO.setReadError(FaultIO.eioError(), forSuffix: "generations/1/entry.js")
        do {
            _ = try await ReleaseCache(baseDirectory: root, io: entryReadFaultIO).beginBoot(
                appId: appId,
                trustedKeys: keys,
                expectedTarget: "watchos"
            )
            XCTFail("Expected EIO error when reading generations/1/entry.js")
        } catch let err as NSError {
            XCTAssertEqual(err.domain, NSPOSIXErrorDomain)
            XCTAssertEqual(err.code, Int(POSIXErrorCode.EIO.rawValue))
        }

        let quarantined = try await ReleaseCache(baseDirectory: root).listQuarantinedGenerations(for: appId)
        XCTAssertTrue(quarantined.isEmpty, "Transient IO read error must not quarantine valid generation")

        let gen = try await verifyWholeGenerationAndJournal(root: root, allowed: [1], trustedKeys: keys)
        XCTAssertEqual(gen, 1)

        // Same when recovering from a quarantined state.json: transient IO read error on entry.js must
        // rethrow before writing an empty state.json that would forget valid generations.
        try Data("{".utf8).write(to: appDir.appendingPathComponent("state.json"), options: .atomic)
        do {
            _ = try await ReleaseCache(baseDirectory: root, io: entryReadFaultIO).beginBoot(
                appId: appId,
                trustedKeys: keys,
                expectedTarget: "watchos"
            )
            XCTFail("Expected EIO error during corrupt-state rebuild")
        } catch let err as NSError {
            XCTAssertEqual(err.domain, NSPOSIXErrorDomain)
            XCTAssertEqual(err.code, Int(POSIXErrorCode.EIO.rawValue))
        }

        let recoveredAfterTransientReadError = try await verifyWholeGenerationAndJournal(
            root: root,
            allowed: [1],
            trustedKeys: keys
        )
        XCTAssertEqual(recoveredAfterTransientReadError, 1)
    }
}
