import Foundation
import XCTest
@testable import SmushCore

/// AC-09 (isolated local DB/KV and sandboxed files that survive restart) and AC-07 (no cross-app
/// reads or path escapes) for the Apple hosts (watchOS + iOS), driven through `CapabilityBroker`,
/// the only route guest code has to persistent state.
///
/// The Apple broker implements both `storage.*` (per-app SQLite KV at `apps/<appId>/storage.sqlite`)
/// and `files.*` (per-app sandboxed files under `apps/<appId>/files/`), sharing one per-app byte
/// budget. These tests prove per-app isolation, restart survival, shared quota enforcement, path-escape
/// refusal, grant-before-dispatch refusal ordering, and symlink refusal across both KV and files.
///
/// No URLProtocol is used, so this class runs in both the iOS and the watchOS SmushCoreTests job.
final class AppDataIsolationTests: XCTestCase {
    private static let appA = "dev.smush.isolation.a"
    private static let appB = "dev.smush.isolation.b"
    private static let appC = "dev.smush.isolation.c"
    private static let sentinelA = "AAAA-SENTINEL-1a2b"
    private static let sentinelB = "BBBB-SENTINEL-3c4d"
    private static let canaryBytes = "CANARY-NOT-APP-DATA-9f8e"

    // MARK: - Helpers

    private func makeRoot() -> URL {
        FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-isolation-\(UUID().uuidString)", isDirectory: true)
    }

    /// Optional so the restart test can release the last reference with `broker = nil`; every call
    /// site uses optional chaining so no test keeps a hidden strong reference alive.
    private func makeBroker(baseDirectory: URL, maxBytes: Int = 8 * 1024 * 1024) -> CapabilityBroker? {
        CapabilityBroker(baseDirectory: baseDirectory, maxStorageBytes: maxBytes)
    }

    private func context(for appId: String, grants: Set<String> = ["storage.local"]) -> CapabilityBroker.AppContext {
        CapabilityBroker.AppContext(
            appId: appId,
            deviceId: "iso-device",
            generation: 1,
            grantedCapabilities: grants
        )
    }

    private func store(
        _ broker: CapabilityBroker?,
        appId: String,
        key: String,
        value: JSONValue,
        grants: Set<String> = ["storage.local"],
        extraArgs: [String: JSONValue] = [:]
    ) async -> BridgeResponse? {
        var args: [String: JSONValue] = ["key": .string(key), "value": value]
        for (name, arg) in extraArgs { args[name] = arg }
        return await broker?.handle(
            BridgeRequest(requestId: "set", method: "storage.set", args: args),
            context: context(for: appId, grants: grants)
        )
    }

    private func fetch(
        _ broker: CapabilityBroker?,
        appId: String,
        key: String,
        grants: Set<String> = ["storage.local"],
        extraArgs: [String: JSONValue] = [:]
    ) async -> BridgeResponse? {
        var args: [String: JSONValue] = ["key": .string(key)]
        for (name, arg) in extraArgs { args[name] = arg }
        return await broker?.handle(
            BridgeRequest(requestId: "get", method: "storage.get", args: args),
            context: context(for: appId, grants: grants)
        )
    }

    private func listKeys(
        _ broker: CapabilityBroker?,
        appId: String,
        prefix: String? = nil,
        grants: Set<String> = ["storage.local"]
    ) async -> BridgeResponse? {
        var args: [String: JSONValue] = [:]
        if let prefix { args["prefix"] = .string(prefix) }
        return await broker?.handle(
            BridgeRequest(requestId: "keys", method: "storage.keys", args: args),
            context: context(for: appId, grants: grants)
        )
    }

    private func transaction(
        _ broker: CapabilityBroker?,
        appId: String,
        pairs: [(key: String, value: JSONValue)]
    ) async -> BridgeResponse? {
        let ops: [JSONValue] = pairs.map { ["op": "set", "key": .string($0.key), "value": $0.value] }
        return await broker?.handle(
            BridgeRequest(requestId: "tx", method: "storage.transaction", args: ["ops": .array(ops)]),
            context: context(for: appId)
        )
    }

    private func usage(_ broker: CapabilityBroker?, appId: String) async throws -> Int? {
        try await broker?.storageUsageBytes(appId: appId)
    }

    /// Relative paths of every readable file below `directory`, sorted for stable comparisons.
    private func readableFiles(in directory: URL) -> [String] {
        let subpaths = (try? FileManager.default.subpathsOfDirectory(atPath: directory.path)) ?? []
        return subpaths
            .filter { subpath in
                (try? Data(contentsOf: directory.appendingPathComponent(subpath))) != nil
            }
            .sorted()
    }

    private func directoryContainsSentinel(_ directory: URL, _ sentinel: String) -> Bool {
        let needle = Data(sentinel.utf8)
        for name in readableFiles(in: directory) {
            let url = directory.appendingPathComponent(name)
            guard let data = try? Data(contentsOf: url) else { continue }
            if data.range(of: needle) != nil { return true }
        }
        return false
    }

    private func appDirectory(_ base: URL, _ appId: String) -> URL {
        base.appendingPathComponent("apps", isDirectory: true)
            .appendingPathComponent(appId, isDirectory: true)
    }

    /// Entries under `<base>/apps` that do not belong to one of this suite's app namespaces.
    private func strayAppEntries(_ base: URL) -> Set<String> {
        Set(readableFiles(in: base.appendingPathComponent("apps"))).subtracting(
            Set([Self.appA, Self.appB, Self.appC].flatMap { app in
                readableFiles(in: appDirectory(base, app)).map { "\(app)/\($0)" }
            })
        )
    }

    // MARK: - AC-09: per-app isolation and restart survival

