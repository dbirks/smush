import Foundation
import SQLite3

private let outboxSQLiteTransient = unsafeBitCast(-1, to: sqlite3_destructor_type.self)

/// Identifies the server and device identity an outbox item is pinned to (J-02).
public struct OutboxPairing: Codable, Sendable, Equatable, Hashable {
    public let serverId: String
    public let deviceId: String

    public init(serverId: String, deviceId: String) {
        self.serverId = serverId
        self.deviceId = deviceId
    }
}

/// Internal durable lifecycle state of an outbox item (matches Android Outbox state machine).
public enum OutboxStatus: String, Codable, Sendable, Equatable, CaseIterable {
    case pending
    case sending
    case sent
    case failed
    case cancelled
    case conflict

    /// Capability-bridge status string per `protocol/capabilities/outbox.json`.
    public var bridgeStatus: String {
        switch self {
        case .pending:
            return "queued_local"
        case .sending:
            return "sending"
        case .sent:
            return "delivered"
        case .failed:
            return "failed"
        case .cancelled:
            return "cancelled"
        case .conflict:
            return "blocked"
        }
    }

    public var isTerminal: Bool {
        switch self {
        case .sent, .failed, .cancelled:
            return true
        case .pending, .sending, .conflict:
            return false
        }
    }
}

/// Durable outbox entry persisted before acknowledging enqueue (J-02).
public struct OutboxItem: Codable, Sendable, Equatable, Identifiable {
    public let id: String
    public let appId: String
    public let appUuid: String?
    public let serverId: String
    public let deviceId: String
    public let targetGeneration: Int
    public let operation: String
    public let payload: String
    public let idempotencyKey: String
    public let target: String?
    public let createdAtMs: Int64
    public var attempts: Int
    public var nextAttemptAtMs: Int64
    public var status: OutboxStatus
    public var lastError: String?

    /// Capability-bridge status string for this item's lifecycle state.
    public var bridgeStatus: String { status.bridgeStatus }

    public init(
        id: String,
        appId: String,
        appUuid: String? = nil,
        serverId: String,
        deviceId: String,
        targetGeneration: Int,
        operation: String,
        payload: String,
        idempotencyKey: String,
        target: String? = nil,
        createdAtMs: Int64,
        attempts: Int = 0,
        nextAttemptAtMs: Int64 = 0,
        status: OutboxStatus = .pending,
        lastError: String? = nil
    ) {
        self.id = id
        self.appId = appId
        self.appUuid = appUuid
        self.serverId = serverId
        self.deviceId = deviceId
        self.targetGeneration = targetGeneration
        self.operation = operation
        self.payload = payload
        self.idempotencyKey = idempotencyKey
        self.target = target
        self.createdAtMs = createdAtMs
        self.attempts = attempts
        self.nextAttemptAtMs = nextAttemptAtMs
        self.status = status
        self.lastError = lastError
    }
}

/// Synchronous atomic transaction handle provided by `OutboxStore`.
public protocol OutboxTransaction {
    func all() throws -> [OutboxItem]
    func put(_ item: OutboxItem) throws
    func delete(id: String) throws
    func deleteApp(_ appId: String) throws
}

/// Durable store backing `Outbox`. Implementations must commit transactions before returning.
public protocol OutboxStore: Sendable {
    func transaction<T>(_ block: (any OutboxTransaction) throws -> T) throws -> T
    func close()
}

extension OutboxStore {
    public func close() {}
}

/// Thread-safe in-memory `OutboxStore` for deterministic unit tests.
public final class InMemoryOutboxStore: @unchecked Sendable, OutboxStore {
    private let lock = NSLock()
    private var rows: [String: OutboxItem] = [:]
    // Insertion order, the in-memory equivalent of SQLite's rowid tie-break.
    private var order: [String: UInt64] = [:]
    private var nextOrder: UInt64 = 0

    public init() {}

