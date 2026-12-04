import Foundation
import SQLite3

private let sqliteTransient = unsafeBitCast(-1, to: sqlite3_destructor_type.self)

/// Per-app SQLite key/value database backed by the system `sqlite3` C library (K-03).
/// Non-Sendable; owned and serialized by `CapabilityBroker` (actor).
final class AppStorageDB {
    static let maxValueBytes = 262_144

    private let dbURL: URL
    private let maxStorageBytes: Int
    private let externalUsedBytes: @Sendable () throws -> Int
    private var db: OpaquePointer?

    init(
        dbURL: URL,
        maxStorageBytes: Int,
        externalUsedBytes: @escaping @Sendable () throws -> Int = { 0 }
    ) throws {
        self.dbURL = dbURL
        self.maxStorageBytes = maxStorageBytes
        self.externalUsedBytes = externalUsedBytes
        try openAndInitialize()
    }

    deinit {
        close()
    }

    func close() {
        if let handle = db {
            sqlite3_close_v2(handle)
            db = nil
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

        try exec("""
        PRAGMA journal_mode = WAL;
        PRAGMA synchronous = NORMAL;
        PRAGMA busy_timeout = 5000;
        CREATE TABLE IF NOT EXISTS kv (
            key TEXT PRIMARY KEY NOT NULL,
            value_json TEXT NOT NULL,
            size_bytes INTEGER NOT NULL,
            updated_at REAL NOT NULL
        );
        """)
    }

    func get(key: String) throws -> JSONValue? {
        guard let db else { throw SmushError(code: .INTERNAL, message: "Database closed") }
        let sql = "SELECT value_json FROM kv WHERE key = ?1 LIMIT 1;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        bindText(stmt, index: 1, value: key)
        let step = sqlite3_step(stmt)
        if step == SQLITE_ROW {
            guard let cStr = sqlite3_column_text(stmt, 0) else {
                return .null
            }
            let jsonStr = String(cString: cStr)
            return try JSONDecoder().decode(JSONValue.self, from: Data(jsonStr.utf8))
        } else if step == SQLITE_DONE {
            return nil
        } else {
            throw sqliteError(db)
        }
    }

    @discardableResult
    func set(key: String, value: JSONValue) throws -> Int {
        let encoded = try encodeValue(value)
        try exec("BEGIN IMMEDIATE;")
        do {
            let size = try setInTransaction(key: key, encoded: encoded)
            try exec("COMMIT;")
            return size
        } catch {
            try? exec("ROLLBACK;")
            throw error
        }
    }

    func delete(key: String) throws -> Bool {
        try exec("BEGIN IMMEDIATE;")
        do {
            let deleted = try deleteInTransaction(key: key)
            try exec("COMMIT;")
            return deleted
        } catch {
            try? exec("ROLLBACK;")
            throw error
        }
    }

    struct KeysPage {
        let keys: [String]
        let truncated: Bool
        let nextCursor: String?
    }

    func keys(prefix: String?, limit: Int, cursor: String?) throws -> KeysPage {
        guard let db else { throw SmushError(code: .INTERNAL, message: "Database closed") }
        let upperBound = prefix.flatMap { Self.prefixUpperBound($0) }

        var clauses: [String] = []
        if let prefix, !prefix.isEmpty, upperBound != nil {
            clauses.append("key >= ?1 AND key < ?2")
        }
        if cursor != nil {
            clauses.append("key > ?3")
        }
        let whereClause = clauses.isEmpty ? "" : "WHERE " + clauses.joined(separator: " AND ")
        let sql = "SELECT key FROM kv \(whereClause) ORDER BY key ASC LIMIT ?4;"

        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        if let prefix, !prefix.isEmpty, let upperBound {
            bindText(stmt, index: 1, value: prefix)
            bindText(stmt, index: 2, value: upperBound)
        }
        if let cursor {
            bindText(stmt, index: 3, value: cursor)
        }
        sqlite3_bind_int64(stmt, 4, Int64(limit + 1))

        var collected: [String] = []
        while true {
            let step = sqlite3_step(stmt)
            if step == SQLITE_ROW {
                if let cStr = sqlite3_column_text(stmt, 0) {
                    collected.append(String(cString: cStr))
                }
            } else if step == SQLITE_DONE {
                break
            } else {
                throw sqliteError(db)
            }
        }

        let truncated = collected.count > limit
        let pageKeys = truncated ? Array(collected.prefix(limit)) : collected
        let nextCursor = truncated ? pageKeys.last : nil
        return KeysPage(keys: pageKeys, truncated: truncated, nextCursor: nextCursor)
    }

    enum TransactionOp {
        case set(key: String, value: JSONValue)
        case delete(key: String)
    }

    func applyTransaction(ops: [TransactionOp]) throws {
        var encodedOps: [(op: TransactionOp, encoded: String?)] = []
        encodedOps.reserveCapacity(ops.count)
        for op in ops {
            switch op {
            case .set(_, let value):
                encodedOps.append((op, try encodeValue(value)))
            case .delete:
                encodedOps.append((op, nil))
            }
        }

        try exec("BEGIN IMMEDIATE;")
        do {
            for item in encodedOps {
                switch item.op {
                case .set(let key, _):
                    if let encoded = item.encoded {
                        _ = try setInTransaction(key: key, encoded: encoded)
                    }
                case .delete(let key):
                    _ = try deleteInTransaction(key: key)
                }
            }
            try exec("COMMIT;")
        } catch {
            try? exec("ROLLBACK;")
            throw error
        }
    }

    func totalStoredBytes() throws -> Int {
        guard let db else { throw SmushError(code: .INTERNAL, message: "Database closed") }
        let sql = "SELECT COALESCE(SUM(size_bytes), 0) FROM kv;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }
        guard sqlite3_step(stmt) == SQLITE_ROW else {
            throw sqliteError(db)
        }
        return Int(sqlite3_column_int64(stmt, 0))
    }

    private func encodeValue(_ value: JSONValue) throws -> String {
        let data = try JSONEncoder().encode(value)
        guard data.count <= Self.maxValueBytes else {
            throw SmushError(
                code: .INVALID_ARGUMENT,
                message: "Storage value exceeds \(Self.maxValueBytes) byte limit"
            )
        }
        return String(decoding: data, as: UTF8.self)
    }

    private func setInTransaction(key: String, encoded: String) throws -> Int {
        guard let db else { throw SmushError(code: .INTERNAL, message: "Database closed") }
        let newBytes = encoded.utf8.count
        let existingBytes = try existingSizeBytes(key: key)
        let currentTotal = try totalStoredBytes()
        let externalTotal = try externalUsedBytes()
        let projectedTotal = currentTotal + externalTotal - existingBytes + newBytes
        guard projectedTotal <= maxStorageBytes else {
            throw SmushError(
                code: .QUOTA,
                message: "App storage quota (\(maxStorageBytes) bytes) exceeded"
            )
        }

        let sql = """
        INSERT INTO kv (key, value_json, size_bytes, updated_at)
        VALUES (?1, ?2, ?3, ?4)
        ON CONFLICT(key) DO UPDATE SET
            value_json = excluded.value_json,
            size_bytes = excluded.size_bytes,
            updated_at = excluded.updated_at;
        """
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        bindText(stmt, index: 1, value: key)
        bindText(stmt, index: 2, value: encoded)
        sqlite3_bind_int64(stmt, 3, Int64(newBytes))
        sqlite3_bind_double(stmt, 4, Date().timeIntervalSince1970)

        guard sqlite3_step(stmt) == SQLITE_DONE else {
            throw sqliteError(db)
        }
        return newBytes
    }

    private func deleteInTransaction(key: String) throws -> Bool {
        guard let db else { throw SmushError(code: .INTERNAL, message: "Database closed") }
        let sql = "DELETE FROM kv WHERE key = ?1;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        bindText(stmt, index: 1, value: key)
        guard sqlite3_step(stmt) == SQLITE_DONE else {
            throw sqliteError(db)
        }
        return sqlite3_changes(db) > 0
    }

    private func existingSizeBytes(key: String) throws -> Int {
        guard let db else { throw SmushError(code: .INTERNAL, message: "Database closed") }
        let sql = "SELECT size_bytes FROM kv WHERE key = ?1 LIMIT 1;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        bindText(stmt, index: 1, value: key)
        if sqlite3_step(stmt) == SQLITE_ROW {
            return Int(sqlite3_column_int64(stmt, 0))
        }
        return 0
    }

    private func exec(_ sql: String) throws {
        guard let db else { throw SmushError(code: .INTERNAL, message: "Database closed") }
        var errMsg: UnsafeMutablePointer<CChar>?
        let rc = sqlite3_exec(db, sql, nil, nil, &errMsg)
        if rc != SQLITE_OK {
            let msg = errMsg.map { String(cString: $0) } ?? String(cString: sqlite3_errmsg(db))
            sqlite3_free(errMsg)
            throw SmushError(code: .INTERNAL, message: msg)
        }
    }

    private func bindText(_ stmt: OpaquePointer, index: Int32, value: String) {
        let utf8Count = Int32(value.utf8.count)
        _ = value.withCString { cStr in
            sqlite3_bind_text(stmt, index, cStr, utf8Count, sqliteTransient)
        }
    }

    private func sqliteError(_ db: OpaquePointer) -> SmushError {
        let msg = String(cString: sqlite3_errmsg(db))
        return SmushError(code: .INTERNAL, message: "SQLite error: \(msg)")
    }

    private static func prefixUpperBound(_ prefix: String) -> String? {
        var bytes = Array(prefix.utf8)
        guard let last = bytes.last, last < 0xFF else { return nil }
        bytes[bytes.count - 1] = last + 1
        return String(bytes: bytes, encoding: .utf8)
    }
}
