import Foundation

/// Outcome counts from a single `Outbox.flush` pass.
public struct OutboxFlushReport: Sendable, Equatable {
    public let attempted: Int
    public let delivered: Int
    public let failed: Int
    public let blocked: Int
    public let skippedOtherServer: Int
    public let deferredBackoff: Int

    public init(
        attempted: Int = 0,
        delivered: Int = 0,
        failed: Int = 0,
        blocked: Int = 0,
        skippedOtherServer: Int = 0,
        deferredBackoff: Int = 0
    ) {
        self.attempted = attempted
        self.delivered = delivered
        self.failed = failed
        self.blocked = blocked
        self.skippedOtherServer = skippedOtherServer
        self.deferredBackoff = deferredBackoff
    }
}

/// Replay transport callback used by `SyncService` to deliver queued outbox items.
public typealias OutboxReplaySender = @Sendable (
    _ item: OutboxItem,
    _ baseURL: URL,
    _ accessToken: String,
    _ deviceKey: DeviceKey
) async throws -> Void

/// Durable client outbox implementing J-02 persistence, idempotency, quotas,
/// grant/pairing/generation guards, cancellation, and exponential backoff with jitter.
public actor Outbox {
    public typealias Clock = @Sendable () -> Int64
    public typealias Jitter = @Sendable () -> Double

    public static let maxItemsPerApp = 512
    public static let maxPayloadBytes = 262_144
    public static let maxTotalBytesPerApp = 5 * 1024 * 1024
    public static let maxAttempts = 8
    public static let maxBackoffMs: Int64 = 900_000
    public static let maxStatusItems = 512
    public static let terminalRetentionMs: Int64 = 7 * 24 * 60 * 60 * 1000
    public static let maxTerminalItemsPerApp = 512

    private let store: any OutboxStore
    private let nowMs: Clock
    private let jitter: Jitter
    private var isFlushing = false
    private var flushWaiters: [CheckedContinuation<Void, Never>] = []

    public init(
        store: any OutboxStore,
        nowMs: @escaping Clock = { Int64(Date().timeIntervalSince1970 * 1000) },
        jitter: @escaping Jitter = { Double.random(in: 0.8...1.2) }
    ) {
        self.store = store
        self.nowMs = nowMs
        self.jitter = jitter
    }

    public func enqueue(
        appId: String,
        appUuid: String? = nil,
        pairing: OutboxPairing,
        generation: Int,
        operation: String,
        payload: String,
        idempotencyKey: String,
        target: String? = nil
    ) throws -> OutboxItem {
        guard !appId.isEmpty, !pairing.serverId.isEmpty, !pairing.deviceId.isEmpty else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Missing app or pairing identity")
        }
        guard Self.isValidOperation(operation) else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid outbox operation: \(operation)")
        }
        guard Self.isValidIdempotencyKey(idempotencyKey) else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid idempotencyKey")
        }
        if let target, target.count > 128 {
            throw SmushError(code: .INVALID_ARGUMENT, message: "target exceeds 128 characters")
        }
        let payloadBytes = payload.utf8.count
        guard payloadBytes <= Self.maxPayloadBytes else {
            throw SmushError(
                code: .INVALID_ARGUMENT,
                message: "Payload exceeds \(Self.maxPayloadBytes) byte limit"
            )
        }

        let createdAt = nowMs()
        return try store.transaction { tx in
            try Self.pruneExpiredTerminalItems(in: tx, nowMs: createdAt)
            let appItems = try tx.all().filter { $0.appId == appId }
            if let existing = appItems.first(where: { $0.idempotencyKey == idempotencyKey }) {
                guard existing.serverId == pairing.serverId,
                      existing.deviceId == pairing.deviceId,
                      existing.targetGeneration == generation,
                      existing.operation == operation,
                      existing.payload == payload,
                      existing.target == target else {
                    throw SmushError(
                        code: .CONFLICT,
                        message: "Idempotency key already exists with different parameters"
                    )
                }
                return existing
            }

            let activeItems = appItems.filter { !$0.status.isTerminal }
            if activeItems.count >= Self.maxItemsPerApp {
                throw SmushError(
                    code: .QUOTA,
                    message: "Outbox row quota (\(Self.maxItemsPerApp)) exceeded for app \(appId)"
                )
            }
            let currentBytes = activeItems.reduce(0) { $0 + $1.payload.utf8.count }
            if currentBytes + payloadBytes > Self.maxTotalBytesPerApp {
                throw SmushError(
                    code: .QUOTA,
                    message: "Outbox byte quota (\(Self.maxTotalBytesPerApp)) exceeded for app \(appId)"
                )
            }

            let item = OutboxItem(
                id: UUID().uuidString.lowercased(),
                appId: appId,
                appUuid: appUuid,
                serverId: pairing.serverId,
                deviceId: pairing.deviceId,
                targetGeneration: generation,
                operation: operation,
                payload: payload,
                idempotencyKey: idempotencyKey,
                target: target,
                createdAtMs: createdAt
            )
            try tx.put(item)
            return item
        }
    }

    public func enqueue(
        appId: String,
        appUuid: String? = nil,
        pairing: OutboxPairing,
        generation: Int,
        operation: String,
        payloadJSON: JSONValue,
        idempotencyKey: String,
        target: String? = nil
    ) throws -> OutboxItem {
        let encoded = try Self.encodePayloadJSON(payloadJSON)
        return try enqueue(
            appId: appId,
            appUuid: appUuid,
            pairing: pairing,
            generation: generation,
            operation: operation,
            payload: encoded,
            idempotencyKey: idempotencyKey,
            target: target
        )
    }

    public func items(appId: String) throws -> [OutboxItem] {
        try store.transaction { tx in
            try tx.all().filter { $0.appId == appId }
        }
    }

    public func status(appId: String, id: String? = nil) throws -> (items: [OutboxItem], pending: Int) {
        try store.transaction { tx in
            let appItems = try tx.all().filter { $0.appId == appId }
            let pending = appItems.filter { $0.status == .pending || $0.status == .sending }.count
            if let id {
                guard let match = appItems.first(where: { $0.id == id }) else {
                    throw SmushError(code: .NOT_FOUND, message: "Outbox item not found: \(id)")
                }
                return ([match], pending)
            }
            return (Array(appItems.prefix(Self.maxStatusItems)), pending)
        }
    }

    public func cancel(appId: String, id: String) throws -> OutboxItem {
        try change(appId: appId, id: id) { item in
            if item.status == .sent || item.status == .sending {
                throw SmushError(
                    code: .CONFLICT,
                    message: "Cannot cancel outbox item in status \(item.status.bridgeStatus)"
                )
            }
            var updated = item
            updated.status = .cancelled
            updated.lastError = nil
            return updated
        }
    }

    public func retry(appId: String, id: String) throws -> OutboxItem {
        try change(appId: appId, id: id) { item in
            if item.status == .sent || item.status == .sending {
                throw SmushError(
                    code: .CONFLICT,
                    message: "Cannot retry outbox item in status \(item.status.bridgeStatus)"
                )
            }
            var updated = item
            updated.status = .pending
            updated.attempts = 0
            updated.nextAttemptAtMs = 0
            updated.lastError = nil
            return updated
        }
    }

    public func deleteApp(_ appId: String) throws {
        try store.transaction { tx in
            try tx.deleteApp(appId)
        }
    }

    /// Replays eligible pending (or crash-interrupted `sending`) items for the active pairing.
    /// Serialized across callers so two flushes never replay the same item concurrently.
    @discardableResult
    public func flush(
        pairing: OutboxPairing,
        generation: @Sendable (String) async -> Int?,
        allowed: @Sendable (String, String) async -> Bool,
        send: @Sendable (OutboxItem) async throws -> Void
    ) async throws -> OutboxFlushReport {
        while isFlushing {
            await withCheckedContinuation { continuation in
                flushWaiters.append(continuation)
            }
        }
        isFlushing = true
        defer {
            isFlushing = false
            if !flushWaiters.isEmpty {
                let next = flushWaiters.removeFirst()
                next.resume()
            }
        }

        let initialNow = nowMs()
        let candidateIds = try store.transaction { tx in
            try Self.pruneExpiredTerminalItems(in: tx, nowMs: initialNow)
            return try tx.all()
                .filter { $0.status == .pending || $0.status == .sending }
                .map(\.id)
        }

        var attempted = 0
        var delivered = 0
        var failed = 0
        var blocked = 0
        var skippedOtherServer = 0
        var deferredBackoff = 0

        for id in candidateIds {
            let nowSnapshot = nowMs()
            var localSkippedOtherServer = 0
            var localDeferredBackoff = 0

            let preflightItem: OutboxItem? = try store.transaction { tx in
                guard var current = try tx.all().first(where: { $0.id == id }) else {
                    return nil
                }
                guard current.status == .pending || current.status == .sending else {
                    return nil
                }
                if current.nextAttemptAtMs > nowSnapshot {
                    localDeferredBackoff += 1
                    return nil
                }
                if current.serverId != pairing.serverId || current.deviceId != pairing.deviceId {
                    if current.status == .sending {
                        current.status = .pending
                    }
                    current.lastError = "belongs to another server"
                    try tx.put(current)
                    localSkippedOtherServer += 1
                    return nil
                }
                return current
            }

            skippedOtherServer += localSkippedOtherServer
            deferredBackoff += localDeferredBackoff
            guard let preflightItem else {
                continue
            }

            let isAllowed = await allowed(preflightItem.appId, preflightItem.operation)
            let currentGen = await generation(preflightItem.appId)

            let claimTime = nowMs()
            var localFailed = 0
            var localBlocked = 0
            var localSkippedClaim = 0
            var localDeferredClaim = 0

            let itemToSend: OutboxItem? = try store.transaction { tx in
                guard var current = try tx.all().first(where: { $0.id == id }) else {
                    return nil
                }
                guard current.status == .pending || current.status == .sending else {
                    return nil
                }
                if current.nextAttemptAtMs > claimTime {
                    localDeferredClaim += 1
                    return nil
                }
                if current.serverId != pairing.serverId || current.deviceId != pairing.deviceId {
                    if current.status == .sending {
                        current.status = .pending
                    }
                    current.lastError = "belongs to another server"
                    try tx.put(current)
                    localSkippedClaim += 1
                    return nil
                }
                if !isAllowed {
                    current.status = .failed
                    current.lastError = "DENIED"
                    try tx.put(current)
                    localFailed += 1
                    return nil
                }
                if currentGen != current.targetGeneration {
                    current.status = .conflict
                    current.lastError = "generation mismatch"
                    try tx.put(current)
                    localBlocked += 1
                    return nil
                }
                current.status = .sending
                try tx.put(current)
                return current
            }

            failed += localFailed
            blocked += localBlocked
            skippedOtherServer += localSkippedClaim
            deferredBackoff += localDeferredClaim

            guard let itemToSend else {
                continue
            }

            attempted += 1
            // Only the send itself is classified as terminal or retryable. The mark-`.sent`
            // settle write below is handled separately so a store fault (e.g. SQLite
            // `INTERNAL` from a full disk) can never terminalise an already-delivered row.
            do {
                try await send(itemToSend)
            } catch {
                if let terminalCode = Self.terminalFailureCode(for: error) {
                    try recordTerminalFailure(item: itemToSend, lastError: terminalCode)
                } else {
                    try recordRetryableFailure(item: itemToSend, lastError: "delivery failed")
                }
                failed += 1
                continue
            }

            do {
                _ = try change(appId: itemToSend.appId, id: itemToSend.id) { current in
                    var updated = current
                    updated.status = .sent
                    updated.lastError = nil
                    return updated
                }
                delivered += 1
            } catch {
                // The server dedupes replay with the same key for 24 hours only
                // (ARCHITECTURE.md, Outbox replay contract); later replay can duplicate effects.
                // Preserve the delivery attempt count: acceptance is not a delivery failure.
                _ = try change(appId: itemToSend.appId, id: itemToSend.id) { current in
                    var updated = current
                    updated.status = .pending
                    updated.nextAttemptAtMs = 0
                    updated.lastError = "accepted, mark-sent write failed"
                    return updated
                }
                failed += 1
            }
        }

        return OutboxFlushReport(
            attempted: attempted,
            delivered: delivered,
            failed: failed,
            blocked: blocked,
            skippedOtherServer: skippedOtherServer,
            deferredBackoff: deferredBackoff
        )
    }

    /// Commits an exhausted attempt: the row is terminal and must never be replayed.
    /// `item` carries the attempted identity; the write applies to the current stored row.
    private func recordTerminalFailure(item: OutboxItem, lastError: String) throws {
        _ = try change(appId: item.appId, id: item.id) { current in
            var updated = current
            updated.attempts = current.attempts + 1
            updated.status = .failed
            updated.nextAttemptAtMs = 0
            updated.lastError = lastError
            return updated
        }
    }

    /// Requeues a row for another attempt after exponential backoff, terminalising it only
    /// once `maxAttempts` is reached.
    private func recordRetryableFailure(item: OutboxItem, lastError: String) throws {
        let failureTime = nowMs()
        let jitterValue = jitter()
        _ = try change(appId: item.appId, id: item.id) { current in
            let attempts = current.attempts + 1
            let delayMs = Self.backoffDelayMs(attempt: attempts, jitterFactor: jitterValue)
            var updated = current
            updated.attempts = attempts
            updated.status = attempts >= Self.maxAttempts ? .failed : .pending
            updated.nextAttemptAtMs = failureTime + delayMs
            updated.lastError = lastError
            return updated
        }
    }

    private func change(
        appId: String,
        id: String,
        update: (OutboxItem) throws -> OutboxItem
    ) throws -> OutboxItem {
        try store.transaction { tx in
            guard let item = try tx.all().first(where: { $0.id == id && $0.appId == appId }) else {
                throw SmushError(code: .NOT_FOUND, message: "Outbox item not found: \(id)")
            }
            let updated = try update(item)
            try tx.put(updated)
            return updated
        }
    }

    /// Delete terminal rows older than `terminalRetentionMs`, then enforce the per-app
    /// `maxTerminalItemsPerApp` count cap by deleting the oldest terminal rows first.
    /// Non-terminal rows (pending, sending, conflict) are never deleted.
    @discardableResult
    private static func pruneExpiredTerminalItems(in tx: any OutboxTransaction, nowMs: Int64) throws -> Int {
        let cutoffMs = nowMs - terminalRetentionMs
        var pruned = 0
        var remaining: [OutboxItem] = []
        for item in try tx.all() {
            if item.status.isTerminal && item.createdAtMs < cutoffMs {
                try tx.delete(id: item.id)
                pruned += 1
            } else {
                remaining.append(item)
            }
        }

        let terminalByApp = Dictionary(grouping: remaining.filter { $0.status.isTerminal }, by: \.appId)
        for appTerminal in terminalByApp.values {
            let excess = appTerminal.count - maxTerminalItemsPerApp
            guard excess > 0 else {
                continue
            }
            let oldestFirst = appTerminal.sorted { lhs, rhs in
                if lhs.createdAtMs != rhs.createdAtMs {
                    return lhs.createdAtMs < rhs.createdAtMs
                }
                return lhs.id < rhs.id
            }
            for item in oldestFirst.prefix(excess) {
                try tx.delete(id: item.id)
                pruned += 1
            }
        }
        return pruned
    }

    private static func terminalFailureCode(for error: Error) -> String? {
        if let apiError = error as? APIClientError,
           case .httpError(let statusCode, let problem) = apiError {
            guard (400...499).contains(statusCode) else {
                return nil
            }
            // Retry only when the server says so (problem.retryable) or the status is transient; other 4xx fail fast.
            if problem?.retryable == true {
                return nil
            }
            if statusCode == 401 || statusCode == 408 || statusCode == 425 || statusCode == 429 {
                return nil
            }
            return problem?.code.rawValue ?? "HTTP_\(statusCode)"
        }
        if let smushError = error as? SmushError, !smushError.retryable {
            return smushError.code.rawValue
        }
        return nil
    }

    // MARK: - Validation, Formatting & Backoff Helpers

    public static func backoffDelayMs(attempt: Int, jitterFactor: Double) -> Int64 {
        let clampedAttempt = min(max(attempt, 1), 20)
        let baseMs = min(maxBackoffMs, Int64(1 << clampedAttempt) * 1000)
        let clampedJitter = min(1.2, max(0.8, jitterFactor))
        let jittered = Int64(Double(baseMs) * clampedJitter)
        return min(maxBackoffMs, max(0, jittered))
    }

    public static func encodePayloadJSON(_ value: JSONValue) throws -> String {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let data = try encoder.encode(value)
        guard data.count <= maxPayloadBytes else {
            throw SmushError(
                code: .INVALID_ARGUMENT,
                message: "Payload exceeds \(maxPayloadBytes) byte limit"
            )
        }
        return String(decoding: data, as: UTF8.self)
    }

    public static func formatRFC3339(milliseconds: Int64) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.timeZone = TimeZone(secondsFromGMT: 0)
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        let date = Date(timeIntervalSince1970: TimeInterval(milliseconds) / 1000.0)
        return formatter.string(from: date)
    }

    public static func isValidOperation(_ operation: String) -> Bool {
        guard !operation.isEmpty, operation.count <= 64, !operation.contains("\n") else {
            return false
        }
        guard let range = operation.range(
            of: "^[a-z][a-zA-Z]*(\\.[a-zA-Z][a-zA-Z]*){1,2}$",
            options: .regularExpression
        ) else {
            return false
        }
        return range == operation.startIndex..<operation.endIndex
    }

    public static func isValidIdempotencyKey(_ key: String) -> Bool {
        guard key.count >= 8, key.count <= 64, !key.contains("\n") else {
            return false
        }
        guard let range = key.range(of: "^[A-Za-z0-9_-]{8,64}$", options: .regularExpression) else {
            return false
        }
        return range == key.startIndex..<key.endIndex
    }

    public static func isValidUUID(_ id: String) -> Bool {
        guard id.count == 36, !id.contains("\n") else {
            return false
        }
        guard let range = id.range(
            of: "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$",
            options: .regularExpression
        ) else {
            return false
        }
        return range == id.startIndex..<id.endIndex
    }

    public static func isOperationAllowed(operation: String, grants: Set<String>) -> Bool {
        let hasOutbox = grants.contains("outbox") || grants.contains("outbox.enqueue")
        guard hasOutbox else {
            return false
        }
        if grants.contains(operation) {
            return true
        }
        switch operation {
        case "jobs.submit":
            return grants.contains("jobs.submit") || grants.contains("jobs")
        case "connections.request":
            return grants.contains("connections") || grants.contains("connections.request")
        case "ai.chat":
            return grants.contains("ai.chat") || grants.contains("ai")
        case "backend.request":
            return grants.contains("backend") || grants.contains("backend.request")
        default:
            if let namespace = operation.split(separator: ".").first.map(String.init) {
                return grants.contains(namespace)
            }
            return false
        }
    }
}

