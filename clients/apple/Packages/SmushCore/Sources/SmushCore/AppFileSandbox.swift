import Foundation
import Darwin

/// Per-app sandboxed filesystem under `apps/<appId>/files/` (K-01, K-03, AC-07, AC-09).
/// All operations validate relative paths, refuse symbolic links at any path component,
/// enforce the per-file (1 MiB) and shared per-app byte budgets, and replace files atomically.
struct AppFileSandbox: Sendable {
    static let defaultMaxFileBytes = 1_048_576
    static let maxListEntries = 2000
    private static let tempPrefix = ".smush-tmp-"

    struct ReadResult: Sendable, Equatable {
        let path: String
        let encoding: String
        let data: String
        let sizeBytes: Int
        let modifiedAt: String?
    }

    struct WriteResult: Sendable, Equatable {
        let path: String
        let sizeBytes: Int
        let created: Bool
    }

    struct ListEntry: Sendable, Equatable {
        let path: String
        let kind: String
        let sizeBytes: Int?
        let modifiedAt: String?
    }

    struct RemoveResult: Sendable, Equatable {
        let path: String
        let deleted: Bool
    }

    let filesDirectory: URL
    let maxFileBytes: Int
    let maxStorageBytes: Int

    init(
        filesDirectory: URL,
        maxFileBytes: Int = AppFileSandbox.defaultMaxFileBytes,
        maxStorageBytes: Int
    ) {
        self.filesDirectory = filesDirectory
        self.maxFileBytes = maxFileBytes
        self.maxStorageBytes = maxStorageBytes
    }

    /// Rejects if any path in `paths` is a symbolic link (including dangling links).
    static func rejectSymbolicPathComponents(_ paths: [String]) throws {
        for path in paths {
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

    /// Computes total regular-file bytes under `filesDirectory`, refusing any planted symlinks.
    static func totalStoredBytes(in filesDirectory: URL) throws -> Int {
        try rejectSymbolicPathComponents([filesDirectory.path])

        var isDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: filesDirectory.path, isDirectory: &isDir) else {
            return 0
        }
        guard isDir.boolValue else {
            throw SmushError(code: .CONFLICT, message: "App files root is not a directory")
        }

        let subpaths = try FileManager.default.subpathsOfDirectory(atPath: filesDirectory.path)
        var total = 0
        for subpath in subpaths {
            let itemURL = filesDirectory.appendingPathComponent(subpath)
            try rejectSymbolicPathComponents([itemURL.path])
            if itemURL.lastPathComponent.hasPrefix(tempPrefix) {
                continue
            }
            let attrs = try FileManager.default.attributesOfItem(atPath: itemURL.path)
            let fileType = attrs[.type] as? FileAttributeType
            if fileType == .typeSymbolicLink {
                throw SmushError(
                    code: .DENIED,
                    message: "App storage path is a symbolic link",
                    retryable: false
                )
            }
            if fileType == .typeRegular {
                total += (attrs[.size] as? NSNumber)?.intValue ?? 0
            }
        }
        return total
    }

    func totalStoredBytes() throws -> Int {
        try Self.totalStoredBytes(in: filesDirectory)
    }

    func read(path rawPath: String, encoding: String) throws -> ReadResult {
        guard encoding == "utf8" || encoding == "base64" else {
            throw Self.invalidArg("encoding must be 'utf8' or 'base64'")
        }
        let validated = try Self.validateAndNormalizePath(rawPath)
        try rejectSymbolicComponents(for: validated.segments)

        let targetURL = url(for: validated.segments)
        let fd = Darwin.open(targetURL.path, O_RDONLY | O_NOFOLLOW | O_NONBLOCK)
        guard fd >= 0 else {
            if errno == ELOOP { throw SmushError(code: .DENIED, message: "App storage path is a symbolic link") }
            if errno == ENOENT { throw SmushError(code: .NOT_FOUND, message: "File not found: \(validated.normalized)") }
            throw SmushError(code: .INTERNAL, message: "Unable to open file")
        }
        defer { _ = Darwin.close(fd) }
        var info = stat()
        guard fstat(fd, &info) == 0 else {
            throw SmushError(code: .INTERNAL, message: "Unable to inspect file")
        }
        guard (info.st_mode & S_IFMT) == S_IFREG else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Path is not a regular file")
        }
        guard Int64(info.st_size) <= Int64(maxFileBytes) else {
            throw SmushError(code: .QUOTA, message: "File exceeds \(maxFileBytes) byte limit")
        }
        let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: false)
        var data = Data()
        while true {
            let chunk = try handle.read(upToCount: min(8192, maxFileBytes - data.count + 1)) ?? Data()
            if chunk.isEmpty { break }
            data.append(chunk)
            guard data.count <= maxFileBytes else {
                throw SmushError(code: .QUOTA, message: "File exceeds \(maxFileBytes) byte limit")
            }
        }

