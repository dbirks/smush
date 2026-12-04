import Foundation
import SQLite3

/// Per-app typed collections backed by the shared `storage.sqlite` handle in `AppStorageDB` (K-03).
/// Non-Sendable; owned and serialized by `CapabilityBroker` (actor).
struct AppCollections {
    static let maxCollections = 64
    static let maxFields = 64
    static let maxWhereClauses = 32
    static let maxOrderByClauses = 8
    static let maxQueryLimit = 500
    static let maxTransactionOps = 200
    static let maxStringLength = 262_144

    enum FieldType: String, Codable, Sendable, Equatable {
        case string
        case number
        case integer
        case boolean
        case json
        case datetime

        var sqliteColumnType: String {
            switch self {
            case .string, .datetime, .json:
                return "TEXT"
            case .integer, .boolean:
                return "INTEGER"
            case .number:
                return "REAL"
            }
        }
    }

    struct FieldDefinition: Codable, Sendable, Equatable {
        let name: String
        let type: FieldType
        let indexed: Bool
        let required: Bool
    }

    struct CollectionInfo: Sendable, Equatable {
        let name: String
        let primaryKey: String
        let fields: [FieldDefinition]
        let recordCount: Int
    }

    struct CreateCollectionResult: Sendable, Equatable {
        let name: String
        let created: Bool
        let version: Int
    }

    struct QueryResult: Sendable, Equatable {
        let records: [[String: JSONValue]]
        let truncated: Bool
        let nextCursor: String?
    }

    struct InsertResult: Sendable, Equatable {
        let id: String
        let created: Bool
    }

    struct UpdateResult: Sendable, Equatable {
        let id: String
        let updated: Bool
    }

    struct DeleteResult: Sendable, Equatable {
        let id: String
        let deleted: Bool
    }

    struct WhereClause: Sendable, Equatable {
        let field: String
        let op: String
        let value: JSONValue
    }

    struct OrderByClause: Sendable, Equatable {
        let field: String
        let descending: Bool
    }

    enum TransactionOp: Sendable, Equatable {
        case insert(collection: String, record: [String: JSONValue])
        case update(collection: String, id: String, patch: [String: JSONValue])
        case delete(collection: String, id: String)
    }

    private struct CollectionSchema {
        let name: String
        let primaryKey: String
        let version: Int
        let fields: [FieldDefinition]
        let fieldMap: [String: FieldDefinition]

        init(name: String, primaryKey: String, version: Int, fields: [FieldDefinition]) {
            self.name = name
            self.primaryKey = primaryKey
            self.version = version
            self.fields = fields
            self.fieldMap = Dictionary(uniqueKeysWithValues: fields.map { ($0.name, $0) })
        }

        func columnExpression(for fieldName: String) -> String {
            if fieldName == primaryKey && fieldMap[fieldName] == nil {
                return "_id"
            }
            return "f_\(fieldName)"
        }
    }

    private enum BoundValue {
        case text(String)
        case int64(Int64)
        case double(Double)
        case null
    }

    private let storageDB: AppStorageDB

    init(storageDB: AppStorageDB) {
        self.storageDB = storageDB
    }

    // MARK: - Public Operations

    func collections() throws -> [CollectionInfo] {
        try storageDB.withSQLiteHandle { db in
            let schemas = try loadAllSchemas(db: db)
            var result: [CollectionInfo] = []
            result.reserveCapacity(schemas.count)
            for schema in schemas {
                let count = try countRecords(db: db, collection: schema.name)
                result.append(CollectionInfo(
                    name: schema.name,
                    primaryKey: schema.primaryKey,
                    fields: schema.fields,
                    recordCount: count
                ))
            }
            return result
        }
    }