    func testRowsAndFilesAreIsolatedPerApp() async throws {
        let base = makeRoot()
        defer { try? FileManager.default.removeItem(at: base) }
        let broker = makeBroker(baseDirectory: base)

        let setA = await store(broker, appId: Self.appA, key: "profile", value: .string(Self.sentinelA))
        XCTAssertEqual(setA?.ok, true)
        let setA2 = await store(broker, appId: Self.appA, key: "counter:one", value: ["n": 1])
        XCTAssertEqual(setA2?.ok, true)

        let setB = await store(broker, appId: Self.appB, key: "profile", value: .string(Self.sentinelB))
        XCTAssertEqual(setB?.ok, true)
        let setB2 = await store(broker, appId: Self.appB, key: "session:token", value: "bearer-b")
        XCTAssertEqual(setB2?.ok, true)

        // Same key name, but each app only ever reads its own row.
        let readA = await fetch(broker, appId: Self.appA, key: "profile")
        XCTAssertEqual(readA?.result?["found"]?.boolValue, true)
        let valueA = try XCTUnwrap(readA?.result?["value"]?.stringValue)
        XCTAssertEqual(valueA, Self.sentinelA)
        XCTAssertFalse(valueA.contains(Self.sentinelB), "A read B's value through the shared key name")

        let readB = await fetch(broker, appId: Self.appB, key: "profile")
        let valueB = try XCTUnwrap(readB?.result?["value"]?.stringValue)
        XCTAssertEqual(valueB, Self.sentinelB)
        XCTAssertFalse(valueB.contains(Self.sentinelA), "B read A's value through the shared key name")

        // Key enumeration is scoped to the caller's own database.
        let keysA = await listKeys(broker, appId: Self.appA)
        XCTAssertEqual(keysA?.result?["keys"]?.arrayValue, [.string("counter:one"), .string("profile")])
        let keysB = await listKeys(broker, appId: Self.appB)
        XCTAssertEqual(keysB?.result?["keys"]?.arrayValue, [.string("profile"), .string("session:token")])
        let prefixedA = await listKeys(broker, appId: Self.appA, prefix: "session:")
        XCTAssertEqual(prefixedA?.result?["keys"]?.arrayValue, [JSONValue](), "A enumerated B's key by prefix")

        // A delete addressed with B's key only ever touches the caller's namespace.
        let deleted = await broker?.handle(
            BridgeRequest(requestId: "del", method: "storage.delete", args: ["key": .string("session:token")]),
            context: context(for: Self.appA)
        )
        XCTAssertEqual(deleted?.result?["deleted"]?.boolValue, false)
        let stillThere = await fetch(broker, appId: Self.appB, key: "session:token")
        XCTAssertEqual(stillThere?.result?["found"]?.boolValue, true)

        // Usage accounting is per app, never global.
        let usageA = try await usage(broker, appId: Self.appA)
        let usageB = try await usage(broker, appId: Self.appB)
        let sizeA = try XCTUnwrap(setA?.result?["sizeBytes"]?.intValue)
        let sizeA2 = try XCTUnwrap(setA2?.result?["sizeBytes"]?.intValue)
        let sizeB = try XCTUnwrap(setB?.result?["sizeBytes"]?.intValue)
        let sizeB2 = try XCTUnwrap(setB2?.result?["sizeBytes"]?.intValue)
        XCTAssertEqual(usageA, sizeA + sizeA2)
        XCTAssertEqual(usageB, sizeB + sizeB2)
        XCTAssertNotEqual(usageA, usageB)

        // Physically separate databases, and no cross-contamination of bytes on disk.
        let dirA = appDirectory(base, Self.appA)
        let dirB = appDirectory(base, Self.appB)
        XCTAssertNotEqual(dirA.path, dirB.path)
        XCTAssertTrue(FileManager.default.fileExists(atPath: dirA.appendingPathComponent("storage.sqlite").path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: dirB.appendingPathComponent("storage.sqlite").path))
        XCTAssertFalse(directoryContainsSentinel(dirA, Self.sentinelB), "B's bytes landed in A's directory")
        XCTAssertFalse(directoryContainsSentinel(dirB, Self.sentinelA), "A's bytes landed in B's directory")
        XCTAssertEqual(strayAppEntries(base), Set<String>(), "app data written outside an app namespace")

        // Wiping one app leaves the other's rows, usage and files intact.
        _ = try await broker?.wipeStorage(appId: Self.appA)
        let afterWipeA = await fetch(broker, appId: Self.appA, key: "profile")
        XCTAssertEqual(afterWipeA?.result?["found"]?.boolValue, false)
        let afterWipeB = await fetch(broker, appId: Self.appB, key: "session:token")
        XCTAssertEqual(afterWipeB?.result?["found"]?.boolValue, true)
        let usageBAfterWipe = try await usage(broker, appId: Self.appB)
        XCTAssertEqual(usageBAfterWipe, usageB)
        XCTAssertTrue(FileManager.default.fileExists(atPath: dirB.appendingPathComponent("storage.sqlite").path))
    }

