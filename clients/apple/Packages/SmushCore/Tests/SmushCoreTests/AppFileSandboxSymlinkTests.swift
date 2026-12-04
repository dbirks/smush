import XCTest
import Foundation
import Darwin
@testable import SmushCore

final class AppFileSandboxSymlinkTests: XCTestCase {
    func testPlantedDirectorySymlinkIsDenied() throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        let root = base.appendingPathComponent("root")
        let outside = base.appendingPathComponent("outside")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: outside, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: base) }
        let sandbox = AppFileSandbox(filesDirectory: root, maxStorageBytes: 1_000_000)
        _ = try sandbox.write(path: "d/x", data: "inside", encoding: "utf8", otherUsedBytes: 0)
        try FileManager.default.removeItem(at: root.appendingPathComponent("d"))
        XCTAssertEqual(symlink(outside.path, root.appendingPathComponent("d").path), 0)
        func denied(_ operation: () throws -> Void) {
            XCTAssertThrowsError(try operation()) { error in
                XCTAssertEqual((error as? SmushError)?.code, .DENIED)
            }
        }
        denied { _ = try sandbox.read(path: "d/x", encoding: "utf8") }
        denied { _ = try sandbox.write(path: "d/x", data: "outside", encoding: "utf8", otherUsedBytes: 0) }
        denied { _ = try sandbox.list(dir: "d", limit: 10) }
        denied { _ = try sandbox.remove(path: "d/x") }
        XCTAssertFalse(FileManager.default.fileExists(atPath: outside.appendingPathComponent("x").path))
    }

    func testPlantedSandboxAncestorSymlinksAreDenied() throws {
        for linkedComponent in ["apps", "app"] {
            let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
            let container = base.appendingPathComponent("container")
            let outside = base.appendingPathComponent("outside")
            try FileManager.default.createDirectory(at: container, withIntermediateDirectories: true)
            try FileManager.default.createDirectory(at: outside, withIntermediateDirectories: true)
            defer { try? FileManager.default.removeItem(at: base) }
            let apps = container.appendingPathComponent("apps")
            if linkedComponent == "app" {
                try FileManager.default.createDirectory(at: apps, withIntermediateDirectories: false)
            }
            let link = linkedComponent == "apps" ? apps : apps.appendingPathComponent("app")
            XCTAssertEqual(Darwin.symlink(outside.path, link.path), Int32(0))
            let sandbox = AppFileSandbox(baseDirectory: container, rootComponents: ["apps", "app", "files"], maxStorageBytes: 1_000_000)
            func denied(_ operation: () throws -> Void) {
                XCTAssertThrowsError(try operation()) { error in
                    XCTAssertEqual((error as? SmushError)?.code, .DENIED)
                }
            }
            denied { _ = try sandbox.read(path: "x", encoding: "utf8") }
            denied { _ = try sandbox.write(path: "x", data: "outside", encoding: "utf8", otherUsedBytes: 0) }
            denied { _ = try sandbox.list(dir: nil, limit: 10) }
            denied { _ = try sandbox.remove(path: "x") }
            XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: outside.path).isEmpty)
        }
    }

    func testConcurrentDirectorySymlinkSwapDoesNotWriteOutside() throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        let root = base.appendingPathComponent("root")
        let outside = base.appendingPathComponent("outside")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: outside, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: base) }
        let directory = root.appendingPathComponent("d")
        let parked = root.appendingPathComponent("parked")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        let sandbox = AppFileSandbox(filesDirectory: root, maxStorageBytes: 1_000_000)
        let group = DispatchGroup()
        group.enter()
        DispatchQueue.global().async {
            defer { group.leave() }
            for _ in 0..<200 {
                if Darwin.rename(directory.path, parked.path) == 0 {
                    _ = symlink(outside.path, directory.path)
                    _ = unlink(directory.path)
                    _ = Darwin.rename(parked.path, directory.path)
                }
            }
        }
        for _ in 0..<200 {
            _ = try? sandbox.write(path: "d/x", data: "value", encoding: "utf8", otherUsedBytes: 0)
        }
        group.wait()
        XCTAssertFalse(FileManager.default.fileExists(atPath: outside.appendingPathComponent("x").path))
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: outside.path).isEmpty)
    }
}
