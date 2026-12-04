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

    let baseDirectory: URL
    let rootComponents: [String]
    let maxFileBytes: Int
    let maxStorageBytes: Int

    init(
        filesDirectory: URL,
        maxFileBytes: Int = AppFileSandbox.defaultMaxFileBytes,
        maxStorageBytes: Int
    ) {
        self.baseDirectory = filesDirectory.deletingLastPathComponent()
        self.rootComponents = [filesDirectory.lastPathComponent]
        self.maxFileBytes = maxFileBytes
        self.maxStorageBytes = maxStorageBytes
    }

    init(baseDirectory: URL, rootComponents: [String], maxFileBytes: Int = AppFileSandbox.defaultMaxFileBytes, maxStorageBytes: Int) {
        self.baseDirectory = baseDirectory
        self.rootComponents = rootComponents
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

    // Darwin SDKs may omit these flags; their kernel values are stable.
    private static let noFollowAny: Int32 = 0x20000000
    private static let renameNoFollowAny: UInt32 = 0x10
    private static let supportsNoFollowAny: Bool = {
        let fd = Darwin.openat(AT_FDCWD, ".", O_RDONLY | O_DIRECTORY | noFollowAny)
        if fd >= 0 { _ = Darwin.close(fd); return true }
        return errno != EINVAL
    }()

    private static func denied() -> SmushError {
        SmushError(code: .DENIED, message: "App storage path is a symbolic link")
    }

    private func rootFD(create: Bool) throws -> (fd: Int32, base: String) {
        var baseFD = Darwin.open(baseDirectory.path, O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW)
        if baseFD < 0 && errno == ENOENT && create {
            try FileManager.default.createDirectory(at: baseDirectory, withIntermediateDirectories: true)
            baseFD = Darwin.open(baseDirectory.path, O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW)
        }
        guard baseFD >= 0 else {
            if errno == ELOOP { throw Self.denied() }
            if errno == ENOENT { throw SmushError(code: .NOT_FOUND, message: "Directory not found") }
            throw SmushError(code: .INTERNAL, message: "Unable to open app files root")
        }
        defer { _ = Darwin.close(baseFD) }
        var buffer = [CChar](repeating: 0, count: Int(MAXPATHLEN))
        let result = buffer.withUnsafeMutableBufferPointer { ptr in
            fcntl(baseFD, F_GETPATH, ptr.baseAddress!)
        }
        guard result == 0 else { throw Self.denied() }
        let base = String(cString: buffer)
        let fd = try Self.directoryFD(baseFD, segments: rootComponents, root: base, create: create)
        return (fd, base)
    }

    // On older kernels, walk one component at a time with O_NOFOLLOW and check
    // F_GETPATH after each open. This fallback cannot make the path check atomic.
    private static func openChild(_ parent: Int32, _ name: String, _ flags: Int32, root: String, mode: mode_t = 0) throws -> Int32 {
        let extra = supportsNoFollowAny ? noFollowAny : O_NOFOLLOW
        let fd = Darwin.openat(parent, name, flags | extra | O_CLOEXEC, mode)
        if fd < 0 {
            if errno == ELOOP || errno == EMLINK { throw denied() }
            return -1
        }
        if !supportsNoFollowAny {
            var buffer = [CChar](repeating: 0, count: Int(MAXPATHLEN))
            let result = buffer.withUnsafeMutableBufferPointer { ptr in
                fcntl(fd, F_GETPATH, ptr.baseAddress!)
            }
            let actual = String(cString: buffer)
            let base = root
            if result != 0 || !(actual == base || actual.hasPrefix(base + "/")) {
                _ = Darwin.close(fd)
                throw denied()
            }
        }
        return fd
    }

    private static func directoryFD(_ rootFD: Int32, segments: [String], root: String, create: Bool) throws -> Int32 {
        var current = dup(rootFD)
        guard current >= 0 else { throw SmushError(code: .INTERNAL, message: "Unable to open directory") }
        do {
            for segment in segments {
                var next = try openChild(current, segment, O_RDONLY | O_DIRECTORY, root: root)
                if next < 0 && errno == ENOENT && create {
                    if mkdirat(current, segment, mode_t(0o700)) != 0 && errno != EEXIST {
                        throw SmushError(code: .INTERNAL, message: "Unable to create directory")
                    }
                    next = try openChild(current, segment, O_RDONLY | O_DIRECTORY, root: root)
                }
                if next < 0 {
                    if errno == ENOTDIR {
                        var info = stat()
                        if fstatat(current, segment, &info, AT_SYMLINK_NOFOLLOW) == 0 && (info.st_mode & S_IFMT) == S_IFLNK { throw denied() }
                        throw SmushError(code: .CONFLICT, message: "Parent path component is an existing file")
                    }
                    throw SmushError(code: .NOT_FOUND, message: "Directory not found")
                }
                _ = Darwin.close(current)
                current = next
            }
            return current
        } catch {
            _ = Darwin.close(current)
            throw error
        }
    }

    private static func scan(_ fd: Int32, root: String) throws -> Int {
        let copy = dup(fd)
        guard copy >= 0, let dir = fdopendir(copy) else {
            if copy >= 0 { _ = Darwin.close(copy) }
            throw SmushError(code: .INTERNAL, message: "Unable to inspect directory")
        }
        defer { closedir(dir) }
        var total = 0
        while let entry = readdir(dir) {
            let name = withUnsafePointer(to: &entry.pointee.d_name) {
                $0.withMemoryRebound(to: CChar.self, capacity: Int(NAME_MAX) + 1) { String(cString: $0) }
            }
            if name == "." || name == ".." || name.hasPrefix(tempPrefix) { continue }
            var info = stat()
            guard fstatat(fd, name, &info, AT_SYMLINK_NOFOLLOW) == 0 else {
                if errno == ENOENT { continue }
                throw SmushError(code: .INTERNAL, message: "Unable to inspect file")
            }
            if (info.st_mode & S_IFMT) == S_IFREG {
                total += Int(info.st_size)
            } else if (info.st_mode & S_IFMT) == S_IFDIR {
                do {
                    let child = try openChild(fd, name, O_RDONLY | O_DIRECTORY, root: root)
                    if child >= 0 {
                        defer { _ = Darwin.close(child) }
                        total += try scan(child, root: root)
                    }
                } catch let error as SmushError where error.code == .DENIED {
                    continue
                }
            }
        }
        return total
    }

    static func totalStoredBytes(in filesDirectory: URL) throws -> Int {
        let appDirectory = filesDirectory.deletingLastPathComponent()
        let appsDirectory = appDirectory.deletingLastPathComponent()
        if filesDirectory.lastPathComponent == "files" && appsDirectory.lastPathComponent == "apps" {
            return try AppFileSandbox(
                baseDirectory: appsDirectory.deletingLastPathComponent(),
                rootComponents: ["apps", appDirectory.lastPathComponent, "files"],
                maxStorageBytes: Int.max
            ).totalStoredBytes()
        }
        return try AppFileSandbox(filesDirectory: filesDirectory, maxStorageBytes: Int.max).totalStoredBytes()
    }

    func totalStoredBytes() throws -> Int {
        let context: (fd: Int32, base: String)
        do { context = try rootFD(create: false) }
        catch let error as SmushError where error.code == .NOT_FOUND { return 0 }
        defer { _ = Darwin.close(context.fd) }
        return try Self.scan(context.fd, root: context.base)
    }

    func read(path rawPath: String, encoding: String) throws -> ReadResult {
        guard encoding == "utf8" || encoding == "base64" else {
            throw Self.invalidArg("encoding must be 'utf8' or 'base64'")
        }
        let validated = try Self.validateAndNormalizePath(rawPath)

        let context: (fd: Int32, base: String)
        do { context = try rootFD(create: false) }
        catch let error as SmushError where error.code == .NOT_FOUND {
            throw SmushError(code: .NOT_FOUND, message: "File not found: \(validated.normalized)")
        }
        let root = context.fd
        defer { _ = Darwin.close(root) }
        let parent: Int32
        do { parent = try Self.directoryFD(root, segments: Array(validated.segments.dropLast()), root: context.base, create: false) }
        catch let error as SmushError where error.code == .NOT_FOUND {
            throw SmushError(code: .NOT_FOUND, message: "File not found: \(validated.normalized)")
        }
        defer { _ = Darwin.close(parent) }
        let fd = try Self.openChild(parent, validated.segments.last!, O_RDONLY | O_NONBLOCK, root: context.base)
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


        guard payload.count <= maxFileBytes else {
            throw SmushError(code: .QUOTA, message: "File exceeds \(maxFileBytes) byte limit")
        }

        let context = try rootFD(create: true)
        let root = context.fd
        defer { _ = Darwin.close(root) }
        #if os(iOS) || os(watchOS)
        _ = fcntl(root, F_SETPROTECTIONCLASS, 3) // completeUntilFirstUserAuthentication (class C)
        #endif
        let parent = try Self.directoryFD(root, segments: Array(validated.segments.dropLast()), root: context.base, create: true)
        defer { _ = Darwin.close(parent) }
        let name = validated.segments.last!
        var info = stat()
        let exists = fstatat(parent, name, &info, AT_SYMLINK_NOFOLLOW) == 0
        if exists && (info.st_mode & S_IFMT) == S_IFLNK { throw Self.denied() }
        if exists && (info.st_mode & S_IFMT) == S_IFDIR {
            throw SmushError(code: .CONFLICT, message: "Target path is an existing directory: \(validated.normalized)")
        }
        let created = !exists
        let existingBytes = exists ? Int(info.st_size) : 0
        let currentFilesBytes = try Self.scan(root, root: context.base)
        let projectedTotal = otherUsedBytes + currentFilesBytes - existingBytes + payload.count
        guard projectedTotal <= maxStorageBytes else {
            throw SmushError(code: .QUOTA, message: "App storage quota (\(maxStorageBytes) bytes) exceeded")
        }

        let tempName = "\(Self.tempPrefix)\(UUID().uuidString)"
        let fd = try Self.openChild(parent, tempName, O_WRONLY | O_CREAT | O_EXCL, root: context.base, mode: mode_t(0o600))
        guard fd >= 0 else { throw SmushError(code: .INTERNAL, message: "Unable to create temporary file") }
        defer { _ = Darwin.close(fd); _ = unlinkat(parent, tempName, 0) }
        do {
            var tempInfo = stat()
            guard fstat(fd, &tempInfo) == 0, (tempInfo.st_mode & S_IFMT) == S_IFREG else {
                throw SmushError(code: .DENIED, message: "Temporary path is not a regular file")
            }
            #if os(iOS) || os(watchOS)
            _ = fcntl(fd, F_SETPROTECTIONCLASS, 3)
            #endif
            let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: false)
            try handle.write(contentsOf: payload)
            try handle.synchronize()
            var result = renameatx_np(parent, tempName, parent, name, Self.renameNoFollowAny)
            if result != 0 && errno == EINVAL {
                // Older kernels lack the rename flag; both names are single components
                // in the already verified parent directory.
                result = renameat(parent, tempName, parent, name)
            }
            guard result == 0 else {
                if errno == ELOOP || errno == EMLINK { throw Self.denied() }
                throw SmushError(code: .INTERNAL, message: "Unable to replace file")
            }
        } catch {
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

        let context: (fd: Int32, base: String)
        do { context = try rootFD(create: false) }
        catch let error as SmushError where error.code == .NOT_FOUND && validated.segments.isEmpty { return [] }
        catch let error as SmushError where error.code == .NOT_FOUND {
            throw SmushError(code: .NOT_FOUND, message: "Directory not found: \(validated.normalized)")
        }
        let root = context.fd
        defer { _ = Darwin.close(root) }
        let target: Int32
        do { target = try Self.directoryFD(root, segments: validated.segments, root: context.base, create: false) }
        catch let error as SmushError where error.code == .NOT_FOUND {
            throw SmushError(code: .NOT_FOUND, message: "Directory not found: \(validated.normalized)")
        } catch let error as SmushError where error.code == .CONFLICT {
            throw Self.invalidArg("Path is not a directory: \(validated.normalized)")
        }
        defer { _ = Darwin.close(target) }
        let copy = dup(target)
        guard copy >= 0, let dir = fdopendir(copy) else {
            if copy >= 0 { _ = Darwin.close(copy) }
            throw SmushError(code: .INTERNAL, message: "Unable to inspect directory")
        }
        defer { closedir(dir) }
        var entries: [ListEntry] = []
        while let entry = readdir(dir) {
            let name = withUnsafePointer(to: &entry.pointee.d_name) {
                $0.withMemoryRebound(to: CChar.self, capacity: Int(NAME_MAX) + 1) { String(cString: $0) }
            }
            if name == "." || name == ".." || name.hasPrefix(Self.tempPrefix) || name == ".DS_Store" { continue }
            var info = stat()
            guard fstatat(target, name, &info, AT_SYMLINK_NOFOLLOW) == 0 else { continue }
            let type = info.st_mode & S_IFMT
            if type == S_IFLNK { throw Self.denied() }
            let modifiedAt = Self.formatRFC3339(Date(timeIntervalSince1970: TimeInterval(info.st_mtimespec.tv_sec) + TimeInterval(info.st_mtimespec.tv_nsec) / 1_000_000_000))
            let entryPath = validated.normalized.isEmpty ? name : "\(validated.normalized)/\(name)"
            if type == S_IFDIR {
                entries.append(ListEntry(path: entryPath, kind: "dir", sizeBytes: nil, modifiedAt: modifiedAt))
            } else if type == S_IFREG {
                entries.append(ListEntry(path: entryPath, kind: "file", sizeBytes: Int(info.st_size), modifiedAt: modifiedAt))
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

        let context: (fd: Int32, base: String)
        do { context = try rootFD(create: false) }
        catch let error as SmushError where error.code == .NOT_FOUND { return RemoveResult(path: validated.normalized, deleted: false) }
        let root = context.fd
        defer { _ = Darwin.close(root) }
        let parent: Int32
        do { parent = try Self.directoryFD(root, segments: Array(validated.segments.dropLast()), root: context.base, create: false) }
        catch let error as SmushError where error.code == .NOT_FOUND { return RemoveResult(path: validated.normalized, deleted: false) }
        defer { _ = Darwin.close(parent) }
        let name = validated.segments.last!
        var info = stat()
        guard fstatat(parent, name, &info, AT_SYMLINK_NOFOLLOW) == 0 else {
            return RemoveResult(path: validated.normalized, deleted: false)
        }
        if (info.st_mode & S_IFMT) == S_IFLNK { throw Self.denied() }
        if (info.st_mode & S_IFMT) == S_IFDIR {
            throw SmushError(code: .NOT_FOUND, message: "no file at path '\(validated.normalized)' (it is a directory)")
        }
        guard unlinkat(parent, name, 0) == 0 else {
            throw SmushError(code: .INTERNAL, message: "Unable to remove file")
        }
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
