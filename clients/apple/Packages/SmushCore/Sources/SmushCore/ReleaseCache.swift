import CryptoKit
import Foundation

public enum ReleaseCacheError: Error, LocalizedError, Sendable, Equatable {
    case invalidAppId(String)
    case missingObject(String)
    case invalidAssetPath(String)
    case generationAlreadyFailed(Int)
    case downgradeRejected(candidate: Int, highestSeen: Int)
    case staleSequence(candidate: Int, highestSeen: Int)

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
        case .staleSequence(let candidate, let highest):
            return "Deployment sequence \(candidate) rejected as stale below \(highest)"
        }
    }
}

public struct CachedRelease: Sendable, Equatable {
    public let manifest: ReleaseManifest
    public let entrySource: String
    public let generationDir: URL
    public let assetsDir: URL
    public let appUuid: String?
    public let displayName: String?
    public let isLauncher: Bool
    public let grantedCapabilities: [String]
    public let deploymentSequence: Int?

    public init(
        manifest: ReleaseManifest,
        entrySource: String,
        generationDir: URL,
        appUuid: String? = nil,
        displayName: String? = nil,
        isLauncher: Bool = false,
        grantedCapabilities: [String] = [],
        deploymentSequence: Int? = nil
    ) {
        self.manifest = manifest
        self.entrySource = entrySource
        self.generationDir = generationDir
        self.assetsDir = generationDir.appendingPathComponent("assets", isDirectory: true)
        self.appUuid = appUuid ?? manifest.appUuid
        self.displayName = displayName ?? manifest.displayName
        self.isLauncher = isLauncher
        self.grantedCapabilities = grantedCapabilities
        self.deploymentSequence = deploymentSequence
    }
}

private enum BootWatchdogOutcome: Sendable {
    case healthy
    case failed(String)
}

private final class BootResumeBox: @unchecked Sendable {
    private let lock = NSLock()
    private var result: BootWatchdogOutcome?
    private var continuation: CheckedContinuation<BootWatchdogOutcome, Never>?

    func attach(_ cont: CheckedContinuation<BootWatchdogOutcome, Never>) {
        lock.lock()
        if let existing = result {
            lock.unlock()
            cont.resume(returning: existing)
            return
        }
        continuation = cont
        lock.unlock()
    }

    func resolve(_ value: BootWatchdogOutcome) {
        lock.lock()
        guard result == nil else {
            lock.unlock()
            return
        }
        result = value
        let cont = continuation
        continuation = nil
        lock.unlock()
        cont?.resume(returning: value)
    }

    var isResolved: Bool {
        lock.lock()
        defer { lock.unlock() }
        return result != nil
    }
}

protocol ReleaseCacheIO: Sendable {
    func read(from url: URL) throws -> Data
    func write(_ data: Data, to url: URL) throws
    func moveItem(at srcURL: URL, to dstURL: URL) throws
    func removeItem(at url: URL) throws
    func createDirectory(at url: URL, withIntermediateDirectories createIntermediates: Bool) throws
    func fileExists(atPath path: String) -> Bool
    func contentsOfDirectory(atPath path: String) throws -> [String]
    func contentsOfDirectory(
        at url: URL,
        includingPropertiesForKeys keys: [URLResourceKey]?,
        options mask: FileManager.DirectoryEnumerationOptions
    ) throws -> [URL]
}

private struct FileManagerReleaseCacheIO: ReleaseCacheIO {
    func read(from url: URL) throws -> Data {
        try Data(contentsOf: url)
    }

    func write(_ data: Data, to url: URL) throws {
        try data.write(to: url, options: .atomic)
    }

    func moveItem(at srcURL: URL, to dstURL: URL) throws {
        try FileManager.default.moveItem(at: srcURL, to: dstURL)
    }

    func removeItem(at url: URL) throws {
        try FileManager.default.removeItem(at: url)
    }

    func createDirectory(at url: URL, withIntermediateDirectories createIntermediates: Bool) throws {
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
        public var appUuid: String?
        public var displayName: String?
        public var isLauncher: Bool
        public var highestSeenSequence: Int
        public var activeDeploymentSequence: Int?
        public var grantedCapabilities: [String]
        public var currentGeneration: Int?
        public var previousGeneration: Int?
        public var highestSeenGeneration: Int
        public var failedGenerations: [Int: String]
        public var failedReleaseHashes: [Int: String]
        public var bootAttempt: BootAttempt?
        public var config: DeviceAppConfig?
        public var generationConfigs: [Int: DeviceAppConfig]

        enum CodingKeys: String, CodingKey {
            case appUuid
            case displayName
            case isLauncher
            case highestSeenSequence
            case activeDeploymentSequence
            case grantedCapabilities
            case currentGeneration
            case previousGeneration
            case highestSeenGeneration
            case failedGenerations
            case failedReleaseHashes
            case bootAttempt
            case config
            case generationConfigs
        }

        public init(
            appUuid: String? = nil,
            displayName: String? = nil,
            isLauncher: Bool = false,
            highestSeenSequence: Int = 0,
            activeDeploymentSequence: Int? = nil,
            grantedCapabilities: [String] = [],
            currentGeneration: Int? = nil,
            previousGeneration: Int? = nil,
            highestSeenGeneration: Int = 0,
            failedGenerations: [Int: String] = [:],
            failedReleaseHashes: [Int: String] = [:],
            bootAttempt: BootAttempt? = nil,
            config: DeviceAppConfig? = nil
        ) {
            self.appUuid = appUuid
            self.displayName = displayName
            self.isLauncher = isLauncher
            self.highestSeenSequence = highestSeenSequence
            self.activeDeploymentSequence = activeDeploymentSequence
            self.grantedCapabilities = grantedCapabilities
            self.currentGeneration = currentGeneration
            self.previousGeneration = previousGeneration
            self.highestSeenGeneration = highestSeenGeneration
            self.failedGenerations = failedGenerations
            self.failedReleaseHashes = failedReleaseHashes
            self.bootAttempt = bootAttempt
            self.config = config
            self.generationConfigs = [:]
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            self.appUuid = try c.decodeIfPresent(String.self, forKey: .appUuid)
            self.displayName = try c.decodeIfPresent(String.self, forKey: .displayName)
            self.isLauncher = try c.decodeIfPresent(Bool.self, forKey: .isLauncher) ?? false
            self.highestSeenSequence = try c.decodeIfPresent(Int.self, forKey: .highestSeenSequence) ?? 0
            self.activeDeploymentSequence = try c.decodeIfPresent(Int.self, forKey: .activeDeploymentSequence)
            self.grantedCapabilities = try c.decodeIfPresent([String].self, forKey: .grantedCapabilities) ?? []
            self.currentGeneration = try c.decodeIfPresent(Int.self, forKey: .currentGeneration)
            self.previousGeneration = try c.decodeIfPresent(Int.self, forKey: .previousGeneration)
            self.highestSeenGeneration = try c.decodeIfPresent(Int.self, forKey: .highestSeenGeneration) ?? 0
            self.failedGenerations = try c.decodeIfPresent([Int: String].self, forKey: .failedGenerations) ?? [:]
            self.failedReleaseHashes = try c.decodeIfPresent([Int: String].self, forKey: .failedReleaseHashes) ?? [:]
            self.bootAttempt = try c.decodeIfPresent(BootAttempt.self, forKey: .bootAttempt)
            self.config = try c.decodeIfPresent(DeviceAppConfig.self, forKey: .config)
            self.generationConfigs = try c.decodeIfPresent([Int: DeviceAppConfig].self, forKey: .generationConfigs) ?? [:]
        }
    }

