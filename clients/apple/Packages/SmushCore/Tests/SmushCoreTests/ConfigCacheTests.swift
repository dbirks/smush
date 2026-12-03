import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

final class ConfigCacheTests: XCTestCase {
    func testConfigAvailableAtFirstBootAndRestoredOnRollback() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let appId = "dev.smush.config"
        let signer = Curve25519.Signing.PrivateKey()
        let keyId = ReleaseVerifier.keyId(for: signer.publicKey)
        let keys = [keyId: signer.publicKey]
        let cache = ReleaseCache(baseDirectory: dir)
        let broker = CapabilityBroker(baseDirectory: dir)
        await broker.setReleaseCache(cache)
        let entry = Data("""
        globalThis.__smushGuest = {
          start: function() {
            __smushHost.post(JSON.stringify({type: "bridge.request", v: 1, requestId: "config",
              method: "config.get", methodVersion: 1, args: {}}));
          },
          receive: function(json) {
            var msg = JSON.parse(json);
            if (msg.type === "bridge.response" && msg.ok && msg.result.values.count === 3) {
              __smushHost.post(JSON.stringify({type: "ui.commit", protocol: 1, instanceId: "config",
                revision: 1, root: {id: "screen", type: "Screen", props: {title: "Config"}, children: []}}));
            }
          }
        };
        """.utf8)
        let hash = "sha256:" + entry.sha256Hex()

        func release(_ generation: Int, minimum: Int) throws -> SignedRelease {
            let schema: JSONValue = ["type": "object", "properties": ["count": ["type": "integer", "minimum": .number(Double(minimum))]], "required": ["count"]]
            let manifest = ReleaseManifest(appId: appId, appUuid: "00000000-0000-4000-8000-000000000002", generation: generation,
                runtimeRange: ">=1.0.0", sdkVersion: "1.0.0", targets: ["ios"], entryKind: "script",
                entryObject: hash, entryBytes: Int64(entry.count), configSchema: schema, createdAt: "2026-01-01T00:00:00Z")
            let data = try JSONEncoder().encode(manifest)
            return SignedRelease(manifest: String(decoding: data, as: UTF8.self),
                signature: try signer.signature(for: data).base64EncodedString(), keyId: keyId, alg: "Ed25519")
        }

        try await cache.stageAndActivate(signedRelease: release(1, minimum: 1), objects: [hash: entry], trustedKeys: keys)
        let first = DeviceAppConfig(version: 1, values: ["count": 3], aliases: [:])
        try await cache.updateConfig(first, for: appId)
        let instance = await MainActor.run { AppInstance(broker: broker) }
        let boot = try await cache.bootWithWatchdogReport(appId: appId, into: instance, profile: .phone, trustedKeys: keys)
        guard case .healthy = boot.outcome else { return XCTFail("First boot did not receive config: \(boot.outcome)") }
        let response = await broker.handle(BridgeRequest(requestId: "first", method: "config.get"), context: .init(appId: appId))
        XCTAssertEqual(response.result?["values"]?["count"], .number(3))
        await MainActor.run { instance.stop() }

        try await cache.stageAndActivate(signedRelease: release(2, minimum: 10), objects: [hash: entry], trustedKeys: keys)
        try await cache.updateConfig(DeviceAppConfig(version: 2, values: ["count": 5], aliases: [:]), for: appId)
        let invalidState = try await cache.state(for: appId)
        XCTAssertEqual(invalidState.config, first)
        let second = DeviceAppConfig(version: 3, values: ["count": 12], aliases: [:])
        try await cache.updateConfig(second, for: appId)
        _ = try await cache.beginBoot(appId: appId, trustedKeys: keys)
        let staged = await broker.handle(BridgeRequest(requestId: "staged", method: "config.get"), context: .init(appId: appId))
        XCTAssertEqual(staged.result?["values"]?["count"], .number(12))
        _ = try await cache.markBootFailed(appId: appId, generation: 2, reason: "test failure", trustedKeys: keys)
        let reopened = ReleaseCache(baseDirectory: dir)
        let rolledBack = try await reopened.state(for: appId)
        XCTAssertEqual(rolledBack.config, first)
    }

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