        let encodedData: String
        if encoding == "utf8" {
            guard let text = String(data: data, encoding: .utf8) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "File is not valid UTF-8")
            }
            encodedData = text
        } else {
            encodedData = data.base64EncodedString()
        }

        let modifiedAt = Self.formatRFC3339(Date(timeIntervalSince1970: TimeInterval(info.st_mtimespec.tv_sec) + TimeInterval(info.st_mtimespec.tv_nsec) / 1_000_000_000))
        return ReadResult(
            path: validated.normalized,
            encoding: encoding,
            data: encodedData,
            sizeBytes: data.count,
            modifiedAt: modifiedAt
        )
    }

    func write(
        path rawPath: String,
        data rawData: String,
        encoding: String,
        otherUsedBytes: Int
    ) throws -> WriteResult {
        guard encoding == "utf8" || encoding == "base64" else {
            throw Self.invalidArg("encoding must be 'utf8' or 'base64'")
        }
        let validated = try Self.validateAndNormalizePath(rawPath)

        let payload: Data
        if encoding == "utf8" {
            payload = Data(rawData.utf8)
        } else {
            guard let decoded = Data(base64Encoded: rawData) else {
                throw Self.invalidArg("Invalid base64 data")
            }
            payload = decoded
        }

        try rejectSymbolicComponents(for: validated.segments)
        try rejectConflicts(for: validated.segments)

        guard payload.count <= maxFileBytes else {
            throw SmushError(code: .QUOTA, message: "File exceeds \(maxFileBytes) byte limit")
        }

        let targetURL = url(for: validated.segments)
        var isDir: ObjCBool = false
        let exists = FileManager.default.fileExists(atPath: targetURL.path, isDirectory: &isDir)
        if exists && isDir.boolValue {
            throw SmushError(code: .CONFLICT, message: "Target path is an existing directory: \(validated.normalized)")
        }

        let created = !exists
        let existingBytes: Int
        if exists {
            let attrs = try FileManager.default.attributesOfItem(atPath: targetURL.path)
            existingBytes = (attrs[.size] as? NSNumber)?.intValue ?? 0
        } else {
            existingBytes = 0
        }

        let currentFilesBytes = try totalStoredBytes()
        let projectedTotal = otherUsedBytes + currentFilesBytes - existingBytes + payload.count
        guard projectedTotal <= maxStorageBytes else {
            throw SmushError(
                code: .QUOTA,
                message: "App storage quota (\(maxStorageBytes) bytes) exceeded"
            )
        }

        let parentURL = targetURL.deletingLastPathComponent()
        try FileManager.default.createDirectory(at: parentURL, withIntermediateDirectories: true)
        #if os(iOS) || os(watchOS)
        try? FileManager.default.setAttributes(
            [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication],
            ofItemAtPath: filesDirectory.path
        )
        #endif

        let tempURL = parentURL.appendingPathComponent("\(Self.tempPrefix)\(UUID().uuidString)", isDirectory: false)
        let fd = Darwin.open(tempURL.path, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, mode_t(0o600))
        guard fd >= 0 else {
            throw SmushError(code: .INTERNAL, message: "Unable to create temporary file")
        }
        defer { _ = Darwin.close(fd) }
        do {
            var info = stat()
            guard fstat(fd, &info) == 0, (info.st_mode & S_IFMT) == S_IFREG else {
                throw SmushError(code: .DENIED, message: "Temporary path is not a regular file")
            }
            let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: false)
            try handle.write(contentsOf: payload)
            try handle.synchronize()
            #if os(iOS) || os(watchOS)
            // Keep the data-protection class the path-based writer used (data at rest, K-03).
            try? FileManager.default.setAttributes(
                [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication],
                ofItemAtPath: tempURL.path
            )
            #endif
            // A hostile writer can still swap a parent between this check and rename.
            try rejectSymbolicComponents(for: Array(validated.segments.dropLast()))
            try rejectSymbolicComponents(for: validated.segments)
            guard Darwin.rename(tempURL.path, targetURL.path) == 0 else {
                throw SmushError(code: .INTERNAL, message: "Unable to replace file")
            }
        } catch {
            try? FileManager.default.removeItem(at: tempURL)
            if let smushError = error as? SmushError { throw smushError }
            throw SmushError(code: .INTERNAL, message: "Unable to write file: \(error.localizedDescription)")
        }

        return WriteResult(path: validated.normalized, sizeBytes: payload.count, created: created)
    }

    func list(dir rawDir: String?, limit: Int) throws -> [ListEntry] {
        guard (1...Self.maxListEntries).contains(limit) else {
            throw Self.invalidArg("limit must be an integer in 1..\(Self.maxListEntries)")
        }
        let validated = try Self.validateAndNormalizeDir(rawDir)
        try rejectSymbolicComponents(for: validated.segments)

        let targetDir = url(for: validated.segments)
        var isDir: ObjCBool = false
        let exists = FileManager.default.fileExists(atPath: targetDir.path, isDirectory: &isDir)
        if !exists {
            if validated.segments.isEmpty {
                return []
            }
            throw SmushError(code: .NOT_FOUND, message: "Directory not found: \(validated.normalized)")
        }
        guard isDir.boolValue else {
            throw Self.invalidArg("Path is not a directory: \(validated.normalized)")
        }

        try rejectSymlinks(inside: targetDir)

        let children = try FileManager.default.contentsOfDirectory(
            at: targetDir,
            includingPropertiesForKeys: nil,
            options: []
        )
        var entries: [ListEntry] = []
        entries.reserveCapacity(children.count)

        for childURL in children {
            let name = childURL.lastPathComponent
            if name.hasPrefix(Self.tempPrefix) || name == ".DS_Store" {
                continue
            }
            try Self.rejectSymbolicPathComponents([childURL.path])
            let attrs = try FileManager.default.attributesOfItem(atPath: childURL.path)
            let fileType = attrs[.type] as? FileAttributeType
            if fileType == .typeSymbolicLink {
                throw SmushError(code: .DENIED, message: "App storage path is a symbolic link", retryable: false)
            }
            let modifiedAt = (attrs[.modificationDate] as? Date).map(Self.formatRFC3339)
            let entryPath = validated.normalized.isEmpty ? name : "\(validated.normalized)/\(name)"

            if fileType == .typeDirectory {
                entries.append(ListEntry(path: entryPath, kind: "dir", sizeBytes: nil, modifiedAt: modifiedAt))
            } else if fileType == .typeRegular {
                let size = (attrs[.size] as? NSNumber)?.intValue ?? 0
                entries.append(ListEntry(path: entryPath, kind: "file", sizeBytes: size, modifiedAt: modifiedAt))
            }
        }

        entries.sort { $0.path < $1.path }
        if entries.count > limit {
            return Array(entries.prefix(limit))
        }
        return entries
    }

    func remove(path rawPath: String) throws -> RemoveResult {
        let validated = try Self.validateAndNormalizePath(rawPath)
        try rejectSymbolicComponents(for: validated.segments)

        let targetURL = url(for: validated.segments)
        var isDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: targetURL.path, isDirectory: &isDir) else {
            return RemoveResult(path: validated.normalized, deleted: false)
        }
        guard !isDir.boolValue else {
            // A directory is not a file (aligned with Android and the mock): NOT_FOUND, directory untouched.
            throw SmushError(code: .NOT_FOUND, message: "no file at path '\(validated.normalized)' (it is a directory)")
        }

        try FileManager.default.removeItem(at: targetURL)
        return RemoveResult(path: validated.normalized, deleted: true)
    }

    // MARK: - Path Validation & Symlink Guards

    static func validateAndNormalizePath(_ rawPath: String) throws -> (segments: [String], normalized: String) {
        guard !rawPath.isEmpty, rawPath.count <= 256, rawPath.utf8.count <= 256 else {
            throw invalidArg("File path must be 1..256 characters")
        }
        guard !rawPath.contains("\0"), !rawPath.contains("\n"), !rawPath.contains("\r") else {
            throw invalidArg("File path contains invalid control characters")
        }
        guard !rawPath.contains("..") else {
            throw invalidArg("File path must not contain '..'")
        }
        guard let range = rawPath.range(of: "^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$", options: .regularExpression),
              range == rawPath.startIndex..<rawPath.endIndex else {
            throw invalidArg("Invalid relative file path: \(rawPath)")
        }

        let segments = rawPath.split(separator: "/", omittingEmptySubsequences: false).map(String.init)
        guard !segments.isEmpty else {
            throw invalidArg("File path cannot be empty")
        }
        for segment in segments {
            if segment.isEmpty || segment == "." || segment == ".." || segment.hasPrefix(tempPrefix) {
                throw invalidArg("Invalid path segment in: \(rawPath)")
            }
        }
        return (segments, segments.joined(separator: "/"))
    }

    static func validateAndNormalizeDir(_ rawDir: String?) throws -> (segments: [String], normalized: String) {
        guard let rawDir, !rawDir.isEmpty else {
            return ([], "")
        }
        guard rawDir.count <= 256, rawDir.utf8.count <= 256 else {
            throw invalidArg("Directory path exceeds 256 characters")
        }
        guard !rawDir.contains("\0"), !rawDir.contains("\n"), !rawDir.contains("\r") else {
            throw invalidArg("Directory path contains invalid control characters")
        }
        guard !rawDir.contains("..") else {
            throw invalidArg("Directory path must not contain '..'")
        }
        guard let range = rawDir.range(of: "^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,254}$", options: .regularExpression),
              range == rawDir.startIndex..<rawDir.endIndex else {
            throw invalidArg("Invalid relative directory path: \(rawDir)")
        }

        let trimmed = rawDir.hasSuffix("/") ? String(rawDir.dropLast()) : rawDir
        let segments = trimmed.split(separator: "/", omittingEmptySubsequences: false).map(String.init)
        for segment in segments {
            if segment.isEmpty || segment == "." || segment == ".." || segment.hasPrefix(tempPrefix) {
                throw invalidArg("Invalid directory segment in: \(rawDir)")
            }
        }
        return (segments, segments.joined(separator: "/"))
    }

    private func url(for segments: [String]) -> URL {
        segments.reduce(filesDirectory) { current, segment in
            current.appendingPathComponent(segment, isDirectory: false)
        }
    }

    private func rejectSymbolicComponents(for segments: [String]) throws {
        var paths = [filesDirectory.path]
        var cursor = filesDirectory
        for segment in segments {
            cursor = cursor.appendingPathComponent(segment, isDirectory: false)
            paths.append(cursor.path)
        }
        try Self.rejectSymbolicPathComponents(paths)
    }

    private func rejectSymlinks(inside directory: URL) throws {
        let subpaths = try FileManager.default.subpathsOfDirectory(atPath: directory.path)
        for subpath in subpaths {
            let candidate = directory.appendingPathComponent(subpath).path
            try Self.rejectSymbolicPathComponents([candidate])
        }
    }

    private func rejectConflicts(for segments: [String]) throws {
        var rootIsDir: ObjCBool = false
        if FileManager.default.fileExists(atPath: filesDirectory.path, isDirectory: &rootIsDir), !rootIsDir.boolValue {
            throw SmushError(code: .CONFLICT, message: "App files root is an existing file")
        }
        guard segments.count > 1 else { return }
        var cursor = filesDirectory
        for segment in segments.dropLast() {
            cursor = cursor.appendingPathComponent(segment, isDirectory: true)
            var isDir: ObjCBool = false
            if FileManager.default.fileExists(atPath: cursor.path, isDirectory: &isDir), !isDir.boolValue {
                throw SmushError(code: .CONFLICT, message: "Parent path component is an existing file")
            }
        }
    }

    private static func invalidArg(_ message: String) -> SmushError {
        SmushError(code: .INVALID_ARGUMENT, message: message)
    }

    private static func formatRFC3339(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.timeZone = TimeZone(secondsFromGMT: 0)
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter.string(from: date)
    }
}