// MARK: - Default HTTP Replay Transport

/// Authenticated DPoP HTTP replay transport for queued outbox items (J-02).
public enum OutboxReplayHTTP {
    public static func send(
        item: OutboxItem,
        appUuid: String? = nil,
        baseURL: URL,
        accessToken: String,
        deviceKey: DeviceKey,
        apiClient: APIClient,
        configuration: URLSessionConfiguration = .ephemeral
    ) async throws {
        _ = configuration
        let spec = try buildRequestSpec(item: item, appUuid: appUuid)
        guard apiClient.pinnedServerSPKI(for: baseURL) != nil else {
            throw APIClientError.untrustedServerCertificate("Outbox replay requires a pinned server certificate")
        }
        try await apiClient.sendAuthenticatedDPoPRequest(
            method: spec.method,
            path: spec.path,
            queryItems: spec.queryItems,
            baseURL: baseURL,
            key: deviceKey,
            accessToken: accessToken,
            idempotencyKey: item.idempotencyKey,
            body: spec.body
        )
    }

    struct RequestSpec {
        let method: String
        let path: String
        let queryItems: [URLQueryItem]
        let body: Data?
    }

    static func buildRequestSpec(item: OutboxItem, appUuid: String? = nil) throws -> RequestSpec {
        let rawUuid = appUuid ?? item.appUuid
        guard let rawUuid,
              !rawUuid.isEmpty,
              let parsedUuid = UUID(uuidString: rawUuid) else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Missing or invalid appUuid for outbox replay")
        }
        let app = parsedUuid.uuidString.lowercased()
        let payloadData = Data(item.payload.utf8)
        let decoded = try JSONDecoder().decode(JSONValue.self, from: payloadData)
        guard let payloadObj = decoded.objectValue else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Outbox replay payload must be a JSON object")
        }

        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]

        switch item.operation {
        case "jobs.submit":
            guard let jobType = payloadObj["type"], jobType.stringValue != nil else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "jobs.submit requires string 'type'")
            }
            guard let jobInput = payloadObj["input"] ?? payloadObj["payload"] else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "jobs.submit requires 'input'")
            }
            let bodyObj: JSONValue = .object([
                "type": jobType,
                "payload": jobInput,
                "idempotencyKey": .string(item.idempotencyKey)
            ])
            return RequestSpec(
                method: "POST",
                path: "/api/v1/apps/\(app)/jobs",
                queryItems: [],
                body: try encoder.encode(bodyObj)
            )

        case "connections.request":
            guard let rawAlias = payloadObj["alias"]?.stringValue else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "connections.request requires 'alias'")
            }
            let alias = try validSegment(rawAlias, label: "alias")
            var forwardObj = payloadObj
            forwardObj.removeValue(forKey: "alias")
            return RequestSpec(
                method: "POST",
                path: "/api/v1/apps/\(app)/connections/\(alias)/request",
                queryItems: [],
                body: try encoder.encode(JSONValue.object(forwardObj))
            )

        case "ai.chat":
            guard let rawProvider = payloadObj["provider"]?.stringValue ?? item.target else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "ai.chat requires 'provider' or target")
            }
            let provider = try validSegment(rawProvider, label: "provider")
            var forwardObj = payloadObj
            forwardObj.removeValue(forKey: "provider")
            return RequestSpec(
                method: "POST",
                path: "/api/v1/providers/\(provider)/chat",
                queryItems: [URLQueryItem(name: "app", value: app)],
                body: try encoder.encode(JSONValue.object(forwardObj))
            )

        case "backend.request":
            guard let subPath = payloadObj["path"]?.stringValue,
                  subPath.hasPrefix("/"),
                  !subPath.contains(".."),
                  !subPath.contains("?") else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "backend.request requires valid 'path'")
            }
            let method = (payloadObj["method"]?.stringValue ?? "POST").uppercased()
            guard ["GET", "POST", "PUT", "PATCH", "DELETE"].contains(method) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Unsupported backend.request HTTP method")
            }
            let bodyData: Data?
            if method != "GET", let bodyVal = payloadObj["body"] {
                bodyData = try encoder.encode(bodyVal)
            } else {
                bodyData = nil
            }
            return RequestSpec(
                method: method,
                path: "/api/v1/apps/\(app)/backend\(subPath)",
                queryItems: [],
                body: bodyData
            )

        default:
            throw SmushError(code: .INVALID_ARGUMENT, message: "Unsupported outbox operation: \(item.operation)")
        }
    }

    private static func validSegment(_ value: String, label: String) throws -> String {
        guard !value.isEmpty, value.count <= 128, !value.contains(".."), !value.contains("\n") else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid \(label) segment")
        }
        guard let range = value.range(of: "^[A-Za-z0-9._-]+$", options: .regularExpression),
              range == value.startIndex..<value.endIndex else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid \(label) segment")
        }
        return value
    }
}
