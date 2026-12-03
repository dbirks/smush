import CryptoKit
import Foundation

public enum ReleaseCacheError: Error, LocalizedError, Sendable, Equatable {
    case invalidAppId(String)
    case missingObject(String)
    case invalidAssetPath(String)
    case generationAlreadyFailed(Int)
    case downgradeRejected(candidate: Int, highestSeen: Int)

    public var errorDescription: String? {
        switch self {
        case .invalidAppId(let id):
            return "Invalid appId for release cache: \(id)"
        case .missingObject(let hash):
            return "Missing object in staging input: \(hash)"
        case .invalidAssetPath(let path):
            return "Unsafe asset path: \(path)"
        case .generationAlreadyFailed(let gen):
            return "Generation \(gen) previously failed boot and is blocked"
        case .downgradeRejected(let candidate, let highest):
            return "Generation \(candidate) rejected as downgrade below \(highest)"
        }
    }
}

public struct CachedRelease: Sendable, Equatable {
    public let manifest: ReleaseManifest
    public let entrySource: String
    public let generationDir: URL

    public init(manifest: ReleaseManifest, entrySource: String, generationDir: URL) {
        self.manifest = manifest
        self.entrySource = entrySource
        self.generationDir = generationDir
    }
}

public actor ReleaseCache {
    public static let defaultBootTimeout: Duration = .seconds(2)

    public struct BootAttempt: Codable, Sendable, Equatable {
        public enum Status: String, Codable, Sendable {
            case pending
            case healthy
            case failed
        }

        public let generation: Int
        public let startedAt: Date
        public var status: Status
    }

    public struct AppReleaseState: Codable, Sendable, Equatable {
        public var currentGeneration: Int?
        public var previousGeneration: Int?
        public var highestSeenGeneration: Int
        public var failedGenerations: [Int: String]
        public var bootAttempt: BootAttempt?

        public init(
            currentGeneration: Int? = nil,
            previousGeneration: Int? = nil,
            highestSeenGeneration: Int = 0,
            failedGenerations: [Int: String] = [:],
            bootAttempt: BootAttempt? = nil
        ) {
            self.currentGeneration = currentGeneration
            self.previousGeneration = previousGeneration
            self.highestSeenGeneration = highestSeenGeneration
            self.failedGenerations = failedGenerations
            self.bootAttempt = bootAttempt
        }
    }

    private let baseDirectory: URL

    public init(baseDirectory: URL? = nil) {
        if let baseDirectory {
            self.baseDirectory = baseDirectory
        } else {
            let support = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
                ?? FileManager.default.temporaryDirectory
            self.baseDirectory = support.appendingPathComponent("Smush/releases", isDirectory: true)
        }
    }

    public func state(for appId: String) throws -> AppReleaseState {
        let appDir = try validatedAppDirectory(appId)
        return try loadState(in: appDir)
    }

    public func listCachedApps() -> [String] {
        let appsRoot = baseDirectory.appendingPathComponent("apps", isDirectory: true)
        guard let entries = try? FileManager.default.contentsOfDirectory(
            at: appsRoot,
            includingPropertiesForKeys: [.isDirectoryKey],
            options: [.skipsHiddenFiles]
        ) else {
            return []
        }
        return entries.map(\.lastPathComponent).sorted()
    }

    /// Stages into a temporary directory, verifies Ed25519 manifest signature and object SHA-256 digests,
    /// atomically moves into generations/<gen>/, and updates the pointer + boot-attempt journal.
    @discardableResult
    public func stageAndActivate(
        signedRelease: SignedRelease,
        objects: [String: Data],
        trustedKeys: [String: Curve25519.Signing.PublicKey],
        expectedTarget: String? = nil,
        allowSameOrLowerGeneration: Bool = false
    ) throws -> ReleaseManifest {
        let manifest = try ReleaseVerifier.verify(
            signedRelease: signedRelease,
            trustedKeys: trustedKeys,
            expectedTarget: expectedTarget
        )

        let appDir = try validatedAppDirectory(manifest.appId)
        try FileManager.default.createDirectory(at: appDir, withIntermediateDirectories: true)

        var state = try loadState(in: appDir)
        if state.failedGenerations[manifest.generation] != nil {
            throw ReleaseCacheError.generationAlreadyFailed(manifest.generation)
        }
        if !allowSameOrLowerGeneration && manifest.generation < state.highestSeenGeneration {
            throw ReleaseCacheError.downgradeRejected(
                candidate: manifest.generation,
                highestSeen: state.highestSeenGeneration
            )
        }

        guard let entryData = objects[manifest.entryObject] else {
            throw ReleaseCacheError.missingObject(manifest.entryObject)
        }
        try ReleaseVerifier.verifyObject(
            data: entryData,
            expectedHash: manifest.entryObject,
            expectedBytes: manifest.entryBytes
        )

        let stageDir = appDir
            .appendingPathComponent("staging", isDirectory: true)
            .appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: stageDir, withIntermediateDirectories: true)

        defer {
            try? FileManager.default.removeItem(at: stageDir)
        }

        let signedData = try JSONEncoder().encode(signedRelease)
        try signedData.write(to: stageDir.appendingPathComponent("signed-release.json"), options: .atomic)
        try Data(signedRelease.manifest.utf8).write(to: stageDir.appendingPathComponent("manifest.json"), options: .atomic)
        try entryData.write(to: stageDir.appendingPathComponent("entry.js"), options: .atomic)

        let assetsRoot = stageDir.appendingPathComponent("assets", isDirectory: true)
        for asset in manifest.assets {
            guard isSafeRelativePath(asset.path) else {
                throw ReleaseCacheError.invalidAssetPath(asset.path)
            }
            guard let assetData = objects[asset.hash] else {
                throw ReleaseCacheError.missingObject(asset.hash)
            }
            try ReleaseVerifier.verifyObject(
                data: assetData,
                expectedHash: asset.hash,
                expectedBytes: asset.bytes
            )
            let dest = assetsRoot.appendingPathComponent(asset.path, isDirectory: false)
            try FileManager.default.createDirectory(at: dest.deletingLastPathComponent(), withIntermediateDirectories: true)
            try assetData.write(to: dest, options: .atomic)
        }

        let generationsDir = appDir.appendingPathComponent("generations", isDirectory: true)
        try FileManager.default.createDirectory(at: generationsDir, withIntermediateDirectories: true)
        let targetDir = generationsDir.appendingPathComponent("\(manifest.generation)", isDirectory: true)
        if FileManager.default.fileExists(atPath: targetDir.path) {
            try FileManager.default.removeItem(at: targetDir)
        }
        try FileManager.default.moveItem(at: stageDir, to: targetDir)

        if let current = state.currentGeneration,
           current != manifest.generation,
           state.failedGenerations[current] == nil,
           state.bootAttempt?.status != .pending {
            state.previousGeneration = current
        }
        state.currentGeneration = manifest.generation
        state.highestSeenGeneration = max(state.highestSeenGeneration, manifest.generation)
        state.bootAttempt = BootAttempt(
            generation: manifest.generation,
            startedAt: Date(),
            status: .pending
        )
        try saveState(state, in: appDir)
        return manifest
    }

    /// Starts a boot attempt for the current generation. If the previous boot attempt is still
    /// `.pending` (indicating an unclean crash before `ui.commit`), marks it failed and rolls back
    /// to `previousGeneration`.
    public func beginBoot(appId: String) throws -> CachedRelease? {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)

        if let attempt = state.bootAttempt, attempt.status == .pending {
            state.failedGenerations[attempt.generation] = "Previous boot did not reach healthy ui.commit"
            if state.currentGeneration == attempt.generation {
                state.currentGeneration = state.previousGeneration
                state.previousGeneration = nil
            }
            state.bootAttempt = nil
            try saveState(state, in: appDir)
        }

        guard let gen = state.currentGeneration else {
            return nil
        }

        if state.bootAttempt == nil || state.bootAttempt?.generation != gen {
            state.bootAttempt = BootAttempt(generation: gen, startedAt: Date(), status: .pending)
            try saveState(state, in: appDir)
        }

        return try loadRelease(appDir: appDir, generation: gen)
    }

    public func markCommitSucceeded(appId: String, generation: Int) throws {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)
        if state.currentGeneration == generation {
            state.bootAttempt = BootAttempt(
                generation: generation,
                startedAt: state.bootAttempt?.startedAt ?? Date(),
                status: .healthy
            )
            try saveState(state, in: appDir)
        }
    }

    @discardableResult
    public func markBootFailed(appId: String, generation: Int, reason: String) throws -> CachedRelease? {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)
        state.failedGenerations[generation] = reason

        if state.currentGeneration == generation {
            state.currentGeneration = state.previousGeneration
            state.previousGeneration = nil
            state.bootAttempt = nil
        }
        try saveState(state, in: appDir)

        guard let fallbackGen = state.currentGeneration else {
            return nil
        }
        return try loadRelease(appDir: appDir, generation: fallbackGen)
    }

    @discardableResult
    public func rollbackToPrevious(appId: String) throws -> CachedRelease? {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)
        guard let prev = state.previousGeneration else { return nil }
        state.currentGeneration = prev
        state.previousGeneration = nil
        state.bootAttempt = nil
        try saveState(state, in: appDir)
        return try loadRelease(appDir: appDir, generation: prev)
    }

    /// Boots `appId` into `instance` and enforces the 2-second boot-attempt watchdog:
    /// if the candidate does not post a valid `ui.commit` within `bootTimeout`, or posts `fatal`,
    /// marks it failed and falls back to `previousGeneration`.
    public func bootWithWatchdog(
        appId: String,
        into instance: AppInstance,
        profile: TreeProfile,
        deviceId: String = "local-device",
        bootTimeout: Duration = ReleaseCache.defaultBootTimeout
    ) async throws -> CachedRelease? {
        guard let candidate = try beginBoot(appId: appId) else {
            return nil
        }

        let generation = candidate.manifest.generation
        let context = CapabilityBroker.AppContext(
            appId: appId,
            deviceId: deviceId,
            generation: generation,
            grantedCapabilities: Set(candidate.manifest.requestedCapabilities)
        )

        enum BootOutcome: Sendable {
            case healthy
            case failed(String)
        }

        let outcome: BootOutcome = await withTaskGroup(of: BootOutcome.self) { group in
            group.addTask {
                await withCheckedContinuation { continuation in
                    final class OnceBox: @unchecked Sendable {
                        private var resumed = false
                        private let lock = NSLock()
                        let cont: CheckedContinuation<BootOutcome, Never>
                        init(_ cont: CheckedContinuation<BootOutcome, Never>) { self.cont = cont }
                        func resolve(_ value: BootOutcome) {
                            lock.lock()
                            defer { lock.unlock() }
                            guard !resumed else { return }
                            resumed = true
                            cont.resume(returning: value)
                        }
                    }

                    let box = OnceBox(continuation)
                    Task { @MainActor in
                        instance.load(
                            bundleSource: candidate.entrySource,
                            filename: "\(appId)@g\(generation).js",
                            context: context,
                            profile: profile,
                            onFirstHealthyCommit: {
                                box.resolve(.healthy)
                            },
                            onFatalError: { reason in
                                box.resolve(.failed(reason))
                            }
                        )
                    }
                }
            }

            group.addTask {
                try? await Task.sleep(for: bootTimeout)
                return .failed("Boot timeout exceeded \(bootTimeout)")
            }

            let first = await group.next() ?? .failed("Boot cancelled")
            group.cancelAll()
            return first
        }

        switch outcome {
        case .healthy:
            try markCommitSucceeded(appId: appId, generation: generation)
            return candidate

        case .failed(let reason):
            await MainActor.run {
                instance.stop()
            }
            if let fallback = try markBootFailed(appId: appId, generation: generation, reason: reason) {
                let fallbackContext = CapabilityBroker.AppContext(
                    appId: appId,
                    deviceId: deviceId,
                    generation: fallback.manifest.generation,
                    grantedCapabilities: Set(fallback.manifest.requestedCapabilities)
                )
                await MainActor.run {
                    instance.load(
                        bundleSource: fallback.entrySource,
                        filename: "\(appId)@g\(fallback.manifest.generation).js",
                        context: fallbackContext,
                        profile: profile
                    )
                }
                return fallback
            }
            return nil
        }
    }

    private func loadRelease(appDir: URL, generation: Int) throws -> CachedRelease {
        let genDir = appDir
            .appendingPathComponent("generations", isDirectory: true)
            .appendingPathComponent("\(generation)", isDirectory: true)
        let manifestData = try Data(contentsOf: genDir.appendingPathComponent("manifest.json"))
        let manifest = try JSONDecoder().decode(ReleaseManifest.self, from: manifestData)
        let entryData = try Data(contentsOf: genDir.appendingPathComponent("entry.js"))
        let entrySource = String(decoding: entryData, as: UTF8.self)
        return CachedRelease(manifest: manifest, entrySource: entrySource, generationDir: genDir)
    }

    private func loadState(in appDir: URL) throws -> AppReleaseState {
        let url = appDir.appendingPathComponent("state.json")
        guard FileManager.default.fileExists(atPath: url.path) else {
            return AppReleaseState()
        }
        let data = try Data(contentsOf: url)
        return try JSONDecoder().decode(AppReleaseState.self, from: data)
    }

    private func saveState(_ state: AppReleaseState, in appDir: URL) throws {
        let url = appDir.appendingPathComponent("state.json")
        let data = try JSONEncoder().encode(state)
        try data.write(to: url, options: .atomic)
    }

    private func validatedAppDirectory(_ appId: String) throws -> URL {
        guard !appId.isEmpty, appId.count <= 128, !appId.contains(".."),
              let range = appId.range(of: "^[a-zA-Z0-9._-]+$", options: .regularExpression),
              range == appId.startIndex..<appId.endIndex else {
            throw ReleaseCacheError.invalidAppId(appId)
        }
        return baseDirectory
            .appendingPathComponent("apps", isDirectory: true)
            .appendingPathComponent(appId, isDirectory: true)
    }

    private func isSafeRelativePath(_ path: String) -> Bool {
        guard !path.isEmpty, !path.hasPrefix("/"), !path.contains("..") else { return false }
        return !path.contains("\\")
    }
}
