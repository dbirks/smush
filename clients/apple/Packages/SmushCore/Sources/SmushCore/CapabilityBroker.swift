import Foundation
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
    private let nowProvider: @Sendable () -> Date

    public init(
        baseDirectory: URL? = nil,
        profile: TreeProfile = .watch,
        maxStorageBytes: Int? = nil,
        outbox: Outbox? = nil,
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
        self.nowProvider = nowProvider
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

    public func appendHostLog(appId: String, level: String, message: String) {
        logRing.append(LogEntry(appId: appId, level: level, message: message))
        if logRing.count > maxLogEntries {
            logRing.removeFirst(logRing.count - maxLogEntries)
        }
    }

    public func storageUsageBytes(appId: String) throws -> Int {
        guard isSafeAppId(appId) else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid appId for storage")
        }
        let db = try openDatabase(for: appId)
        return try db.totalStoredBytes()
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
            return handleStorage(request, context: context)

        case "haptics.play":
            return await handleHaptics(request)

        case "outbox.enqueue", "outbox.status", "outbox.cancel", "outbox.retry":
            guard grants.contains(request.method) || grants.contains("outbox") else {
                return denied(request.requestId, grant: "outbox")
            }
            return await handleOutbox(request, context: context)

        default:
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
        appendHostLog(appId: context.appId, level: level, message: message)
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

    private func openDatabase(for appId: String) throws -> AppStorageDB {
        if let existing = databases[appId] {
            return existing
        }
        try rejectSymbolicStoragePath(appId: appId)
        let dbURL = appDirectory(for: appId).appendingPathComponent("storage.sqlite", isDirectory: false)
        let db = try AppStorageDB(dbURL: dbURL, maxStorageBytes: maxStorageBytes)
        databases[appId] = db
        return db
    }

    /// AC-07: an app's storage path is derived from its appId, so opening or wiping app data
    /// must refuse whenever any component of that path (the apps root, the app directory, or the
    /// SQLite file itself) has been replaced by a symbolic link. Without this, a link planted
    /// inside app A's directory silently redirects A's rows into app B's database.
    private func rejectSymbolicStoragePath(appId: String) throws {
        let appsRoot = baseDirectory.appendingPathComponent("apps", isDirectory: true)
        let appDir = appDirectory(for: appId)
        let candidates = [
            appsRoot.path,
            appDir.path,
            appDir.appendingPathComponent("storage.sqlite", isDirectory: false).path
        ]
        for path in candidates {
            if let destination = try? FileManager.default.destinationOfSymbolicLink(atPath: path),
               !destination.isEmpty {
                throw SmushError(
                    code: .DENIED,
                    message: "App storage path is a symbolic link",
                    retryable: false
                )
            }
        }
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
