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

        public init(
            appId: String,
            deviceId: String = "local-device",
            generation: Int = 1,
            platform: String = Self.defaultPlatform,
            screenClass: String = Self.defaultScreenClass,
            grantedCapabilities: Set<String> = ["storage.local", "haptics", "log", "device"]
        ) {
            self.appId = appId
            self.deviceId = deviceId
            self.generation = generation
            self.platform = platform
            self.screenClass = screenClass
            self.grantedCapabilities = grantedCapabilities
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

    public init(
        baseDirectory: URL? = nil,
        profile: TreeProfile = .watch,
        maxStorageBytes: Int? = nil
    ) {
        if let baseDirectory {
            self.baseDirectory = baseDirectory
        } else {
            let support = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
                ?? FileManager.default.temporaryDirectory
            self.baseDirectory = support.appendingPathComponent("Smush", isDirectory: true)
        }
        self.maxStorageBytes = maxStorageBytes ?? profile.maxAppStorageBytes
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
        let appsRoot = baseDirectory.appendingPathComponent("apps", isDirectory: true)
        if FileManager.default.fileExists(atPath: appsRoot.path) {
            try FileManager.default.removeItem(at: appsRoot)
        }
    }

    public func handle(_ request: BridgeRequest, context: AppContext) async -> BridgeResponse {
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

        case "storage.get", "storage.set", "storage.delete", "storage.keys", "storage.transaction":
            guard isStorageGranted(context: context) else {
                return denied(request.requestId, grant: "storage.local")
            }
            return handleStorage(request, context: context)

        case "haptics.play":
            guard isGranted(method: request.method, grants: ["haptics"], context: context) else {
                return denied(request.requestId, grant: "haptics")
            }
            return await handleHaptics(request)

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
        return grants.contains("storage.local") || grants.contains("storage")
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

    private func openDatabase(for appId: String) throws -> AppStorageDB {
        if let existing = databases[appId] {
            return existing
        }
        let dbURL = appDirectory(for: appId).appendingPathComponent("storage.sqlite", isDirectory: false)
        let db = try AppStorageDB(dbURL: dbURL, maxStorageBytes: maxStorageBytes)
        databases[appId] = db
        return db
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
