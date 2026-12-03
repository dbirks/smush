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
            grantedCapabilities: Set<String> = ["storage", "haptics", "log", "device"]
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
            return "watch-compact"
            #elseif os(iOS)
            return "phone"
            #else
            return "desktop"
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

    private let baseDirectory: URL
    private let maxStorageBytes: Int
    private var logRing: [LogEntry] = []
    private let maxLogEntries = 200

    public init(baseDirectory: URL? = nil, maxStorageBytes: Int = 1024 * 1024) {
        if let baseDirectory {
            self.baseDirectory = baseDirectory
        } else {
            let support = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
                ?? FileManager.default.temporaryDirectory
            self.baseDirectory = support.appendingPathComponent("Smush", isDirectory: true)
        }
        self.maxStorageBytes = maxStorageBytes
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

    public func handle(_ request: BridgeRequest, context: AppContext) async -> BridgeResponse {
        switch request.method {
        case "log.debug", "log.info", "log.warn", "log.error":
            return handleLog(request, context: context)

        case "device.info":
            return .success(
                requestId: request.requestId,
                result: .object([
                    "platform": .string(context.platform),
                    "screenClass": .string(context.screenClass),
                    "runtimeVersion": .string("1.0.0")
                ])
            )

        case "storage.get", "storage.set", "storage.delete", "storage.keys":
            guard isGranted(method: request.method, namespace: "storage", context: context) else {
                return denied(request.requestId, method: request.method)
            }
            return handleStorage(request, context: context)

        case "haptics.play":
            guard isGranted(method: request.method, namespace: "haptics", context: context) else {
                return denied(request.requestId, method: request.method)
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

    private func isGranted(method: String, namespace: String, context: AppContext) -> Bool {
        context.grantedCapabilities.contains(method) || context.grantedCapabilities.contains(namespace)
    }

    private func denied(_ requestId: String, method: String) -> BridgeResponse {
        .failure(
            requestId: requestId,
            error: SmushError(
                code: .DENIED,
                message: "Capability '\(method)' is not granted",
                retryable: false
            )
        )
    }

    private func handleLog(_ request: BridgeRequest, context: AppContext) -> BridgeResponse {
        let level = String(request.method.dropFirst("log.".count))
        let message = request.args["message"]?.stringValue ?? ""
        appendHostLog(appId: context.appId, level: level, message: message)
        return .success(requestId: request.requestId, result: .bool(true))
    }

    private func handleStorage(_ request: BridgeRequest, context: AppContext) -> BridgeResponse {
        guard isSafeAppId(context.appId) else {
            return .failure(
                requestId: request.requestId,
                error: SmushError(code: .INVALID_ARGUMENT, message: "Invalid appId for storage")
            )
        }

        let kvURL = baseDirectory
            .appendingPathComponent("apps", isDirectory: true)
            .appendingPathComponent(context.appId, isDirectory: true)
            .appendingPathComponent("kv.json", isDirectory: false)

        do {
            var store = try loadKV(at: kvURL)

            switch request.method {
            case "storage.get":
                guard let key = request.args["key"]?.stringValue, !key.isEmpty else {
                    return invalidArg(request.requestId, "Missing string key")
                }
                return .success(requestId: request.requestId, result: store[key] ?? .null)

            case "storage.set":
                guard let key = request.args["key"]?.stringValue, !key.isEmpty else {
                    return invalidArg(request.requestId, "Missing string key")
                }
                let value = request.args["value"] ?? .null
                store[key] = value
                try saveKV(store, to: kvURL)
                return .success(requestId: request.requestId, result: .bool(true))

            case "storage.delete":
                guard let key = request.args["key"]?.stringValue, !key.isEmpty else {
                    return invalidArg(request.requestId, "Missing string key")
                }
                let existed = store.removeValue(forKey: key) != nil
                try saveKV(store, to: kvURL)
                return .success(requestId: request.requestId, result: .bool(existed))

            case "storage.keys":
                let prefix = request.args["prefix"]?.stringValue
                let keys = store.keys
                    .filter { key in
                        if let prefix { return key.hasPrefix(prefix) }
                        return true
                    }
                    .sorted()
                    .map { JSONValue.string($0) }
                return .success(requestId: request.requestId, result: .array(keys))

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

    private func loadKV(at url: URL) throws -> [String: JSONValue] {
        guard FileManager.default.fileExists(atPath: url.path) else {
            return [:]
        }
        let data = try Data(contentsOf: url)
        if data.isEmpty { return [:] }
        return try JSONDecoder().decode([String: JSONValue].self, from: data)
    }

    private func saveKV(_ dict: [String: JSONValue], to url: URL) throws {
        let data = try JSONEncoder().encode(dict)
        if data.count > maxStorageBytes {
            throw SmushError(code: .QUOTA, message: "App storage quota exceeded")
        }
        try FileManager.default.createDirectory(
            at: url.deletingLastPathComponent(),
            withIntermediateDirectories: true
        )
        try data.write(to: url, options: .atomic)
    }

    private func handleHaptics(_ request: BridgeRequest) async -> BridgeResponse {
        let style = request.args["style"]?.stringValue ?? "click"
        await Self.triggerHaptic(style: style)
        return .success(requestId: request.requestId, result: .bool(true))
    }

    @MainActor
    private static func triggerHaptic(style: String) {
        #if os(watchOS)
        let type: WKHapticType
        switch style {
        case "success": type = .success
        case "failure": type = .failure
        case "warning", "heavy": type = .notification
        case "light": type = .directionUp
        default: type = .click
        }
        WKInterfaceDevice.current().play(type)
        #elseif os(iOS)
        switch style {
        case "success":
            UINotificationFeedbackGenerator().notificationOccurred(.success)
        case "failure":
            UINotificationFeedbackGenerator().notificationOccurred(.error)
        case "warning":
            UINotificationFeedbackGenerator().notificationOccurred(.warning)
        case "light":
            UIImpactFeedbackGenerator(style: .light).impactOccurred()
        case "heavy":
            UIImpactFeedbackGenerator(style: .heavy).impactOccurred()
        default:
            UIImpactFeedbackGenerator(style: .medium).impactOccurred()
        }
        #else
        _ = style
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
}