    public func transaction<T>(_ block: (any OutboxTransaction) throws -> T) throws -> T {
        lock.lock()
        defer { lock.unlock() }
        var staged = rows
        var stagedOrder = order
        var stagedNext = nextOrder
        let tx = MemoryTransaction(
            readAll: {
                staged.values.sorted { lhs, rhs in
                    if lhs.createdAtMs != rhs.createdAtMs {
                        return lhs.createdAtMs < rhs.createdAtMs
                    }
                    return (stagedOrder[lhs.id] ?? 0) < (stagedOrder[rhs.id] ?? 0)
                }
            },
            writeItem: { item in
                if stagedOrder[item.id] == nil {
                    stagedOrder[item.id] = stagedNext
                    stagedNext += 1
                }
                staged[item.id] = item
            },
            removeItem: { id in
                staged.removeValue(forKey: id)
            },
            removeApp: { appId in
                staged = staged.filter { $0.value.appId != appId }
            }
        )
        let result = try block(tx)
        rows = staged
        order = stagedOrder.filter { staged[$0.key] != nil }
        nextOrder = stagedNext
        return result
    }

    private final class MemoryTransaction: OutboxTransaction {
        private let readAll: () -> [OutboxItem]
        private let writeItem: (OutboxItem) -> Void
        private let removeItem: (String) -> Void
        private let removeApp: (String) -> Void

        init(
            readAll: @escaping () -> [OutboxItem],
            writeItem: @escaping (OutboxItem) -> Void,
            removeItem: @escaping (String) -> Void,
            removeApp: @escaping (String) -> Void
        ) {
            self.readAll = readAll
            self.writeItem = writeItem
            self.removeItem = removeItem
            self.removeApp = removeApp
        }

        func all() throws -> [OutboxItem] {
            readAll()
        }

        func put(_ item: OutboxItem) throws {
            writeItem(item)
        }

        func delete(id: String) throws {
            removeItem(id)
        }

        func deleteApp(_ appId: String) throws {
            removeApp(appId)
        }
    }
}

/// SQLite-backed durable `OutboxStore` using the system `sqlite3` C library (J-02).
public final class SQLiteOutboxStore: @unchecked Sendable, OutboxStore {
    public let dbURL: URL
    private let lock = NSLock()
    private var db: OpaquePointer?

    public init(dbURL: URL) throws {
        self.dbURL = dbURL
        try openAndInitialize()
    }

    deinit {
        close()
    }

    public func close() {
        lock.lock()
        defer { lock.unlock() }
        if let handle = db {
            sqlite3_close_v2(handle)
            db = nil
        }
    }

    public func transaction<T>(_ block: (any OutboxTransaction) throws -> T) throws -> T {
        lock.lock()
        defer { lock.unlock() }
        guard let db else {
            throw SmushError(code: .INTERNAL, message: "Outbox database is closed")
        }
        try Self.exec(db: db, sql: "BEGIN IMMEDIATE;")
        do {
            let tx = SQLiteTransaction(db: db)
            let result = try block(tx)
            try Self.exec(db: db, sql: "COMMIT;")
            return result
        } catch {
            try? Self.exec(db: db, sql: "ROLLBACK;")
            throw error
        }
    }

    private func openAndInitialize() throws {
        let dir = dbURL.deletingLastPathComponent()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)

        var handle: OpaquePointer?
        let flags = SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE | SQLITE_OPEN_FULLMUTEX
        let rc = sqlite3_open_v2(dbURL.path, &handle, flags, nil)
        guard rc == SQLITE_OK, let handle else {
            let msg = handle.flatMap { String(cString: sqlite3_errmsg($0)) } ?? "sqlite3_open_v2 failed (\(rc))"
            if let handle { sqlite3_close_v2(handle) }
            throw SmushError(code: .INTERNAL, message: msg)
        }
        self.db = handle

        #if os(iOS) || os(watchOS)
        try? FileManager.default.setAttributes(
            [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication],
            ofItemAtPath: dbURL.path
        )
        #endif

