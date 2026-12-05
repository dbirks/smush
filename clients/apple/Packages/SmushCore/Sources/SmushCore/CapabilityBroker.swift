import Foundation
import Darwin
#if canImport(AVFoundation)
import AVFoundation
#endif
#if canImport(UserNotifications)
import UserNotifications
#endif
#if os(watchOS)
import WatchKit
#elseif os(iOS)
import UIKit
#endif

public actor CapabilityBroker {
    public struct AppContext: Sendable, Equatable {
        public let appId: String
        public let deviceId: String
        public let generation: Int
        public let platform: String
        public let screenClass: String
        public let grantedCapabilities: Set<String>
        public let serverId: String?
        public let appUuid: String?

        public init(
            appId: String,
            deviceId: String = "local-device",
            generation: Int = 1,
            platform: String = Self.defaultPlatform,
            screenClass: String = Self.defaultScreenClass,
            grantedCapabilities: Set<String> = [],
            serverId: String? = nil,
            appUuid: String? = nil
        ) {
            self.appId = appId
            self.deviceId = deviceId
            self.generation = generation
            self.platform = platform
            self.screenClass = screenClass
            self.grantedCapabilities = grantedCapabilities
            self.serverId = serverId
            self.appUuid = appUuid
        }

        public static var defaultPlatform: String {
            #if os(watchOS)
            return "watchos"
            #elseif os(iOS)
            return "ios"
            #else
            return "macos"
            #endif
        }

        public static var defaultScreenClass: String {
            #if os(watchOS)
            return "compact"
            #else
            return "regular"
            #endif
        }
    }

    public struct LogEntry: Sendable, Equatable, Identifiable {
        public let id: UUID
        public let timestamp: Date
        public let appId: String
        public let level: String
        public let message: String

        public init(id: UUID = UUID(), timestamp: Date = Date(), appId: String, level: String, message: String) {
            self.id = id
            self.timestamp = timestamp
            self.appId = appId
            self.level = level
            self.message = message
        }
    }

    public let baseDirectory: URL
    public let maxStorageBytes: Int
    private var databases: [String: AppStorageDB] = [:]
    private var liveGrants: [String: Set<String>] = [:]
    private var logRing: [LogEntry] = []
    private let maxLogEntries = 200
    private var outboxStore: (any OutboxStore)?
    private var outboxInstance: Outbox?
    private var currentPairing: OutboxPairing?
    private var releaseCache: ReleaseCache?
    private var serverClient: (any ServerCapabilityClient)?
    private weak var hostUI: (any CapabilityHostUI)?
    private let nowProvider: @Sendable () -> Date

    public init(
        baseDirectory: URL? = nil,
        profile: TreeProfile = .watch,
        maxStorageBytes: Int? = nil,
        outbox: Outbox? = nil,
        serverClient: (any ServerCapabilityClient)? = nil,
        hostUI: (any CapabilityHostUI)? = nil,
        nowProvider: @escaping @Sendable () -> Date = { Date() }
    ) {
        if let baseDirectory {
            self.baseDirectory = baseDirectory
        } else {
            let support = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
                ?? FileManager.default.temporaryDirectory
            self.baseDirectory = support.appendingPathComponent("Smush", isDirectory: true)
        }
        self.maxStorageBytes = maxStorageBytes ?? profile.maxAppStorageBytes
        self.outboxInstance = outbox
        self.serverClient = serverClient
        self.hostUI = hostUI
        self.nowProvider = nowProvider
    }

    public func setServerClient(_ client: (any ServerCapabilityClient)?) {
        serverClient = client
    }

    public func setHostUI(_ hostUI: (any CapabilityHostUI)?) {
        self.hostUI = hostUI
    }

    public func setReleaseCache(_ cache: ReleaseCache) {
        releaseCache = cache
    }

    public func setPairing(_ pairing: OutboxPairing?) {
        currentPairing = pairing
    }

    public func currentOutboxPairing() -> OutboxPairing? {
        currentPairing
    }

    public func configuredOutbox() throws -> Outbox {
        try resolveOutbox()
    }

    public func recentLogs() -> [LogEntry] {
        logRing
    }

    /// Records one line in the app log ring (`log.*` text and host diagnostics alike).
    ///
    /// Guest text is arbitrary app payload, so `log.*` handlers sanitize it before calling this; the
    /// entry is always clamped to the `log.json` message cap here, so no writer has to (`LogRing.append`
    /// on Android, which clamps to a tighter host budget).
    public func appendHostLog(appId: String, level: String, message: String) {
        let text = LogSanitizer.truncateUtf8(message, maxBytes: LogSanitizer.maxMessageBytes)
        logRing.append(LogEntry(appId: appId, level: level, message: text))
        if logRing.count > maxLogEntries {
            logRing.removeFirst(logRing.count - maxLogEntries)
        }
    }

    public func storageUsageBytes(appId: String) throws -> Int {
        guard isSafeAppId(appId) else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid appId for storage")
        }
        try rejectSymbolicStoragePath(appId: appId)
        let dbBytes = try existingDatabaseStoredBytes(for: appId)
        let filesBytes = try fileSandbox(for: appId).totalStoredBytes()
        return dbBytes + filesBytes + (try voiceBytes(for: appId))
    }

    public func setGrants(_ capabilities: Set<String>, for appId: String) {
        liveGrants[appId] = capabilities
    }

    public func clearGrants(for appId: String) {
        liveGrants.removeValue(forKey: appId)
    }

    public func currentGrants(for appId: String) -> Set<String>? {
        liveGrants[appId]
    }

    public func wipeStorage(appId: String) throws {
        guard isSafeAppId(appId) else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid appId for storage")
        }
        try rejectSymbolicStoragePath(appId: appId)
        liveGrants.removeValue(forKey: appId)
        if let db = databases.removeValue(forKey: appId) {
            db.close()
        }
        let appDir = appDirectory(for: appId)
        if FileManager.default.fileExists(atPath: appDir.path) {
            try FileManager.default.removeItem(at: appDir)
        }
    }

    public func wipeAllStorage() throws {
        liveGrants.removeAll()
        for db in databases.values {
            db.close()
        }
        databases.removeAll()
        if let store = outboxStore {
            store.close()
            outboxStore = nil
        }
        outboxInstance = nil
        let appsRoot = baseDirectory.appendingPathComponent("apps", isDirectory: true)
        if FileManager.default.fileExists(atPath: appsRoot.path) {
            try FileManager.default.removeItem(at: appsRoot)
        }
        let outboxDB = baseDirectory.appendingPathComponent("outbox.sqlite", isDirectory: false)
        for suffix in ["", "-wal", "-shm"] {
            let fileURL = URL(fileURLWithPath: outboxDB.path + suffix)
            if FileManager.default.fileExists(atPath: fileURL.path) {
                try FileManager.default.removeItem(at: fileURL)
            }
        }
    }

    public func handle(_ request: BridgeRequest, context: AppContext) async -> BridgeResponse {
        let grants: Set<String>
        if let releaseCache {
            do {
                grants = try await releaseCache.policyGrants(for: context.appId, deviceId: context.deviceId, now: nowProvider())
                    ?? effectiveGrants(for: context)
            } catch {
                grants = []
            }
        } else {
            grants = effectiveGrants(for: context)
        }
        switch request.method {
        case "log.debug", "log.info", "log.warn", "log.error":
            return handleLog(request, context: context)

        case "device.info":
            let locale = Locale.current.identifier.replacingOccurrences(of: "_", with: "-")
            return .success(
                requestId: request.requestId,
                result: .object([
                    "platform": .string(context.platform),
                    "screenClass": .string(context.screenClass),
                    "runtimeVersion": .string("1.0.0"),
                    "sdkVersion": .string("1.0.0"),
                    "locale": .string(locale.isEmpty ? "en-US" : locale)
                ])
            )

        case "device.capabilities":
            return .success(
                requestId: request.requestId,
                result: .object([
                    "targets": .array([.string("watchos"), .string("ios"), .string("android"), .string("preview")]),
                    "protocolVersion": .number(1),
                    "runtimeVersion": .string("1.0.0"),
                    "sdkVersion": .string("1.0.0")
                ])
            )

        case "capabilities.describe", "capabilities.status":
            return await handleCapabilities(request, context: context, grants: grants)

        case "permissions.status", "permissions.request":
            guard request.args.count == 1, let capability = request.args["capability"]?.stringValue,
                  capability.count <= 64,
                  capability.range(of: "^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$", options: .regularExpression) != nil else {
                return invalidArg(request.requestId, "Missing or invalid capability")
            }
            let knownNames = Set(Self.registryMetadata.map { $0.id }).union(Set(Self.registryMetadata.compactMap { $0.grant })).union(Set(Self.registryMetadata.map { String($0.id.split(separator: ".")[0]) }))
            guard knownNames.contains(capability) else {
                return .failure(requestId: request.requestId, error: SmushError(code: .NOT_FOUND, message: "Unknown capability"))
            }
            if request.method == "permissions.request" {
                if capability == "permissions" || capability.hasPrefix("permissions.") {
                    return denied(request.requestId, grant: "permissions")
                }
                if ["notifications", "notifications.request", "notifications.permission"].contains(capability) {
                    do {
                        let state = try await notificationPermission()
                        return .success(requestId: request.requestId, result: .object(["capability": .string(capability), "state": .string(state)]))
                    } catch {
                        return .failure(requestId: request.requestId, error: SmushError(code: .INTERNAL, message: "Unable to request notification permission"))
                    }
                }
                if ["voice", "voice.record", "voice.dictate"].contains(capability) {
                    #if canImport(AVFoundation) && (os(iOS) || os(watchOS))
                    guard Bundle.main.bundleURL.pathExtension == "app" else {
                        return .failure(requestId: request.requestId, error: SmushError(code: .UNAVAILABLE, message: "Microphone permission unavailable"))
                    }
                    let allowed = await AVAudioApplication.requestRecordPermission()
                    return .success(requestId: request.requestId, result: .object(["capability": .string(capability), "state": .string(allowed ? "granted" : "denied")]))
                    #else
                    return .failure(requestId: request.requestId, error: SmushError(code: .UNAVAILABLE, message: "Microphone permission unavailable"))
                    #endif
                }
            }
            let registryGrant = Self.registryMetadataById[capability]?.grant
            let granted = grants.contains(capability) || (registryGrant.map { grants.contains($0) } ?? false)
            return .success(requestId: request.requestId, result: .object([
                "capability": .string(capability), "state": .string(granted ? "granted" : "denied")
            ]))

        case "notifications.permission":
            guard grants.contains(request.method) || grants.contains("notifications") else {
                return denied(request.requestId, grant: "notifications")
            }
            guard request.args.isEmpty else {
                return invalidArg(request.requestId, "notifications.permission takes no arguments")
            }
            do {
                let status = try await notificationPermission()
                return .success(requestId: request.requestId, result: .object(["status": .string(status)]))
            } catch {
                return .failure(requestId: request.requestId, error: SmushError(code: .INTERNAL, message: "Unable to request notification permission"))
            }

        case "notifications.request":
            guard grants.contains(request.method) || grants.contains("notifications") else {
                return denied(request.requestId, grant: "notifications")
            }
            guard Set(request.args.keys).isSubset(of: ["title", "body", "at"]),
                  let title = request.args["title"]?.stringValue, !title.isEmpty, title.utf8.count <= 192,
                  let body = request.args["body"]?.stringValue, !body.isEmpty, body.utf8.count <= 1024 else {
                return invalidArg(request.requestId, "Invalid notification arguments")
            }
            let now = nowProvider()
            var scheduled = now
            if let atValue = request.args["at"] {
                guard let at = atValue.stringValue, at.utf8.count <= 40,
                      at.range(of: #"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,6})?Z$"#, options: .regularExpression) != nil else {
                    return invalidArg(request.requestId, "Invalid notification time")
                }
                let formatter = ISO8601DateFormatter()
                formatter.formatOptions = at.contains(".") ? [.withInternetDateTime, .withFractionalSeconds] : [.withInternetDateTime]
                guard let parsed = formatter.date(from: at), parsed > now else {
                    return invalidArg(request.requestId, "Notification time must be in the future")
                }
                scheduled = parsed
            }
            #if canImport(UserNotifications)
            guard Bundle.main.bundleURL.pathExtension == "app" else {
                return .failure(requestId: request.requestId, error: SmushError(code: .UNAVAILABLE, message: "Notifications unavailable"))
            }
            do {
                let permission = try await notificationPermission()
                guard permission == "granted" else {
                    if permission == "denied" { return denied(request.requestId, grant: "notifications") }
                    return .failure(requestId: request.requestId, error: SmushError(code: .UNAVAILABLE, message: "Notifications unavailable"))
                }
                guard try consumeNotificationSlot(appId: context.appId, now: nowProvider()) else {
                    return .failure(requestId: request.requestId, error: SmushError(code: .QUOTA, message: "Notification rate limit exceeded"))
                }
                let id = UUID().uuidString.lowercased()
                let content = UNMutableNotificationContent()
                let displayName = (try? await releaseCache?.state(for: context.appId).displayName) ?? context.appId
                content.title = "\(displayName): \(title)"
                content.body = body
                content.threadIdentifier = context.appId
                content.sound = .default
                let trigger = request.args["at"] == nil ? nil : UNTimeIntervalNotificationTrigger(timeInterval: max(1, scheduled.timeIntervalSinceNow), repeats: false)
                try await UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: id, content: content, trigger: trigger))
                let formatter = ISO8601DateFormatter()
                formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
                return .success(requestId: request.requestId, result: .object(["id": .string(id), "scheduledAt": .string(formatter.string(from: scheduled))]))
            } catch {
                return .failure(requestId: request.requestId, error: SmushError(code: .INTERNAL, message: "Unable to schedule notification"))
            }
            #else
            return .failure(requestId: request.requestId, error: SmushError(code: .UNAVAILABLE, message: "Notifications unavailable"))
            #endif

        case "config.get":
            guard request.args.isEmpty else { return invalidArg(request.requestId, "config.get takes no arguments") }
            let cache = releaseCache ?? ReleaseCache(baseDirectory: baseDirectory.appendingPathComponent("releases"))
            do {
                let config = try await cache.state(for: context.appId).config
                return .success(requestId: request.requestId, result: .object([
                    "values": .object(config?.values ?? [:]),
                    "aliases": .object((config?.aliases ?? [:]).mapValues { .string($0) })
                ]))
            } catch {
                return .failure(requestId: request.requestId, error: SmushError(code: .INTERNAL, message: "Unable to read config"))
            }

        case "storage.get", "storage.set", "storage.delete", "storage.keys", "storage.transaction":
            guard grants.contains("storage.local") else {
                return denied(request.requestId, grant: "storage.local")
            }
            return AppStorageReservations.shared.withLock { handleStorage(request, context: context) }

        case "files.read", "files.write", "files.list", "files.remove":
            guard grants.contains(request.method) || grants.contains("storage.files") else {
                return denied(request.requestId, grant: "storage.files")
            }
            return AppStorageReservations.shared.withLock { handleFiles(request, context: context) }

        case "db.collections", "db.createCollection", "db.query", "db.insert", "db.update", "db.delete", "db.transaction":
            guard grants.contains(request.method) || grants.contains("storage.db") else {
                return denied(request.requestId, grant: "storage.db")
            }
            return AppStorageReservations.shared.withLock { handleDB(request, context: context) }

        case "haptics.play":
            return await handleHaptics(request)

        case "outbox.enqueue", "outbox.status", "outbox.cancel", "outbox.retry":
            guard grants.contains(request.method) || grants.contains("outbox") else {
                return denied(request.requestId, grant: "outbox")
            }
            return await handleOutbox(request, context: context)

        case "jobs.submit", "jobs.get", "jobs.list", "jobs.cancel",
             "connections.request", "connections.list",
             "ai.chat", "backend.request":
            if let requiredGrant = Self.registryGrants[request.method] ?? nil {
                guard grants.contains(request.method) || grants.contains(requiredGrant) else {
                    return denied(request.requestId, grant: requiredGrant)
                }
            }
            return await handleServerCapability(request, context: context)

        case "voice.record", "voice.transcribe":
            guard grants.contains(request.method) || grants.contains("voice") else {
                return denied(request.requestId, grant: "voice")
            }
            return await handleVoice(request, context: context)

        case "ui.toast", "ui.alert", "voice.dictate",
             "navigation.push", "navigation.replace", "navigation.pop", "navigation.openApp",
             "apps.listInstalled":
            if let requiredGrant = Self.registryGrants[request.method] ?? nil {
                guard grants.contains(request.method) || grants.contains(requiredGrant) else {
                    return denied(request.requestId, grant: requiredGrant)
                }
            }
            return await handleHostUICapability(request, context: context)

        default:
            // AC-27 refusal order: unregistered -> UNAVAILABLE; registered without required grant -> DENIED;
            // registered and permitted (or grant-free) but unimplemented on Apple -> UNAVAILABLE.
            if let requiredGrant = Self.registryGrants[request.method] ?? nil {
                guard grants.contains(request.method) || grants.contains(requiredGrant) else {
                    return denied(request.requestId, grant: requiredGrant)
                }
            }
            return .failure(
                requestId: request.requestId,
                error: SmushError(
                    code: .UNAVAILABLE,
                    message: "Unsupported capability method: \(request.method)",
                    retryable: false
                )
            )
        }
    }

    struct CapabilityMetadata: Sendable, Equatable {
        let id: String
        let version: Int
        let grant: String?
        let targets: [String]
        let location: String
        let interaction: String
        let offline: String
        let timeoutMs: Int
        let errors: [String]
        let sensitive: Bool
        let consent: String?
        let idempotent: Bool
        let description: String

        var jsonValue: JSONValue {
            var obj: [String: JSONValue] = [
                "id": .string(id),
                "version": .number(Double(version)),
                "grant": grant.map(JSONValue.string) ?? .null,
                "targets": .array(targets.map(JSONValue.string)),
                "location": .string(location),
                "interaction": .string(interaction),
                "offline": .string(offline),
                "timeoutMs": .number(Double(timeoutMs)),
                "errors": .array(errors.map(JSONValue.string)),
                "sensitive": .bool(sensitive),
                "idempotent": .bool(idempotent),
                "description": .string(description)
            ]
            if let consent {
                obj["consent"] = .string(consent)
            }
            return .object(obj)
        }
    }

    private static let serverBackedMethods: Set<String> = [
        "jobs.submit", "jobs.get", "jobs.list", "jobs.cancel",
        "connections.request", "connections.list",
        "ai.chat", "backend.request", "voice.transcribe"
    ]

    private static let hostUIBackedMethods: Set<String> = [
        "ui.toast", "ui.alert", "voice.dictate", "voice.record",
        "navigation.push", "navigation.replace", "navigation.pop", "navigation.openApp",
        "apps.listInstalled"
    ]

    private static let implementedMethods: Set<String> = [
        "log.debug", "log.info", "log.warn", "log.error",
        "device.info", "device.capabilities",
        "capabilities.describe", "capabilities.status",
        "notifications.permission", "notifications.request", "permissions.status", "permissions.request",
        "config.get",
        "storage.get", "storage.set", "storage.delete", "storage.keys", "storage.transaction",
        "files.read", "files.write", "files.list", "files.remove",
        "db.collections", "db.createCollection", "db.query", "db.insert", "db.update", "db.delete", "db.transaction",
        "haptics.play",
        "outbox.enqueue", "outbox.status", "outbox.cancel", "outbox.retry",
        "jobs.submit", "jobs.get", "jobs.list", "jobs.cancel",
        "connections.request", "connections.list",
        "ai.chat", "backend.request", "voice.transcribe",
        "ui.toast", "ui.alert", "voice.dictate", "voice.record",
        "navigation.push", "navigation.replace", "navigation.pop", "navigation.openApp",
        "apps.listInstalled"
    ]

    private func notificationPermission() async throws -> String {
        #if canImport(UserNotifications)
        guard Bundle.main.bundleURL.pathExtension == "app" else { return "unavailable" }
        let center = UNUserNotificationCenter.current()
        let settings = await center.notificationSettings()
        switch settings.authorizationStatus {
        case .authorized, .provisional, .ephemeral: return "granted"
        case .denied: return "denied"
        case .notDetermined:
            return try await center.requestAuthorization(options: [.alert, .sound]) ? "granted" : "denied"
        @unknown default: return "unavailable"
        }
        #else
        return "unavailable"
        #endif
    }

    private static let registryMetadata: [CapabilityMetadata] = [
        CapabilityMetadata(id: "ai.chat", version: 1, grant: "ai.chat", targets: ["watchos", "ios", "android", "preview"], location: "server", interaction: "mutation", offline: "unavailable", timeoutMs: 30000, errors: ["INVALID_ARGUMENT", "INCOMPATIBLE", "DENIED", "UNAVAILABLE", "OFFLINE", "QUOTA", "TIMEOUT", "INTERNAL"], sensitive: true, consent: "ai-provider", idempotent: false, description: "Send a bounded message list to a configured provider alias and return one assistant reply."),
        CapabilityMetadata(id: "ai.models", version: 1, grant: "ai.chat", targets: ["watchos", "ios", "android", "preview"], location: "server", interaction: "query", offline: "unavailable", timeoutMs: 30000, errors: ["INVALID_ARGUMENT", "DENIED", "UNAVAILABLE", "OFFLINE", "TIMEOUT", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "List configured provider aliases with the capability flags this app may rely on."),
        CapabilityMetadata(id: "apps.listInstalled", version: 1, grant: "launcher", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "List installed apps with id, display name, active generation and optional icon reference."),
        CapabilityMetadata(id: "backend.request", version: 1, grant: "backend", targets: ["watchos", "ios", "android", "preview"], location: "server", interaction: "mutation", offline: "unavailable", timeoutMs: 30000, errors: ["INVALID_ARGUMENT", "CONFLICT", "DENIED", "UNAVAILABLE", "OFFLINE", "QUOTA", "TIMEOUT", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Send one request to this app's own backend route, optionally idempotent via a caller key."),
        CapabilityMetadata(id: "capabilities.describe", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Return the safe registry subset for one method or one namespace; never leaks other apps' scope."),
        CapabilityMetadata(id: "capabilities.status", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Report evaluated availability as separate supported/configured/granted/online/available flags."),
        CapabilityMetadata(id: "config.get", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Read validated nonsecret configuration values for this app install, served from cache offline."),
        CapabilityMetadata(id: "connections.list", version: 1, grant: "connections", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "List safe connection aliases, allowed methods and path prefixes granted to this app."),
        CapabilityMetadata(id: "connections.request", version: 1, grant: "connections", targets: ["watchos", "ios", "android", "preview"], location: "server", interaction: "mutation", offline: "unavailable", timeoutMs: 30000, errors: ["INVALID_ARGUMENT", "DENIED", "UNAVAILABLE", "OFFLINE", "QUOTA", "TIMEOUT", "INTERNAL"], sensitive: true, consent: nil, idempotent: false, description: "Issue one brokered HTTP request to a granted connection alias; credentials never reach the device."),
        CapabilityMetadata(id: "db.collections", version: 1, grant: "storage.db", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Describe every collection this app declared, with fields, types, indexes and primary key."),
        CapabilityMetadata(id: "db.createCollection", version: 1, grant: "storage.db", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "CONFLICT", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Declare a new versioned collection with typed fields, indexes and a primary key. A `datetime` value is an RFC 3339 `date-time` with an explicit offset: ^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,9})?(Z|[+-]\\d{2}:\\d{2})$ (month 01-12, day valid, hour 00-23, minute 00-59, second 00-60, offset hour 00-23; lowercase t/z and a missing offset refused), stored as written. A value matches its declared type: `integer` is a JSON number with no fractional part in the safe-integer range. ADR-0037 rules 1-2."),
        CapabilityMetadata(id: "db.delete", version: 1, grant: "storage.db", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Delete one record by primary key; deleting an absent record succeeds."),
        CapabilityMetadata(id: "db.insert", version: 1, grant: "storage.db", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "CONFLICT", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Insert one validated record into a collection and return its primary key. ADR-0037: a value must match its declared type and the db.createCollection `datetime` grammar (rules 1-2) and stay inside the jsonValue bounds and depth cap (rule 3); a violation answers INVALID_ARGUMENT. `null` on an optional field is the same as omitting it, so results carry no explicit `null`; `null` on a required field does not (rule 4). An absent or `null` primary key is generated; an empty or non-string key is refused (rule 5)."),
        CapabilityMetadata(id: "db.query", version: 1, grant: "storage.db", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Run a validated, parameterized selection with filters, ordering, limit and cursor pagination. ADR-0037: every `where` value carries the write bounds of rule 3, but a value whose type contradicts the declaration, or a `datetime` outside the rule 1 grammar, is never an error and never matches - zero rows (rules 1-2). `limit` is an integer 1..maxLimit and `null` answers INVALID_ARGUMENT (rule 6). `null` written to an optional field is absent; a `null` inside a `json` value is data and round-trips (rule 4)."),
        CapabilityMetadata(id: "db.transaction", version: 1, grant: "storage.db", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "CONFLICT", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Apply a batch of insert/update/delete operations atomically in one SQLite transaction. Every `record` and `patch` is validated as db.insert and db.update validate one - ADR-0037 rules 1-5: declared types, the `datetime` grammar with an explicit offset, the jsonValue bounds, `null` meaning absent on an optional field and INVALID_ARGUMENT on a required one, a generated key for an absent or `null` insert key, INVALID_ARGUMENT for an empty or non-string key, CONFLICT for a patch that moves the key."),
        CapabilityMetadata(id: "db.update", version: 1, grant: "storage.db", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "CONFLICT", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Apply a partial patch to one record by primary key. The patch carries the db.insert value contract (ADR-0037 rules 1-4): declared types, the `datetime` grammar, the jsonValue bounds, `null` on an optional field removing the property and `null` on a required field answering INVALID_ARGUMENT. A patch naming the primary key with a non-string answers INVALID_ARGUMENT, with a different string answers CONFLICT, with its own value is a no-op (rule 5)."),
        CapabilityMetadata(id: "device.capabilities", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "List the capability targets and protocol versions this host advertises for the running app."),
        CapabilityMetadata(id: "device.info", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Report minimal non-identifying platform and device-class information for the active host."),
        CapabilityMetadata(id: "files.list", version: 1, grant: "storage.files", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "List entries under one app-relative directory, defaulting to the sandbox root."),
        CapabilityMetadata(id: "files.read", version: 1, grant: "storage.files", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Read one app-relative file as UTF-8 text or base64."),
        CapabilityMetadata(id: "files.remove", version: 1, grant: "storage.files", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Delete one app-relative file; removing an absent file succeeds. Removing a directory path fails with NOT_FOUND."),
        CapabilityMetadata(id: "files.write", version: 1, grant: "storage.files", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "CONFLICT", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Write or replace one app-relative file atomically from UTF-8 text or base64 data."),
        CapabilityMetadata(id: "haptics.play", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "UNAVAILABLE", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Play one bounded haptic pattern; preview hosts return a simulated acknowledgement."),
        CapabilityMetadata(id: "jobs.cancel", version: 1, grant: "jobs.submit", targets: ["watchos", "ios", "android", "preview"], location: "server", interaction: "mutation", offline: "unavailable", timeoutMs: 30000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "CONFLICT", "DENIED", "UNAVAILABLE", "OFFLINE", "TIMEOUT", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Request cancellation of a queued or running job owned by this app."),
        CapabilityMetadata(id: "jobs.get", version: 1, grant: "jobs.submit", targets: ["watchos", "ios", "android", "preview"], location: "server", interaction: "query", offline: "unavailable", timeoutMs: 30000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "UNAVAILABLE", "OFFLINE", "TIMEOUT", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Fetch one job's state, attempt count and result metadata by id."),
        CapabilityMetadata(id: "jobs.list", version: 1, grant: "jobs.submit", targets: ["watchos", "ios", "android", "preview"], location: "server", interaction: "query", offline: "unavailable", timeoutMs: 30000, errors: ["INVALID_ARGUMENT", "DENIED", "UNAVAILABLE", "OFFLINE", "TIMEOUT", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "List this app's jobs, optionally filtered by state, newest first with a cursor."),
        CapabilityMetadata(id: "jobs.submit", version: 1, grant: "jobs.submit", targets: ["watchos", "ios", "android", "preview"], location: "server", interaction: "mutation", offline: "queued", timeoutMs: 30000, errors: ["INVALID_ARGUMENT", "CONFLICT", "DENIED", "UNAVAILABLE", "OFFLINE", "QUOTA", "TIMEOUT", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Submit a job of a declared type with an idempotency key so retries never duplicate work."),
        CapabilityMetadata(id: "log.debug", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Append a debug-level message and optional structured data to this app's log ring."),
        CapabilityMetadata(id: "log.error", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Append an error-level message and optional structured data to this app's log ring."),
        CapabilityMetadata(id: "log.info", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Append an info-level message and optional structured data to this app's log ring."),
        CapabilityMetadata(id: "log.warn", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Append a warning-level message and optional structured data to this app's log ring."),
        CapabilityMetadata(id: "navigation.openApp", version: 1, grant: "launcher", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "UNAVAILABLE", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Hand off to another installed app through the launcher (requires the launcher grant)."),
        CapabilityMetadata(id: "navigation.pop", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "CONFLICT", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Pop the top screen of this app's navigation stack."),
        CapabilityMetadata(id: "navigation.push", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "UNAVAILABLE", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Push one declared screen of this app onto the navigation stack."),
        CapabilityMetadata(id: "navigation.replace", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "UNAVAILABLE", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Replace the top screen of this app's navigation stack with another declared screen."),
        CapabilityMetadata(id: "notifications.permission", version: 1, grant: "notifications", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "user-initiated", offline: "works", timeoutMs: 130000, errors: ["INVALID_ARGUMENT", "DENIED", "UNAVAILABLE", "CANCELLED", "INTERNAL"], sensitive: true, consent: "os-notifications", idempotent: false, description: "Ask the operating system for notification permission and report the resulting state."),
        CapabilityMetadata(id: "notifications.request", version: 1, grant: "notifications", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "DENIED", "UNAVAILABLE", "QUOTA", "INTERNAL"], sensitive: true, consent: "os-notifications", idempotent: false, description: "Request one local notification now or at a future time after OS permission is granted."),
        CapabilityMetadata(id: "outbox.cancel", version: 1, grant: "outbox", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "CONFLICT", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Cancel an unsent outbox item; delivered items cannot be recalled."),
        CapabilityMetadata(id: "outbox.enqueue", version: 1, grant: "outbox", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "CONFLICT", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Persist an operation and payload in the local outbox before returning, replaying it online."),
        CapabilityMetadata(id: "outbox.retry", version: 1, grant: "outbox", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "CONFLICT", "DENIED", "OFFLINE", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Retry one outbox item now without rewriting its captured payload."),
        CapabilityMetadata(id: "outbox.status", version: 1, grant: "outbox", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Report outbox items, all or one, with attempts and next retry time."),
        CapabilityMetadata(id: "permissions.request", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "user-initiated", offline: "works", timeoutMs: 130000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "UNAVAILABLE", "CANCELLED", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Prompt the user or operating system for one capability; requests for permissions itself are denied."),
        CapabilityMetadata(id: "permissions.status", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Report the OS/user approval state for one capability without prompting."),
        CapabilityMetadata(id: "storage.delete", version: 1, grant: "storage.local", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Remove one app-scoped key; deleting an absent key succeeds."),
        CapabilityMetadata(id: "storage.get", version: 1, grant: "storage.local", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "Read one app-scoped value by key, reporting absence rather than erroring."),
        CapabilityMetadata(id: "storage.keys", version: 1, grant: "storage.local", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "query", offline: "works", timeoutMs: 5000, errors: ["INVALID_ARGUMENT", "DENIED", "INTERNAL"], sensitive: false, consent: nil, idempotent: true, description: "List app-scoped keys, optionally filtered by prefix, in ascending order with a cursor."),
        CapabilityMetadata(id: "storage.set", version: 1, grant: "storage.local", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Store one JSON value under an app-scoped key, overwriting any previous value."),
        CapabilityMetadata(id: "storage.transaction", version: 1, grant: "storage.local", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "CONFLICT", "DENIED", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Apply a batch of set/delete operations atomically, all committing or none."),
        CapabilityMetadata(id: "ui.alert", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "user-initiated", offline: "works", timeoutMs: 130000, errors: ["INVALID_ARGUMENT", "UNAVAILABLE", "CANCELLED", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Show a short app-local alert with up to three buttons and resolve with the chosen index."),
        CapabilityMetadata(id: "ui.toast", version: 1, grant: nil, targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "mutation", offline: "works", timeoutMs: 10000, errors: ["INVALID_ARGUMENT", "UNAVAILABLE", "QUOTA", "INTERNAL"], sensitive: false, consent: nil, idempotent: false, description: "Show a brief non-blocking app-local toast describing an outcome."),
        CapabilityMetadata(id: "voice.dictate", version: 1, grant: "voice", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "user-initiated", offline: "platform-dependent", timeoutMs: 130000, errors: ["INVALID_ARGUMENT", "DENIED", "UNAVAILABLE", "CANCELLED", "QUOTA", "INTERNAL"], sensitive: true, consent: "os-microphone", idempotent: false, description: "Present the platform dictation UI and return the transcript, typed fallback, or a cancellation."),
        CapabilityMetadata(id: "voice.record", version: 1, grant: "voice", targets: ["watchos", "ios", "android", "preview"], location: "device", interaction: "user-initiated", offline: "platform-dependent", timeoutMs: 130000, errors: ["INVALID_ARGUMENT", "DENIED", "UNAVAILABLE", "CANCELLED", "QUOTA", "INTERNAL"], sensitive: true, consent: "os-microphone", idempotent: false, description: "Capture microphone audio to an app-owned opaque handle for later server transcription."),
        CapabilityMetadata(id: "voice.transcribe", version: 1, grant: "voice", targets: ["watchos", "ios", "android", "preview"], location: "server", interaction: "mutation", offline: "unavailable", timeoutMs: 30000, errors: ["INVALID_ARGUMENT", "NOT_FOUND", "DENIED", "UNAVAILABLE", "OFFLINE", "QUOTA", "TIMEOUT", "INTERNAL"], sensitive: true, consent: "ai-provider", idempotent: false, description: "Transcribe a recorded handle on the server via a configured STT adapter; requires a live server connection (unavailable offline).")
    ]

    private static let registryMetadataById: [String: CapabilityMetadata] = Dictionary(
        uniqueKeysWithValues: registryMetadata.map { ($0.id, $0) }
    )

    /// Canonical method id -> grant table mirroring `protocol/capabilities/catalog.json` (checked by
    /// `CapabilityBrokerStorageTests.testRegistryGrantParity`).
    static let registryGrants: [String: String?] = Dictionary(
        uniqueKeysWithValues: registryMetadata.map { ($0.id, $0.grant) }
    )

    private func effectiveGrants(for context: AppContext) -> Set<String> {
        liveGrants[context.appId] ?? context.grantedCapabilities
    }

    private func isStorageGranted(context: AppContext) -> Bool {
        let grants = effectiveGrants(for: context)
        return grants.contains("storage.local")
    }

    private func isGranted(method: String, grants: [String], context: AppContext) -> Bool {
        let effective = effectiveGrants(for: context)
        if effective.contains(method) {
            return true
        }
        return grants.contains { effective.contains($0) }
    }

    private func denied(_ requestId: String, grant: String) -> BridgeResponse {
        .failure(
            requestId: requestId,
            error: SmushError(
                code: .DENIED,
                message: "grant \(grant) is not granted to this app",
                retryable: false
            )
        )
    }

    private func handleLog(_ request: BridgeRequest, context: AppContext) -> BridgeResponse {
        let level = String(request.method.dropFirst("log.".count))
        guard let message = request.args["message"]?.stringValue,
              !message.isEmpty,
              message.utf8.count <= 4096 else {
            return invalidArg(request.requestId, "Missing or invalid log message")
        }
        // The message is guest-authored, so device tokens, Authorization values and JWTs in it are
        // redacted before the ring keeps the line (log.json's "sanitized", audit F-1/F-5).
        appendHostLog(appId: context.appId, level: level, message: LogSanitizer.sanitize(message))
        return .success(requestId: request.requestId, result: .object(["accepted": .bool(true)]))
    }

    private func handleStorage(_ request: BridgeRequest, context: AppContext) -> BridgeResponse {
        guard isSafeAppId(context.appId) else {
            return invalidArg(request.requestId, "Invalid appId for storage")
        }

        do {
            let db = try openDatabase(for: context.appId)

            switch request.method {
            case "storage.get":
                guard let key = request.args["key"]?.stringValue, isValidStorageKey(key) else {
                    return invalidArg(request.requestId, "Invalid or missing storage key")
                }
                if let value = try db.get(key: key) {
                    return .success(
                        requestId: request.requestId,
                        result: .object(["found": .bool(true), "value": value])
                    )
                }
                return .success(
                    requestId: request.requestId,
                    result: .object(["found": .bool(false)])
                )

            case "storage.set":
                guard let key = request.args["key"]?.stringValue, isValidStorageKey(key) else {
                    return invalidArg(request.requestId, "Invalid or missing storage key")
                }
                guard let value = request.args["value"] else {
                    return invalidArg(request.requestId, "Missing storage value")
                }
                let sizeBytes = try db.set(key: key, value: value)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "applied": .bool(true),
                        "sizeBytes": .number(Double(sizeBytes))
                    ])
                )

            case "storage.delete":
                guard let key = request.args["key"]?.stringValue, isValidStorageKey(key) else {
                    return invalidArg(request.requestId, "Invalid or missing storage key")
                }
                let deleted = try db.delete(key: key)
                return .success(
                    requestId: request.requestId,
                    result: .object(["deleted": .bool(deleted)])
                )

            case "storage.keys":
                let prefix = request.args["prefix"]?.stringValue
                if let prefix, !isValidStoragePrefix(prefix) {
                    return invalidArg(request.requestId, "Invalid storage key prefix")
                }
                let limit: Int
                if let rawLimit = request.args["limit"] {
                    guard let intLimit = rawLimit.intValue, (1...1000).contains(intLimit) else {
                        return invalidArg(request.requestId, "limit must be an integer in 1..1000")
                    }
                    limit = intLimit
                } else {
                    limit = 1000
                }
                let cursor = request.args["cursor"]?.stringValue
                if let cursor, cursor.count > 256 {
                    return invalidArg(request.requestId, "cursor exceeds 256 characters")
                }

                let page = try db.keys(prefix: prefix, limit: limit, cursor: cursor)
                var resultObj: [String: JSONValue] = [
                    "keys": .array(page.keys.map { .string($0) }),
                    "truncated": .bool(page.truncated)
                ]
                if let nextCursor = page.nextCursor {
                    resultObj["cursor"] = .string(nextCursor)
                }
                return .success(requestId: request.requestId, result: .object(resultObj))

            case "storage.transaction":
                guard let rawOps = request.args["ops"]?.arrayValue,
                      (1...100).contains(rawOps.count) else {
                    return invalidArg(request.requestId, "ops must be an array of 1..100 operations")
                }
                var parsedOps: [AppStorageDB.TransactionOp] = []
                parsedOps.reserveCapacity(rawOps.count)
                for item in rawOps {
                    guard let obj = item.objectValue,
                          let opKind = obj["op"]?.stringValue,
                          let key = obj["key"]?.stringValue,
                          isValidStorageKey(key) else {
                        return invalidArg(request.requestId, "Invalid operation in storage.transaction")
                    }
                    switch opKind {
                    case "set":
                        guard let value = obj["value"] else {
                            return invalidArg(request.requestId, "Missing value for set operation")
                        }
                        parsedOps.append(.set(key: key, value: value))
                    case "delete":
                        parsedOps.append(.delete(key: key))
                    default:
                        return invalidArg(request.requestId, "Unsupported transaction op: \(opKind)")
                    }
                }
                try db.applyTransaction(ops: parsedOps)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "applied": .bool(true),
                        "count": .number(Double(parsedOps.count))
                    ])
                )

            default:
                return .failure(
                    requestId: request.requestId,
                    error: SmushError(code: .UNAVAILABLE, message: "Unknown storage method")
                )
            }
        } catch let err as SmushError {
            return .failure(requestId: request.requestId, error: err)
        } catch {
            return .failure(
                requestId: request.requestId,
                error: SmushError(code: .INTERNAL, message: "Storage error: \(error.localizedDescription)")
            )
        }
    }

    private func handleFiles(_ request: BridgeRequest, context: AppContext) -> BridgeResponse {
        guard isSafeAppId(context.appId) else {
            return invalidArg(request.requestId, "Invalid appId for files")
        }

        do {
            try rejectSymbolicStoragePath(appId: context.appId)
            let sandbox = fileSandbox(for: context.appId)

            switch request.method {
            case "files.read":
                let allowedKeys: Set<String> = ["path", "encoding"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in files.read")
                }
                guard let path = request.args["path"]?.stringValue else {
                    return invalidArg(request.requestId, "Missing or invalid path")
                }
                let encoding: String
                if let rawEncoding = request.args["encoding"] {
                    guard let enc = rawEncoding.stringValue else {
                        return invalidArg(request.requestId, "encoding must be a string")
                    }
                    encoding = enc
                } else {
                    encoding = "utf8"
                }
                let res = try sandbox.read(path: path, encoding: encoding)
                var obj: [String: JSONValue] = [
                    "path": .string(res.path),
                    "encoding": .string(res.encoding),
                    "data": .string(res.data),
                    "sizeBytes": .number(Double(res.sizeBytes))
                ]
                if let modifiedAt = res.modifiedAt {
                    obj["modifiedAt"] = .string(modifiedAt)
                }
                return .success(requestId: request.requestId, result: .object(obj))

            case "files.write":
                let allowedKeys: Set<String> = ["path", "data", "encoding"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in files.write")
                }
                guard let path = request.args["path"]?.stringValue,
                      let data = request.args["data"]?.stringValue else {
                    return invalidArg(request.requestId, "Missing or invalid path or data")
                }
                let encoding: String
                if let rawEncoding = request.args["encoding"] {
                    guard let enc = rawEncoding.stringValue else {
                        return invalidArg(request.requestId, "encoding must be a string")
                    }
                    encoding = enc
                } else {
                    encoding = "utf8"
                }
                let dbBytes = try existingDatabaseStoredBytes(for: context.appId)
                let res = try sandbox.write(
                    path: path,
                    data: data,
                    encoding: encoding,
                    otherUsedBytes: dbBytes + (try voiceBytes(for: context.appId)) + AppStorageReservations.shared.reserved(reservationKey(for: context.appId))
                )
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "path": .string(res.path),
                        "sizeBytes": .number(Double(res.sizeBytes)),
                        "created": .bool(res.created)
                    ])
                )

            case "files.list":
                let allowedKeys: Set<String> = ["dir", "limit"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in files.list")
                }
                let dir: String?
                if let rawDir = request.args["dir"] {
                    guard let dirStr = rawDir.stringValue else {
                        return invalidArg(request.requestId, "dir must be a string")
                    }
                    dir = dirStr
                } else {
                    dir = nil
                }
                let limit: Int
                if let rawLimit = request.args["limit"] {
                    guard let intLimit = rawLimit.intValue else {
                        return invalidArg(request.requestId, "limit must be an integer")
                    }
                    limit = intLimit
                } else {
                    limit = AppFileSandbox.maxListEntries
                }
                let entries = try sandbox.list(dir: dir, limit: limit)
                let encoded: [JSONValue] = entries.map { entry in
                    var obj: [String: JSONValue] = [
                        "path": .string(entry.path),
                        "kind": .string(entry.kind)
                    ]
                    if let sizeBytes = entry.sizeBytes {
                        obj["sizeBytes"] = .number(Double(sizeBytes))
                    }
                    if let modifiedAt = entry.modifiedAt {
                        obj["modifiedAt"] = .string(modifiedAt)
                    }
                    return .object(obj)
                }
                return .success(requestId: request.requestId, result: .array(encoded))

            case "files.remove":
                let allowedKeys: Set<String> = ["path"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in files.remove")
                }
                guard let path = request.args["path"]?.stringValue else {
                    return invalidArg(request.requestId, "Missing or invalid path")
                }
                let res = try sandbox.remove(path: path)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "path": .string(res.path),
                        "deleted": .bool(res.deleted)
                    ])
                )

            default:
                return .failure(
                    requestId: request.requestId,
                    error: SmushError(code: .UNAVAILABLE, message: "Unknown files method")
                )
            }
        } catch let err as SmushError {
            return .failure(requestId: request.requestId, error: err)
        } catch {
            return .failure(
                requestId: request.requestId,
                error: SmushError(code: .INTERNAL, message: "Files error: \(error.localizedDescription)")
            )
        }
    }

    private func handleCapabilities(
        _ request: BridgeRequest,
        context: AppContext,
        grants: Set<String>
    ) async -> BridgeResponse {
        let allowedKeys: Set<String> = ["method"]
        guard Set(request.args.keys).isSubset(of: allowedKeys) else {
            return invalidArg(request.requestId, "Unexpected argument in \(request.method)")
        }
        guard let method = request.args["method"]?.stringValue,
              !method.isEmpty,
              method.count <= 64 else {
            return invalidArg(request.requestId, "Missing or invalid method argument")
        }

        switch request.method {
        case "capabilities.describe":
            guard matchesFullRegex(method, pattern: "^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$") else {
                return invalidArg(request.requestId, "Invalid method or namespace pattern: \(method)")
            }
            let matched: [CapabilityMetadata]
            if method.contains(".") {
                matched = Self.registryMetadataById[method].map { [$0] } ?? []
            } else {
                let prefix = "\(method)."
                matched = Self.registryMetadata.filter { $0.id.hasPrefix(prefix) }
            }
            guard !matched.isEmpty else {
                return .failure(
                    requestId: request.requestId,
                    error: SmushError(
                        code: .NOT_FOUND,
                        message: "Unknown capability method or namespace: \(method)"
                    )
                )
            }
            return .success(
                requestId: request.requestId,
                result: .object(["methods": .array(matched.map(\.jsonValue))])
            )

        case "capabilities.status":
            guard matchesFullRegex(method, pattern: "^[a-z][a-zA-Z]*\\.[a-z][a-zA-Z]*$") else {
                return invalidArg(request.requestId, "Invalid capability method id: \(method)")
            }
            guard let meta = Self.registryMetadataById[method] else {
                return .failure(
                    requestId: request.requestId,
                    error: SmushError(code: .NOT_FOUND, message: "Unknown capability method: \(method)")
                )
            }
            let supported = Self.implementedMethods.contains(method)
            let granted = meta.grant.map { grants.contains(method) || grants.contains($0) } ?? true
            let configured: Bool
            if !supported {
                configured = false
            } else if method == "outbox.enqueue" {
                let resolvedServerId = context.serverId ?? currentPairing?.serverId
                configured = !(resolvedServerId ?? "").isEmpty && resolvedServerId != "local-server"
            } else if Self.serverBackedMethods.contains(method) {
                let resolvedUuid = await resolveAppUuid(for: context)
                configured = serverClient != nil && resolvedUuid != nil
            } else if Self.hostUIBackedMethods.contains(method) {
                configured = hostUI != nil
            } else {
                configured = true
            }
            let online = true
            let offlineOk = meta.location == "device" || online
            let available = supported && configured && granted && offlineOk

            let reason: String?
            if !supported {
                reason = "not_supported"
            } else if !granted {
                reason = "not_granted"
            } else if !configured {
                reason = "not_configured"
            } else if !offlineOk {
                reason = "offline"
            } else {
                reason = nil
            }

            var result: [String: JSONValue] = [
                "supported": .bool(supported),
                "configured": .bool(configured),
                "granted": .bool(granted),
                "online": .bool(online),
                "available": .bool(available)
            ]
            if let reason {
                result["reason"] = .string(reason)
            }
            return .success(requestId: request.requestId, result: .object(result))

        default:
            return .failure(
                requestId: request.requestId,
                error: SmushError(code: .UNAVAILABLE, message: "Unknown capabilities method")
            )
        }
    }

    private func handleDB(_ request: BridgeRequest, context: AppContext) -> BridgeResponse {
        guard isSafeAppId(context.appId) else {
            return invalidArg(request.requestId, "Invalid appId for db")
        }

        do {
            try rejectSymbolicStoragePath(appId: context.appId)
            let db = try openDatabase(for: context.appId)
            let collections = AppCollections(storageDB: db)

            switch request.method {
            case "db.collections":
                guard request.args.isEmpty else {
                    return invalidArg(request.requestId, "db.collections takes no arguments")
                }
                let items = try collections.collections()
                let encoded: [JSONValue] = items.map { info in
                    .object([
                        "name": .string(info.name),
                        "primaryKey": .string(info.primaryKey),
                        "fields": .array(info.fields.map { field in
                            .object([
                                "name": .string(field.name),
                                "type": .string(field.type.rawValue),
                                "indexed": .bool(field.indexed),
                                "required": .bool(field.required)
                            ])
                        }),
                        "recordCount": .number(Double(info.recordCount))
                    ])
                }
                return .success(requestId: request.requestId, result: .array(encoded))

            case "db.createCollection":
                let allowedKeys: Set<String> = ["name", "fields", "primaryKey"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in db.createCollection")
                }
                guard let name = request.args["name"]?.stringValue,
                      let rawFields = request.args["fields"]?.objectValue else {
                    return invalidArg(request.requestId, "name and fields object are required")
                }
                let primaryKey: String
                if let rawPK = request.args["primaryKey"] {
                    guard let pkStr = rawPK.stringValue else {
                        return invalidArg(request.requestId, "primaryKey must be a string")
                    }
                    primaryKey = pkStr
                } else {
                    primaryKey = "id"
                }
                let fields = try parseCollectionFields(rawFields)
                let res = try collections.createCollection(name: name, fields: fields, primaryKey: primaryKey)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "name": .string(res.name),
                        "created": .bool(res.created),
                        "version": .number(Double(res.version))
                    ])
                )

            case "db.query":
                let allowedKeys: Set<String> = ["collection", "where", "orderBy", "limit", "cursor"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in db.query")
                }
                guard let collection = request.args["collection"]?.stringValue else {
                    return invalidArg(request.requestId, "collection is required")
                }
                let whereClauses = try parseWhereClauses(request.args["where"])
                let orderBy = try parseOrderByClauses(request.args["orderBy"])
                let limit: Int
                if let rawLimit = request.args["limit"] {
                    guard let intLimit = rawLimit.intValue,
                          (1...AppCollections.maxQueryLimit).contains(intLimit) else {
                        return invalidArg(
                            request.requestId,
                            "limit must be an integer in 1..\(AppCollections.maxQueryLimit)"
                        )
                    }
                    limit = intLimit
                } else {
                    limit = AppCollections.maxQueryLimit
                }
                let offset = try parseQueryCursor(request.args["cursor"])
                let res = try collections.query(
                    collection: collection,
                    whereClauses: whereClauses,
                    orderBy: orderBy,
                    limit: limit,
                    offset: offset
                )
                var resultObj: [String: JSONValue] = [
                    "records": .array(res.records.map { .object($0) }),
                    "truncated": .bool(res.truncated)
                ]
                if let nextCursor = res.nextCursor {
                    resultObj["nextCursor"] = .string(nextCursor)
                }
                return .success(requestId: request.requestId, result: .object(resultObj))

            case "db.insert":
                let allowedKeys: Set<String> = ["collection", "record"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in db.insert")
                }
                guard let collection = request.args["collection"]?.stringValue,
                      let record = request.args["record"]?.objectValue else {
                    return invalidArg(request.requestId, "collection and record object are required")
                }
                let res = try collections.insert(collection: collection, record: record)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "id": .string(res.id),
                        "created": .bool(res.created)
                    ])
                )

            case "db.update":
                let allowedKeys: Set<String> = ["collection", "id", "patch"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in db.update")
                }
                guard let collection = request.args["collection"]?.stringValue,
                      let id = request.args["id"]?.stringValue,
                      let patch = request.args["patch"]?.objectValue else {
                    return invalidArg(request.requestId, "collection, id, and patch object are required")
                }
                let res = try collections.update(collection: collection, id: id, patch: patch)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "id": .string(res.id),
                        "updated": .bool(res.updated)
                    ])
                )

            case "db.delete":
                let allowedKeys: Set<String> = ["collection", "id"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in db.delete")
                }
                guard let collection = request.args["collection"]?.stringValue,
                      let id = request.args["id"]?.stringValue else {
                    return invalidArg(request.requestId, "collection and id are required")
                }
                let res = try collections.delete(collection: collection, id: id)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "id": .string(res.id),
                        "deleted": .bool(res.deleted)
                    ])
                )

            case "db.transaction":
                let allowedKeys: Set<String> = ["ops"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in db.transaction")
                }
                let ops = try parseTransactionOps(request.args["ops"])
                let count = try collections.applyTransaction(ops: ops)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "applied": .bool(true),
                        "count": .number(Double(count))
                    ])
                )

            default:
                return .failure(
                    requestId: request.requestId,
                    error: SmushError(code: .UNAVAILABLE, message: "Unknown db method")
                )
            }
        } catch let err as SmushError {
            return .failure(requestId: request.requestId, error: err)
        } catch {
            return .failure(
                requestId: request.requestId,
                error: SmushError(code: .INTERNAL, message: "DB error: \(error.localizedDescription)")
            )
        }
    }

    private func parseCollectionFields(_ rawFields: [String: JSONValue]) throws -> [AppCollections.FieldDefinition] {
        guard (1...AppCollections.maxFields).contains(rawFields.count) else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "fields must have 1..\(AppCollections.maxFields) entries")
        }
        let allowedDefKeys: Set<String> = ["type", "indexed", "required"]
        var result: [AppCollections.FieldDefinition] = []
        result.reserveCapacity(rawFields.count)
        for (name, rawDef) in rawFields {
            guard let def = rawDef.objectValue,
                  Set(def.keys).isSubset(of: allowedDefKeys),
                  let typeStr = def["type"]?.stringValue,
                  let fieldType = AppCollections.FieldType(rawValue: typeStr) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid definition for field '\(name)'")
            }
            let indexed: Bool
            if let rawIndexed = def["indexed"] {
                guard let val = rawIndexed.boolValue else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "Field '\(name)' indexed must be boolean")
                }
                indexed = val
            } else {
                indexed = false
            }
            let required: Bool
            if let rawRequired = def["required"] {
                guard let val = rawRequired.boolValue else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "Field '\(name)' required must be boolean")
                }
                required = val
            } else {
                required = false
            }
            result.append(AppCollections.FieldDefinition(
                name: name,
                type: fieldType,
                indexed: indexed,
                required: required
            ))
        }
        return result
    }

    private func parseWhereClauses(_ raw: JSONValue?) throws -> [AppCollections.WhereClause] {
        guard let raw else { return [] }
        guard let items = raw.arrayValue,
              (1...AppCollections.maxWhereClauses).contains(items.count) else {
            throw SmushError(
                code: .INVALID_ARGUMENT,
                message: "where must be an array of 1..\(AppCollections.maxWhereClauses) clauses"
            )
        }
        let allowedKeys: Set<String> = ["field", "op", "value"]
        var clauses: [AppCollections.WhereClause] = []
        clauses.reserveCapacity(items.count)
        for item in items {
            guard let obj = item.objectValue,
                  Set(obj.keys).isSubset(of: allowedKeys),
                  let field = obj["field"]?.stringValue,
                  let op = obj["op"]?.stringValue,
                  let value = obj["value"] else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid where clause")
            }
            // ADR-0037 rule 3: every clause value carries the write bounds, whatever the declared
            // column type (the registry states the same `$defs/jsonValue` for both paths). What is
            // *not* an error here is a value whose type contradicts the declaration, or a `datetime`
            // outside the rule 1 grammar: rules 1-2 make those never-match, which
            // `AppCollections.buildWhereFragment` answers with a predicate that cannot be true.
            try AppCollections.checkValueBounds(value)
            clauses.append(AppCollections.WhereClause(field: field, op: op, value: value))
        }
        return clauses
    }

    private func parseOrderByClauses(_ raw: JSONValue?) throws -> [AppCollections.OrderByClause] {
        guard let raw else { return [] }
        guard let items = raw.arrayValue,
              (1...AppCollections.maxOrderByClauses).contains(items.count) else {
            throw SmushError(
                code: .INVALID_ARGUMENT,
                message: "orderBy must be an array of 1..\(AppCollections.maxOrderByClauses) items"
            )
        }
        let allowedKeys: Set<String> = ["field", "dir"]
        var clauses: [AppCollections.OrderByClause] = []
        clauses.reserveCapacity(items.count)
        for item in items {
            guard let obj = item.objectValue,
                  Set(obj.keys).isSubset(of: allowedKeys),
                  let field = obj["field"]?.stringValue else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid orderBy item")
            }
            let descending: Bool
            if let rawDir = obj["dir"] {
                guard let dir = rawDir.stringValue, dir == "asc" || dir == "desc" else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "orderBy dir must be 'asc' or 'desc'")
                }
                descending = (dir == "desc")
            } else {
                descending = false
            }
            clauses.append(AppCollections.OrderByClause(field: field, descending: descending))
        }
        return clauses
    }

    private func parseQueryCursor(_ raw: JSONValue?) throws -> Int {
        guard let raw else { return 0 }
        guard let cursor = raw.stringValue,
              cursor.count <= 256,
              !cursor.isEmpty,
              cursor.allSatisfy({ $0.isASCII && $0.isNumber }),
              let offset = Int(cursor),
              offset >= 0 else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid query cursor")
        }
        return offset
    }

    private func parseTransactionOps(_ raw: JSONValue?) throws -> [AppCollections.TransactionOp] {
        guard let rawOps = raw?.arrayValue,
              (1...AppCollections.maxTransactionOps).contains(rawOps.count) else {
            throw SmushError(
                code: .INVALID_ARGUMENT,
                message: "ops must be an array of 1..\(AppCollections.maxTransactionOps) operations"
            )
        }
        var ops: [AppCollections.TransactionOp] = []
        ops.reserveCapacity(rawOps.count)
        for item in rawOps {
            guard let obj = item.objectValue,
                  let opKind = obj["op"]?.stringValue,
                  let collection = obj["collection"]?.stringValue else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid operation in db.transaction")
            }
            switch opKind {
            case "insert":
                let allowedKeys: Set<String> = ["op", "collection", "record"]
                guard Set(obj.keys).isSubset(of: allowedKeys),
                      let record = obj["record"]?.objectValue else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid insert operation in db.transaction")
                }
                ops.append(.insert(collection: collection, record: record))
            case "update":
                let allowedKeys: Set<String> = ["op", "collection", "id", "patch"]
                guard Set(obj.keys).isSubset(of: allowedKeys),
                      let id = obj["id"]?.stringValue,
                      let patch = obj["patch"]?.objectValue else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid update operation in db.transaction")
                }
                ops.append(.update(collection: collection, id: id, patch: patch))
            case "delete":
                let allowedKeys: Set<String> = ["op", "collection", "id"]
                guard Set(obj.keys).isSubset(of: allowedKeys),
                      let id = obj["id"]?.stringValue else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid delete operation in db.transaction")
                }
                ops.append(.delete(collection: collection, id: id))
            default:
                throw SmushError(code: .INVALID_ARGUMENT, message: "Unsupported db.transaction op: \(opKind)")
            }
        }
        return ops
    }

    private func matchesFullRegex(_ value: String, pattern: String) -> Bool {
        guard !value.contains("\n"), !value.contains("\r"), !value.contains("\0") else {
            return false
        }
        guard let range = value.range(of: pattern, options: .regularExpression) else {
            return false
        }
        return range == value.startIndex..<value.endIndex
    }

    private static let allowedToastKinds: Set<String> = ["info", "success", "warning", "failure"]
    private static let navigationScreenPattern = "^[a-z][a-zA-Z0-9]*(\\.[a-z][a-zA-Z0-9]*)*$"
    private static let appIdPattern = "^[a-z0-9]+(\\.[a-z0-9-]+)+$"

    private func handleVoice(_ request: BridgeRequest, context: AppContext) async -> BridgeResponse {
        if request.method == "voice.record", hostUI == nil {
            return .failure(requestId: request.requestId, error: SmushError(code: .UNAVAILABLE, message: "Host UI unavailable"))
        }
        if request.method == "voice.transcribe", serverClient == nil {
            return .failure(requestId: request.requestId, error: SmushError(code: .UNAVAILABLE, message: "Server client unavailable"))
        }
        guard isSafeAppId(context.appId) else { return invalidArg(request.requestId, "Invalid appId") }
        let directory = appDirectory(for: context.appId).appendingPathComponent("voice", isDirectory: true)
        do {
            try rejectSymbolicStoragePath(appId: context.appId)
            try AppFileSandbox.rejectSymbolicPathComponents([directory.path])
            if request.method == "voice.record" {
                guard Set(request.args.keys).isSubset(of: ["maxSeconds"]) else { return invalidArg(request.requestId, "Unexpected argument") }
                let seconds: Int
                if let raw = request.args["maxSeconds"] {
                    guard let value = raw.intValue, (1...120).contains(value) else { return invalidArg(request.requestId, "Invalid duration") }
                    seconds = value
                } else { seconds = 120 }
                guard let hostUI else { return .failure(requestId: request.requestId, error: SmushError(code: .UNAVAILABLE, message: "Host UI unavailable")) }
                let reservations = AppStorageReservations.shared
                let key = reservationKey(for: context.appId)
                let cap = try reservations.withLock { () throws -> Int in
                    try pruneVoiceRecordings(in: directory, now: nowProvider())
                    let remaining = maxStorageBytes - (try storageUsageBytes(appId: context.appId)) - reservations.reserved(key)
                    guard remaining >= 4096 else { throw SmushError(code: .QUOTA, message: "App storage quota exceeded") }
                    let cap = min(10_485_760, remaining)
                    reservations.add(cap, for: key)
                    return cap
                }
                defer { reservations.withLock { reservations.remove(cap, for: key) } }
                let recorded = await hostUI.record(appId: context.appId, maxSeconds: seconds, maxBytes: cap)
                guard let source = recorded.fileURL else {
                    return .failure(requestId: request.requestId, error: SmushError(code: .DENIED, message: "Microphone permission denied"))
                }
                defer { try? FileManager.default.removeItem(at: source) }
                if recorded.cancelled { return .success(requestId: request.requestId, result: .object(["cancelled": .bool(true)])) }
                let attrs = try FileManager.default.attributesOfItem(atPath: source.path)
                let bytes = (attrs[.size] as? NSNumber)?.intValue ?? 0
                guard bytes <= cap else { return .failure(requestId: request.requestId, error: SmushError(code: .QUOTA, message: "Recording exceeds size limit")) }
                try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
                try rejectSymbolicStoragePath(appId: context.appId)
                try AppFileSandbox.rejectSymbolicPathComponents([directory.path])
                let alphabet = Array("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-")
                var generator = SystemRandomNumberGenerator()
                let handle = String((0..<16).map { _ in alphabet.randomElement(using: &generator)! })
                let destination = directory.appendingPathComponent(handle + ".m4a")
                do {
                    try reservations.withLock { try FileManager.default.moveItem(at: source, to: destination) }
                } catch {
                    try? FileManager.default.removeItem(at: destination)
                    throw error
                }
                return .success(requestId: request.requestId, result: .object(["cancelled": .bool(false), "handle": .string(handle), "durationMs": .number(Double(max(0, min(120_000, recorded.durationMs)))), "bytes": .number(Double(bytes))]))
            }
            guard Set(request.args.keys).isSubset(of: ["handle", "provider"]), let handle = request.args["handle"]?.stringValue,
                  matchesFullRegex(handle, pattern: "^[A-Za-z0-9_-]{8,64}$") else { return invalidArg(request.requestId, "Invalid recording handle") }
            let provider: String
            if let raw = request.args["provider"] {
                guard let value = raw.stringValue, matchesFullRegex(value, pattern: "^[a-z][a-z0-9-]{0,63}$") else { return invalidArg(request.requestId, "Invalid provider") }
                provider = value
            } else { provider = "default" }
            let file = directory.appendingPathComponent(handle + ".m4a")
            try AppFileSandbox.rejectSymbolicPathComponents([file.path])
            guard FileManager.default.fileExists(atPath: file.path) else { return .failure(requestId: request.requestId, error: SmushError(code: .NOT_FOUND, message: "Recording not found")) }
            guard let serverClient, let uuid = await resolveAppUuid(for: context) else { return .failure(requestId: request.requestId, error: SmushError(code: .UNAVAILABLE, message: "Server client or app UUID unavailable")) }
            let audio = try Data(contentsOf: file)
            guard audio.count <= 10_485_760 else { return .failure(requestId: request.requestId, error: SmushError(code: .QUOTA, message: "Recording exceeds size limit")) }
            let result = try await serverClient.transcribe(audio: audio, provider: provider, appUuid: uuid)
            return .success(requestId: request.requestId, result: result)
        } catch let error as SmushError {
            return .failure(requestId: request.requestId, error: error)
        } catch {
            return .failure(requestId: request.requestId, error: DPoPServerCapabilityClient.mapError(error))
        }
    }

    private func handleHostUICapability(_ request: BridgeRequest, context: AppContext) async -> BridgeResponse {
        guard let hostUI else {
            return .failure(
                requestId: request.requestId,
                error: SmushError(
                    code: .UNAVAILABLE,
                    message: "Host UI is unavailable for \(request.method)",
                    retryable: false
                )
            )
        }

        do {
            switch request.method {
            case "voice.dictate":
                guard Set(request.args.keys).isSubset(of: ["mode", "prompt", "maxSeconds"]) else {
                    return invalidArg(request.requestId, "Unexpected argument in voice.dictate")
                }
                if let rawMode = request.args["mode"] {
                    guard let mode = rawMode.stringValue, ["capture", "short"].contains(mode) else {
                        return invalidArg(request.requestId, "Invalid dictation mode")
                    }
                }
                var prompt: String?
                if let rawPrompt = request.args["prompt"] {
                    guard let value = rawPrompt.stringValue, (1...256).contains(value.unicodeScalars.count) else {
                        return invalidArg(request.requestId, "Dictation prompt must be 1..256 characters")
                    }
                    prompt = value
                }
                var maxSeconds = 120
                if let rawSeconds = request.args["maxSeconds"] {
                    guard let value = rawSeconds.intValue, (1...120).contains(value) else {
                        return invalidArg(request.requestId, "Dictation duration must be 1..120 seconds")
                    }
                    maxSeconds = value
                }
                let dictated = await hostUI.dictate(appId: context.appId, prompt: prompt, maxSeconds: maxSeconds)
                var result: [String: JSONValue] = ["cancelled": .bool(dictated.cancelled), "source": .string("typed")]
                if let text = dictated.text {
                    result["text"] = .string(String(String.UnicodeScalarView(text.unicodeScalars.prefix(32768))))
                }
                return .success(requestId: request.requestId, result: .object(result))

            case "ui.toast":
                let allowedKeys: Set<String> = ["message", "kind"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in ui.toast")
                }
                guard let message = request.args["message"]?.stringValue,
                      !message.isEmpty,
                      message.count <= 512,
                      message.utf8.count <= 512 else {
                    return invalidArg(request.requestId, "ui.toast requires a message of 1..512 bytes")
                }
                if let rawKind = request.args["kind"] {
                    guard let kind = rawKind.stringValue, Self.allowedToastKinds.contains(kind) else {
                        return invalidArg(request.requestId, "Invalid toast kind")
                    }
                }
                await hostUI.showToast(appId: context.appId, text: message, durationMs: nil)
                return .success(requestId: request.requestId, result: .object(["shown": .bool(true)]))

            case "ui.alert":
                let allowedKeys: Set<String> = ["title", "message", "buttons"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in ui.alert")
                }
                guard let title = request.args["title"]?.stringValue,
                      !title.isEmpty,
                      title.count <= 256 else {
                    return invalidArg(request.requestId, "ui.alert requires a title of 1..256 characters")
                }
                let message: String?
                if let rawMessage = request.args["message"] {
                    guard let msg = rawMessage.stringValue, msg.count <= 4096 else {
                        return invalidArg(request.requestId, "ui.alert message must be a string up to 4096 characters")
                    }
                    message = msg
                } else {
                    message = nil
                }
                let buttons: [String]
                if let rawButtons = request.args["buttons"] {
                    guard let items = rawButtons.arrayValue, (1...3).contains(items.count) else {
                        return invalidArg(request.requestId, "ui.alert buttons must contain 1..3 labels")
                    }
                    var parsed: [String] = []
                    parsed.reserveCapacity(items.count)
                    for item in items {
                        guard let label = item.stringValue, !label.isEmpty, label.count <= 64 else {
                            return invalidArg(request.requestId, "Each ui.alert button label must be 1..64 characters")
                        }
                        parsed.append(label)
                    }
                    buttons = parsed
                } else {
                    buttons = ["OK"]
                }

                let chosenIndex = await hostUI.showAlert(
                    appId: context.appId,
                    title: title,
                    message: message,
                    buttons: buttons
                )
                if let idx = chosenIndex {
                    if idx == -1 {
                        return .success(
                            requestId: request.requestId,
                            result: .object(["index": .number(-1), "dismissed": .bool(true)])
                        )
                    }
                    guard (0..<buttons.count).contains(idx) else {
                        return .failure(
                            requestId: request.requestId,
                            error: SmushError(code: .INTERNAL, message: "Invalid alert button index \(idx)")
                        )
                    }
                    return .success(
                        requestId: request.requestId,
                        result: .object([
                            "index": .number(Double(idx)),
                            "label": .string(buttons[idx]),
                            "dismissed": .bool(false)
                        ])
                    )
                }
                return .success(
                    requestId: request.requestId,
                    result: .object(["index": .number(-1), "dismissed": .bool(true)])
                )

            case "navigation.push", "navigation.replace":
                let allowedKeys: Set<String> = ["screen", "params"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in \(request.method)")
                }
                guard let screen = request.args["screen"]?.stringValue,
                      !screen.isEmpty,
                      screen.count <= 128,
                      matchesFullRegex(screen, pattern: Self.navigationScreenPattern) else {
                    return invalidArg(request.requestId, "Invalid or missing navigation screen")
                }
                let params = try parseNavigationParams(request.args["params"])
                let action: NavigationAction = request.method == "navigation.push"
                    ? .push(screen: screen, params: params)
                    : .replace(screen: screen, params: params)
                let result = try await hostUI.navigate(appId: context.appId, action: action)
                return .success(requestId: request.requestId, result: result)

            case "navigation.pop":
                guard request.args.isEmpty else {
                    return invalidArg(request.requestId, "navigation.pop takes no arguments")
                }
                let result = try await hostUI.navigate(appId: context.appId, action: .pop)
                return .success(requestId: request.requestId, result: result)

            case "navigation.openApp":
                let allowedKeys: Set<String> = ["appId", "screen", "params"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in navigation.openApp")
                }
                guard let targetAppId = request.args["appId"]?.stringValue,
                      !targetAppId.isEmpty,
                      targetAppId.count <= 128,
                      matchesFullRegex(targetAppId, pattern: Self.appIdPattern) else {
                    return invalidArg(request.requestId, "Invalid or missing target appId")
                }
                if let rawScreen = request.args["screen"] {
                    guard let screen = rawScreen.stringValue,
                          !screen.isEmpty,
                          screen.count <= 128,
                          matchesFullRegex(screen, pattern: Self.navigationScreenPattern) else {
                        return invalidArg(request.requestId, "Invalid navigation screen")
                    }
                }
                _ = try parseNavigationParams(request.args["params"])
                try await hostUI.openApp(appId: context.appId, targetAppId: targetAppId)
                return .success(requestId: request.requestId, result: .object(["opened": .bool(true)]))

            case "apps.listInstalled":
                guard request.args.isEmpty else {
                    return invalidArg(request.requestId, "apps.listInstalled takes no arguments")
                }
                let apps = await hostUI.listInstalledApps()
                return .success(requestId: request.requestId, result: .array(Array(apps.prefix(256))))

            default:
                return .failure(
                    requestId: request.requestId,
                    error: SmushError(code: .UNAVAILABLE, message: "Unsupported host UI method: \(request.method)")
                )
            }
        } catch let err as SmushError {
            return .failure(requestId: request.requestId, error: err)
        } catch {
            return .failure(
                requestId: request.requestId,
                error: SmushError(code: .INTERNAL, message: "Host UI error: \(error.localizedDescription)")
            )
        }
    }

    private func parseNavigationParams(_ raw: JSONValue?) throws -> [String: JSONValue]? {
        guard let raw else { return nil }
        guard let obj = raw.objectValue, obj.count <= 64 else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Navigation params must be an object with at most 64 keys")
        }
        for (key, value) in obj {
            guard key.count <= 64, isValidNavigationJSONValue(value) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid navigation param '\(key)'")
            }
        }
        return obj
    }

    private func isValidNavigationJSONValue(_ value: JSONValue, depth: Int = 0) -> Bool {
        guard depth <= 32 else { return false }
        switch value {
        case .null, .bool:
            return true
        case .number(let num):
            return num.isFinite
        case .string(let str):
            return str.count <= 262_144
        case .array(let items):
            return items.count <= 1024 && items.allSatisfy { isValidNavigationJSONValue($0, depth: depth + 1) }
        case .object(let obj):
            return obj.count <= 1024 && obj.allSatisfy {
                $0.key.count <= 256 && isValidNavigationJSONValue($0.value, depth: depth + 1)
            }
        }
    }

    private func handleServerCapability(_ request: BridgeRequest, context: AppContext) async -> BridgeResponse {
        guard let serverClient else {
            return .failure(
                requestId: request.requestId,
                error: SmushError(
                    code: .UNAVAILABLE,
                    message: "Server capability client is unavailable for \(request.method)",
                    retryable: false
                )
            )
        }

        let argsValue = JSONValue.object(request.args)
        do {
            try DPoPServerCapabilityClient.validateArgs(method: request.method, args: argsValue)
        } catch let err as SmushError {
            return .failure(requestId: request.requestId, error: err)
        } catch {
            return invalidArg(request.requestId, error.localizedDescription)
        }

        guard let resolvedUuid = await resolveAppUuid(for: context) else {
            return .failure(
                requestId: request.requestId,
                error: SmushError(
                    code: .UNAVAILABLE,
                    message: "App server UUID is unavailable for \(request.method)",
                    retryable: false
                )
            )
        }

        let idempotencyKey = DPoPServerCapabilityClient.resolvedIdempotencyKey(
            method: request.method,
            args: argsValue,
            explicit: nil
        )

        do {
            let result = try await serverClient.call(
                method: request.method,
                args: argsValue,
                appId: context.appId,
                appUuid: resolvedUuid,
                idempotencyKey: idempotencyKey
            )
            return .success(requestId: request.requestId, result: result)
        } catch let err as SmushError {
            return .failure(requestId: request.requestId, error: err)
        } catch {
            return .failure(requestId: request.requestId, error: DPoPServerCapabilityClient.mapError(error))
        }
    }

    private func resolveAppUuid(for context: AppContext) async -> String? {
        let candidate: String?
        if let ctxUuid = context.appUuid, !ctxUuid.isEmpty {
            candidate = ctxUuid
        } else if let releaseCache {
            candidate = (try? await releaseCache.state(for: context.appId))?.appUuid
        } else {
            candidate = nil
        }
        guard let candidate,
              !candidate.isEmpty,
              !candidate.contains("\n"),
              let parsed = UUID(uuidString: candidate) else {
            return nil
        }
        return parsed.uuidString.lowercased()
    }

    private func resolveOutbox() throws -> Outbox {
        if let existing = outboxInstance {
            return existing
        }
        let dbURL = baseDirectory.appendingPathComponent("outbox.sqlite", isDirectory: false)
        let store = try SQLiteOutboxStore(dbURL: dbURL)
        let created = Outbox(store: store)
        self.outboxStore = store
        self.outboxInstance = created
        return created
    }

    private func handleOutbox(_ request: BridgeRequest, context: AppContext) async -> BridgeResponse {
        guard isSafeAppId(context.appId) else {
            return invalidArg(request.requestId, "Invalid appId for outbox")
        }

        do {
            let outbox = try resolveOutbox()

            switch request.method {
            case "outbox.enqueue":
                let allowedKeys: Set<String> = ["operation", "payload", "idempotencyKey", "target"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in outbox.enqueue")
                }
                guard let operation = request.args["operation"]?.stringValue,
                      let payloadValue = request.args["payload"],
                      let idempotencyKey = request.args["idempotencyKey"]?.stringValue else {
                    return invalidArg(request.requestId, "Missing required outbox.enqueue arguments")
                }
                let target: String?
                if let rawTarget = request.args["target"], rawTarget != .null {
                    guard let t = rawTarget.stringValue else {
                        return invalidArg(request.requestId, "target must be a string")
                    }
                    target = t
                } else {
                    target = nil
                }

                let encodedPayload = try Outbox.encodePayloadJSON(payloadValue)
                guard let resolvedServerId = context.serverId ?? currentPairing?.serverId,
                      !resolvedServerId.isEmpty, resolvedServerId != "local-server" else {
                    throw SmushError(code: .UNAVAILABLE, message: "Server pairing is required for outbox enqueue")
                }
                let resolvedDeviceId = context.deviceId != "local-device"
                    ? context.deviceId
                    : (currentPairing?.deviceId ?? context.deviceId)
                let pairing = OutboxPairing(serverId: resolvedServerId, deviceId: resolvedDeviceId)

                let item = try await outbox.enqueue(
                    appId: context.appId,
                    appUuid: context.appUuid,
                    pairing: pairing,
                    generation: context.generation,
                    operation: operation,
                    payload: encodedPayload,
                    idempotencyKey: idempotencyKey,
                    target: target
                )
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "id": .string(item.id),
                        "status": .string(item.bridgeStatus)
                    ])
                )

            case "outbox.status":
                let allowedKeys: Set<String> = ["id"]
                guard Set(request.args.keys).isSubset(of: allowedKeys) else {
                    return invalidArg(request.requestId, "Unexpected argument in outbox.status")
                }
                let filterId: String?
                if let rawId = request.args["id"], rawId != .null {
                    guard let idStr = rawId.stringValue, Outbox.isValidUUID(idStr) else {
                        return invalidArg(request.requestId, "Invalid outbox item id")
                    }
                    filterId = idStr
                } else {
                    filterId = nil
                }

                let snapshot = try await outbox.status(appId: context.appId, id: filterId)
                let encodedItems: [JSONValue] = snapshot.items.map { item in
                    var obj: [String: JSONValue] = [
                        "id": .string(item.id),
                        "operation": .string(item.operation),
                        "status": .string(item.bridgeStatus),
                        "attempts": .number(Double(item.attempts)),
                        "capturedAt": .string(Outbox.formatRFC3339(milliseconds: item.createdAtMs))
                    ]
                    if let target = item.target {
                        obj["target"] = .string(target)
                    }
                    if item.nextAttemptAtMs > 0 {
                        obj["nextAttemptAt"] = .string(Outbox.formatRFC3339(milliseconds: item.nextAttemptAtMs))
                    }
                    if let lastError = item.lastError {
                        obj["error"] = .string(lastError)
                    }
                    return .object(obj)
                }
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "items": .array(encodedItems),
                        "pending": .number(Double(snapshot.pending))
                    ])
                )

            case "outbox.retry":
                let allowedKeys: Set<String> = ["id"]
                guard Set(request.args.keys).isSubset(of: allowedKeys),
                      let id = request.args["id"]?.stringValue,
                      Outbox.isValidUUID(id) else {
                    return invalidArg(request.requestId, "Missing or invalid outbox item id")
                }
                let item = try await outbox.retry(appId: context.appId, id: id)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "id": .string(item.id),
                        "status": .string(item.bridgeStatus)
                    ])
                )

            case "outbox.cancel":
                let allowedKeys: Set<String> = ["id"]
                guard Set(request.args.keys).isSubset(of: allowedKeys),
                      let id = request.args["id"]?.stringValue,
                      Outbox.isValidUUID(id) else {
                    return invalidArg(request.requestId, "Missing or invalid outbox item id")
                }
                let item = try await outbox.cancel(appId: context.appId, id: id)
                return .success(
                    requestId: request.requestId,
                    result: .object([
                        "id": .string(item.id),
                        "status": .string(item.bridgeStatus)
                    ])
                )

            default:
                return .failure(
                    requestId: request.requestId,
                    error: SmushError(code: .UNAVAILABLE, message: "Unknown outbox method")
                )
            }
        } catch let err as SmushError {
            return .failure(requestId: request.requestId, error: err)
        } catch {
            return .failure(
                requestId: request.requestId,
                error: SmushError(code: .INTERNAL, message: "Outbox error: \(error.localizedDescription)")
            )
        }
    }

    func armDiskFullForTesting(appId: String) throws -> Int {
        guard isSafeAppId(appId) else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid appId for storage")
        }
        let db = try openDatabase(for: appId)
        let pageCount = try db.currentPageCountForTesting()
        return try db.setMaxPageCountForTesting(pageCount)
    }

    func restoreDiskFullForTesting(appId: String) throws {
        guard isSafeAppId(appId) else { return }
        if let db = databases[appId] {
            _ = try db.setMaxPageCountForTesting(nil)
        }
    }

    private func openDatabase(for appId: String) throws -> AppStorageDB {
        if let existing = databases[appId] {
            return existing
        }
        try rejectSymbolicStoragePath(appId: appId)
        let dbURL = appDirectory(for: appId).appendingPathComponent("storage.sqlite", isDirectory: false)
        let filesDir = filesDirectory(for: appId)
        let voiceDir = appDirectory(for: appId).appendingPathComponent("voice", isDirectory: true)
        let reservationKey = reservationKey(for: appId)
        let db = try AppStorageDB(
            dbURL: dbURL,
            maxStorageBytes: maxStorageBytes,
            externalUsedBytes: { try AppFileSandbox.totalStoredBytes(in: filesDir) + AppFileSandbox.totalStoredBytes(in: voiceDir) + AppStorageReservations.shared.reserved(reservationKey) }
        )
        databases[appId] = db
        return db
    }

    private func existingDatabaseStoredBytes(for appId: String) throws -> Int {
        if let db = databases[appId] {
            return try db.totalStoredBytes()
        }
        let dbURL = appDirectory(for: appId).appendingPathComponent("storage.sqlite", isDirectory: false)
        guard FileManager.default.fileExists(atPath: dbURL.path) else {
            return 0
        }
        let db = try openDatabase(for: appId)
        return try db.totalStoredBytes()
    }

    private func fileSandbox(for appId: String) -> AppFileSandbox {
        AppFileSandbox(
            baseDirectory: baseDirectory,
            rootComponents: ["apps", appId, "files"],
            maxStorageBytes: maxStorageBytes
        )
    }

    private func reservationKey(for appId: String) -> String {
        appDirectory(for: appId).standardizedFileURL.path
    }

    private func voiceBytes(for appId: String) throws -> Int {
        try AppFileSandbox.totalStoredBytes(in: appDirectory(for: appId).appendingPathComponent("voice", isDirectory: true))
    }

    private func pruneVoiceRecordings(in directory: URL, now: Date) throws {
        let fm = FileManager.default
        guard fm.fileExists(atPath: directory.path) else { return }
        try AppFileSandbox.rejectSymbolicPathComponents([directory.path])
        let urls = try fm.contentsOfDirectory(at: directory, includingPropertiesForKeys: [.isRegularFileKey, .isSymbolicLinkKey, .contentModificationDateKey])
        var recordings: [(URL, Date)] = []
        for url in urls where url.pathExtension == "m4a" {
            let values = try url.resourceValues(forKeys: [.isRegularFileKey, .isSymbolicLinkKey, .contentModificationDateKey])
            guard values.isSymbolicLink != true, values.isRegularFile == true else { continue }
            recordings.append((url, values.contentModificationDate ?? .distantPast))
        }
        recordings.sort { $0.1 > $1.1 }
        for (index, item) in recordings.enumerated() where index >= 20 || now.timeIntervalSince(item.1) > 7 * 24 * 3600 {
            try fm.removeItem(at: item.0)
        }
    }

    // flock serializes read-modify-write across broker instances and processes.
    func consumeNotificationSlot(appId: String, now: Date) throws -> Bool {
        guard isSafeAppId(appId) else { throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid appId") }
        try rejectSymbolicStoragePath(appId: appId)
        let directory = appDirectory(for: appId)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let lockPath = directory.appendingPathComponent("notifications.lock").path
        let dataURL = directory.appendingPathComponent("notifications.json")
        try AppFileSandbox.rejectSymbolicPathComponents([lockPath, dataURL.path])
        let fd = Darwin.open(lockPath, O_CREAT | O_RDWR | O_NOFOLLOW, mode_t(0o600))
        guard fd >= 0 else { throw SmushError(code: .INTERNAL, message: "Unable to open notification lock") }
        defer { _ = Darwin.close(fd) }
        guard flock(fd, LOCK_EX) == 0 else { throw SmushError(code: .INTERNAL, message: "Unable to lock notification store") }
        defer { _ = flock(fd, LOCK_UN) }
        let times: [Double]
        if FileManager.default.fileExists(atPath: dataURL.path) {
            times = try JSONDecoder().decode([Double].self, from: Data(contentsOf: dataURL))
        } else { times = [] }
        let current = now.timeIntervalSince1970
        var recent = times.filter { current - $0 < 3600 }
        guard recent.count < 10 else { return false }
        recent.append(current)
        try JSONEncoder().encode(recent).write(to: dataURL, options: .atomic)
        return true
    }

    private func filesDirectory(for appId: String) -> URL {
        appDirectory(for: appId).appendingPathComponent("files", isDirectory: true)
    }

    /// AC-07: an app's storage path is derived from its appId, so opening or wiping app data
    /// must refuse whenever any component of that path (the apps root, the app directory, the
    /// SQLite file, or the files sandbox root) has been replaced by a symbolic link. Without this,
    /// a link planted inside app A's directory silently redirects A's data into app B's namespace.
    private func rejectSymbolicStoragePath(appId: String) throws {
        let appsRoot = baseDirectory.appendingPathComponent("apps", isDirectory: true)
        let appDir = appDirectory(for: appId)
        try AppFileSandbox.rejectSymbolicPathComponents([
            appsRoot.path,
            appDir.path,
            appDir.appendingPathComponent("storage.sqlite", isDirectory: false).path,
            filesDirectory(for: appId).path
        ])
    }

    private func appDirectory(for appId: String) -> URL {
        baseDirectory
            .appendingPathComponent("apps", isDirectory: true)
            .appendingPathComponent(appId, isDirectory: true)
    }

    private func handleHaptics(_ request: BridgeRequest) async -> BridgeResponse {
        let pattern = request.args["pattern"]?.stringValue
            ?? request.args["style"]?.stringValue
            ?? "click"
        await Self.triggerHaptic(pattern: pattern)
        return .success(requestId: request.requestId, result: .object(["played": .bool(true)]))
    }

    @MainActor
    private static func triggerHaptic(pattern: String) {
        #if os(watchOS)
        let type: WKHapticType
        switch pattern {
        case "success": type = .success
        case "failure": type = .failure
        case "warning": type = .notification
        case "start": type = .start
        case "stop": type = .stop
        default: type = .click
        }
        WKInterfaceDevice.current().play(type)
        #elseif os(iOS)
        switch pattern {
        case "success":
            UINotificationFeedbackGenerator().notificationOccurred(.success)
        case "failure":
            UINotificationFeedbackGenerator().notificationOccurred(.error)
        case "warning":
            UINotificationFeedbackGenerator().notificationOccurred(.warning)
        case "start":
            UIImpactFeedbackGenerator(style: .light).impactOccurred()
        case "stop":
            UIImpactFeedbackGenerator(style: .heavy).impactOccurred()
        default:
            UIImpactFeedbackGenerator(style: .medium).impactOccurred()
        }
        #else
        _ = pattern
        #endif
    }

    private func invalidArg(_ requestId: String, _ message: String) -> BridgeResponse {
        .failure(requestId: requestId, error: SmushError(code: .INVALID_ARGUMENT, message: message))
    }

    private func isSafeAppId(_ appId: String) -> Bool {
        guard !appId.isEmpty, appId.count <= 128, !appId.contains("..") else { return false }
        // "." resolves to the shared apps root, which would place one app's database among every
        // other app's namespace (and let wipeStorage remove all apps). Leading/trailing dots are
        // not produced by reverse-DNS app ids, so rejecting them costs nothing.
        guard !appId.hasPrefix("."), !appId.hasSuffix(".") else { return false }
        guard let range = appId.range(of: "^[a-zA-Z0-9._-]+$", options: .regularExpression) else { return false }
        return range == appId.startIndex..<appId.endIndex
    }

    private func isValidStorageKey(_ key: String) -> Bool {
        guard !key.isEmpty, key.count <= 256 else { return false }
        guard let range = key.range(of: "^[A-Za-z0-9_.:-]+$", options: .regularExpression) else { return false }
        return range == key.startIndex..<key.endIndex
    }

    private func isValidStoragePrefix(_ prefix: String) -> Bool {
        guard prefix.count <= 256 else { return false }
        if prefix.isEmpty { return true }
        guard let range = prefix.range(of: "^[A-Za-z0-9_.:-]+$", options: .regularExpression) else { return false }
        return range == prefix.startIndex..<prefix.endIndex
    }
}