    public struct CachedAppSummary: Sendable, Equatable, Identifiable {
        public var id: String { appId }
        public let appId: String
        public let appUuid: String?
        public let displayName: String
        public let isLauncher: Bool
        public let currentGeneration: Int?
        public let previousGeneration: Int?
        public let highestSeenSequence: Int
        public let activeDeploymentSequence: Int?
        public let lastFailure: String?
    }

    public enum BootReportOutcome: Sendable, Equatable {
        case none
        case healthy(CachedRelease)
        case rolledBack(failedGeneration: Int, reason: String, fallback: CachedRelease)
        case failed(failedGeneration: Int, reason: String)
    }

    public struct BootReport: Sendable, Equatable {
        public let outcome: BootReportOutcome

        public var activeRelease: CachedRelease? {
            switch outcome {
            case .none, .failed:
                return nil
            case .healthy(let release):
                return release
            case .rolledBack(_, _, let fallback):
                return fallback
            }
        }
    }

    private struct AppGrantsState: Codable, Sendable, Equatable {
        var grantedCapabilities: [String]
        var policy: [JSONValue]? = nil
        var appUuid: String? = nil
        var deviceId: String? = nil
    }

    private let baseDirectory: URL
    private let io: any ReleaseCacheIO
    private var cachedTrustedKeys: [String: Curve25519.Signing.PublicKey] = [:]

    public init(baseDirectory: URL? = nil) {
        self.init(baseDirectory: baseDirectory, io: FileManagerReleaseCacheIO())
    }

    init(baseDirectory: URL? = nil, io: any ReleaseCacheIO) {
        if let baseDirectory {
            self.baseDirectory = baseDirectory
        } else {
            let support = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
                ?? FileManager.default.temporaryDirectory
            self.baseDirectory = support.appendingPathComponent("Smush/releases", isDirectory: true)
        }
        self.io = io
    }

    public static func releaseFingerprint(for signedRelease: SignedRelease) -> String {
        "sha256:" + Data((signedRelease.manifest + "|" + signedRelease.signature + "|" + signedRelease.keyId).utf8).sha256Hex()
    }

