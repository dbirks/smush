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

    /// CFG-01 / AC-28 keyword parity: the host refuses a config whose keys violate the active
    /// release's `propertyNames` / `not` subschemas and keeps the last compatible config. The same
    /// schema and value pairs are asserted by `internal/appconfig/keywords_test.go` (control plane)
    /// and by `ConfigSchemaTest` through `config-schema-vectors.json` (Android host); this test drives
    /// three of those cases through the cached-config path end to end, and
    /// `testSharedConfigSchemaVectorsAgreeWithTheAppleHost` below replays the whole vector file
    /// through the host's validator. The Apple CI lane is the only thing that can run either.
    func testPropertyNamesAndNotRefuseIncompatibleConfig() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let appId = "dev.smush.config"
        let appDir = dir.appendingPathComponent("apps/\(appId)")
        let genDir = appDir.appendingPathComponent("generations/1")
        try FileManager.default.createDirectory(at: genDir, withIntermediateDirectories: true)
        try JSONEncoder().encode(ReleaseCache.AppReleaseState(currentGeneration: 1))
            .write(to: appDir.appendingPathComponent("state.json"))
        let cache = ReleaseCache(baseDirectory: dir)

        func activate(_ schemaJSON: String) throws {
            let schema = try JSONDecoder().decode(JSONValue.self, from: Data(schemaJSON.utf8))
            let manifest = ReleaseManifest(appId: appId, appUuid: "fake-uuid", generation: 1,
                runtimeRange: "*", sdkVersion: "1", targets: ["ios"], entryKind: "script",
                entryObject: "fake", entryBytes: 0, configSchema: schema, createdAt: "fake")
            try JSONEncoder().encode(manifest).write(to: genDir.appendingPathComponent("manifest.json"))
        }
        func storedConfig() async throws -> DeviceAppConfig? {
            try await ReleaseCache(baseDirectory: dir).state(for: appId).config
        }

        // `db.insert` `record` (protocol/capabilities/db.json): a record field name never contains
        // a space. The registry states that as `pattern`, which no config-subset validator supports,
        // so an enum of the declared names stands in for it; `BAD NAME` is declared under
        // `properties` as well, so only `propertyNames` can refuse it.
        let dbFieldsSchema = "{\"type\":\"object\",\"properties\":{\"fields\":{\"type\":\"object\","
            + "\"properties\":{\"name\":{\"type\":\"string\"},\"BAD NAME\":{\"type\":\"string\"}},"
            + "\"propertyNames\":{\"type\":\"string\",\"enum\":[\"name\"]}}}}"
        try activate(dbFieldsSchema)
        let goodRecord = DeviceAppConfig(version: 1, values: ["fields": ["name": "a"]], aliases: [:])
        try await cache.updateConfig(goodRecord, for: appId)
        let stored1 = try await storedConfig()
        XCTAssertEqual(stored1, goodRecord)
        try await cache.updateConfig(
            DeviceAppConfig(version: 2, values: ["fields": ["BAD NAME": "x"]], aliases: [:]), for: appId)
        let stored2 = try await storedConfig()
        XCTAssertEqual(stored2, goodRecord,
            "a record field name with a space must not replace the cached config")

        // `navigation.push` `params` (protocol/capabilities/navigation.json): every param name is a
        // string of at most 64 characters.
        let longKey = String(repeating: "k", count: 65)
        try activate("{\"type\":\"object\",\"properties\":{\"params\":{\"type\":\"object\","
            + "\"propertyNames\":{\"type\":\"string\",\"maxLength\":64},"
            + "\"properties\":{\"a\":{\"type\":\"string\"},\"" + longKey + "\":{\"type\":\"string\"}}}}}")
        let shortParams = DeviceAppConfig(version: 3, values: ["params": ["a": "v"]], aliases: [:])
        try await cache.updateConfig(shortParams, for: appId)
        let stored3 = try await storedConfig()
        XCTAssertEqual(stored3, shortParams)
        try await cache.updateConfig(
            DeviceAppConfig(version: 4, values: ["params": [longKey: "v"]], aliases: [:]), for: appId)
        let stored4 = try await storedConfig()
        XCTAssertEqual(stored4, shortParams,
            "a param name over maxLength 64 must not replace the cached config")

        // `files.read` `path` (protocol/capabilities/files.json) states its traversal rule as `not`;
        // an in-subset `not` refuses exactly the value it negates.
        try activate("{\"type\":\"object\",\"properties\":{\"path\":{\"type\":\"string\","
            + "\"not\":{\"type\":\"string\",\"enum\":[\"..\"]}}}}")
        let insideSandbox = DeviceAppConfig(version: 5, values: ["path": "notes/a.md"], aliases: [:])
        try await cache.updateConfig(insideSandbox, for: appId)
        let stored5 = try await storedConfig()
        XCTAssertEqual(stored5, insideSandbox)
        try await cache.updateConfig(DeviceAppConfig(version: 6, values: ["path": ".."], aliases: [:]), for: appId)
        let stored6 = try await storedConfig()
        XCTAssertEqual(stored6, insideSandbox,
            "a value that matches its not-schema must not replace the cached config")

        // The registry spells the files.* traversal rule as a bare `not: {pattern: ...}` with no
        // `type`, which is outside this subset: the whole schema fails closed, as it already does
        // on the server and on Android, rather than being ignored.
        try activate("{\"type\":\"object\",\"properties\":{\"path\":{\"type\":\"string\",\"not\":{\"pattern\":\"\\\\.\\\\.\"}}}}")
        try await cache.updateConfig(DeviceAppConfig(version: 7, values: ["path": "notes/a.md"], aliases: [:]), for: appId)
        let stored7 = try await storedConfig()
        XCTAssertEqual(stored7, insideSandbox,
            "a not-subschema outside the config subset must fail closed, as the server refuses that schema")
    }

    /// One entry of `config-schema-vectors.json`, the shared host vector file.
    private struct ConfigVector: Decodable {
        struct Case: Decodable {
            let name: String
            let valid: Bool
            let schema: JSONValue
            let values: JSONValue
        }

        let cases: [Case]
    }

    /// RR34-002: `config-schema-vectors.json` is the shared contract for *both* hosts, so the Apple
    /// host runs it too rather than mirroring four cases by hand. The file is the Android `:core` test
    /// resource copied byte-for-byte into this bundle (`TestSharedConfigSchemaVectorsCopiesAreIdentical`
    /// in `internal/appconfig/keywords_test.go` fails the control-plane suite when the two copies
    /// drift); `TestSharedConfigSchemaVectorsAgreeWithControlPlane` in that file fails it when the
    /// vectors stop naming the server's own verdicts. So a green run of all three suites means the
    /// control plane, the Android host and this host answer every vector the same way.
    func testSharedConfigSchemaVectorsAgreeWithTheAppleHost() throws {
        let source = try TestResources.loadString(name: "config-schema-vectors", ext: "json")
        let vectors = try JSONDecoder().decode(ConfigVector.self, from: Data(source.utf8))
        XCTAssertFalse(vectors.cases.isEmpty, "the shared vector list holds no cases")

        var mismatched: [String] = []
        for vector in vectors.cases {
            // `configValues(_:match:)` is the entry point `updateConfig` uses, so this is the verdict
            // the host really reaches for: schema validity first, then the values against it.
            let hostSaysValid = ReleaseCache.configValues(vector.values, match: vector.schema)
            if hostSaysValid != vector.valid {
                mismatched.append("\(vector.name): Apple host says \(hostSaysValid), the vector says \(vector.valid)")
            }
        }
        // The keyword pairs this file's own tests are about must be represented, or a green run here
        // would not be evidence about them (the same rule `keywords_test.go` applies to this file).
        for keyword in ["propertyNames", "not"] {
            let covered = vectors.cases.contains { vector in
                let encoded = (try? JSONEncoder().encode(vector.schema)).map { String(decoding: $0, as: UTF8.self) } ?? ""
                return encoded.contains("\"\(keyword)\"")
            }
            XCTAssertTrue(covered, "no vector exercises \(keyword), so this test proves nothing shared")
        }
        XCTAssertTrue(mismatched.isEmpty, "the Apple host disagrees with the shared vectors:\n" + mismatched.joined(separator: "\n"))
    }

    /// RR34-001: `configSchemaSupported` is a port of `check`, not of part of it. Each shape below is
    /// refused by `appconfig.ValidateSchema` and by `ConfigSchema.checkSchema`; the gate that
    /// `cdc939f` added accepted all of them, which left the host enforcing the half of the subschema
    /// it understood while the console had refused the whole schema.
    func testInvalidSubschemasUnderNotAndPropertyNamesFailClosed() throws {
        let rejected = [
            "{\"type\":\"number\",\"minLength\":2}", // bound on the wrong type
            "{\"type\":\"string\",\"maxLength\":\"3\"}", // bound that is not a number
            "{\"type\":\"string\",\"minLength\":1.5}", // fractional bound
            "{\"type\":\"string\",\"minLength\":-1}", // negative bound
            "{\"type\":\"string\",\"minimum\":1}", // number bound on a string
            "{\"type\":\"string\",\"enum\":[]}", // empty enum
            "{\"type\":\"string\",\"x-smush-secret\":\"Bad Name\"}", // secret on a bad alias
            "{\"type\":\"integer\",\"x-smush-secret\":\"vault\"}", // secret on a non-string
            "{\"type\":\"string\",\"default\":5}", // default failing its own type
            "{\"type\":\"string\",\"minLength\":3,\"default\":\"ab\"}", // default failing its own bound
            "{\"type\":\"object\",\"properties\":{\"a\":{\"type\":\"string\"}},\"required\":[\"nope\"]}", // required ⊄ properties
            "{\"type\":\"string\",\"properties\":{}}", // object keywords on a non-object
            "{\"type\":\"string\",\"pattern\":\"\\\\.\\\\.\"}", // the registry's own files.json shape
        ]
        for keyword in ["not", "propertyNames"] {
            for subschema in rejected {
                let schemaJSON = "{\"type\":\"object\",\"properties\":{\"v\":{\"type\":\"string\",\"\(keyword)\":\(subschema)}}}"
                let schema = try JSONDecoder().decode(JSONValue.self, from: Data(schemaJSON.utf8))
                XCTAssertFalse(ReleaseCache.configSchemaSupported(schema),
                    "a \(keyword) subschema as unsound as \(subschema) must reject the whole schema, as the server does")
                XCTAssertFalse(ReleaseCache.configValues(.object(["v": .string("x")]), match: schema),
                    "a config under a schema with \(keyword): \(subschema) must be refused, not half-enforced")
            }
        }

        // The same nesting bound the hosts use (RR34-003): 64 nodes is the last schema accepted.
        func chain(_ nodes: Int) -> String {
            var schema = "{\"type\":\"string\"}"
            for _ in 2 ..< nodes {
                schema = "{\"type\":\"string\",\"not\":\(schema)}"
            }
            return "{\"type\":\"object\",\"properties\":{\"c\":\(schema)}}"
        }
        let accepted = try JSONDecoder().decode(JSONValue.self, from: Data(chain(64).utf8))
        let refused = try JSONDecoder().decode(JSONValue.self, from: Data(chain(65).utf8))
        XCTAssertTrue(ReleaseCache.configSchemaSupported(accepted), "a 64-node not chain is inside the bound both hosts apply")
        XCTAssertFalse(ReleaseCache.configSchemaSupported(refused), "a 65-node not chain is deeper than the hosts evaluate")
    }
}