        try Self.exec(db: handle, sql: """
        PRAGMA journal_mode = WAL;
        PRAGMA synchronous = FULL;
        PRAGMA busy_timeout = 5000;
        CREATE TABLE IF NOT EXISTS outbox (
            id TEXT PRIMARY KEY NOT NULL,
            app_id TEXT NOT NULL,
            app_uuid TEXT,
            server_id TEXT NOT NULL,
            device_id TEXT NOT NULL,
            generation INTEGER NOT NULL,
            operation TEXT NOT NULL,
            payload TEXT NOT NULL,
            idempotency_key TEXT NOT NULL,
            target TEXT,
            created_at_ms INTEGER NOT NULL,
            attempts INTEGER NOT NULL,
            next_attempt_at_ms INTEGER NOT NULL,
            status TEXT NOT NULL,
            last_error TEXT
        );
        CREATE INDEX IF NOT EXISTS idx_outbox_app_created ON outbox(app_id, created_at_ms, id);
        """)
        try Self.ensureColumn(db: handle, table: "outbox", column: "app_uuid", definition: "TEXT")
        try Self.exec(db: handle, sql: "CREATE UNIQUE INDEX IF NOT EXISTS idx_outbox_app_idemp ON outbox(app_id, idempotency_key);")
    }

    private static func ensureColumn(db: OpaquePointer, table: String, column: String, definition: String) throws {
        var stmt: OpaquePointer?
        let sql = "PRAGMA table_info(\(table));"
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }
        var found = false
        while sqlite3_step(stmt) == SQLITE_ROW {
            if let cName = sqlite3_column_text(stmt, 1), String(cString: cName) == column {
                found = true
                break
            }
        }
        if !found {
            try exec(db: db, sql: "ALTER TABLE \(table) ADD COLUMN \(column) \(definition);")
        }
    }

    private final class SQLiteTransaction: OutboxTransaction {
        private let db: OpaquePointer

        init(db: OpaquePointer) {
            self.db = db
        }

        func all() throws -> [OutboxItem] {
            let sql = """
            SELECT id, app_id, server_id, device_id, generation, operation, payload,
                   idempotency_key, target, created_at_ms, attempts, next_attempt_at_ms,
                   status, last_error, app_uuid
            FROM outbox
            ORDER BY created_at_ms ASC, rowid ASC;
            """
            var stmt: OpaquePointer?
            guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
                throw SQLiteOutboxStore.sqliteError(db)
            }
            defer { sqlite3_finalize(stmt) }

            var items: [OutboxItem] = []
            while true {
                let step = sqlite3_step(stmt)
                if step == SQLITE_ROW {
                    let id = try requiredText(stmt, index: 0, column: "id")
                    let appId = try requiredText(stmt, index: 1, column: "app_id")
                    let serverId = try requiredText(stmt, index: 2, column: "server_id")
                    let deviceId = try requiredText(stmt, index: 3, column: "device_id")
                    let generation = Int(sqlite3_column_int64(stmt, 4))
                    let operation = try requiredText(stmt, index: 5, column: "operation")
                    let payload = try requiredText(stmt, index: 6, column: "payload")
                    let idempotencyKey = try requiredText(stmt, index: 7, column: "idempotency_key")
                    let target = optionalText(stmt, index: 8)
                    let createdAtMs = sqlite3_column_int64(stmt, 9)
                    let attempts = Int(sqlite3_column_int64(stmt, 10))
                    let nextAttemptAtMs = sqlite3_column_int64(stmt, 11)
                    let statusRaw = try requiredText(stmt, index: 12, column: "status")
                    guard let status = OutboxStatus(rawValue: statusRaw) else {
                        throw SmushError(code: .INTERNAL, message: "Invalid stored outbox status: \(statusRaw)")
                    }
                    let lastError = optionalText(stmt, index: 13)
                    let appUuid = optionalText(stmt, index: 14)

                    items.append(OutboxItem(
                        id: id,
                        appId: appId,
                        appUuid: appUuid,
                        serverId: serverId,
                        deviceId: deviceId,
                        targetGeneration: generation,
                        operation: operation,
                        payload: payload,
                        idempotencyKey: idempotencyKey,
                        target: target,
                        createdAtMs: createdAtMs,
                        attempts: attempts,
                        nextAttemptAtMs: nextAttemptAtMs,
                        status: status,
                        lastError: lastError
                    ))
                } else if step == SQLITE_DONE {
                    break
                } else {
                    throw SQLiteOutboxStore.sqliteError(db)
                }
            }
            return items
        }

        func put(_ item: OutboxItem) throws {
            let sql = """
            INSERT INTO outbox (
                id, app_id, server_id, device_id, generation, operation, payload,
                idempotency_key, target, created_at_ms, attempts, next_attempt_at_ms,
                status, last_error, app_uuid
            ) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15)
            ON CONFLICT(id) DO UPDATE SET
                app_id = excluded.app_id,
                server_id = excluded.server_id,
                device_id = excluded.device_id,
                generation = excluded.generation,
                operation = excluded.operation,
                payload = excluded.payload,
                idempotency_key = excluded.idempotency_key,
                target = excluded.target,
                created_at_ms = excluded.created_at_ms,
                attempts = excluded.attempts,
                next_attempt_at_ms = excluded.next_attempt_at_ms,
                status = excluded.status,
                last_error = excluded.last_error,
                app_uuid = excluded.app_uuid;
            """
            var stmt: OpaquePointer?
            guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
                throw SQLiteOutboxStore.sqliteError(db)
            }
            defer { sqlite3_finalize(stmt) }

            bindText(stmt, index: 1, value: item.id)
            bindText(stmt, index: 2, value: item.appId)
            bindText(stmt, index: 3, value: item.serverId)
            bindText(stmt, index: 4, value: item.deviceId)
            sqlite3_bind_int64(stmt, 5, Int64(item.targetGeneration))
            bindText(stmt, index: 6, value: item.operation)
            bindText(stmt, index: 7, value: item.payload)
            bindText(stmt, index: 8, value: item.idempotencyKey)
            bindOptionalText(stmt, index: 9, value: item.target)
            sqlite3_bind_int64(stmt, 10, item.createdAtMs)
            sqlite3_bind_int64(stmt, 11, Int64(item.attempts))
            sqlite3_bind_int64(stmt, 12, item.nextAttemptAtMs)
            bindText(stmt, index: 13, value: item.status.rawValue)
            bindOptionalText(stmt, index: 14, value: item.lastError)
            bindOptionalText(stmt, index: 15, value: item.appUuid)

            guard sqlite3_step(stmt) == SQLITE_DONE else {
                throw SQLiteOutboxStore.sqliteError(db)
            }
        }

        func delete(id: String) throws {
            let sql = "DELETE FROM outbox WHERE id = ?1;"
            var stmt: OpaquePointer?
            guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
                throw SQLiteOutboxStore.sqliteError(db)
            }
            defer { sqlite3_finalize(stmt) }
            bindText(stmt, index: 1, value: id)
            guard sqlite3_step(stmt) == SQLITE_DONE else {
                throw SQLiteOutboxStore.sqliteError(db)
            }
        }

        func deleteApp(_ appId: String) throws {
            let sql = "DELETE FROM outbox WHERE app_id = ?1;"
            var stmt: OpaquePointer?
            guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
                throw SQLiteOutboxStore.sqliteError(db)
            }
            defer { sqlite3_finalize(stmt) }
            bindText(stmt, index: 1, value: appId)
            guard sqlite3_step(stmt) == SQLITE_DONE else {
                throw SQLiteOutboxStore.sqliteError(db)
            }
        }

        private func requiredText(_ stmt: OpaquePointer, index: Int32, column: String) throws -> String {
            guard let text = optionalText(stmt, index: index) else {
                throw SmushError(code: .INTERNAL, message: "Missing required outbox column: \(column)")
            }
            return text
        }

        private func optionalText(_ stmt: OpaquePointer, index: Int32) -> String? {
            guard sqlite3_column_type(stmt, index) != SQLITE_NULL,
                  let cStr = sqlite3_column_text(stmt, index) else {
                return nil
            }
            return String(cString: cStr)
        }

        private func bindText(_ stmt: OpaquePointer, index: Int32, value: String) {
            let utf8Count = Int32(value.utf8.count)
            _ = value.withCString { cStr in
                sqlite3_bind_text(stmt, index, cStr, utf8Count, outboxSQLiteTransient)
            }
        }

        private func bindOptionalText(_ stmt: OpaquePointer, index: Int32, value: String?) {
            if let value {
                bindText(stmt, index: index, value: value)
            } else {
                sqlite3_bind_null(stmt, index)
            }
        }
    }

    private static func exec(db: OpaquePointer, sql: String) throws {
        var errMsg: UnsafeMutablePointer<CChar>?
        let rc = sqlite3_exec(db, sql, nil, nil, &errMsg)
        if rc != SQLITE_OK {
            let msg = errMsg.map { String(cString: $0) } ?? String(cString: sqlite3_errmsg(db))
            sqlite3_free(errMsg)
            throw SmushError(code: .INTERNAL, message: "SQLite error: \(msg)")
        }
    }

    private static func sqliteError(_ db: OpaquePointer) -> SmushError {
        let msg = String(cString: sqlite3_errmsg(db))
        return SmushError(code: .INTERNAL, message: "SQLite error: \(msg)")
    }
}
