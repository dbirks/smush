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

    /// ADR-0037 rule 3: a string inside a value is bounded in UTF-16 code units, as the registry's
    /// `jsonValue` `maxLength` counts them. Applied to writes and to every `where` value alike.
    static let maxStringLength = 262_144

    /// ADR-0037 rule 3: object keys inside one value, in UTF-16 code units.
    static let maxValueKeyLength = 256

    /// ADR-0037 rule 3: items in one array value.
    static let maxValueArrayItems = 1024

    /// ADR-0037 rule 3: properties in one object value.
    static let maxValueObjectProperties = 1024

    /// ADR-0037 rule 3: nesting depth, counting a scalar as 0 and `[1]` as 1.
    static let maxValueDepth = 32

    /// ADR-0037 rule 2: the IEEE-754 safe-integer range an `integer` value must sit inside.
    static let maxSafeInteger: Int64 = 9_007_199_254_740_991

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

    // MARK: - ADR-0037 value contract
    //
    // The five rules of docs/DECISIONS.md ADR-0037, transcribing `protocol/capabilities/db.json` (the
    // grammar and the declared-type sentence in `db.createCollection.description`, the bounds in every
    // `$defs/jsonValue`). Every db path goes through these functions, so `handleDB` in
    // `CapabilityBroker`, the store below, and the shared `db-value-vectors.json` suite cannot disagree
    // about a value; the rest of this file only turns an accepted value into a bound SQL parameter.
    // Android's `DbValues`/`DbArgs`, the preview fake and the `@smush/testing` fakes implement the same
    // verdicts against the same vector file.

    /// Rule 1: the registry `datetime` grammar with the calendar validity the same sentence demands.
    /// The scanner is hand-written rather than a regular expression because the grammar is fixed-width
    /// and the ranges are the point: `2026-13-01T00:00:00Z`, `2026-02-29T00:00:00Z` in a common year,
    /// `…T10:00:61Z`, `…+24:00`, a lowercase `t`/`z`, ten fraction digits and a missing offset all fail
    /// here, while `…T23:59:60Z` (a leap second) and `…+02:00` pass.
    static func isValidDatetime(_ text: String) -> Bool {
        guard let parts = datetimeParts(text) else {
            return false
        }
        guard (1...12).contains(parts.month) else {
            return false
        }
        guard (1...daysInMonth(parts.year, month: parts.month)).contains(parts.day) else {
            return false
        }
        guard parts.hour <= 23, parts.minute <= 59 else {
            return false
        }
        guard parts.second <= 60 else { // 60 is an accepted leap second
            return false
        }
        return parts.offsetHour <= 23 && parts.offsetMinute <= 59
    }

    /// The rule 1 grammar split into fields, or nil when `text` does not match it exactly. The offset
    /// of a `Z` stamp is reported as `0:00`.
    private static func datetimeParts(
        _ text: String
    ) -> (year: Int, month: Int, day: Int, hour: Int, minute: Int, second: Int, offsetHour: Int, offsetMinute: Int)? {
        // `YYYY-MM-DDTHH:MM:SS` is 19 units, the offset is `Z` or `±HH:MM`, the fraction is `.` plus
        // 1-9 digits: nothing outside 20..35 code units can match the grammar.
        guard (20...35).contains(text.utf16.count) else {
            return nil
        }
        let chars = Array(text)
        func digits(_ start: Int, _ width: Int) -> Int? {
            guard start >= 0, start + width <= chars.count else {
                return nil
            }
            var value = 0
            for position in start ..< (start + width) {
                guard let ascii = chars[position].asciiValue, ascii >= 0x30, ascii <= 0x39 else {
                    return nil
                }
                value = value * 10 + Int(ascii - 0x30)
            }
            return value
        }
        func literal(_ position: Int, _ expected: Character) -> Bool {
            position < chars.count && chars[position] == expected
        }
        guard let year = digits(0, 4), literal(4, "-"),
              let month = digits(5, 2), literal(7, "-"),
              let day = digits(8, 2), literal(10, "T"),
              let hour = digits(11, 2), literal(13, ":"),
              let minute = digits(14, 2), literal(16, ":"),
              let second = digits(17, 2) else {
            return nil
        }
        var offsetStart = 19
        if literal(19, ".") {
            var fraction = 0
            while 20 + fraction < chars.count {
                guard let ascii = chars[20 + fraction].asciiValue, ascii >= 0x30, ascii <= 0x39 else {
                    break
                }
                fraction += 1
            }
            guard fraction >= 1, fraction <= 9 else { // ten digits break the grammar
                return nil
            }
            offsetStart = 20 + fraction
        }
        var offsetHour = 0
        var offsetMinute = 0
        if literal(offsetStart, "Z") {
            guard offsetStart + 1 == chars.count else {
                return nil
            }
        } else if literal(offsetStart, "+") || literal(offsetStart, "-") {
            guard offsetStart + 6 == chars.count,
                  let offsetHours = digits(offsetStart + 1, 2), literal(offsetStart + 3, ":"),
                  let offsetMinutes = digits(offsetStart + 4, 2) else {
                return nil
            }
            offsetHour = offsetHours
            offsetMinute = offsetMinutes
        } else {
            return nil
        }
        return (year, month, day, hour, minute, second, offsetHour, offsetMinute)
    }

    private static func daysInMonth(_ year: Int, month: Int) -> Int {
        switch month {
        case 1, 3, 5, 7, 8, 10, 12:
            return 31
        case 4, 6, 9, 11:
            return 30
        default:
            return (year % 4 == 0 && (year % 100 != 0 || year % 400 == 0)) ? 29 : 28
        }
    }

    /// Rule 2: the whole number behind an `integer` value, or nil when the value must be refused.
    /// `3` and `3.0` are integers; `3.5`, `1e30`, `9007199254740992`, a string and a boolean are not.
    static func integerValue(_ value: JSONValue) -> Int64? {
        guard case .number(let number) = value, number.isFinite else {
            return nil
        }
        guard number >= -Double(maxSafeInteger), number <= Double(maxSafeInteger) else {
            return nil
        }
        return Int64(exactly: number)
    }

    /// Rule 2 for a non-null value: whether it may be written to, or compared against, a field of
    /// declared type `type`. Used for writes (a violation is INVALID_ARGUMENT) and for `where` values
    /// (a violation is not an error, it only never matches). A `json` field takes any `jsonValue`;
    /// rule 3 bounds it separately, and rule 4 keeps nulls out of this function.
    static func matchesFieldType(_ type: FieldType, _ value: JSONValue) -> Bool {
        switch type {
        case .string:
            guard case .string = value else {
                return false
            }
            return true
        case .datetime:
            guard case .string(let text) = value else {
                return false
            }
            return isValidDatetime(text)
        case .integer:
            return integerValue(value) != nil
        case .number:
            guard case .number(let number) = value else {
                return false
            }
            return number.isFinite
        case .boolean:
            guard case .bool = value else {
                return false
            }
            return true
        case .json:
            return true
        }
    }

    /// Rule 3: the registry `jsonValue` bounds plus the depth cap, on a write value and a `where`
    /// value alike. `depth` is the number of containers above `value`: a scalar is 0, `[1]` is 1.
    /// A container is a level of its own, so the cap is checked on the container *before* it is
    /// iterated: an empty object or array at level 33 is over the cap, as on the TypeScript hosts.
    static func checkValueBounds(_ value: JSONValue, depth: Int = 0) throws {
        guard depth <= maxValueDepth else {
            throw invalidArg("Value nests deeper than \(maxValueDepth) levels")
        }
        switch value {
        case .array(let items):
            guard depth < maxValueDepth else {
                throw invalidArg("Value nests deeper than \(maxValueDepth) levels")
            }
            guard items.count <= maxValueArrayItems else {
                throw invalidArg("Value array exceeds \(maxValueArrayItems) items")
            }
            for item in items {
                try checkValueBounds(item, depth: depth + 1)
            }
        case .object(let properties):
            guard depth < maxValueDepth else {
                throw invalidArg("Value nests deeper than \(maxValueDepth) levels")
            }
            guard properties.count <= maxValueObjectProperties else {
                throw invalidArg("Value object exceeds \(maxValueObjectProperties) properties")
            }
            for (key, nested) in properties {
                guard key.utf16.count <= maxValueKeyLength else {
                    throw invalidArg("Value object key exceeds \(maxValueKeyLength) characters")
                }
                try checkValueBounds(nested, depth: depth + 1)
            }
        case .string(let text):
            guard text.utf16.count <= maxStringLength else {
                throw invalidArg("Value string exceeds \(maxStringLength) characters")
            }
        case .null, .bool, .number:
            break
        }
    }

    /// Rule 5 on insert: an absent or `null` primary key returns nil (the caller generates a UUID);
    /// `""`, a non-string, or a string outside the registry id pattern answers INVALID_ARGUMENT.
    static func insertPrimaryKey(_ value: JSONValue?, fieldName: String) throws -> String? {
        guard let value, value != .null else {
            return nil
        }
        guard case .string(let text) = value else {
            throw invalidArg("Primary key '\(fieldName)' must be a string")
        }
        guard !text.isEmpty else {
            throw invalidArg("Primary key '\(fieldName)' must not be empty")
        }
        guard isValidRecordId(text) else {
            throw invalidArg("Primary key '\(fieldName)' must match ^[A-Za-z0-9_.:-]{1,128}$")
        }
        return text
    }

    /// Rule 5 on update: a patch naming the primary key with a non-string (a `null` included) answers
    /// INVALID_ARGUMENT, with a different string answers CONFLICT, with its own value is a no-op.
    static func checkPatchPrimaryKey(_ value: JSONValue, currentId: String, fieldName: String) throws {
        guard case .string(let text) = value else {
            throw invalidArg("Primary key '\(fieldName)' must be a string")
        }
        guard text == currentId else {
            throw SmushError(code: .CONFLICT, message: "Cannot modify primary key '\(fieldName)'")
        }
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
                // ADR-0037 rule 3: a where value carries the write bounds, whatever the column type.
                try Self.checkValueBounds(clause.value)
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

        // ADR-0037 rule 5: an absent or `null` key generates a UUID; `""` or a non-string is refused.
        let id = try Self.insertPrimaryKey(record[schema.primaryKey], fieldName: schema.primaryKey)
            ?? UUID().uuidString.lowercased()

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
        // ADR-0037 rule 5: a non-string (a `null` included) is INVALID_ARGUMENT, a different string is
        // CONFLICT — the code the registry declares for db.update — and the key's own value is a no-op.
        if let pkPatch = patch[schema.primaryKey] {
            try Self.checkPatchPrimaryKey(pkPatch, currentId: id, fieldName: schema.primaryKey)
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
                // ADR-0037 rule 2: a value that contradicts the declaration never matches, so the
                // always-true fragment this returned until now is gone; the Android host answers the
                // same clause with an empty page.
                return "0 = 1"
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
            guard prefix.utf16.count <= Self.maxStringLength else { // rule 3, counted in UTF-16 units
                throw Self.invalidArg("prefix exceeds \(Self.maxStringLength) characters")
            }
            // ADR-0037 rule 2: `prefix` compares the stored text, so it is legal on a `string`, a
            // `datetime` and a `json` column alike - and on a `json` column the stored text is the
            // canonical JSON, which for a string value opens with its own quote. That is the pattern
            // the Android port binds (`"\(prefix)%`, AppCollectionsSqlite.kt `buildWhere`), and it is
            // why an integer/number/boolean column still answers with an empty page.
            guard fieldType == .string || fieldType == .datetime || fieldType == .json else {
                return "0 = 1"
            }
            if fieldType == .datetime, !Self.isValidDatetime(prefix) {
                // Rule 1: a malformed stamp is not a prefix of any stored stamp.
                return "0 = 1"
            }
            // On a `json` column the needle is the canonical text of a string value, quote included;
            // an empty prefix therefore matches json strings only, and never a number or a container.
            let needle = fieldType == .json ? "\"" + prefix : prefix
            if needle.isEmpty {
                return "\(col) IS NOT NULL"
            }
            if let upper = AppStorageDB.prefixUpperBound(needle) {
                params.append(.text(needle))
                let lowIdx = params.count
                params.append(.text(upper))
                let highIdx = params.count
                return "(\(col) >= ?\(lowIdx) AND \(col) < ?\(highIdx))"
            } else {
                params.append(.int64(Int64(needle.count)))
                let lenIdx = params.count
                params.append(.text(needle))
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

    /// Rules 2-4 for one record value: the declared type decides the verdict, the rule 3 bounds apply
    /// to every value including a `json` tree, and this function's job is only to bind what passed.
    private static func validateAndBindField(_ value: JSONValue, field: FieldDefinition) throws -> BoundValue {
        guard matchesFieldType(field.type, value) else {
            throw invalidArg("Field '\(field.name)' does not match declared type '\(field.type.rawValue)'")
        }
        try checkValueBounds(value)
        switch field.type {
        case .string, .datetime:
            guard case .string(let text) = value else {
                throw invalidArg("Field '\(field.name)' must be a string")
            }
            return .text(text)

        case .integer:
            guard let intVal = integerValue(value) else {
                throw invalidArg("Field '\(field.name)' must be an integer")
            }
            return .int64(intVal)

        case .number:
            guard case .number(let number) = value, number.isFinite else {
                throw invalidArg("Field '\(field.name)' must be a finite number")
            }
            return .double(number)

        case .boolean:
            guard case .bool(let flag) = value else {
                throw invalidArg("Field '\(field.name)' must be a boolean")
            }
            return .int64(flag ? 1 : 0)

        case .json:
            let data = try encodeCanonicalJSON(value)
            return .text(String(decoding: data, as: UTF8.self))
        }
    }

    /// Rules 1-2 on the read path: nil means the clause cannot match, which is not an error. The
    /// bounds of rule 3 are checked by `query` and by the broker before a value gets here.
    private static func boundValueForEquality(_ value: JSONValue, fieldType: FieldType) throws -> BoundValue? {
        guard matchesFieldType(fieldType, value) else {
            return nil
        }
        switch fieldType {
        case .string, .datetime:
            guard case .string(let text) = value else { return nil }
            return .text(text)
        case .integer:
            guard let intVal = integerValue(value) else { return nil }
            return .int64(intVal)
        case .number:
            guard case .number(let number) = value, number.isFinite else { return nil }
            return .double(number)
        case .boolean:
            guard case .bool(let flag) = value else { return nil }
            return .int64(flag ? 1 : 0)
        case .json:
            let data = try encodeCanonicalJSON(value)
            return .text(String(decoding: data, as: UTF8.self))
        }
    }

    /// Rules 1-2 for an ordering clause. Beyond `boundValueForEquality` an array or object on a `json`
    /// field is incomparable, so it never matches, and an `integer` field takes only a whole number.
    private static func boundValueForComparison(_ value: JSONValue, fieldType: FieldType) throws -> BoundValue? {
        guard matchesFieldType(fieldType, value) else {
            return nil
        }
        switch value {
        case .array, .object:
            return nil
        default:
            break
        }
        switch fieldType {
        case .string, .datetime:
            guard case .string(let text) = value else { return nil }
            return .text(text)
        case .integer:
            guard let intVal = integerValue(value) else { return nil }
            return .int64(intVal)
        case .number:
            guard case .number(let number) = value, number.isFinite else { return nil }
            return .double(number)
        case .boolean:
            guard case .bool(let flag) = value else { return nil }
            return .int64(flag ? 1 : 0)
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