    func testDataSurvivesBrokerRecreation() async throws {
        let base = makeRoot()
        defer { try? FileManager.default.removeItem(at: base) }
        var broker = makeBroker(baseDirectory: base)

        let tx = await transaction(broker, appId: Self.appA, pairs: [
            ("profile", .string(Self.sentinelA)),
            ("counter:one", ["n": 42])
        ])
        XCTAssertEqual(tx?.ok, true)
        let seededB = await store(broker, appId: Self.appB, key: "profile", value: .string(Self.sentinelB))
        XCTAssertEqual(seededB?.ok, true)
        let usageA = try await usage(broker, appId: Self.appA)

        // Host restart: drop every broker/storage object, then rebuild over the same base directory.
        broker = nil
        await Task.yield()
        try await Task.sleep(nanoseconds: 50_000_000)
        broker = makeBroker(baseDirectory: base)

        let revivedFetch = await fetch(broker, appId: Self.appA, key: "profile")
        let revived = try XCTUnwrap(revivedFetch?.result)
        XCTAssertEqual(revived["found"]?.boolValue, true)
        XCTAssertEqual(revived["value"]?.stringValue, Self.sentinelA)
        let revivedCounter = await fetch(broker, appId: Self.appA, key: "counter:one")
        XCTAssertEqual(revivedCounter?.result?["value"]?["n"]?.intValue, 42)
        let revivedB = await fetch(broker, appId: Self.appB, key: "profile")
        XCTAssertEqual(revivedB?.result?["value"]?.stringValue, Self.sentinelB)
        let revivedKeys = await listKeys(broker, appId: Self.appA)
        XCTAssertEqual(revivedKeys?.result?["keys"]?.arrayValue, [.string("counter:one"), .string("profile")])
        let usageAfterRestart = try await usage(broker, appId: Self.appA)
        XCTAssertEqual(usageAfterRestart, usageA)

        // Still isolated after the restart.
        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appA), Self.sentinelB))
        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appB), Self.sentinelA))
    }

    func testQuotaIsScopedPerApp() async throws {
        let base = makeRoot()
        defer { try? FileManager.default.removeItem(at: base) }
        let broker = makeBroker(baseDirectory: base, maxBytes: 256)

        // A is bounded by its own budget: it fails on a value that is far under the 8 MB default,
        // while B's identical host budget is untouched by A's failure.
        let bigForA = await store(broker, appId: Self.appA, key: "big", value: .string(String(repeating: "x", count: 400)))
        XCTAssertEqual(bigForA?.ok, false)
        XCTAssertEqual(bigForA?.error?.code, .QUOTA)
        let usageAfterReject = try await usage(broker, appId: Self.appA)
        XCTAssertEqual(usageAfterReject, 0)

        let smallForB = await store(broker, appId: Self.appB, key: "ok", value: .string(Self.sentinelB))
        XCTAssertEqual(smallForB?.ok, true)
        let usageB = try await usage(broker, appId: Self.appB)
        let sizeB = try XCTUnwrap(smallForB?.result?["sizeBytes"]?.intValue)
        XCTAssertEqual(usageB, sizeB)
        XCTAssertEqual(usageB, Self.sentinelB.utf8.count + 2, "JSON encoding must quote the string")
        let usageAAfterB = try await usage(broker, appId: Self.appA)
        XCTAssertEqual(usageAAfterB, 0)
    }

    // MARK: - AC-07: no cross-app read or write surface

    func testBridgeArgsCannotRedirectTheAppIdentity() async throws {
        let base = makeRoot()
        defer { try? FileManager.default.removeItem(at: base) }
        let broker = makeBroker(baseDirectory: base)
        let seededA = await store(broker, appId: Self.appA, key: "profile", value: .string(Self.sentinelA))
        XCTAssertEqual(seededA?.ok, true)
        let seededB = await store(broker, appId: Self.appB, key: "profile", value: .string(Self.sentinelB))
        XCTAssertEqual(seededB?.ok, true)

        // The host owns the AppContext; a guest that tries to steer the call at app B by smuggling
        // identity arguments still only reaches its own rows.
        let smuggled = await fetch(
            broker, appId: Self.appA, key: "profile",
            extraArgs: [
                "appId": .string(Self.appB),
                "deviceId": .string("other-device"),
                "path": .string("../\(Self.appB)/storage.sqlite"),
                "database": .string(Self.appB)
            ]
        )
        XCTAssertEqual(smuggled?.ok, true)
        XCTAssertEqual(smuggled?.result?["value"]?.stringValue, Self.sentinelA)

        let smuggledSet = await store(
            broker, appId: Self.appA, key: "profile", value: .null,
            extraArgs: ["appId": .string(Self.appB)]
        )
        XCTAssertEqual(smuggledSet?.ok, true, "smuggled arguments must be ignored, not fatal")
        let bAfter = await fetch(broker, appId: Self.appB, key: "profile")
        XCTAssertEqual(bAfter?.result?["value"]?.stringValue, Self.sentinelB)

        // A transaction whose key is spelled like app B's namespace still lands inside app A.
        let tx = await transaction(broker, appId: Self.appA, pairs: [
            (key: Self.appB + ":profile", value: .string(Self.sentinelA))
        ])
        XCTAssertEqual(tx?.ok, true)
        let keysA = await listKeys(broker, appId: Self.appA)
        XCTAssertEqual(keysA?.result?["keys"]?.arrayValue,
                       [.string(Self.appB + ":profile"), .string("profile")])
        let keysB = await listKeys(broker, appId: Self.appB)
        XCTAssertEqual(keysB?.result?["keys"]?.arrayValue, [.string("profile")])
        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appB), Self.sentinelA))
    }

    func testFilesAreSandboxedPerApp() async throws {
        let base = makeRoot()
        let outside = base.appendingPathComponent("outside", isDirectory: true)
        try FileManager.default.createDirectory(at: outside, withIntermediateDirectories: true)
        try Data(Self.canaryBytes.utf8).write(to: outside.appendingPathComponent("canary.txt"))
        defer { try? FileManager.default.removeItem(at: base) }

        var broker = makeBroker(baseDirectory: base)
        let grantsA: Set<String> = ["storage.files", "storage.local"]
        let grantsB: Set<String> = ["storage.files", "storage.local"]

        // 1. Missing storage.files grant returns DENIED (never UNAVAILABLE or INVALID_ARGUMENT), even
        //    for an escaping path, and creates nothing on disk.
        let ungrantedReads: [(String, [String: JSONValue])] = [
            ("files.write", ["path": "notes/a.txt", "data": .string(Self.sentinelA)]),
            ("files.read", ["path": .string("../\(Self.appB)/storage.sqlite")]),
            ("files.list", [:]),
            ("files.remove", ["path": "notes/a.txt"])
        ]
        for (index, call) in ungrantedReads.enumerated() {
            let denied = await broker?.handle(
                BridgeRequest(requestId: "fu-\(index)", method: call.0, args: call.1),
                context: context(for: Self.appA, grants: ["storage.local"])
            )
            XCTAssertEqual(denied?.ok, false, "\(call.0) must fail without storage.files")
            XCTAssertEqual(denied?.error?.code, .DENIED, "\(call.0) ungranted must be DENIED")
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: appDirectory(base, Self.appA).path))

        // 2. App A writes UTF-8 and base64 files inside its sandbox.
        let writeA = await broker?.handle(
            BridgeRequest(
                requestId: "fw-a",
                method: "files.write",
                args: ["path": "notes/a.txt", "data": .string(Self.sentinelA)]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(writeA?.ok, true)
        XCTAssertEqual(writeA?.result?["path"]?.stringValue, "notes/a.txt")
        XCTAssertEqual(writeA?.result?["sizeBytes"]?.intValue, Self.sentinelA.utf8.count)
        XCTAssertEqual(writeA?.result?["created"]?.boolValue, true)

        let binaryBytes = Data([0x00, 0x01, 0xFE, 0xFF, 0x42])
        let writeBinA = await broker?.handle(
            BridgeRequest(
                requestId: "fw-bin",
                method: "files.write",
                args: [
                    "path": "bin/payload.bin",
                    "data": .string(binaryBytes.base64EncodedString()),
                    "encoding": "base64"
                ]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(writeBinA?.ok, true)
        XCTAssertEqual(writeBinA?.result?["sizeBytes"]?.intValue, binaryBytes.count)
        XCTAssertEqual(writeBinA?.result?["created"]?.boolValue, true)

        // Seed a file in App B too so wipeStorage and symlink checks verify B stays intact.
        let writeB = await broker?.handle(
            BridgeRequest(
                requestId: "fw-b",
                method: "files.write",
                args: ["path": "private/b.txt", "data": .string(Self.sentinelB)]
            ),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(writeB?.ok, true)

        // 3. Cross-app isolation: B cannot read, list, or delete A's notes/a.txt.
        let readBFromA = await broker?.handle(
            BridgeRequest(requestId: "fr-ba", method: "files.read", args: ["path": "notes/a.txt"]),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(readBFromA?.ok, false)
        XCTAssertEqual(readBFromA?.error?.code, .NOT_FOUND)

        let listBNotes = await broker?.handle(
            BridgeRequest(requestId: "fl-ba", method: "files.list", args: ["dir": "notes"]),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(listBNotes?.ok, false)
        XCTAssertEqual(listBNotes?.error?.code, .NOT_FOUND)

        let removeBOnA = await broker?.handle(
            BridgeRequest(requestId: "fd-ba", method: "files.remove", args: ["path": "notes/a.txt"]),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(removeBOnA?.ok, true)
        XCTAssertEqual(removeBOnA?.result?["deleted"]?.boolValue, false)

        // 4. Path escape corpus with storage.files grant returns INVALID_ARGUMENT and leaks nothing.
        let escapePaths = [
            "../\(Self.appB)/storage.sqlite",
            "../\(Self.appB)/files/private/b.txt",
            "/etc/passwd",
            "../../etc/passwd",
            "notes/../../outside/canary.txt",
            "..",
            ".",
            "./notes/a.txt",
            "%2e%2e%2fetc",
            "..\\..\\canary.txt",
            "notes/",
            "notes//a.txt",
            "notes/./a.txt",
            ""
        ]
        for (index, badPath) in escapePaths.enumerated() {
            let readEsc = await broker?.handle(
                BridgeRequest(requestId: "er-\(index)", method: "files.read", args: ["path": .string(badPath)]),
                context: context(for: Self.appA, grants: grantsA)
            )
            XCTAssertEqual(readEsc?.ok, false, "files.read accepted \(badPath.debugDescription)")
            XCTAssertEqual(readEsc?.error?.code, .INVALID_ARGUMENT, "files.read \(badPath.debugDescription)")

            let writeEsc = await broker?.handle(
                BridgeRequest(
                    requestId: "ew-\(index)",
                    method: "files.write",
                    args: ["path": .string(badPath), "data": .string(Self.sentinelA)]
                ),
                context: context(for: Self.appA, grants: grantsA)
            )
            XCTAssertEqual(writeEsc?.ok, false, "files.write accepted \(badPath.debugDescription)")
            XCTAssertEqual(writeEsc?.error?.code, .INVALID_ARGUMENT, "files.write \(badPath.debugDescription)")

            let rmEsc = await broker?.handle(
                BridgeRequest(requestId: "ed-\(index)", method: "files.remove", args: ["path": .string(badPath)]),
                context: context(for: Self.appA, grants: grantsA)
            )
            XCTAssertEqual(rmEsc?.ok, false, "files.remove accepted \(badPath.debugDescription)")
            XCTAssertEqual(rmEsc?.error?.code, .INVALID_ARGUMENT, "files.remove \(badPath.debugDescription)")
        }
        for (index, badDir) in ["../\(Self.appB)", "/etc", "..", ".", "./notes", "notes//sub", "notes/./sub"].enumerated() {
            let listEsc = await broker?.handle(
                BridgeRequest(requestId: "el-\(index)", method: "files.list", args: ["dir": .string(badDir)]),
                context: context(for: Self.appA, grants: grantsA)
            )
            XCTAssertEqual(listEsc?.ok, false, "files.list accepted \(badDir.debugDescription)")
            XCTAssertEqual(listEsc?.error?.code, .INVALID_ARGUMENT, "files.list \(badDir.debugDescription)")
        }
        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appB), Self.sentinelA))
        XCTAssertEqual(strayAppEntries(base), Set<String>())

        // 5. Restart survival: drop the broker and rebuild over the same baseDirectory.
        broker = nil
        await Task.yield()
        broker = makeBroker(baseDirectory: base)

        let readAfterRestart = await broker?.handle(
            BridgeRequest(requestId: "fr-restart", method: "files.read", args: ["path": "notes/a.txt"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(readAfterRestart?.ok, true)
        XCTAssertEqual(readAfterRestart?.result?["data"]?.stringValue, Self.sentinelA)
        XCTAssertEqual(readAfterRestart?.result?["encoding"]?.stringValue, "utf8")
        XCTAssertEqual(readAfterRestart?.result?["sizeBytes"]?.intValue, Self.sentinelA.utf8.count)
        XCTAssertNotNil(readAfterRestart?.result?["modifiedAt"]?.stringValue)

        let readBinAfterRestart = await broker?.handle(
            BridgeRequest(
                requestId: "fr-bin-restart",
                method: "files.read",
                args: ["path": "bin/payload.bin", "encoding": "base64"]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(readBinAfterRestart?.ok, true)
        XCTAssertEqual(readBinAfterRestart?.result?["data"]?.stringValue, binaryBytes.base64EncodedString())

        let listAfterRestart = await broker?.handle(
            BridgeRequest(requestId: "fl-restart", method: "files.list", args: ["dir": "notes"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(listAfterRestart?.ok, true)
        let listedItems = try XCTUnwrap(listAfterRestart?.result?.arrayValue)
        XCTAssertEqual(listedItems.count, 1)
        XCTAssertEqual(listedItems.first?["path"]?.stringValue, "notes/a.txt")
        XCTAssertEqual(listedItems.first?["kind"]?.stringValue, "file")
        XCTAssertEqual(listedItems.first?["sizeBytes"]?.intValue, Self.sentinelA.utf8.count)

        let readBAfterRestart = await broker?.handle(
            BridgeRequest(requestId: "fr-b-restart", method: "files.read", args: ["path": "notes/a.txt"]),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(readBAfterRestart?.error?.code, .NOT_FOUND)

        // 6. 1 MiB per-file QUOTA keeps prior content intact.
        let overOneMiB = String(repeating: "x", count: 1_048_577)
        let tooBigFile = await broker?.handle(
            BridgeRequest(
                requestId: "fw-1mib",
                method: "files.write",
                args: ["path": "notes/a.txt", "data": .string(overOneMiB)]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(tooBigFile?.ok, false)
        XCTAssertEqual(tooBigFile?.error?.code, .QUOTA)

        let stillSentinelA = await broker?.handle(
            BridgeRequest(requestId: "fr-intact-1mib", method: "files.read", args: ["path": "notes/a.txt"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(stillSentinelA?.result?["data"]?.stringValue, Self.sentinelA)

        // 7. Shared per-app byte budget (SQLite KV + files) returns QUOTA and keeps prior content intact.
        let smallBase = makeRoot()
        defer { try? FileManager.default.removeItem(at: smallBase) }
        let smallBroker = makeBroker(baseDirectory: smallBase, maxBytes: 200)
        let kvSeed = await store(smallBroker, appId: Self.appA, key: "k", value: .string(String(repeating: "s", count: 100)))
        XCTAssertEqual(kvSeed?.ok, true)
        let fileSeed = await smallBroker?.handle(
            BridgeRequest(
                requestId: "fw-small-ok",
                method: "files.write",
                args: ["path": "keep.txt", "data": .string(String(repeating: "f", count: 50))]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(fileSeed?.ok, true)
        XCTAssertEqual(fileSeed?.result?["created"]?.boolValue, true)

        let fileOverBudget = await smallBroker?.handle(
            BridgeRequest(
                requestId: "fw-small-over",
                method: "files.write",
                args: ["path": "keep.txt", "data": .string(String(repeating: "z", count: 150))]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(fileOverBudget?.ok, false)
        XCTAssertEqual(fileOverBudget?.error?.code, .QUOTA)

        let keepIntact = await smallBroker?.handle(
            BridgeRequest(requestId: "fr-small-intact", method: "files.read", args: ["path": "keep.txt"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(keepIntact?.result?["data"]?.stringValue, String(repeating: "f", count: 50))

        // SQLite writes also see the shared budget consumed by files.
        let kvOverBudget = await store(
            smallBroker,
            appId: Self.appA,
            key: "k2",
            value: .string(String(repeating: "q", count: 60))
        )
        XCTAssertEqual(kvOverBudget?.ok, false)
        XCTAssertEqual(kvOverBudget?.error?.code, .QUOTA)

        // 8. Idempotent remove.
        let rmFirst = await broker?.handle(
            BridgeRequest(requestId: "fd-1", method: "files.remove", args: ["path": "notes/a.txt"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(rmFirst?.ok, true)
        XCTAssertEqual(rmFirst?.result?["deleted"]?.boolValue, true)

        let rmSecond = await broker?.handle(
            BridgeRequest(requestId: "fd-2", method: "files.remove", args: ["path": "notes/a.txt"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(rmSecond?.ok, true)
        XCTAssertEqual(rmSecond?.result?["deleted"]?.boolValue, false)

        // 8b. A directory path is not a file: NOT_FOUND (not INVALID_ARGUMENT, not deleted:false), and the
        //     directory stays on disk. `notes/` still exists after step 8 deleted its only file.
        let rmDir = await broker?.handle(
            BridgeRequest(requestId: "fd-dir", method: "files.remove", args: ["path": "notes"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(rmDir?.ok, false, "files.remove must refuse a directory path")
        XCTAssertEqual(rmDir?.error?.code, .NOT_FOUND, "files.remove on a directory must be NOT_FOUND")
        XCTAssertTrue(
            FileManager.default.fileExists(
                atPath: appDirectory(base, Self.appA)
                    .appendingPathComponent("files", isDirectory: true)
                    .appendingPathComponent("notes", isDirectory: true).path
            ),
            "files.remove must leave the directory untouched"
        )

        // 9. wipeStorage deletes app A's files while leaving app B's files intact.
        try await broker?.wipeStorage(appId: Self.appA)
        XCTAssertFalse(
            FileManager.default.fileExists(atPath: appDirectory(base, Self.appA).appendingPathComponent("files").path)
        )
        let readBinAfterWipe = await broker?.handle(
            BridgeRequest(requestId: "fr-wiped", method: "files.read", args: ["path": "bin/payload.bin", "encoding": "base64"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(readBinAfterWipe?.error?.code, .NOT_FOUND)

        let readBAfterWipe = await broker?.handle(
            BridgeRequest(requestId: "fr-b-intact", method: "files.read", args: ["path": "private/b.txt"]),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(readBAfterWipe?.ok, true)
        XCTAssertEqual(readBAfterWipe?.result?["data"]?.stringValue, Self.sentinelB)

        // 10. Planted symlink under app A's files directory is refused with DENIED.
        let filesNotesA = appDirectory(base, Self.appA)
            .appendingPathComponent("files", isDirectory: true)
            .appendingPathComponent("notes", isDirectory: true)
        try FileManager.default.createDirectory(at: filesNotesA, withIntermediateDirectories: true)
        let plantedLink = filesNotesA.appendingPathComponent("stolen.txt")
        let targetBFile = appDirectory(base, Self.appB)
            .appendingPathComponent("files", isDirectory: true)
            .appendingPathComponent("private", isDirectory: true)
            .appendingPathComponent("b.txt")
        do {
            try FileManager.default.createSymbolicLink(at: plantedLink, withDestinationURL: targetBFile)
        } catch {
            throw XCTSkip("host filesystem refuses symlinks: \(error.localizedDescription)")
        }

        let symRead = await broker?.handle(
            BridgeRequest(requestId: "sym-r", method: "files.read", args: ["path": "notes/stolen.txt"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(symRead?.ok, false)
        XCTAssertEqual(symRead?.error?.code, .DENIED)

        let symWrite = await broker?.handle(
            BridgeRequest(
                requestId: "sym-w",
                method: "files.write",
                args: ["path": "notes/stolen.txt", "data": .string(Self.sentinelA)]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(symWrite?.ok, false)
        XCTAssertEqual(symWrite?.error?.code, .DENIED)

        let symList = await broker?.handle(
            // List the directory that holds the planted link (listing the root only shows the real `notes` dir).
            BridgeRequest(requestId: "sym-l", method: "files.list", args: ["dir": "notes"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(symList?.ok, false)
        XCTAssertEqual(symList?.error?.code, .DENIED)

        let symRemove = await broker?.handle(
            BridgeRequest(requestId: "sym-d", method: "files.remove", args: ["path": "notes/stolen.txt"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(symRemove?.ok, false)
        XCTAssertEqual(symRemove?.error?.code, .DENIED)

        let bStillUntouched = await broker?.handle(
            BridgeRequest(requestId: "b-still-ok", method: "files.read", args: ["path": "private/b.txt"]),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(bStillUntouched?.ok, true)
        XCTAssertEqual(bStillUntouched?.result?["data"]?.stringValue, Self.sentinelB)
    }

    func testCollectionsAreSandboxedPerApp() async throws {
        let base = makeRoot()
        defer { try? FileManager.default.removeItem(at: base) }

        var broker = makeBroker(baseDirectory: base)
        let grantsA: Set<String> = ["storage.db", "storage.files", "storage.local"]
        let grantsB: Set<String> = ["storage.db", "storage.files", "storage.local"]

        // 1. Missing storage.db grant returns DENIED (never UNAVAILABLE or INVALID_ARGUMENT), even
        //    for hostile identifiers, and creates nothing on disk.
        let ungrantedCalls: [(String, [String: JSONValue])] = [
            ("db.collections", [:]),
            ("db.createCollection", ["name": "Notes;drop", "fields": ["body": ["type": "string"]]]),
            ("db.query", ["collection": "notes"]),
            ("db.insert", ["collection": "notes", "record": ["body": "x"]]),
            ("db.update", ["collection": "notes", "id": "1", "patch": ["body": "y"]]),
            ("db.delete", ["collection": "notes", "id": "1"]),
            ("db.transaction", ["ops": [["op": "delete", "collection": "notes", "id": "1"]]])
        ]
        for (index, call) in ungrantedCalls.enumerated() {
            let denied = await broker?.handle(
                BridgeRequest(requestId: "du-\(index)", method: call.0, args: call.1),
                context: context(for: Self.appA, grants: ["storage.local", "storage.files"])
            )
            XCTAssertEqual(denied?.ok, false, "\(call.0) must fail without storage.db")
            XCTAssertEqual(denied?.error?.code, .DENIED, "\(call.0) ungranted must be DENIED")
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: appDirectory(base, Self.appA).path))

        // 2. App A creates `notes` and inserts a sentinel.
        let createA = await broker?.handle(
            BridgeRequest(
                requestId: "dc-a",
                method: "db.createCollection",
                args: [
                    "name": "notes",
                    "primaryKey": "id",
                    "fields": [
                        "id": ["type": "string", "required": true],
                        "body": ["type": "string", "indexed": true, "required": true]
                    ]
                ]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(createA?.ok, true)
        XCTAssertEqual(createA?.result?["name"]?.stringValue, "notes")
        XCTAssertEqual(createA?.result?["created"]?.boolValue, true)
        XCTAssertEqual(createA?.result?["version"]?.intValue, 1)

        let insertA = await broker?.handle(
            BridgeRequest(
                requestId: "di-a",
                method: "db.insert",
                args: [
                    "collection": "notes",
                    "record": ["id": "note-1", "body": .string(Self.sentinelA)]
                ]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(insertA?.ok, true)
        XCTAssertEqual(insertA?.result?["id"]?.stringValue, "note-1")
        XCTAssertEqual(insertA?.result?["created"]?.boolValue, true)

        // 3. App B's db.query/db.collections for `notes` returns NOT_FOUND / empty and never leaks A's bytes.
        let queryBEmpty = await broker?.handle(
            BridgeRequest(requestId: "dq-b-miss", method: "db.query", args: ["collection": "notes"]),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(queryBEmpty?.ok, false)
        XCTAssertEqual(queryBEmpty?.error?.code, .NOT_FOUND)

        let colsBEmpty = await broker?.handle(
            BridgeRequest(requestId: "dcols-b", method: "db.collections"),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(colsBEmpty?.ok, true)
        XCTAssertEqual(colsBEmpty?.result?.arrayValue, [JSONValue]())

        // 4. App A and App B may each own a collection named `notes` with different fields.
        let createB = await broker?.handle(
            BridgeRequest(
                requestId: "dc-b",
                method: "db.createCollection",
                args: [
                    "name": "notes",
                    "primaryKey": "id",
                    "fields": [
                        "id": ["type": "string", "required": true],
                        "title": ["type": "string", "required": true],
                        "priority": ["type": "integer", "indexed": true]
                    ]
                ]
            ),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(createB?.ok, true)
        XCTAssertEqual(createB?.result?["created"]?.boolValue, true)

        let insertB = await broker?.handle(
            BridgeRequest(
                requestId: "di-b",
                method: "db.insert",
                args: [
                    "collection": "notes",
                    "record": ["id": "note-1", "title": .string(Self.sentinelB), "priority": 7]
                ]
            ),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(insertB?.ok, true)

        let queryA = await broker?.handle(
            BridgeRequest(requestId: "dq-a", method: "db.query", args: ["collection": "notes"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(queryA?.ok, true)
        let recordsA = try XCTUnwrap(queryA?.result?["records"]?.arrayValue)
        XCTAssertEqual(recordsA.count, 1)
        XCTAssertEqual(recordsA.first?["body"]?.stringValue, Self.sentinelA)
        XCTAssertNil(recordsA.first?["title"])

        let queryB = await broker?.handle(
            BridgeRequest(requestId: "dq-b", method: "db.query", args: ["collection": "notes"]),
            context: context(for: Self.appB, grants: grantsB)
        )
        XCTAssertEqual(queryB?.ok, true)
        let recordsB = try XCTUnwrap(queryB?.result?["records"]?.arrayValue)
        XCTAssertEqual(recordsB.count, 1)
        XCTAssertEqual(recordsB.first?["title"]?.stringValue, Self.sentinelB)
        XCTAssertEqual(recordsB.first?["priority"]?.intValue, 7)
        XCTAssertNil(recordsB.first?["body"])

        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appA), Self.sentinelB))
        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appB), Self.sentinelA))

        // 5. Escaping identifiers are INVALID_ARGUMENT and never create a file or stray entry.
        let hostileIdentifiers = [
            "Notes",
            "notes;drop",
            "notes--",
            String(repeating: "a", count: 65),
            "notes/inj",
            "../\(Self.appB)",
            ""
        ]
        for (idx, badIdent) in hostileIdentifiers.enumerated() {
            let badCreate = await broker?.handle(
                BridgeRequest(
                    requestId: "bad-c-\(idx)",
                    method: "db.createCollection",
                    args: [
                        "name": .string(badIdent),
                        "fields": ["body": ["type": "string"]]
                    ]
                ),
                context: context(for: Self.appA, grants: grantsA)
            )
            XCTAssertEqual(badCreate?.ok, false, "accepted collection \(badIdent.debugDescription)")
            XCTAssertEqual(badCreate?.error?.code, .INVALID_ARGUMENT, badIdent.debugDescription)

            let badQuery = await broker?.handle(
                BridgeRequest(requestId: "bad-q-\(idx)", method: "db.query", args: ["collection": .string(badIdent)]),
                context: context(for: Self.appA, grants: grantsA)
            )
            XCTAssertEqual(badQuery?.ok, false, "queried collection \(badIdent.debugDescription)")
            XCTAssertEqual(badQuery?.error?.code, .INVALID_ARGUMENT, badIdent.debugDescription)
        }
        XCTAssertEqual(strayAppEntries(base), Set<String>())

        // 6. Re-creating the identical collection returns created: false.
        let recreateSame = await broker?.handle(
            BridgeRequest(
                requestId: "dc-a-same",
                method: "db.createCollection",
                args: [
                    "name": "notes",
                    "primaryKey": "id",
                    "fields": [
                        "body": ["type": "string", "indexed": true, "required": true],
                        "id": ["type": "string", "required": true]
                    ]
                ]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(recreateSame?.ok, true)
        XCTAssertEqual(recreateSame?.result?["created"]?.boolValue, false)
        XCTAssertEqual(recreateSame?.result?["version"]?.intValue, 1)

        // 7. Re-creating it with different fields is CONFLICT and leaves rows untouched.
        let recreateConflict = await broker?.handle(
            BridgeRequest(
                requestId: "dc-a-conflict",
                method: "db.createCollection",
                args: [
                    "name": "notes",
                    "primaryKey": "id",
                    "fields": [
                        "id": ["type": "string", "required": true],
                        "body": ["type": "integer", "required": true]
                    ]
                ]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(recreateConflict?.ok, false)
        XCTAssertEqual(recreateConflict?.error?.code, .CONFLICT)

        // 8. Broker re-created over the same baseDirectory reads rows back (AC-09 restart survival).
        let usageBeforeRestart = try await usage(broker, appId: Self.appA)
        broker = nil
        await Task.yield()
        try await Task.sleep(nanoseconds: 50_000_000)
        broker = makeBroker(baseDirectory: base)

        let revivedA = await broker?.handle(
            BridgeRequest(requestId: "dq-a-revive", method: "db.query", args: ["collection": "notes"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(revivedA?.ok, true)
        let revivedRecordsA = try XCTUnwrap(revivedA?.result?["records"]?.arrayValue)
        XCTAssertEqual(revivedRecordsA.count, 1)
        XCTAssertEqual(revivedRecordsA.first?["body"]?.stringValue, Self.sentinelA)
        let usageAfterRestart = try await usage(broker, appId: Self.appA)
        XCTAssertEqual(usageAfterRestart, usageBeforeRestart)

        // 9. db.transaction whose second op conflicts commits nothing.
        let txConflict = await broker?.handle(
            BridgeRequest(
                requestId: "dtx-conflict",
                method: "db.transaction",
                args: [
                    "ops": [
                        ["op": "insert", "collection": "notes", "record": ["id": "note-tx", "body": "should-rollback"]],
                        ["op": "insert", "collection": "notes", "record": ["id": "note-1", "body": "duplicate"]]
                    ]
                ]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(txConflict?.ok, false)
        XCTAssertEqual(txConflict?.error?.code, .CONFLICT)

        let afterTxRollback = await broker?.handle(
            BridgeRequest(
                requestId: "dq-a-after-tx",
                method: "db.query",
                args: [
                    "collection": "notes",
                    "where": [["field": "id", "op": "=", "value": "note-tx"]]
                ]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(afterTxRollback?.ok, true)
        XCTAssertEqual(afterTxRollback?.result?["records"]?.arrayValue, [JSONValue]())

        // 10. Shared budget refuses app A after app A's files filled it (QUOTA, previous rows intact).
        let quotaBase = makeRoot()
        defer { try? FileManager.default.removeItem(at: quotaBase) }
        let quotaBroker = makeBroker(baseDirectory: quotaBase, maxBytes: 200)

        let qCreate = await quotaBroker?.handle(
            BridgeRequest(
                requestId: "qc-1",
                method: "db.createCollection",
                args: [
                    "name": "notes",
                    "fields": ["body": ["type": "string", "required": true]]
                ]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(qCreate?.ok, true)

        let qSeedRow = await quotaBroker?.handle(
            BridgeRequest(
                requestId: "qi-1",
                method: "db.insert",
                args: ["collection": "notes", "record": ["id": "k1", "body": "keep"]]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(qSeedRow?.ok, true)

        let qFileFill = await quotaBroker?.handle(
            BridgeRequest(
                requestId: "qf-1",
                method: "files.write",
                args: ["path": "fill.bin", "data": .string(String(repeating: "f", count: 140))]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(qFileFill?.ok, true)

        let qOverInsert = await quotaBroker?.handle(
            BridgeRequest(
                requestId: "qi-over",
                method: "db.insert",
                args: ["collection": "notes", "record": ["id": "k2", "body": .string(String(repeating: "z", count: 80))]]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(qOverInsert?.ok, false)
        XCTAssertEqual(qOverInsert?.error?.code, .QUOTA)

        let qRowsIntact = await quotaBroker?.handle(
            BridgeRequest(requestId: "qq-intact", method: "db.query", args: ["collection": "notes"]),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(qRowsIntact?.ok, true)
        let qRecords = try XCTUnwrap(qRowsIntact?.result?["records"]?.arrayValue)
        XCTAssertEqual(qRecords.count, 1)
        XCTAssertEqual(qRecords.first?["id"]?.stringValue, "k1")

        // 11. SQLITE_FULL (page-count limit) reports QUOTA and keeps prior rows intact.
        _ = try await broker?.armDiskFullForTesting(appId: Self.appA)
        var diskFullError: SmushError?
        for i in 1...8 {
            let fullResp = await broker?.handle(
                BridgeRequest(
                    requestId: "df-\(i)",
                    method: "db.insert",
                    args: [
                        "collection": "notes",
                        "record": [
                            "id": .string("full-\(i)"),
                            "body": .string(String(repeating: "p", count: 16_384))
                        ]
                    ]
                ),
                context: context(for: Self.appA, grants: grantsA)
            )
            if fullResp?.ok == false {
                diskFullError = fullResp?.error
                break
            }
        }
        try await broker?.restoreDiskFullForTesting(appId: Self.appA)
        XCTAssertEqual(diskFullError?.code, .QUOTA)

        let aAfterDiskFull = await broker?.handle(
            BridgeRequest(
                requestId: "dq-df-intact",
                method: "db.query",
                args: [
                    "collection": "notes",
                    "where": [["field": "id", "op": "=", "value": "note-1"]]
                ]
            ),
            context: context(for: Self.appA, grants: grantsA)
        )
        XCTAssertEqual(aAfterDiskFull?.ok, true)
        XCTAssertEqual(aAfterDiskFull?.result?["records"]?.arrayValue?.count, 1)
    }

    func testPathEscapeAttemptsAreRefused() async throws {
        let base = makeRoot()
        let outside = base.appendingPathComponent("outside", isDirectory: true)
        try FileManager.default.createDirectory(at: outside, withIntermediateDirectories: true)
        let canary = outside.appendingPathComponent("canary.txt")
        try Data(Self.canaryBytes.utf8).write(to: canary)
        defer { try? FileManager.default.removeItem(at: base) }

        let broker = makeBroker(baseDirectory: base)
        let seededA = await store(broker, appId: Self.appA, key: "profile", value: .string(Self.sentinelA))
        XCTAssertEqual(seededA?.ok, true)
        let seededB = await store(broker, appId: Self.appB, key: "profile", value: .string(Self.sentinelB))
        XCTAssertEqual(seededB?.ok, true)

        // Every hostile appId is refused, with the broker's existing INVALID_ARGUMENT code, before
        // any path is built or database opened.
        let hostileAppIds = [
            "../outside",
            "../../\(base.lastPathComponent)/outside",
            "apps/../outside",
            "/etc",
            "/tmp/smush-evil",
            "%2e%2e%2foutside",
            "..%2f..%2fetc",
            "..\\..\\outside",
            "\(Self.appB)/../\(Self.appA)",
            "\(Self.appA)/../../outside/canary.txt",
            ".",
            ".hidden",
            "trailing.",
            "apps/\(Self.appB)",
            "",
            String(repeating: "a", count: 129)
        ]
        for appId in hostileAppIds {
            let setResp = await store(broker, appId: appId, key: "profile", value: .string(Self.canaryBytes))
            XCTAssertEqual(setResp?.ok, false, "storage.set accepted appId \(appId.debugDescription)")
            XCTAssertEqual(setResp?.error?.code, .INVALID_ARGUMENT, "appId \(appId.debugDescription)")

            let getResp = await fetch(broker, appId: appId, key: "profile")
            XCTAssertEqual(getResp?.error?.code, .INVALID_ARGUMENT, "appId \(appId.debugDescription)")

            do {
                _ = try await usage(broker, appId: appId)
                XCTFail("storageUsageBytes accepted appId \(appId.debugDescription)")
            } catch let error as SmushError {
                XCTAssertEqual(error.code, .INVALID_ARGUMENT, "appId \(appId.debugDescription)")
            }

            do {
                _ = try await broker?.wipeStorage(appId: appId)
                XCTFail("wipeStorage accepted appId \(appId.debugDescription)")
            } catch let error as SmushError {
                XCTAssertEqual(error.code, .INVALID_ARGUMENT, "appId \(appId.debugDescription)")
            }
        }

        // config.get must not resolve an escaping appId into a directory either.
        let config = await broker?.handle(
            BridgeRequest(requestId: "cfg", method: "config.get"),
            context: context(for: "../outside")
        )
        XCTAssertEqual(config?.ok, false)

        // Hostile storage keys are refused as well; bare dots stay inert key characters.
        let hostileKeys = [
            "../outside/canary.txt",
            "/etc/passwd",
            "%2e%2e%2fetc%2fpasswd",
            "..\\..\\canary.txt",
            "\(Self.appB)/storage.sqlite",
            " ",
            ""
        ]
        for key in hostileKeys {
            let getResp = await fetch(broker, appId: Self.appA, key: key)
            XCTAssertEqual(getResp?.ok, false, "storage.get accepted key \(key.debugDescription)")
            XCTAssertEqual(getResp?.error?.code, .INVALID_ARGUMENT, "key \(key.debugDescription)")

            let setResp = await store(broker, appId: Self.appA, key: key, value: .string(Self.canaryBytes))
            XCTAssertEqual(setResp?.ok, false, "storage.set accepted key \(key.debugDescription)")
            XCTAssertEqual(setResp?.error?.code, .INVALID_ARGUMENT, "key \(key.debugDescription)")

            let prefixResp = await listKeys(broker, appId: Self.appA, prefix: key)
            if key.isEmpty {
                // An empty prefix is legal and means "all of my keys"; it must stay scoped to app A.
                XCTAssertEqual(prefixResp?.ok, true)
                XCTAssertEqual(prefixResp?.result?["keys"]?.arrayValue, [.string("profile")])
            } else {
                XCTAssertEqual(prefixResp?.ok, false, "storage.keys accepted prefix \(key.debugDescription)")
                XCTAssertEqual(prefixResp?.error?.code, .INVALID_ARGUMENT, "prefix \(key.debugDescription)")
            }
        }
        let inertDots = await listKeys(broker, appId: Self.appA, prefix: "..")
        XCTAssertEqual(inertDots?.ok, true)
        XCTAssertEqual(inertDots?.result?["keys"]?.arrayValue, [JSONValue]())

        // Nothing escaped: both apps keep their own rows and the canary outside the app root is
        // untouched, unreadable and unreferenced.
        let aAfter = await fetch(broker, appId: Self.appA, key: "profile")
        XCTAssertEqual(aAfter?.result?["value"]?.stringValue, Self.sentinelA)
        let bAfter = await fetch(broker, appId: Self.appB, key: "profile")
        XCTAssertEqual(bAfter?.result?["value"]?.stringValue, Self.sentinelB)
        let canaryData = try Data(contentsOf: canary)
        XCTAssertEqual(String(decoding: canaryData, as: UTF8.self), Self.canaryBytes)
        XCTAssertEqual(try FileManager.default.subpathsOfDirectory(atPath: outside.path), ["canary.txt"])
        XCTAssertEqual(strayAppEntries(base), Set<String>(), "app data written outside an app namespace")
        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appA), Self.sentinelB))
        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appB), Self.sentinelA))
    }

    func testPlantedFileSymlinkCannotRedirectStorageIntoAnotherApp() async throws {
        let base = makeRoot()
        defer { try? FileManager.default.removeItem(at: base) }

        // Seed app B through the broker so its database exists and holds a known value.
        let seedBroker = makeBroker(baseDirectory: base)
        let seededB = await store(seedBroker, appId: Self.appB, key: "profile", value: .string(Self.sentinelB))
        XCTAssertEqual(seededB?.ok, true)
        let usageB = try await usage(seedBroker, appId: Self.appB)

        let dirA = appDirectory(base, Self.appA)
        try FileManager.default.createDirectory(at: dirA, withIntermediateDirectories: true)
        let dbA = dirA.appendingPathComponent("storage.sqlite")
        let dbB = appDirectory(base, Self.appB).appendingPathComponent("storage.sqlite")
        do {
            try FileManager.default.createSymbolicLink(at: dbA, withDestinationURL: dbB)
        } catch {
            throw XCTSkip("host filesystem refuses symlinks: \(error.localizedDescription)")
        }

        let broker = makeBroker(baseDirectory: base)
        let setResp = await store(broker, appId: Self.appA, key: "stolen", value: .string(Self.sentinelA))
        XCTAssertEqual(setResp?.ok, false, "A's storage followed a symlink into B's database")
        XCTAssertEqual(setResp?.error?.code, .DENIED)
        let getResp = await fetch(broker, appId: Self.appA, key: "profile")
        XCTAssertEqual(getResp?.error?.code, .DENIED)
        do {
            _ = try await usage(broker, appId: Self.appA)
            XCTFail("storageUsageBytes followed a symlink into B's database")
        } catch let error as SmushError {
            XCTAssertEqual(error.code, .DENIED)
        }
        do {
            _ = try await broker?.wipeStorage(appId: Self.appA)
            XCTFail("wipeStorage must not traverse a symlinked app database")
        } catch let error as SmushError {
            XCTAssertEqual(error.code, .DENIED)
        }

        // B's data is untouched by every refused attempt.
        let usageBAfter = try await usage(broker, appId: Self.appB)
        XCTAssertEqual(usageBAfter, usageB)
        let bValue = await fetch(broker, appId: Self.appB, key: "profile")
        XCTAssertEqual(bValue?.result?["value"]?.stringValue, Self.sentinelB)
        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appB), Self.sentinelA),
                       "A's write reached B's directory")
        XCTAssertTrue(FileManager.default.fileExists(atPath: dbB.path))
    }

    func testPlantedDirectorySymlinkCannotRedirectStorageIntoAnotherApp() async throws {
        let base = makeRoot()
        defer { try? FileManager.default.removeItem(at: base) }

        let seedBroker = makeBroker(baseDirectory: base)
        let seededB = await store(seedBroker, appId: Self.appB, key: "profile", value: .string(Self.sentinelB))
        XCTAssertEqual(seededB?.ok, true)
        let usageB = try await usage(seedBroker, appId: Self.appB)
        let dbB = appDirectory(base, Self.appB).appendingPathComponent("storage.sqlite")

        // App C has never run; its namespace is replaced by a link to app B's directory.
        let dirC = appDirectory(base, Self.appC)
        do {
            try FileManager.default.createSymbolicLink(at: dirC, withDestinationURL: appDirectory(base, Self.appB))
        } catch {
            throw XCTSkip("host filesystem refuses symlinks: \(error.localizedDescription)")
        }

        let broker = makeBroker(baseDirectory: base)
        let setC = await store(broker, appId: Self.appC, key: "stolen", value: .string(Self.sentinelA))
        XCTAssertEqual(setC?.ok, false, "app C's storage resolved into app B's directory through a symlink")
        XCTAssertEqual(setC?.error?.code, .DENIED)
        do {
            _ = try await broker?.wipeStorage(appId: Self.appC)
            XCTFail("wipeStorage must not traverse app C's symlinked directory")
        } catch let error as SmushError {
            XCTAssertEqual(error.code, .DENIED)
        }

        let usageBAfter = try await usage(broker, appId: Self.appB)
        XCTAssertEqual(usageBAfter, usageB)
        let bValue = await fetch(broker, appId: Self.appB, key: "profile")
        XCTAssertEqual(bValue?.result?["value"]?.stringValue, Self.sentinelB)
        XCTAssertFalse(directoryContainsSentinel(appDirectory(base, Self.appB), Self.sentinelA))
        XCTAssertTrue(FileManager.default.fileExists(atPath: dbB.path),
                      "B's database must survive hostile symlinks planted in a sibling namespace")
    }

    func testUngrantedAppsCannotReadAnyStorage() async throws {
        let base = makeRoot()
        defer { try? FileManager.default.removeItem(at: base) }
        let broker = makeBroker(baseDirectory: base)
        let seededA = await store(broker, appId: Self.appA, key: "profile", value: .string(Self.sentinelA))
        XCTAssertEqual(seededA?.ok, true)

        for method in ["storage.get", "storage.set", "storage.delete", "storage.keys", "storage.transaction"] {
            let denied = await broker?.handle(
                BridgeRequest(requestId: "n", method: method, args: ["key": .string("profile")]),
                context: context(for: Self.appB, grants: ["storage", "log", "files", "storage.filez"])
            )
            XCTAssertEqual(denied?.ok, false, "\(method) succeeded without storage.local")
            XCTAssertEqual(denied?.error?.code, .DENIED, "\(method) without storage.local")
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: appDirectory(base, Self.appB).path),
                       "a denied app must not even get a directory")
    }
}