    public func state(for appId: String) throws -> AppReleaseState {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)
        if !state.generationConfigs.isEmpty {
            let configs = state.generationConfigs
            state.config = state.currentGeneration.flatMap { configs[$0] }
        } else if state.currentGeneration == nil {
            state.config = nil
        }
        return state
    }

    /// Store only config compatible with the currently active release.
    public func updateConfig(_ config: DeviceAppConfig, for appId: String) throws {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)
        guard let generation = state.currentGeneration, config.version >= 0,
              config.values.count <= 128, config.aliases.count <= 32,
              config.aliases.values.allSatisfy({ $0.count <= 256 }),
              config.values.values.allSatisfy({ (try? JSONEncoder().encode($0).count).map { $0 <= 262144 } ?? false }) else { return }
        let url = appDir.appendingPathComponent("generations/\(generation)/manifest.json")
        guard let data = try? io.read(from: url),
              let manifest = try? JSONDecoder().decode(ReleaseManifest.self, from: data),
              let schema = manifest.configSchema,
              Self.configValues(.object(config.values), match: schema) else { return }
        state.config = config
        state.generationConfigs[generation] = config
        try saveState(state, in: appDir)
    }

    /// Keywords the per-install config subset accepts, i.e. the `allowed` set in `check` in
    /// `internal/appconfig/schema.go` and the `KEYWORDS` set in Android's `ConfigSchema`.
    private static let configSchemaKeywords: Set<String> = [
        "type", "properties", "required", "default", "enum",
        "minLength", "maxLength", "minimum", "maximum", "x-smush-secret",
        "propertyNames", "not",
    ]

    /// The five `type` values the subset accepts (`TYPES` in `ConfigSchema.kt`).
    private static let configSchemaTypes: Set<String> = [
        "object", "string", "number", "integer", "boolean",
    ]

    /// `aliasRE` in `internal/appconfig/schema.go` / `ALIAS` in `ConfigSchema.kt`: the opaque form a
    /// secret binding must have.
    private static let configSecretAlias = "^[a-z0-9][a-z0-9_.-]{0,63}$"

    /// `presentNotNull` in `ConfigSchema.kt`, i.e. `m[k] != nil` in Go: an explicit JSON null counts
    /// as an absent keyword there, so it may not count as a present one here.
    private static func configSchemaPresent(_ value: JSONValue?) -> Bool {
        guard let value else { return false }
        if case .null = value { return false }
        return true
    }

    /// The schema-validity half of `check` (`internal/appconfig/schema.go`) / `checkSchema`
    /// (`ConfigSchema.kt`) for one node of a config schema — the root included. `updateConfig` runs
    /// it over the whole manifest schema before judging any value, so a schema outside the subset
    /// fails closed here exactly as it does on the other two platforms instead of being quietly
    /// half-enforced: this gate used to cover only the keyword set, the type set, a non-empty `enum`,
    /// the secret-alias form and the recursion, which let RR34-001's `not: {"type":"number",
    /// "minLength":2}` through as "supported" while the control plane refused the whole schema.
    ///
    /// Every clause of `check` is mirrored: the keyword allowlist, the type set, `x-smush-secret`
    /// (string only, alias form), the bound cross-checks (`minimum`/`maximum` only on
    /// number/integer; `minLength`/`maxLength` only on string, integral, non-negative and finite —
    /// `floor`/`isFinite` as `ConfigSchema.kt` writes them), a non-empty `enum`, `required ⊆
    /// properties`, object keywords on a non-object type, the `default` satisfying its own schema, and
    /// the same nesting bound (`depth <= 64`, `MAX_NESTING` on Android).
    static func configSchemaSupported(_ schema: JSONValue, depth: Int = 1) -> Bool {
        guard depth <= 64, case .object(let rules) = schema else { return false }
        for keyword in rules.keys where !configSchemaKeywords.contains(keyword) { return false }
        guard case .string(let type) = rules["type"], configSchemaTypes.contains(type) else { return false }
        if let secret = rules["x-smush-secret"] {
            guard type == "string", case .string(let alias) = secret,
                  alias.range(of: configSecretAlias, options: .regularExpression) != nil else { return false }
        }
        for keyword in ["minimum", "maximum", "minLength", "maxLength"] {
            guard let bound = rules[keyword] else { continue }
            // `v.(float64)` in Go and `doubleOrNull` in Kotlin both refuse a non-number first; a
            // decoded `JSONValue` number is always finite, so `isFinite` is a formality kept for the
            // two hosts' sake.
            guard case .number(let n) = bound, n.isFinite else { return false }
            if keyword == "minLength" || keyword == "maxLength" {
                guard type == "string", n >= 0, n == n.rounded(.down) else { return false }
            } else {
                guard type == "number" || type == "integer" else { return false }
            }
        }
        if let declared = rules["enum"] {
            guard case .array(let choices) = declared, !choices.isEmpty else { return false }
        }
        for keyword in ["propertyNames", "not"] where rules.keys.contains(keyword) {
            guard let subschema = rules[keyword], configSchemaSupported(subschema, depth: depth + 1) else { return false }
        }
        if type == "object" {
            if rules.keys.contains("properties") {
                guard case .object(let properties) = rules["properties"] else { return false }
                for child in properties.values where !configSchemaSupported(child, depth: depth + 1) { return false }
            }
            if rules.keys.contains("required") {
                guard case .array(let required) = rules["required"] else { return false }
                let properties = rules["properties"]?.objectValue ?? [:]
                for item in required {
                    guard case .string(let key) = item, properties[key] != nil else { return false }
                }
            }
        } else if configSchemaPresent(rules["properties"]) || configSchemaPresent(rules["required"]) {
            return false
        }
        // `default` must satisfy the schema that declares it (`schema.go` refuses
        // `invalid default at <path>`, `ConfigSchema.kt` returns false), so a default the console
        // would refuse can never be cached against this schema.
        if let declaredDefault = rules["default"],
           !configValue(declaredDefault, matches: schema, depth: depth + 1) { return false }
        return true
    }

    /// The host verdict for one (values, schema) pair: `ConfigSchema.matches` on Android, i.e.
    /// `parse`'s root rule plus `check` plus `validate` on the server. The schema is judged before the
    /// values, so an unsupported schema drops the config rather than weakening the check. This is the
    /// entry point `updateConfig` uses and the one `ConfigCacheTests` replays the shared vector file
    /// through.
    static func configValues(_ values: JSONValue, match schema: JSONValue) -> Bool {
        guard configSchemaSupported(schema), case .object(let root) = schema,
              case .string(let type) = root["type"], type == "object" else { return false }
        return configValue(values, matches: schema)
    }

    private static func configValue(_ value: JSONValue, matches schema: JSONValue, depth: Int = 1) -> Bool {
        guard depth <= 64 else { return false }
        guard case .object(let rules) = schema, case .string(let type) = rules["type"] else { return false }
        if case .array(let choices) = rules["enum"], !choices.contains(value) { return false }
        // `not` in `packages/protocol/src/schema.ts`: a value that validates cleanly against the
        // subschema is refused.
        if rules.keys.contains("not") {
            guard let negated = rules["not"], configSchemaSupported(negated, depth: depth + 1),
                  !configValue(value, matches: negated, depth: depth + 1) else { return false }
        }
        switch (type, value) {
        case ("object", .object(let object)):
            let properties = rules["properties"]?.objectValue ?? [:]
            if case .array(let required) = rules["required"] {
                for item in required {
                    guard case .string(let key) = item, object[key] != nil else { return false }
                }
            }
            // `propertyNames` in `packages/protocol/src/schema.ts`: every key of the object is
            // validated as a string against the subschema.
            if rules.keys.contains("propertyNames") {
                guard let nameRules = rules["propertyNames"], configSchemaSupported(nameRules, depth: depth + 1) else { return false }
                for key in object.keys where !configValue(.string(key), matches: nameRules, depth: depth + 1) {
                    return false
                }
            }
            return object.allSatisfy { key, child in
                guard let rule = properties[key] else { return false }
                return configValue(child, matches: rule, depth: depth + 1)
            }
        case ("string", .string(let text)):
            let count = Double(text.unicodeScalars.count)
            if case .number(let min) = rules["minLength"], count < min { return false }
            if case .number(let max) = rules["maxLength"], count > max { return false }
            if rules["x-smush-secret"] != nil,
               text.range(of: configSecretAlias, options: .regularExpression) == nil { return false }
            return true
        case ("number", .number(let number)), ("integer", .number(let number)):
            if type == "integer" && number.rounded(.towardZero) != number { return false }
            if case .number(let min) = rules["minimum"], number < min { return false }
            if case .number(let max) = rules["maximum"], number > max { return false }
            return true
        case ("boolean", .bool): return true
        default: return false
        }
    }

    public func setGrants(_ capabilities: [String], for appId: String) throws {
        let appDir = try validatedAppDirectory(appId)
        try io.createDirectory(at: appDir, withIntermediateDirectories: true)
        try saveGrants(capabilities, in: appDir)
    }

    public func grants(for appId: String) throws -> [String] {
        let appDir = try validatedAppDirectory(appId)
        return try loadGrants(in: appDir)
    }

    public func setGrantPolicy(_ policy: [JSONValue], appId: String, appUuid: String, deviceId: String, now: Date) throws {
        let appDir = try validatedAppDirectory(appId)
        try io.createDirectory(at: appDir, withIntermediateDirectories: true)
        let capabilities = SyncService.parseGrants(from: policy, appId: appId, appUuid: appUuid, deviceId: deviceId, now: now)
        let value = AppGrantsState(grantedCapabilities: capabilities, policy: policy, appUuid: appUuid, deviceId: deviceId)
        try io.write(JSONEncoder().encode(value), to: appDir.appendingPathComponent("grants.json"))
    }

    public func policyGrants(for appId: String, deviceId: String, now: Date) throws -> Set<String>? {
        let appDir = try validatedAppDirectory(appId)
        let url = appDir.appendingPathComponent("grants.json")
        guard io.fileExists(atPath: url.path) else { return nil }
        let state = try JSONDecoder().decode(AppGrantsState.self, from: io.read(from: url))
        guard let policy = state.policy else { return nil }
        guard state.deviceId == deviceId else { return [] }
        return Set(SyncService.parseGrants(from: policy, appId: appId, appUuid: state.appUuid ?? "", deviceId: deviceId, now: now))
    }

    public func pendingAcks(for appId: String) throws -> [DeviceAckRequest] {
        try pendingAcksForSync(for: appId).acks
    }

    func pendingAcksForSync(for appId: String) throws -> (acks: [DeviceAckRequest], discarded: Bool) {
        let appDir = try validatedAppDirectory(appId)
        let url = appDir.appendingPathComponent("pending-acks.json")
        guard io.fileExists(atPath: url.path) else {
            return ([], false)
        }
        let maxBytes = 1_048_576
        let size = try url.resourceValues(forKeys: [.fileSizeKey]).fileSize ?? 0
        if size > maxBytes {
            NSLog("Discarding oversized pending acknowledgement queue")
            return ([], true)
        }
        let data: Data
        if io is FileManagerReleaseCacheIO {
            let handle = try FileHandle(forReadingFrom: url)
            defer { try? handle.close() }
            data = try handle.read(upToCount: maxBytes + 1) ?? Data()
        } else {
            // Injected I/O is used by tests to simulate read failures.
            data = try io.read(from: url)
        }
        if data.count > maxBytes {
            NSLog("Discarding oversized pending acknowledgement queue")
            return ([], true)
        }
        do {
            return (try JSONDecoder().decode([DeviceAckRequest].self, from: data), false)
        } catch is DecodingError {
            let suffix = "\(Int64(Date().timeIntervalSince1970 * 1000))-\(UUID().uuidString)"
            let quarantined = appDir.appendingPathComponent("pending-acks.json.corrupt-\(suffix)")
            try io.moveItem(at: url, to: quarantined)
            return ([], false)
        }
    }

    public func setPendingAcks(_ acks: [DeviceAckRequest], for appId: String) throws {
        let appDir = try validatedAppDirectory(appId)
        let url = appDir.appendingPathComponent("pending-acks.json")
        if acks.isEmpty {
            if io.fileExists(atPath: url.path) {
                try io.removeItem(at: url)
            }
            return
        }
        try io.createDirectory(at: appDir, withIntermediateDirectories: true)
        let data = try JSONEncoder().encode(acks)
        try io.write(data, to: url)
    }

    // MARK: - Conflict-backoff journal (Android's `ack-backoff-<sequence>` parity)

    /// The conflict-retry windows `SyncService` armed for `appId`, journalled in the same app
    /// directory as `pending-acks.json` so a relaunch keeps waiting out the window instead of
    /// retrying immediately. Reading mirrors `pendingAcksForSync`'s error handling: an absent
    /// journal is empty, an oversized one is discarded, and undecodable bytes are quarantined and
    /// never trusted. The journal is bounded (one window per owed sequence, capped by the pending
    /// queue's own sequence limit), so its cap is far smaller than the ack queue's.
    func ackConflictBackoff(for appId: String) throws -> [AckConflictBackoffEntry] {
        let appDir = try validatedAppDirectory(appId)
        let url = appDir.appendingPathComponent("ack-backoff.json")
        guard io.fileExists(atPath: url.path) else { return [] }
        let maxBytes = 262_144
        let size = try url.resourceValues(forKeys: [.fileSizeKey]).fileSize ?? 0
        if size > maxBytes {
            NSLog("Discarding oversized conflict-backoff journal")
            return []
        }
        let data: Data
        if io is FileManagerReleaseCacheIO {
            let handle = try FileHandle(forReadingFrom: url)
            defer { try? handle.close() }
            data = try handle.read(upToCount: maxBytes + 1) ?? Data()
        } else {
            // Injected I/O is used by tests to simulate read failures.
            data = try io.read(from: url)
        }
        if data.count > maxBytes {
            NSLog("Discarding oversized conflict-backoff journal")
            return []
        }
        do {
            return try JSONDecoder().decode([AckConflictBackoffEntry].self, from: data)
        } catch is DecodingError {
            let suffix = "\(Int64(Date().timeIntervalSince1970 * 1000))-\(UUID().uuidString)"
            let quarantined = appDir.appendingPathComponent("ack-backoff.json.corrupt-\(suffix)")
            try io.moveItem(at: url, to: quarantined)
            return []
        }
    }

    /// Replace the journaled ladder of `appId`; an empty ladder deletes the file, so a journal
    /// never outlives the windows it holds. Unlike a pre-send ack journal, a write failure here is
    /// never a deployment failure: the caller keeps the in-memory window for this cycle.
    func setAckConflictBackoff(_ entries: [AckConflictBackoffEntry], for appId: String) throws {
        let appDir = try validatedAppDirectory(appId)
        let url = appDir.appendingPathComponent("ack-backoff.json")
        if entries.isEmpty {
            if io.fileExists(atPath: url.path) {
                try io.removeItem(at: url)
            }
            return
        }
        try io.createDirectory(at: appDir, withIntermediateDirectories: true)
        try io.write(try JSONEncoder().encode(entries), to: url)
    }

    public func listQuarantinedGenerations(for appId: String) throws -> [String] {
        let appDir = try validatedAppDirectory(appId)
        let quarantineDir = appDir.appendingPathComponent("quarantine", isDirectory: true)
        guard let entries = try? io.contentsOfDirectory(
            at: quarantineDir,
            includingPropertiesForKeys: nil,
            options: [.skipsHiddenFiles]
        ) else {
            return []
        }
        return entries.map(\.lastPathComponent).sorted()
    }

    public func listCachedApps() -> [String] {
        let appsRoot = baseDirectory.appendingPathComponent("apps", isDirectory: true)
        guard let entries = try? io.contentsOfDirectory(
            at: appsRoot,
            includingPropertiesForKeys: [.isDirectoryKey],
            options: [.skipsHiddenFiles]
        ) else {
            return []
        }
        return entries.map(\.lastPathComponent).sorted()
    }

    public func listAppSummaries() -> [CachedAppSummary] {
        listCachedApps().compactMap { appId in
            guard let appDir = try? validatedAppDirectory(appId),
                  let state = try? loadState(in: appDir) else {
                return nil
            }
            let manifestName: String? = state.currentGeneration.flatMap { gen in
                let manifestURL = appDir
                    .appendingPathComponent("generations", isDirectory: true)
                    .appendingPathComponent("\(gen)", isDirectory: true)
                    .appendingPathComponent("manifest.json")
                guard let data = try? io.read(from: manifestURL),
                      let manifest = try? JSONDecoder().decode(ReleaseManifest.self, from: data) else {
                    return nil
                }
                return manifest.displayName
            }
            let name = state.displayName ?? manifestName ?? appId
            let lastFailure = state.failedGenerations
                .sorted { $0.key > $1.key }
                .first?
                .value
            return CachedAppSummary(
                appId: appId,
                appUuid: state.appUuid,
                displayName: name,
                isLauncher: state.isLauncher,
                currentGeneration: state.currentGeneration,
                previousGeneration: state.previousGeneration,
                highestSeenSequence: state.highestSeenSequence,
                activeDeploymentSequence: state.activeDeploymentSequence,
                lastFailure: lastFailure
            )
        }
        .sorted { lhs, rhs in
            if lhs.isLauncher != rhs.isLauncher {
                return lhs.isLauncher && !rhs.isLauncher
            }
            return lhs.displayName.localizedCaseInsensitiveCompare(rhs.displayName) == .orderedAscending
        }
    }

    public func wipeApp(appId: String) throws {
        let appDir = try validatedAppDirectory(appId)
        if io.fileExists(atPath: appDir.path) {
            try io.removeItem(at: appDir)
        }
    }

    public func wipeAll() throws {
        cachedTrustedKeys.removeAll()
        let appsRoot = baseDirectory.appendingPathComponent("apps", isDirectory: true)
        if io.fileExists(atPath: appsRoot.path) {
            try io.removeItem(at: appsRoot)
        }
    }

    /// Stages into a temporary directory, verifies Ed25519 manifest signature and object SHA-256 digests,
    /// atomically moves into generations/<gen>/, and updates the pointer + boot-attempt journal.
    @discardableResult
    public func stageAndActivate(
        signedRelease: SignedRelease,
        objects: [String: Data],
        trustedKeys: [String: Curve25519.Signing.PublicKey],
        expectedTarget: String? = nil,
        allowSameOrLowerGeneration: Bool = false,
        sequence: Int? = nil,
        isRollback: Bool = false,
        appUuid: String? = nil,
        displayName: String? = nil,
        isLauncher: Bool = false,
        grantedCapabilities: [String]? = nil
    ) throws -> ReleaseManifest {
        for (keyId, key) in trustedKeys {
            cachedTrustedKeys[keyId] = key
        }
        let manifest = try ReleaseVerifier.verify(
            signedRelease: signedRelease,
            trustedKeys: trustedKeys,
            expectedTarget: expectedTarget
        )

        let appDir = try validatedAppDirectory(manifest.appId)
        try io.createDirectory(at: appDir, withIntermediateDirectories: true)

        var state = try loadState(in: appDir)
        let currentReleaseHash = Self.releaseFingerprint(for: signedRelease)
        if let sequence, sequence < state.highestSeenSequence {
            throw ReleaseCacheError.staleSequence(candidate: sequence, highestSeen: state.highestSeenSequence)
        }
        if state.failedGenerations[manifest.generation] != nil {
            let failedHash = state.failedReleaseHashes[manifest.generation]
            if !isRollback && (failedHash == nil || failedHash == currentReleaseHash) {
                throw ReleaseCacheError.generationAlreadyFailed(manifest.generation)
            }
            state.failedGenerations.removeValue(forKey: manifest.generation)
            state.failedReleaseHashes.removeValue(forKey: manifest.generation)
        }
        if !allowSameOrLowerGeneration && !isRollback && manifest.generation < state.highestSeenGeneration {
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
        try io.createDirectory(at: stageDir, withIntermediateDirectories: true)

        let backupDir = appDir
            .appendingPathComponent("staging", isDirectory: true)
            .appendingPathComponent("\(UUID().uuidString)-backup", isDirectory: true)

        defer {
            if io.fileExists(atPath: stageDir.path) {
                try? io.removeItem(at: stageDir)
            }
            if io.fileExists(atPath: backupDir.path) {
                try? io.removeItem(at: backupDir)
            }
        }

        let signedData = try JSONEncoder().encode(signedRelease)
        try io.write(signedData, to: stageDir.appendingPathComponent("signed-release.json"))
        try io.write(Data(signedRelease.manifest.utf8), to: stageDir.appendingPathComponent("manifest.json"))
        try io.write(entryData, to: stageDir.appendingPathComponent("entry.js"))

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
            try io.createDirectory(at: dest.deletingLastPathComponent(), withIntermediateDirectories: true)
            try io.write(assetData, to: dest)
        }

        let generationsDir = appDir.appendingPathComponent("generations", isDirectory: true)
        try io.createDirectory(at: generationsDir, withIntermediateDirectories: true)
        let targetDir = generationsDir.appendingPathComponent("\(manifest.generation)", isDirectory: true)
        // Move any existing generation aside rather than deleting it upfront so a failed move
        // into generations/<gen> restores the previous verified copy on disk.
        var movedExistingToBackup = false
        if io.fileExists(atPath: targetDir.path) {
            try io.moveItem(at: targetDir, to: backupDir)
            movedExistingToBackup = true
        }
        do {
            try io.moveItem(at: stageDir, to: targetDir)
        } catch {
            if movedExistingToBackup {
                try? io.moveItem(at: backupDir, to: targetDir)
            }
            throw error
        }

        if let current = state.currentGeneration,
           current != manifest.generation,
           state.failedGenerations[current] == nil,
           state.bootAttempt?.status != .pending {
            state.previousGeneration = current
        }
        state.appUuid = appUuid ?? manifest.appUuid
        if let displayName, !displayName.isEmpty {
            state.displayName = displayName
        } else if let mName = manifest.displayName, !mName.isEmpty {
            state.displayName = mName
        }
        state.isLauncher = isLauncher
        if let sequence {
            state.highestSeenSequence = max(state.highestSeenSequence, sequence)
            state.activeDeploymentSequence = sequence
        }
        if let grantedCapabilities {
            try saveGrants(grantedCapabilities, in: appDir)
        }
        // Preserve the active generation's config for rollback, including legacy state files.
        if let current = state.currentGeneration, current != manifest.generation {
            let previousConfig = state.generationConfigs.isEmpty ? state.config : state.generationConfigs[current]
            if let previousConfig {
                state.generationConfigs[current] = previousConfig
                state.generationConfigs[manifest.generation] = previousConfig
            } else {
                state.generationConfigs.removeValue(forKey: manifest.generation)
            }
        }
        state.currentGeneration = manifest.generation
        state.highestSeenGeneration = max(state.highestSeenGeneration, manifest.generation)
        // Clear any prior bootAttempt so beginBoot starts a fresh pending attempt when boot runs.
        state.bootAttempt = nil
        try saveState(state, in: appDir)
        return manifest
    }

    private struct BeginBootResult {
        let candidate: CachedRelease?
        let initialFailure: (generation: Int, reason: String)?
    }

    /// Starts a boot attempt for the current generation. If the previous boot attempt is still
    /// `.pending` (indicating an unclean crash before `ui.commit`), marks it failed and rolls back
    /// to `previousGeneration`. Always re-verifies signature and hashes before returning a release;
    /// quarantines corrupted generations and falls back to a verified previous generation.
    public func beginBoot(
        appId: String,
        trustedKeys: [String: Curve25519.Signing.PublicKey]? = nil,
        expectedTarget: String? = nil
    ) throws -> CachedRelease? {
        try beginBootInternal(appId: appId, trustedKeys: trustedKeys, expectedTarget: expectedTarget).candidate
    }

    private func beginBootInternal(
        appId: String,
        trustedKeys: [String: Curve25519.Signing.PublicKey]? = nil,
        expectedTarget: String? = nil
    ) throws -> BeginBootResult {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)

        // A quarantined journal contains no trustworthy generation pointers. Rebuild them only
        // after checking each signed envelope and every object against the pinned keys.
        let stateURL = appDir.appendingPathComponent("state.json")
        let files = (try? io.contentsOfDirectory(atPath: appDir.path)) ?? []
        if !io.fileExists(atPath: stateURL.path),
           files.contains(where: { $0.hasPrefix("state.json.corrupt-") }) {
            let keys = try resolveTrustedKeys(trustedKeys)
            let generationsDir = appDir.appendingPathComponent("generations", isDirectory: true)
            let names = (try? io.contentsOfDirectory(atPath: generationsDir.path)) ?? []
            let generations = names.compactMap { name -> Int? in
                guard let value = Int(name), value > 0, String(value) == name else { return nil }
                return value
            }.sorted(by: >)
            for generation in generations {
                let release: CachedRelease
                do {
                    release = try verifyAndLoadRelease(
                        appDir: appDir, appId: appId, generation: generation, state: nil,
                        trustedKeys: keys, expectedTarget: expectedTarget
                    )
                } catch {
                    // Only skip generations that fail integrity/missing-file checks; rethrow
                    // transient IO errors so we do not write an empty state.json over recovery.
                    guard Self.shouldQuarantineGeneration(for: error) else { throw error }
                    continue
                }
                if state.currentGeneration == nil {
                    state.currentGeneration = generation
                    state.highestSeenGeneration = generation
                    state.appUuid = release.manifest.appUuid
                    state.displayName = release.manifest.displayName
                } else if state.previousGeneration == nil,
                          release.manifest.appUuid.caseInsensitiveCompare(state.appUuid ?? "") == .orderedSame {
                    state.previousGeneration = generation
                }
            }
            try saveState(state, in: appDir)
        }

        if let attempt = state.bootAttempt, attempt.status == .pending {
            state.failedGenerations[attempt.generation] = "Previous boot did not reach healthy ui.commit"
            if let fp = storedReleaseFingerprint(appDir: appDir, generation: attempt.generation) {
                state.failedReleaseHashes[attempt.generation] = fp
            }
            if state.currentGeneration == attempt.generation {
                state.currentGeneration = state.previousGeneration
                state.previousGeneration = nil
            }
            state.bootAttempt = nil
            try saveState(state, in: appDir)
        }

        let keys = try resolveTrustedKeys(trustedKeys)
        var firstFailure: (generation: Int, reason: String)?

        while let gen = state.currentGeneration {
            do {
                let release = try verifyAndLoadRelease(
                    appDir: appDir,
                    appId: appId,
                    generation: gen,
                    state: state,
                    trustedKeys: keys,
                    expectedTarget: expectedTarget
                )
                if state.bootAttempt == nil || state.bootAttempt?.generation != gen {
                    state.bootAttempt = BootAttempt(generation: gen, startedAt: Date(), status: .pending)
                    try saveState(state, in: appDir)
                }
                return BeginBootResult(candidate: release, initialFailure: firstFailure)
            } catch {
                guard Self.shouldQuarantineGeneration(for: error) else { throw error }
                let reason = "Integrity check failed: \(error.localizedDescription)"
                if firstFailure == nil {
                    firstFailure = (gen, reason)
                }
                try quarantineGeneration(appDir: appDir, generation: gen, reason: reason, state: &state)
            }
        }

        return BeginBootResult(candidate: nil, initialFailure: firstFailure)
    }

    public func markCommitSucceeded(appId: String, generation: Int) throws {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)
        if state.currentGeneration == generation {
            state.failedGenerations.removeValue(forKey: generation)
            state.failedReleaseHashes.removeValue(forKey: generation)
            state.bootAttempt = BootAttempt(
                generation: generation,
                startedAt: state.bootAttempt?.startedAt ?? Date(),
                status: .healthy
            )
            try saveState(state, in: appDir)
        }
    }

    @discardableResult
    public func markBootFailed(
        appId: String,
        generation: Int,
        reason: String,
        trustedKeys: [String: Curve25519.Signing.PublicKey]? = nil,
        expectedTarget: String? = nil
    ) throws -> CachedRelease? {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)
        state.failedGenerations[generation] = reason
        if let fp = storedReleaseFingerprint(appDir: appDir, generation: generation) {
            state.failedReleaseHashes[generation] = fp
        }

        if state.currentGeneration == generation {
            state.currentGeneration = state.previousGeneration
            state.previousGeneration = nil
            state.bootAttempt = nil
        }
        try saveState(state, in: appDir)

        guard let fallbackGen = state.currentGeneration else {
            return nil
        }
        let keys = try resolveTrustedKeys(trustedKeys)
        do {
            return try verifyAndLoadRelease(
                appDir: appDir,
                appId: appId,
                generation: fallbackGen,
                state: state,
                trustedKeys: keys,
                expectedTarget: expectedTarget
            )
        } catch {
            guard Self.shouldQuarantineGeneration(for: error) else { throw error }
            let integrityReason = "Integrity check failed on fallback generation \(fallbackGen): \(error.localizedDescription)"
            try quarantineGeneration(appDir: appDir, generation: fallbackGen, reason: integrityReason, state: &state)
            return nil
        }
    }

    @discardableResult
    public func rollbackToPrevious(
        appId: String,
        trustedKeys: [String: Curve25519.Signing.PublicKey]? = nil,
        expectedTarget: String? = nil
    ) throws -> CachedRelease? {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)
        guard let prev = state.previousGeneration else { return nil }
        let keys = try resolveTrustedKeys(trustedKeys)
        let release: CachedRelease
        do {
            // Verify previousGeneration before switching currentGeneration and saving state.json
            // so a missing/corrupt fallback or transient IO error never commits a broken pointer.
            release = try verifyAndLoadRelease(
                appDir: appDir,
                appId: appId,
                generation: prev,
                state: state,
                trustedKeys: keys,
                expectedTarget: expectedTarget
            )
        } catch {
            guard Self.shouldQuarantineGeneration(for: error) else { throw error }
            let integrityReason = "Integrity check failed on previous generation \(prev): \(error.localizedDescription)"
            try quarantineGeneration(appDir: appDir, generation: prev, reason: integrityReason, state: &state)
            return nil
        }
        state.currentGeneration = prev
        state.previousGeneration = nil
        state.bootAttempt = nil
        try saveState(state, in: appDir)
        return release
    }

    public func bootWithWatchdog(
        appId: String,
        into instance: AppInstance,
        profile: TreeProfile,
        deviceId: String = "local-device",
        serverId: String? = nil,
        bootTimeout: Duration = ReleaseCache.defaultBootTimeout,
        trustedKeys: [String: Curve25519.Signing.PublicKey]? = nil
    ) async throws -> CachedRelease? {
        let report = try await bootWithWatchdogReport(
            appId: appId,
            into: instance,
            profile: profile,
            deviceId: deviceId,
            serverId: serverId,
            bootTimeout: bootTimeout,
            trustedKeys: trustedKeys
        )
        return report.activeRelease
    }

    /// Boots `appId` into `instance` and enforces the 2-second boot-attempt watchdog:
    /// if the candidate does not post a valid `ui.commit` within `bootTimeout`, or posts `fatal`,
    /// marks it failed and falls back to a verified `previousGeneration`.
    public func bootWithWatchdogReport(
        appId: String,
        into instance: AppInstance,
        profile: TreeProfile,
        deviceId: String = "local-device",
        serverId: String? = nil,
        bootTimeout: Duration = ReleaseCache.defaultBootTimeout,
        trustedKeys: [String: Curve25519.Signing.PublicKey]? = nil
    ) async throws -> BootReport {
        let expectedTarget = profile == .watch ? "watchos" : "ios"
        let bootStart = try beginBootInternal(
            appId: appId,
            trustedKeys: trustedKeys,
            expectedTarget: expectedTarget
        )
        guard let candidate = bootStart.candidate else {
            await MainActor.run {
                instance.stop()
            }
            if let initialFailure = bootStart.initialFailure {
                return BootReport(outcome: .failed(failedGeneration: initialFailure.generation, reason: initialFailure.reason))
            }
            return BootReport(outcome: .none)
        }

        let generation = candidate.manifest.generation
        let granted = resolvedCapabilities(for: candidate)
        let broker = await MainActor.run { instance.broker }
        await broker.setReleaseCache(self)
        await broker.setGrants(granted, for: appId)
        let context = CapabilityBroker.AppContext(
            appId: appId,
            deviceId: deviceId,
            generation: generation,
            grantedCapabilities: granted,
            serverId: serverId,
            appUuid: candidate.appUuid
        )

        let outcome: BootWatchdogOutcome = await withTaskGroup(of: BootWatchdogOutcome.self) { group in
            group.addTask {
                let box = BootResumeBox()
                return await withTaskCancellationHandler {
                    await withCheckedContinuation { continuation in
                        box.attach(continuation)
                        Task { @MainActor in
                            guard !box.isResolved else { return }
                            instance.load(
                                bundleSource: candidate.entrySource,
                                filename: "\(appId)@g\(generation).js",
                                context: context,
                                profile: profile,
                                assetsBaseURL: candidate.assetsDir,
                                onFirstHealthyCommit: {
                                    box.resolve(.healthy)
                                },
                                onFatalError: { reason in
                                    box.resolve(.failed(reason))
                                }
                            )
                        }
                    }
                } onCancel: {
                    box.resolve(.failed("Boot cancelled"))
                }
            }

            group.addTask {
                do {
                    try await Task.sleep(for: bootTimeout)
                    return .failed("Boot timeout exceeded \(bootTimeout)")
                } catch {
                    return .failed("Boot cancelled")
                }
            }

            let first = await group.next() ?? .failed("Boot cancelled")
            group.cancelAll()
            return first
        }

        switch outcome {
        case .healthy:
            try markCommitSucceeded(appId: appId, generation: generation)
            if let initialFailure = bootStart.initialFailure {
                return BootReport(
                    outcome: .rolledBack(
                        failedGeneration: initialFailure.generation,
                        reason: initialFailure.reason,
                        fallback: candidate
                    )
                )
            }
            return BootReport(outcome: .healthy(candidate))

        case .failed(let reason):
            await MainActor.run {
                instance.stop()
            }
            if let fallback = try markBootFailed(
                appId: appId,
                generation: generation,
                reason: reason,
                trustedKeys: trustedKeys,
                expectedTarget: expectedTarget
            ) {
                let fallbackGranted = resolvedCapabilities(for: fallback)
                await broker.setGrants(fallbackGranted, for: appId)
                let fallbackGen = fallback.manifest.generation
                let fallbackContext = CapabilityBroker.AppContext(
                    appId: appId,
                    deviceId: deviceId,
                    generation: fallbackGen,
                    grantedCapabilities: fallbackGranted,
                    serverId: serverId,
                    appUuid: fallback.appUuid
                )
                await MainActor.run {
                    instance.load(
                        bundleSource: fallback.entrySource,
                        filename: "\(appId)@g\(fallbackGen).js",
                        context: fallbackContext,
                        profile: profile,
                        assetsBaseURL: fallback.assetsDir,
                        onFirstHealthyCommit: {
                            Task {
                                try? await self.markCommitSucceeded(appId: appId, generation: fallbackGen)
                            }
                        }
                    )
                }
                return BootReport(outcome: .rolledBack(failedGeneration: generation, reason: reason, fallback: fallback))
            }
            return BootReport(outcome: .failed(failedGeneration: generation, reason: reason))
        }
    }

    public func recordPermanentFailure(
        appId: String,
        failedGeneration: Int,
        failureReason: String,
        sequence: Int? = nil,
        releaseHash: String? = nil,
        appUuid: String? = nil,
        displayName: String? = nil,
        isLauncher: Bool? = nil
    ) throws {
        let appDir = try validatedAppDirectory(appId)
        try io.createDirectory(at: appDir, withIntermediateDirectories: true)
        var state = try loadState(in: appDir)
        if let appUuid, !appUuid.isEmpty {
            state.appUuid = appUuid
        }
        if let displayName, !displayName.isEmpty {
            state.displayName = displayName
        }
        if let isLauncher {
            state.isLauncher = isLauncher
        }
        state.failedGenerations[failedGeneration] = failureReason
        if let releaseHash {
            state.failedReleaseHashes[failedGeneration] = releaseHash
        } else {
            state.failedReleaseHashes.removeValue(forKey: failedGeneration)
        }
        if let sequence {
            state.highestSeenSequence = max(state.highestSeenSequence, sequence)
        }
        if state.currentGeneration == failedGeneration {
            state.currentGeneration = state.previousGeneration
            state.previousGeneration = nil
            state.bootAttempt = nil
        }
        try saveState(state, in: appDir)
    }

    /// Restores and verifies the currently cached active generation when staging/download of a newer
    /// generation fails before activation, ensuring the running `AppInstance` stays on the verified release.
    public func restoreActiveGenerationAfterStagingFailure(
        appId: String,
        failedGeneration: Int,
        failureReason: String,
        sequence: Int? = nil,
        releaseHash: String? = nil,
        recordFailure: Bool = true,
        into instance: AppInstance,
        profile: TreeProfile,
        deviceId: String = "local-device",
        serverId: String? = nil,
        trustedKeys: [String: Curve25519.Signing.PublicKey]? = nil
    ) async throws -> CachedRelease? {
        let appDir = try validatedAppDirectory(appId)
        var state = try loadState(in: appDir)
        if state.currentGeneration == failedGeneration {
            state.currentGeneration = state.previousGeneration
            state.previousGeneration = nil
            state.bootAttempt = nil
        }
        if recordFailure {
            state.failedGenerations[failedGeneration] = failureReason
            if let releaseHash {
                state.failedReleaseHashes[failedGeneration] = releaseHash
            } else {
                state.failedReleaseHashes.removeValue(forKey: failedGeneration)
            }
            if let sequence {
                state.highestSeenSequence = max(state.highestSeenSequence, sequence)
            }
        }
        if state.currentGeneration != nil || recordFailure {
            try saveState(state, in: appDir)
        }
        guard let activeGen = state.currentGeneration, activeGen != failedGeneration else {
            return nil
        }

        let expectedTarget = profile == .watch ? "watchos" : "ios"
        let keys = try resolveTrustedKeys(trustedKeys)
        let activeRelease: CachedRelease
        do {
            activeRelease = try verifyAndLoadRelease(
                appDir: appDir,
                appId: appId,
                generation: activeGen,
                state: state,
                trustedKeys: keys,
                expectedTarget: expectedTarget
            )
        } catch {
            guard Self.shouldQuarantineGeneration(for: error) else { throw error }
            let integrityReason = "Integrity check failed on fallback generation \(activeGen): \(error.localizedDescription)"
            try quarantineGeneration(appDir: appDir, generation: activeGen, reason: integrityReason, state: &state)
            return nil
        }

        let granted = resolvedCapabilities(for: activeRelease)
        let broker = await MainActor.run { instance.broker }
        await broker.setReleaseCache(self)
        await broker.setGrants(granted, for: appId)

        let isAlreadyRunning = await MainActor.run {
            if case .running = instance.state,
               instance.currentAppId == appId,
               instance.currentGeneration == activeGen,
               instance.tree != nil {
                instance.updateGrantedCapabilities(granted)
                return true
            }
            return false
        }

        if !isAlreadyRunning {
            let context = CapabilityBroker.AppContext(
                appId: appId,
                deviceId: deviceId,
                generation: activeGen,
                grantedCapabilities: granted,
                serverId: serverId,
                appUuid: activeRelease.appUuid
            )
            await MainActor.run {
                instance.load(
                    bundleSource: activeRelease.entrySource,
                    filename: "\(appId)@g\(activeGen).js",
                    context: context,
                    profile: profile,
                    assetsBaseURL: activeRelease.assetsDir,
                    onFirstHealthyCommit: {
                        Task {
                            try? await self.markCommitSucceeded(appId: appId, generation: activeGen)
                        }
                    }
                )
            }
        }

        return activeRelease
    }

    private func resolvedCapabilities(for release: CachedRelease) -> Set<String> {
        Set(release.grantedCapabilities)
    }

    private func resolveTrustedKeys(
        _ override: [String: Curve25519.Signing.PublicKey]?
    ) throws -> [String: Curve25519.Signing.PublicKey] {
        let keys = override ?? cachedTrustedKeys
        guard !keys.isEmpty else {
            throw ReleaseVerificationError.untrustedKey(keyId: "no-trusted-keys")
        }
        return keys
    }

    private func verifyAndLoadRelease(
        appDir: URL,
        appId: String,
        generation: Int,
        state: AppReleaseState?,
        trustedKeys: [String: Curve25519.Signing.PublicKey],
        expectedTarget: String?
    ) throws -> CachedRelease {
        let genDir = appDir
            .appendingPathComponent("generations", isDirectory: true)
            .appendingPathComponent("\(generation)", isDirectory: true)

        let signedData = try io.read(from: genDir.appendingPathComponent("signed-release.json"))
        let signedRelease = try JSONDecoder().decode(SignedRelease.self, from: signedData)

        let diskManifestData = try io.read(from: genDir.appendingPathComponent("manifest.json"))
        guard diskManifestData == Data(signedRelease.manifest.utf8) else {
            throw ReleaseVerificationError.invalidManifestJSON("Cached manifest.json does not match signed envelope")
        }

        let manifest = try ReleaseVerifier.verify(
            signedRelease: signedRelease,
            trustedKeys: trustedKeys,
            expectedTarget: expectedTarget
        )
        guard manifest.appId == appId else {
            throw ReleaseVerificationError.invalidManifestFields(
                "Cached manifest appId '\(manifest.appId)' does not match '\(appId)'"
            )
        }
        guard manifest.generation == generation else {
            throw ReleaseVerificationError.invalidManifestFields(
                "Cached manifest generation \(manifest.generation) does not match \(generation)"
            )
        }
        if let expectedUuid = state?.appUuid,
           manifest.appUuid.caseInsensitiveCompare(expectedUuid) != .orderedSame {
            throw ReleaseVerificationError.invalidManifestFields(
                "Cached manifest appUuid '\(manifest.appUuid)' does not match '\(expectedUuid)'"
            )
        }

        let entryData = try io.read(from: genDir.appendingPathComponent("entry.js"))
        try ReleaseVerifier.verifyObject(
            data: entryData,
            expectedHash: manifest.entryObject,
            expectedBytes: manifest.entryBytes
        )

        let assetsRoot = genDir.appendingPathComponent("assets", isDirectory: true)
        for asset in manifest.assets {
            guard isSafeRelativePath(asset.path) else {
                throw ReleaseCacheError.invalidAssetPath(asset.path)
            }
            let assetURL = assetsRoot.appendingPathComponent(asset.path, isDirectory: false)
            let assetData = try io.read(from: assetURL)
            try ReleaseVerifier.verifyObject(
                data: assetData,
                expectedHash: asset.hash,
                expectedBytes: asset.bytes
            )
        }

        let currentGrants = try loadGrants(in: appDir)
        let entrySource = String(decoding: entryData, as: UTF8.self)
        return CachedRelease(
            manifest: manifest,
            entrySource: entrySource,
            generationDir: genDir,
            appUuid: state?.appUuid ?? manifest.appUuid,
            displayName: state?.displayName ?? manifest.displayName,
            isLauncher: state?.isLauncher ?? false,
            grantedCapabilities: currentGrants,
            deploymentSequence: state?.activeDeploymentSequence
        )
    }

    private func storedReleaseFingerprint(appDir: URL, generation: Int) -> String? {
        let signedURL = appDir
            .appendingPathComponent("generations", isDirectory: true)
            .appendingPathComponent("\(generation)", isDirectory: true)
            .appendingPathComponent("signed-release.json")
        guard let data = try? io.read(from: signedURL),
              let signed = try? JSONDecoder().decode(SignedRelease.self, from: data) else {
            return nil
        }
        return Self.releaseFingerprint(for: signed)
    }

    private func quarantineGeneration(
        appDir: URL,
        generation: Int,
        reason: String,
        state: inout AppReleaseState
    ) throws {
        let fp = storedReleaseFingerprint(appDir: appDir, generation: generation)
        let genDir = appDir
            .appendingPathComponent("generations", isDirectory: true)
            .appendingPathComponent("\(generation)", isDirectory: true)
        if io.fileExists(atPath: genDir.path) {
            let quarantineRoot = appDir.appendingPathComponent("quarantine", isDirectory: true)
            try io.createDirectory(at: quarantineRoot, withIntermediateDirectories: true)
            let dest = quarantineRoot.appendingPathComponent("\(generation)-\(UUID().uuidString)", isDirectory: true)
            try io.moveItem(at: genDir, to: dest)
        }

        state.failedGenerations[generation] = reason
        if let fp {
            state.failedReleaseHashes[generation] = fp
        }
        if state.currentGeneration == generation {
            state.currentGeneration = state.previousGeneration
            state.previousGeneration = nil
            state.bootAttempt = nil
        } else if state.previousGeneration == generation {
            state.previousGeneration = nil
        }
        try saveState(state, in: appDir)
    }

    private func loadGrants(in appDir: URL) throws -> [String] {
        let url = appDir.appendingPathComponent("grants.json")
        guard io.fileExists(atPath: url.path) else {
            return []
        }
        let data = try io.read(from: url)
        return try JSONDecoder().decode(AppGrantsState.self, from: data).grantedCapabilities
    }

    private func saveGrants(_ capabilities: [String], in appDir: URL) throws {
        let url = appDir.appendingPathComponent("grants.json")
        var state: AppGrantsState
        if io.fileExists(atPath: url.path) {
            // Propagate transient IO read errors rather than silently dropping policy metadata.
            let existingData = try io.read(from: url)
            state = (try? JSONDecoder().decode(AppGrantsState.self, from: existingData))
                ?? AppGrantsState(grantedCapabilities: capabilities)
        } else {
            state = AppGrantsState(grantedCapabilities: capabilities)
        }
        state.grantedCapabilities = capabilities
        let data = try JSONEncoder().encode(state)
        try io.write(data, to: url)
    }

    private func loadState(in appDir: URL) throws -> AppReleaseState {
        let url = appDir.appendingPathComponent("state.json")
        guard io.fileExists(atPath: url.path) else {
            return AppReleaseState()
        }
        let data = try io.read(from: url)
        do {
            return try JSONDecoder().decode(AppReleaseState.self, from: data)
        } catch is DecodingError {
            let suffix = "\(Int64(Date().timeIntervalSince1970 * 1000))-\(UUID().uuidString)"
            let quarantined = appDir.appendingPathComponent("state.json.corrupt-\(suffix)")
            try io.moveItem(at: url, to: quarantined)
            return AppReleaseState()
        }
    }

    private func saveState(_ state: AppReleaseState, in appDir: URL) throws {
        let url = appDir.appendingPathComponent("state.json")
        let data = try JSONEncoder().encode(state)
        try io.write(data, to: url)
    }

    private static func shouldQuarantineGeneration(for error: Error) -> Bool {
        if error is DecodingError || error is ReleaseVerificationError || error is ReleaseCacheError {
            return true
        }
        return isMissingFileError(error)
    }

    private static func isMissingFileError(_ error: Error) -> Bool {
        if let cocoa = error as? CocoaError,
           cocoa.code == .fileReadNoSuchFile || cocoa.code == .fileNoSuchFile {
            return true
        }
        if let posix = error as? POSIXError, posix.code == .ENOENT {
            return true
        }
        let nsError = error as NSError
        if let underlying = nsError.userInfo[NSUnderlyingErrorKey] as? Error {
            return isMissingFileError(underlying)
        }
        return false
    }

    private func validatedAppDirectory(_ appId: String) throws -> URL {
        // A leading or trailing dot ("." in particular) would resolve to the shared apps root.
        guard !appId.isEmpty, appId.count <= 128, !appId.contains(".."),
              !appId.hasPrefix("."), !appId.hasSuffix("."),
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