    func createCollection(
        name: String,
        fields: [FieldDefinition],
        primaryKey: String = "id"
    ) throws -> CreateCollectionResult {
        guard AppStorageDB.isValidSQLIdentifier(name) else {
            throw Self.invalidArg("Invalid collection name: \(name)")
        }
        guard AppStorageDB.isValidSQLIdentifier(primaryKey) else {
            throw Self.invalidArg("Invalid primaryKey: \(primaryKey)")
        }
        guard (1...Self.maxFields).contains(fields.count) else {
            throw Self.invalidArg("fields must declare 1..\(Self.maxFields) fields")
        }

        var seenNames: Set<String> = []
        for field in fields {
            guard AppStorageDB.isValidSQLIdentifier(field.name) else {
                throw Self.invalidArg("Invalid field name: \(field.name)")
            }
            guard seenNames.insert(field.name).inserted else {
                throw Self.invalidArg("Duplicate field name: \(field.name)")
            }
            if field.name == primaryKey && field.type != .string {
                throw Self.invalidArg("Primary key field '\(primaryKey)' must have type 'string'")
            }
        }

        let sortedFields = fields.sorted { $0.name < $1.name }
        let fieldsData = try Self.encodeCanonicalJSON(sortedFields)
        let fieldsJSON = String(decoding: fieldsData, as: UTF8.self)
        let definitionHash = Data("\(primaryKey)\n\(fieldsJSON)".utf8).sha256Hex()

        return try storageDB.inTransaction { db in
            if let existing = try loadSchemaMetadata(db: db, name: name) {
                if existing.definitionHash == definitionHash {
                    return CreateCollectionResult(name: name, created: false, version: existing.version)
                }
                throw SmushError(
                    code: .CONFLICT,
                    message: "Collection '\(name)' already exists with a different definition"
                )
            }

            let count = try countCollections(db: db)
            guard count < Self.maxCollections else {
                throw SmushError(code: .QUOTA, message: "Collection limit (\(Self.maxCollections)) exceeded")
            }

            let currentUsed = try storageDB.totalUsedBytesIncludingExternal()
            guard currentUsed < storageDB.storageBudgetBytes else {
                throw SmushError(
                    code: .QUOTA,
                    message: "App storage quota (\(storageDB.storageBudgetBytes) bytes) exceeded"
                )
            }

            let colDefs = ["_id TEXT PRIMARY KEY NOT NULL", "_size_bytes INTEGER NOT NULL"]
                + sortedFields.map { "f_\($0.name) \($0.type.sqliteColumnType)" }
            let createTableSQL = "CREATE TABLE c_\(name) (\(colDefs.joined(separator: ", ")));"
            try storageDB.exec(createTableSQL)

            for field in sortedFields where field.indexed {
                let indexName = "idx_\(name.utf8.count)_\(name)_\(field.name)"
                let indexSQL = "CREATE INDEX \(indexName) ON c_\(name) (f_\(field.name));"
                try storageDB.exec(indexSQL)
            }

            let insertMetaSQL = """
            INSERT INTO smush_collections (name, definition_hash, version, fields_json, primary_key)
            VALUES (?1, ?2, ?3, ?4, ?5);
            """
            var stmt: OpaquePointer?
            guard sqlite3_prepare_v2(db, insertMetaSQL, -1, &stmt, nil) == SQLITE_OK, let stmt else {
                throw storageDB.sqliteError(db)
            }
            defer { sqlite3_finalize(stmt) }
            storageDB.bindText(stmt, index: 1, value: name)
            storageDB.bindText(stmt, index: 2, value: definitionHash)
            sqlite3_bind_int64(stmt, 3, 1)
            storageDB.bindText(stmt, index: 4, value: fieldsJSON)
            storageDB.bindText(stmt, index: 5, value: primaryKey)
            let step = sqlite3_step(stmt)
            guard step == SQLITE_DONE else {
                throw storageDB.sqliteError(db, stepCode: step, mapConstraintToConflict: true)
            }

            return CreateCollectionResult(name: name, created: true, version: 1)
        }
    }

