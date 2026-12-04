import Foundation
import XCTest
@testable import SmushCore

private final class ParityMessages: @unchecked Sendable {
    private let condition = NSCondition()
    private var messages: [[String: Any]] = []

    func append(_ raw: String) {
        guard let data = raw.data(using: .utf8), let value = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return }
        condition.lock()
        messages.append(value)
        condition.broadcast()
        condition.unlock()
    }

    func wait(_ predicate: ([String: Any]) -> Bool) throws -> [String: Any] {
        condition.lock()
        defer { condition.unlock() }
        let deadline = Date().addingTimeInterval(5)
        while true {
            if let message = messages.last(where: predicate) { return message }
            if !condition.wait(until: deadline) { throw NSError(domain: "CounterParity", code: 1) }
        }
    }
}

final class CounterParityTests: XCTestCase {
    func testSignedCounterRendersSharedTrees() throws {
        let subdirectory = "parity/counter"
        func data(_ name: String, _ ext: String) throws -> Data {
            try TestResources.loadResource(name: name, ext: ext, subdirectory: subdirectory)
        }
        let signed = try JSONDecoder().decode(SignedRelease.self, from: data("signed-release", "json"))
        let publicKey = try ReleaseVerifier.publicKey(fromBase64: String(decoding: data("public-key", "txt"), as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines))
        XCTAssertEqual(ReleaseVerifier.keyId(for: publicKey), signed.keyId)
        let manifest = try ReleaseVerifier.verify(signedRelease: signed, trustedKeys: [signed.keyId: publicKey])
        let bundle = try data("bundle", "js")
        try ReleaseVerifier.verifyObject(data: bundle, expectedHash: manifest.entryObject, expectedBytes: manifest.entryBytes)
        let messages = ParityMessages()
        let engine = try Engine(limits: .defaults(for: .watch)) { messages.append($0) }
        defer { engine.disposeSync() }
        engine.setSliceMs(2000)
        try engine.evalSync(source: String(decoding: bundle, as: UTF8.self), filename: "parity-counter.js")
        try engine.startSync()
        engine.setSliceMs(0)
        func reply(_ method: String, _ result: [String: Any]) throws {
            let message = try messages.wait { ($0["request"] as? [String: Any])?["method"] as? String == method }
            let request = try XCTUnwrap(message["request"] as? [String: Any])
            let response: [String: Any] = ["type": "bridge.response", "response": ["v": 1, "requestId": try XCTUnwrap(request["requestId"]), "ok": true, "result": result]]
            let bytes = try JSONSerialization.data(withJSONObject: response)
            try engine.deliverSync(json: String(decoding: bytes, as: UTF8.self))
        }
        func tree(_ revision: Int) throws -> [String: Any] {
            let message = try messages.wait { ($0["tree"] as? [String: Any])?["revision"] as? Int == revision }
            return try XCTUnwrap(message["tree"] as? [String: Any])
        }
        func compare(_ actual: [String: Any], _ name: String) throws {
            // The instance id is host-generated. All node ids and handler tokens are compared.
            var normalized = actual
            normalized["instanceId"] = "iparity"
            let expected = try JSONSerialization.jsonObject(with: data(name, "json"))
            XCTAssertEqual(try JSONSerialization.data(withJSONObject: normalized, options: [.sortedKeys]), try JSONSerialization.data(withJSONObject: expected, options: [.sortedKeys]))
        }
        try reply("storage.get", ["found": false])
        let initial = try tree(1)
        try compare(initial, "expected-tree")
        let root = try XCTUnwrap(initial["root"] as? [String: Any])
        let stack = try XCTUnwrap((root["children"] as? [[String: Any]])?.first)
        let button = try XCTUnwrap((stack["children"] as? [[String: Any]])?.last)
        let props = try XCTUnwrap(button["props"] as? [String: Any])
        let event: [String: Any] = ["type": "ui.event", "event": ["instanceId": try XCTUnwrap(initial["instanceId"]), "revision": try XCTUnwrap(initial["revision"]), "nodeId": try XCTUnwrap(button["id"]), "eventType": "press", "handlerId": try XCTUnwrap(props["onPress"])]]
        try engine.deliverSync(json: String(decoding: JSONSerialization.data(withJSONObject: event), as: UTF8.self))
        try reply("storage.set", ["applied": true])
        try compare(tree(2), "expected-tree-after-press")
    }
}
