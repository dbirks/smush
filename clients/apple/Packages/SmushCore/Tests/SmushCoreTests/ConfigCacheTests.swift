import Foundation
import XCTest
@testable import SmushCore

final class ConfigCacheTests: XCTestCase {
    func testDecodedConfigPersistsAndInvalidConfigKeepsPreviousOffline() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let appId = "dev.smush.config"
        let appDir = dir.appendingPathComponent("apps/\(appId)")
        let genDir = appDir.appendingPathComponent("generations/1")
        try FileManager.default.createDirectory(at: genDir, withIntermediateDirectories: true)
        let schema: JSONValue = ["type": "object", "properties": ["count": ["type": "integer", "minimum": 1]], "required": ["count"]]
        let manifest = ReleaseManifest(appId: appId, appUuid: "fake-uuid", generation: 1,
            runtimeRange: "*", sdkVersion: "1", targets: ["ios"], entryKind: "script",
            entryObject: "fake", entryBytes: 0, configSchema: schema, createdAt: "fake")
        try JSONEncoder().encode(manifest).write(to: genDir.appendingPathComponent("manifest.json"))
        try JSONEncoder().encode(ReleaseCache.AppReleaseState(currentGeneration: 1))
            .write(to: appDir.appendingPathComponent("state.json"))
        let json = """
        {"appUuid":"fake-uuid","appId":"dev.smush.config","name":"Config","isLauncher":false,
         "deployment":{"sequence":1,"desiredGeneration":1,"isRollback":false},"objects":[],
         "config":{"version":2,"values":{"count":3},"aliases":{"weather":"Test connection"}}}
        """
        let app = try JSONDecoder().decode(DeviceSyncApp.self, from: Data(json.utf8))
        let config = try XCTUnwrap(app.config)
        let cache = ReleaseCache(baseDirectory: dir)
        try await cache.updateConfig(config, for: appId)
        try await cache.updateConfig(DeviceAppConfig(version: 3, values: ["count": 0], aliases: [:]), for: appId)
        try await cache.updateConfig(DeviceAppConfig(version: 4, values: ["count": .string(String(repeating: "x", count: 262145))], aliases: [:]), for: appId)
        let reopened = ReleaseCache(baseDirectory: dir)
        let state = try await reopened.state(for: appId)
        XCTAssertEqual(state.config, config)
        let broker = CapabilityBroker(baseDirectory: dir)
        await broker.setReleaseCache(reopened)
        let response = await broker.handle(BridgeRequest(requestId: "a", method: "config.get"), context: .init(appId: appId))
        XCTAssertEqual(response.result?["values"]?["count"], .number(3))
        XCTAssertEqual(response.result?["aliases"]?["weather"], .string("Test connection"))
        let other = await broker.handle(BridgeRequest(requestId: "b", method: "config.get"), context: .init(appId: "other"))
        XCTAssertEqual(other.result?["values"], .object([:]))
        XCTAssertEqual(other.result?["aliases"], .object([:]))
    }
}