    func query(
        collection: String,
        whereClauses: [WhereClause] = [],
        orderBy: [OrderByClause] = [],
        limit: Int = Self.maxQueryLimit,
        offset: Int = 0
    ) throws -> QueryResult {
        guard AppStorageDB.isValidSQLIdentifier(collection) else {
            throw Self.invalidArg("Invalid collection name: \(collection)")
        }
        guard whereClauses.count <= Self.maxWhereClauses else {
            throw Self.invalidArg("where exceeds \(Self.maxWhereClauses) clauses")
        }
        guard orderBy.count <= Self.maxOrderByClauses else {
            throw Self.invalidArg("orderBy exceeds \(Self.maxOrderByClauses) clauses")
        }
        guard (1...Self.maxQueryLimit).contains(limit) else {
            throw Self.invalidArg("limit must be an integer in 1..\(Self.maxQueryLimit)")
        }
        guard offset >= 0 else {
            throw Self.invalidArg("Invalid query cursor")
        }

        return try storageDB.withSQLiteHandle { db in
            let schema = try requireSchema(db: db, name: collection)

            var params: [BoundValue] = []
            var whereFragments: [String] = []
            whereFragments.reserveCapacity(whereClauses.count)
            for clause in whereClauses {
                guard AppStorageDB.isValidSQLIdentifier(clause.field),
                      schema.fieldMap[clause.field] != nil || clause.field == schema.primaryKey else {
                    throw Self.invalidArg("Unknown or invalid field in where clause: \(clause.field)")
                }
                whereFragments.append(try buildWhereFragment(clause: clause, schema: schema, params: &params))
            }

            var orderFragments: [String] = []
            orderFragments.reserveCapacity(orderBy.count + 1)
            for item in orderBy {
                guard AppStorageDB.isValidSQLIdentifier(item.field),
                      schema.fieldMap[item.field] != nil || item.field == schema.primaryKey else {
                    throw Self.invalidArg("Unknown or invalid field in orderBy: \(item.field)")
                }
                let dir = item.descending ? "DESC" : "ASC"
                orderFragments.append("\(schema.columnExpression(for: item.field)) \(dir)")
            }
            orderFragments.append("rowid ASC")

            let selectCols = (["_id"] + schema.fields.map { "f_\($0.name)" }).joined(separator: ", ")
            let whereSQL = whereFragments.isEmpty ? "" : " WHERE " + whereFragments.joined(separator: " AND ")
            let orderSQL = " ORDER BY " + orderFragments.joined(separator: ", ")

            params.append(.int64(Int64(limit + 1)))
            let limitIdx = params.count
            params.append(.int64(Int64(offset)))
            let offsetIdx = params.count

            let sql = "SELECT \(selectCols) FROM c_\(schema.name)\(whereSQL)\(orderSQL) LIMIT ?\(limitIdx) OFFSET ?\(offsetIdx);"
            var stmt: OpaquePointer?
            guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
                throw storageDB.sqliteError(db)
            }
            defer { sqlite3_finalize(stmt) }

            for (paramIdx, param) in params.enumerated() {
                bind(param, to: stmt, index: Int32(paramIdx + 1))
            }

            var rows: [[String: JSONValue]] = []
            while true {
                let step = sqlite3_step(stmt)
                if step == SQLITE_ROW {
                    rows.append(try decodeRow(stmt: stmt, schema: schema))
                } else if step == SQLITE_DONE {
                    break
                } else {
                    throw storageDB.sqliteError(db, stepCode: step)
                }
            }

            let truncated = rows.count > limit
            let pageRows = truncated ? Array(rows.prefix(limit)) : rows
            let nextCursor = truncated ? String(offset + limit) : nil
            return QueryResult(records: pageRows, truncated: truncated, nextCursor: nextCursor)
        }
    }

    func insert(collection: String, record: [String: JSONValue]) throws -> InsertResult {
        try storageDB.inTransaction { db in
            try insertInTransaction(db: db, collection: collection, record: record)
        }
    }

    func update(collection: String, id: String, patch: [String: JSONValue]) throws -> UpdateResult {
        try storageDB.inTransaction { db in
            try updateInTransaction(db: db, collection: collection, id: id, patch: patch)
        }
    }

    func delete(collection: String, id: String) throws -> DeleteResult {
        try storageDB.inTransaction { db in
            try deleteInTransaction(db: db, collection: collection, id: id)
        }
    }

    func applyTransaction(ops: [TransactionOp]) throws -> Int {
        guard (1...Self.maxTransactionOps).contains(ops.count) else {
            throw Self.invalidArg("ops must be an array of 1..\(Self.maxTransactionOps) operations")
        }
        return try storageDB.inTransaction { db in
            for op in ops {
                switch op {
                case .insert(let collection, let record):
                    _ = try insertInTransaction(db: db, collection: collection, record: record)
                case .update(let collection, let id, let patch):
                    _ = try updateInTransaction(db: db, collection: collection, id: id, patch: patch)
                case .delete(let collection, let id):
                    _ = try deleteInTransaction(db: db, collection: collection, id: id)
                }
            }
            return ops.count
        }
    }

    // MARK: - In-Transaction Mutations

    private func insertInTransaction(
        db: OpaquePointer,
        collection: String,
        record: [String: JSONValue]
    ) throws -> InsertResult {
        guard AppStorageDB.isValidSQLIdentifier(collection) else {
            throw Self.invalidArg("Invalid collection name: \(collection)")
        }
        guard (1...Self.maxFields).contains(record.count) else {
            throw Self.invalidArg("record must have 1..\(Self.maxFields) properties")
        }
        let schema = try requireSchema(db: db, name: collection)

        for key in record.keys {
            guard AppStorageDB.isValidSQLIdentifier(key),
                  schema.fieldMap[key] != nil || key == schema.primaryKey else {
                throw Self.invalidArg("Unknown or invalid field in record: \(key)")
            }
        }

        let id: String
        if let rawPk = record[schema.primaryKey] {
            guard let pkStr = rawPk.stringValue, Self.isValidRecordId(pkStr) else {
                throw Self.invalidArg("Primary key '\(schema.primaryKey)' must match ^[A-Za-z0-9_.:-]{1,128}$")
            }
            id = pkStr
        } else {
            id = UUID().uuidString.lowercased()
        }

        if try recordExists(db: db, collection: schema.name, id: id) {
            throw SmushError(
                code: .CONFLICT,
                message: "Record '\(id)' already exists in '\(schema.name)'"
            )
        }

        var normalizedRecord: [String: JSONValue] = [schema.primaryKey: .string(id)]
        var boundFields: [BoundValue] = []
        boundFields.reserveCapacity(schema.fields.count)

        for field in schema.fields {
            let rawVal: JSONValue? = (field.name == schema.primaryKey) ? .string(id) : record[field.name]
            if let val = rawVal, val != .null {
                let bound = try Self.validateAndBindField(val, field: field)
                normalizedRecord[field.name] = val
                boundFields.append(bound)
            } else {
                guard !field.required else {
                    throw Self.invalidArg("Missing required field '\(field.name)'")
                }
                boundFields.append(.null)
            }
        }

        let sizeBytes = try Self.encodeCanonicalJSON(JSONValue.object(normalizedRecord)).count
        let currentUsed = try storageDB.totalUsedBytesIncludingExternal()
        guard currentUsed + sizeBytes <= storageDB.storageBudgetBytes else {
            throw SmushError(
                code: .QUOTA,
                message: "App storage quota (\(storageDB.storageBudgetBytes) bytes) exceeded"
            )
        }

        let colNames = ["_id", "_size_bytes"] + schema.fields.map { "f_\($0.name)" }
        let placeholders = (1...colNames.count).map { "?\($0)" }.joined(separator: ", ")
        let sql = "INSERT INTO c_\(schema.name) (\(colNames.joined(separator: ", "))) VALUES (\(placeholders));"

        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw storageDB.sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        storageDB.bindText(stmt, index: 1, value: id)
        sqlite3_bind_int64(stmt, 2, Int64(sizeBytes))
        for (idx, bound) in boundFields.enumerated() {
            bind(bound, to: stmt, index: Int32(idx + 3))
        }

        let step = sqlite3_step(stmt)
        guard step == SQLITE_DONE else {
            throw storageDB.sqliteError(db, stepCode: step, mapConstraintToConflict: true)
        }

        return InsertResult(id: id, created: true)
    }

    private func updateInTransaction(
        db: OpaquePointer,
        collection: String,
        id: String,
        patch: [String: JSONValue]
    ) throws -> UpdateResult {
        guard AppStorageDB.isValidSQLIdentifier(collection) else {
            throw Self.invalidArg("Invalid collection name: \(collection)")
        }
        guard Self.isValidRecordId(id) else {
            throw Self.invalidArg("Invalid record id: \(id)")
        }
        guard (1...Self.maxFields).contains(patch.count) else {
            throw Self.invalidArg("patch must have 1..\(Self.maxFields) properties")
        }
        let schema = try requireSchema(db: db, name: collection)

        for key in patch.keys {
            guard AppStorageDB.isValidSQLIdentifier(key),
                  schema.fieldMap[key] != nil || key == schema.primaryKey else {
                throw Self.invalidArg("Unknown or invalid field in patch: \(key)")
            }
        }
        if let pkPatch = patch[schema.primaryKey], pkPatch != .string(id) {
            throw Self.invalidArg("Cannot modify primary key '\(schema.primaryKey)'")
        }

        guard let existing = try loadExistingRecord(db: db, schema: schema, id: id) else {
            throw SmushError(code: .NOT_FOUND, message: "Record '\(id)' not found in '\(schema.name)'")
        }

        var merged = existing.record
        for (key, value) in patch where key != schema.primaryKey {
            if value == .null {
                merged.removeValue(forKey: key)
            } else {
                merged[key] = value
            }
        }
        merged[schema.primaryKey] = .string(id)

        var normalizedRecord: [String: JSONValue] = [schema.primaryKey: .string(id)]
        var boundFields: [BoundValue] = []
        boundFields.reserveCapacity(schema.fields.count)

        for field in schema.fields {
            let rawVal: JSONValue? = (field.name == schema.primaryKey) ? .string(id) : merged[field.name]
            if let val = rawVal, val != .null {
                let bound = try Self.validateAndBindField(val, field: field)
                normalizedRecord[field.name] = val
                boundFields.append(bound)
            } else {
                guard !field.required else {
                    throw Self.invalidArg("Missing required field '\(field.name)'")
                }
                boundFields.append(.null)
            }
        }

        let newSizeBytes = try Self.encodeCanonicalJSON(JSONValue.object(normalizedRecord)).count
        let currentUsed = try storageDB.totalUsedBytesIncludingExternal()
        let projected = currentUsed - existing.sizeBytes + newSizeBytes
        guard projected <= storageDB.storageBudgetBytes else {
            throw SmushError(
                code: .QUOTA,
                message: "App storage quota (\(storageDB.storageBudgetBytes) bytes) exceeded"
            )
        }

        var setClauses = ["_size_bytes = ?1"]
        for (idx, field) in schema.fields.enumerated() {
            setClauses.append("f_\(field.name) = ?\(idx + 2)")
        }
        let idParamIdx = Int32(schema.fields.count + 2)
        let sql = "UPDATE c_\(schema.name) SET \(setClauses.joined(separator: ", ")) WHERE _id = ?\(idParamIdx);"

        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw storageDB.sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        sqlite3_bind_int64(stmt, 1, Int64(newSizeBytes))
        for (idx, bound) in boundFields.enumerated() {
            bind(bound, to: stmt, index: Int32(idx + 2))
        }
        storageDB.bindText(stmt, index: idParamIdx, value: id)

        let step = sqlite3_step(stmt)
        guard step == SQLITE_DONE else {
            throw storageDB.sqliteError(db, stepCode: step, mapConstraintToConflict: true)
        }

        return UpdateResult(id: id, updated: true)
    }

    private func deleteInTransaction(
        db: OpaquePointer,
        collection: String,
        id: String
    ) throws -> DeleteResult {
        guard AppStorageDB.isValidSQLIdentifier(collection) else {
            throw Self.invalidArg("Invalid collection name: \(collection)")
        }
        guard Self.isValidRecordId(id) else {
            throw Self.invalidArg("Invalid record id: \(id)")
        }
        let schema = try requireSchema(db: db, name: collection)

        let sql = "DELETE FROM c_\(schema.name) WHERE _id = ?1;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw storageDB.sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        storageDB.bindText(stmt, index: 1, value: id)
        let step = sqlite3_step(stmt)
        guard step == SQLITE_DONE else {
            throw storageDB.sqliteError(db, stepCode: step)
        }
        return DeleteResult(id: id, deleted: sqlite3_changes(db) > 0)
    }

    // MARK: - Schema & Row Helpers

    private func loadAllSchemas(db: OpaquePointer) throws -> [CollectionSchema] {
        let sql = "SELECT name, version, fields_json, primary_key FROM smush_collections ORDER BY name ASC;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw storageDB.sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        var schemas: [CollectionSchema] = []
        while true {
            let step = sqlite3_step(stmt)
            if step == SQLITE_ROW {
                guard let namePtr = sqlite3_column_text(stmt, 0),
                      let fieldsPtr = sqlite3_column_text(stmt, 2),
                      let pkPtr = sqlite3_column_text(stmt, 3) else {
                    throw SmushError(code: .INTERNAL, message: "Corrupt collection metadata row")
                }
                let name = String(cString: namePtr)
                let version = Int(sqlite3_column_int64(stmt, 1))
                let fieldsJSON = String(cString: fieldsPtr)
                let primaryKey = String(cString: pkPtr)
                guard AppStorageDB.isValidSQLIdentifier(name), AppStorageDB.isValidSQLIdentifier(primaryKey) else {
                    throw SmushError(code: .INTERNAL, message: "Corrupt collection identifier in metadata")
                }
                let fields = try decodeFields(fieldsJSON)
                schemas.append(CollectionSchema(name: name, primaryKey: primaryKey, version: version, fields: fields))
            } else if step == SQLITE_DONE {
                break
            } else {
                throw storageDB.sqliteError(db, stepCode: step)
            }
        }
        return schemas
    }

    private func loadSchemaMetadata(
        db: OpaquePointer,
        name: String
    ) throws -> (definitionHash: String, version: Int, fieldsJSON: String, primaryKey: String)? {
        let sql = "SELECT definition_hash, version, fields_json, primary_key FROM smush_collections WHERE name = ?1 LIMIT 1;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw storageDB.sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        storageDB.bindText(stmt, index: 1, value: name)
        let step = sqlite3_step(stmt)
        if step == SQLITE_ROW {
            guard let hashPtr = sqlite3_column_text(stmt, 0),
                  let fieldsPtr = sqlite3_column_text(stmt, 2),
                  let pkPtr = sqlite3_column_text(stmt, 3) else {
                throw SmushError(code: .INTERNAL, message: "Corrupt collection metadata row")
            }
            return (
                String(cString: hashPtr),
                Int(sqlite3_column_int64(stmt, 1)),
                String(cString: fieldsPtr),
                String(cString: pkPtr)
            )
        } else if step == SQLITE_DONE {
            return nil
        } else {
            throw storageDB.sqliteError(db, stepCode: step)
        }
    }

    private func requireSchema(db: OpaquePointer, name: String) throws -> CollectionSchema {
        guard let meta = try loadSchemaMetadata(db: db, name: name) else {
            throw SmushError(code: .NOT_FOUND, message: "Collection '\(name)' not found")
        }
        guard AppStorageDB.isValidSQLIdentifier(meta.primaryKey) else {
            throw SmushError(code: .INTERNAL, message: "Corrupt primaryKey in collection metadata")
        }
        let fields = try decodeFields(meta.fieldsJSON)
        return CollectionSchema(name: name, primaryKey: meta.primaryKey, version: meta.version, fields: fields)
    }

    private func decodeFields(_ json: String) throws -> [FieldDefinition] {
        let fields = try JSONDecoder().decode([FieldDefinition].self, from: Data(json.utf8))
        var names = Set<String>()
        guard (1...Self.maxFields).contains(fields.count),
              fields.allSatisfy({ AppStorageDB.isValidSQLIdentifier($0.name) && names.insert($0.name).inserted }) else {
            throw SmushError(code: .INTERNAL, message: "Corrupt collection fields in metadata")
        }
        return fields
    }

    private func countCollections(db: OpaquePointer) throws -> Int {
        let sql = "SELECT COUNT(*) FROM smush_collections;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw storageDB.sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }
        guard sqlite3_step(stmt) == SQLITE_ROW else {
            throw storageDB.sqliteError(db)
        }
        return Int(sqlite3_column_int64(stmt, 0))
    }

    private func countRecords(db: OpaquePointer, collection: String) throws -> Int {
        let sql = "SELECT COUNT(*) FROM c_\(collection);"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw storageDB.sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }
        guard sqlite3_step(stmt) == SQLITE_ROW else {
            throw storageDB.sqliteError(db)
        }
        return Int(sqlite3_column_int64(stmt, 0))
    }

    private func recordExists(db: OpaquePointer, collection: String, id: String) throws -> Bool {
        let sql = "SELECT 1 FROM c_\(collection) WHERE _id = ?1 LIMIT 1;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw storageDB.sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }
        storageDB.bindText(stmt, index: 1, value: id)
        let step = sqlite3_step(stmt)
        if step == SQLITE_ROW {
            return true
        } else if step == SQLITE_DONE {
            return false
        } else {
            throw storageDB.sqliteError(db, stepCode: step)
        }
    }

    private func loadExistingRecord(
        db: OpaquePointer,
        schema: CollectionSchema,
        id: String
    ) throws -> (record: [String: JSONValue], sizeBytes: Int)? {
        let selectCols = (["_id", "_size_bytes"] + schema.fields.map { "f_\($0.name)" }).joined(separator: ", ")
        let sql = "SELECT \(selectCols) FROM c_\(schema.name) WHERE _id = ?1 LIMIT 1;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw storageDB.sqliteError(db)
        }
        defer { sqlite3_finalize(stmt) }

        storageDB.bindText(stmt, index: 1, value: id)
        let step = sqlite3_step(stmt)
        if step == SQLITE_ROW {
            let sizeBytes = Int(sqlite3_column_int64(stmt, 1))
            let record = try decodeRow(stmt: stmt, schema: schema, firstFieldColIndex: 2)
            return (record, sizeBytes)
        } else if step == SQLITE_DONE {
            return nil
        } else {
            throw storageDB.sqliteError(db, stepCode: step)
        }
    }

    private func decodeRow(
        stmt: OpaquePointer,
        schema: CollectionSchema,
        firstFieldColIndex: Int32 = 1
    ) throws -> [String: JSONValue] {
        guard sqlite3_column_type(stmt, 0) != SQLITE_NULL,
              let idPtr = sqlite3_column_text(stmt, 0) else {
            throw SmushError(code: .INTERNAL, message: "Missing primary key in collection row")
        }
        var record: [String: JSONValue] = [schema.primaryKey: .string(String(cString: idPtr))]
        for (idx, field) in schema.fields.enumerated() {
            if field.name == schema.primaryKey {
                continue
            }
            let colIdx = firstFieldColIndex + Int32(idx)
            if sqlite3_column_type(stmt, colIdx) == SQLITE_NULL {
                continue
            }
            switch field.type {
            case .string, .datetime:
                if let cStr = sqlite3_column_text(stmt, colIdx) {
                    let length = Int(sqlite3_column_bytes(stmt, colIdx))
                    record[field.name] = .string(String(decoding: UnsafeBufferPointer(start: cStr, count: length), as: UTF8.self))
                }
            case .integer:
                record[field.name] = .number(Double(sqlite3_column_int64(stmt, colIdx)))
            case .number:
                record[field.name] = .number(sqlite3_column_double(stmt, colIdx))
            case .boolean:
                record[field.name] = .bool(sqlite3_column_int64(stmt, colIdx) != 0)
            case .json:
                if let cStr = sqlite3_column_text(stmt, colIdx) {
                    let jsonStr = String(cString: cStr)
                    record[field.name] = try JSONDecoder().decode(JSONValue.self, from: Data(jsonStr.utf8))
                }
            }
        }
        return record
    }

    // MARK: - Query & Value Validation Helpers

    private func buildWhereFragment(
        clause: WhereClause,
        schema: CollectionSchema,
        params: inout [BoundValue]
    ) throws -> String {
        let fieldType = schema.fieldMap[clause.field]?.type ?? .string
        let col = schema.columnExpression(for: clause.field)

        switch clause.op {
        case "=":
            if clause.value == .null {
                return "\(col) IS NULL"
            }
            guard let bound = try Self.boundValueForEquality(clause.value, fieldType: fieldType) else {
                return "0 = 1"
            }
            params.append(bound)
            return "\(col) = ?\(params.count)"

        case "!=":
            if clause.value == .null {
                return "\(col) IS NOT NULL"
            }
            guard let bound = try Self.boundValueForEquality(clause.value, fieldType: fieldType) else {
                return "1 = 1"
            }
            params.append(bound)
            return "(\(col) IS NULL OR \(col) != ?\(params.count))"

        case "<", "<=", ">", ">=":
            if clause.value == .null {
                return "0 = 1"
            }
            guard let bound = try Self.boundValueForComparison(clause.value, fieldType: fieldType) else {
                return "0 = 1"
            }
            params.append(bound)
            return "(\(col) IS NOT NULL AND \(col) \(clause.op) ?\(params.count))"

        case "in":
            guard case .array(let items) = clause.value else {
                throw Self.invalidArg("'in' operator requires an array value")
            }
            guard items.count <= 1024 else {
                throw Self.invalidArg("'in' array exceeds 1024 items")
            }
            var hasNull = false
            var placeholders: [String] = []
            for item in items {
                if item == .null {
                    hasNull = true
                } else if let bound = try Self.boundValueForEquality(item, fieldType: fieldType) {
                    params.append(bound)
                    placeholders.append("?\(params.count)")
                }
            }
            if !hasNull && placeholders.isEmpty {
                return "0 = 1"
            }
            if hasNull && placeholders.isEmpty {
                return "\(col) IS NULL"
            }
            let inSQL = "\(col) IN (\(placeholders.joined(separator: ", ")))"
            return hasNull ? "(\(col) IS NULL OR \(inSQL))" : inSQL

        case "prefix":
            guard case .string(let prefix) = clause.value else {
                throw Self.invalidArg("'prefix' operator requires a string value")
            }
            guard prefix.count <= Self.maxStringLength else {
                throw Self.invalidArg("prefix exceeds \(Self.maxStringLength) characters")
            }
            guard fieldType == .string || fieldType == .datetime else {
                return "0 = 1"
            }
            if prefix.isEmpty {
                return "\(col) IS NOT NULL"
            }
            if let upper = AppStorageDB.prefixUpperBound(prefix) {
                params.append(.text(prefix))
                let lowIdx = params.count
                params.append(.text(upper))
                let highIdx = params.count
                return "(\(col) >= ?\(lowIdx) AND \(col) < ?\(highIdx))"
            } else {
                params.append(.int64(Int64(prefix.count)))
                let lenIdx = params.count
                params.append(.text(prefix))
                let valIdx = params.count
                return "(\(col) IS NOT NULL AND substr(\(col), 1, ?\(lenIdx)) = ?\(valIdx))"
            }

        default:
            throw Self.invalidArg("Unsupported query operator: \(clause.op)")
        }
    }

    private func bind(_ value: BoundValue, to stmt: OpaquePointer, index: Int32) {
        switch value {
        case .text(let str):
            storageDB.bindText(stmt, index: index, value: str)
        case .int64(let num):
            sqlite3_bind_int64(stmt, index, num)
        case .double(let num):
            sqlite3_bind_double(stmt, index, num)
        case .null:
            sqlite3_bind_null(stmt, index)
        }
    }

    private static func validateAndBindField(_ value: JSONValue, field: FieldDefinition) throws -> BoundValue {
        switch field.type {
        case .string, .datetime:
            guard case .string(let s) = value else {
                throw invalidArg("Field '\(field.name)' must be a string")
            }
            guard s.count <= maxStringLength else {
                throw invalidArg("Field '\(field.name)' exceeds \(maxStringLength) characters")
            }
            return .text(s)

        case .integer:
            guard case .number(let d) = value, d.isFinite, let intVal = Int64(exactly: d) else {
                throw invalidArg("Field '\(field.name)' must be an integer")
            }
            return .int64(intVal)

        case .number:
            guard case .number(let d) = value, d.isFinite else {
                throw invalidArg("Field '\(field.name)' must be a finite number")
            }
            return .double(d)

        case .boolean:
            guard case .bool(let b) = value else {
                throw invalidArg("Field '\(field.name)' must be a boolean")
            }
            return .int64(b ? 1 : 0)

        case .json:
            let data = try encodeCanonicalJSON(value)
            return .text(String(decoding: data, as: UTF8.self))
        }
    }

    private static func boundValueForEquality(_ value: JSONValue, fieldType: FieldType) throws -> BoundValue? {
        switch fieldType {
        case .string, .datetime:
            guard case .string(let s) = value else { return nil }
            guard s.count <= maxStringLength else {
                throw invalidArg("Query string value exceeds \(maxStringLength) characters")
            }
            return .text(s)
        case .integer:
            guard case .number(let d) = value, d.isFinite, let intVal = Int64(exactly: d) else { return nil }
            return .int64(intVal)
        case .number:
            guard case .number(let d) = value, d.isFinite else { return nil }
            return .double(d)
        case .boolean:
            guard case .bool(let b) = value else { return nil }
            return .int64(b ? 1 : 0)
        case .json:
            let data = try encodeCanonicalJSON(value)
            return .text(String(decoding: data, as: UTF8.self))
        }
    }

    private static func boundValueForComparison(_ value: JSONValue, fieldType: FieldType) throws -> BoundValue? {
        switch fieldType {
        case .string, .datetime:
            guard case .string(let s) = value else { return nil }
            guard s.count <= maxStringLength else {
                throw invalidArg("Query string value exceeds \(maxStringLength) characters")
            }
            return .text(s)
        case .integer, .number:
            guard case .number(let d) = value, d.isFinite else { return nil }
            if fieldType == .integer, let intVal = Int64(exactly: d) {
                return .int64(intVal)
            }
            return .double(d)
        case .boolean:
            guard case .bool(let b) = value else { return nil }
            return .int64(b ? 1 : 0)
        case .json:
            let data = try encodeCanonicalJSON(value)
            return .text(String(decoding: data, as: UTF8.self))
        }
    }

    static func isValidRecordId(_ id: String) -> Bool {
        guard !id.isEmpty, id.count <= 128,
              !id.contains("\n"), !id.contains("\r"), !id.contains("\0") else {
            return false
        }
        guard let range = id.range(of: "^[A-Za-z0-9_.:-]{1,128}$", options: .regularExpression) else {
            return false
        }
        return range == id.startIndex..<id.endIndex
    }

    private static func encodeCanonicalJSON<T: Encodable>(_ value: T) throws -> Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return try encoder.encode(value)
    }

    private static func invalidArg(_ message: String) -> SmushError {
        SmushError(code: .INVALID_ARGUMENT, message: message)
    }
}
