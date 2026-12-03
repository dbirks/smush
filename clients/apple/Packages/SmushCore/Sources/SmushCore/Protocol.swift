import CryptoKit
import Foundation

// MARK: - Base64URL & Hashing Helpers

extension Data {
    /// Encodes bytes as unpadded base64url (RFC 4648 §5).
    public func base64URLEncodedString() -> String {
        base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    /// Decodes an unpadded or padded base64url string.
    public init?(base64URLEncoded string: String) {
        var base64 = string
            .replacingOccurrences(of: "-", with: "+")
            .replacingOccurrences(of: "_", with: "/")
        let remainder = base64.count % 4
        if remainder != 0 {
            base64.append(String(repeating: "=", count: 4 - remainder))
        }
        self.init(base64Encoded: base64)
    }

    /// Returns lowercase hex-encoded SHA-256 digest.
    public func sha256Hex() -> String {
        let digest = SHA256.hash(data: self)
        return digest.map { String(format: "%02x", $0) }.joined()
    }
}

// MARK: - JSONValue

/// Type-safe JSON value for dynamic UI node props, bridge args, and error details.
public enum JSONValue: Codable, Sendable, Equatable, Hashable {
    case null
    case bool(Bool)
    case number(Double)
    case string(String)
    case array([JSONValue])
    case object([String: JSONValue])

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            self = .null
        } else if let boolVal = try? container.decode(Bool.self) {
            self = .bool(boolVal)
        } else if let intVal = try? container.decode(Int64.self) {
            self = .number(Double(intVal))
        } else if let doubleVal = try? container.decode(Double.self) {
            guard doubleVal.isFinite else {
                throw DecodingError.dataCorruptedError(
                    in: container,
                    debugDescription: "Non-finite JSON number is not allowed"
                )
            }
            self = .number(doubleVal)
        } else if let stringVal = try? container.decode(String.self) {
            self = .string(stringVal)
        } else if let arrayVal = try? container.decode([JSONValue].self) {
            self = .array(arrayVal)
        } else if let objectVal = try? container.decode([String: JSONValue].self) {
            self = .object(objectVal)
        } else {
            throw DecodingError.dataCorruptedError(
                in: container,
                debugDescription: "Unsupported JSON value"
            )
        }
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        switch self {
        case .null:
            try container.encodeNil()
        case .bool(let value):
            try container.encode(value)
        case .number(let value):
            guard value.isFinite else {
                throw EncodingError.invalidValue(
                    value,
                    EncodingError.Context(
                        codingPath: encoder.codingPath,
                        debugDescription: "Non-finite number cannot be encoded to JSON"
                    )
                )
            }
            if value.rounded() == value, let intVal = Int64(exactly: value) {
                try container.encode(intVal)
            } else {
                try container.encode(value)
            }
        case .string(let value):
            try container.encode(value)
        case .array(let value):
            try container.encode(value)
        case .object(let value):
            try container.encode(value)
        }
    }

    public var boolValue: Bool? {
        if case .bool(let v) = self { return v }
        return nil
    }

    public var doubleValue: Double? {
        if case .number(let v) = self { return v }
        return nil
    }

    public var intValue: Int? {
        if case .number(let v) = self, v.isFinite {
            return Int(exactly: v)
        }
        return nil
    }

    public var stringValue: String? {
        if case .string(let v) = self { return v }
        return nil
    }

    public var arrayValue: [JSONValue]? {
        if case .array(let v) = self { return v }
        return nil
    }

    public var objectValue: [String: JSONValue]? {
        if case .object(let v) = self { return v }
        return nil
    }

    public subscript(key: String) -> JSONValue? {
        if case .object(let dict) = self {
            return dict[key]
        }
        return nil
    }
}

extension JSONValue: ExpressibleByNilLiteral {
    public init(nilLiteral: ()) { self = .null }
}

extension JSONValue: ExpressibleByBooleanLiteral {
    public init(booleanLiteral value: Bool) { self = .bool(value) }
}

extension JSONValue: ExpressibleByIntegerLiteral {
    public init(integerLiteral value: Int) { self = .number(Double(value)) }
}

extension JSONValue: ExpressibleByFloatLiteral {
    public init(floatLiteral value: Double) { self = .number(value) }
}

extension JSONValue: ExpressibleByStringLiteral {
    public init(stringLiteral value: String) { self = .string(value) }
}

extension JSONValue: ExpressibleByArrayLiteral {
    public init(arrayLiteral elements: JSONValue...) { self = .array(elements) }
}

extension JSONValue: ExpressibleByDictionaryLiteral {
    public init(dictionaryLiteral elements: (String, JSONValue)...) {
        self = .object(Dictionary(uniqueKeysWithValues: elements))
    }
}

// MARK: - Error (error.v1.json)

public enum SmushErrorCode: String, Codable, Sendable, Equatable, CaseIterable {
    case UNAVAILABLE
    case DENIED
    case OFFLINE
    case QUOTA
    case TIMEOUT
    case INVALID_ARGUMENT
    case CONFLICT
    case STALE_REVISION
    case INCOMPATIBLE
    case INTERNAL
    case UNAUTHENTICATED
    case FORBIDDEN
    case NOT_FOUND
    case CANCELLED
}

public struct SmushError: Error, Codable, Sendable, Equatable {
    public let code: SmushErrorCode
    public let message: String
    public let retryable: Bool
    public let details: [String: JSONValue]?

    public init(
        code: SmushErrorCode,
        message: String,
        retryable: Bool = false,
        details: [String: JSONValue]? = nil
    ) {
        self.code = code
        self.message = message
        self.retryable = retryable
        self.details = details
    }
}

// MARK: - UI Tree & Events (ui-tree.v1.json, ui-event.v1.json)

public enum KnownUiNodeType: String, Codable, Sendable, CaseIterable {
    case Screen
    case VStack
    case HStack
    case ZStack
    case ScrollView
    case Text
    case Button
    case Icon
    case Image
    case List
    case Divider
    case Spacer
    case TextInput
    case Toggle
    case Picker
    case Slider
    case Progress
    case NavigationLink
    case Modal
    case EmptyState

    public var isLeaf: Bool {
        switch self {
        case .Text, .Icon, .Image, .Divider, .Spacer,
             .TextInput, .Toggle, .Picker, .Slider, .Progress, .EmptyState:
            return true
        case .Screen, .VStack, .HStack, .ZStack, .ScrollView, .Button, .List, .NavigationLink, .Modal:
            return false
        }
    }
}

public struct UiNode: Codable, Sendable, Equatable, Identifiable {
    public let id: String
    public let type: String
    public let props: [String: JSONValue]
    public let children: [UiNode]

    public init(
        id: String,
        type: String,
        props: [String: JSONValue] = [:],
        children: [UiNode] = []
    ) {
        self.id = id
        self.type = type
        self.props = props
        self.children = children
    }
}

public struct UiTree: Codable, Sendable, Equatable {
    public let protocolVersion: Int
    public let instanceId: String
    public let revision: Int
    public let root: UiNode

    enum CodingKeys: String, CodingKey {
        case protocolVersion = "protocol"
        case instanceId
        case revision
        case root
    }

    public init(protocolVersion: Int = 1, instanceId: String, revision: Int, root: UiNode) {
        self.protocolVersion = protocolVersion
        self.instanceId = instanceId
        self.revision = revision
        self.root = root
    }
}

public enum UiEventType: String, Codable, Sendable, Equatable {
    case press
    case change
    case submit
    case toggle
    case dismiss
    case endReached
}

public struct UiEventPayload: Codable, Sendable, Equatable {
    public let value: JSONValue?

    public init(value: JSONValue? = nil) {
        self.value = value
    }
}

public struct UiEvent: Codable, Sendable, Equatable {
    public let instanceId: String
    public let revision: Int
    public let nodeId: String
    public let eventType: UiEventType
    public let handlerId: String
    public let payload: UiEventPayload?

    public init(
        instanceId: String,
        revision: Int,
        nodeId: String,
        eventType: UiEventType,
        handlerId: String,
        payload: UiEventPayload? = nil
    ) {
        self.instanceId = instanceId
        self.revision = revision
        self.nodeId = nodeId
        self.eventType = eventType
        self.handlerId = handlerId
        self.payload = payload
    }
}

// MARK: - Bridge Request / Response (bridge-request.v1.json, bridge-response.v1.json)

public struct BridgeRequest: Codable, Sendable, Equatable {
    public let v: Int
    public let requestId: String
    public let method: String
    public let methodVersion: Int
    public let args: [String: JSONValue]

    public init(
        v: Int = 1,
        requestId: String,
        method: String,
        methodVersion: Int = 1,
        args: [String: JSONValue] = [:]
    ) {
        self.v = v
        self.requestId = requestId
        self.method = method
        self.methodVersion = methodVersion
        self.args = args
    }
}

public struct BridgeResponse: Codable, Sendable, Equatable {
    public let v: Int
    public let requestId: String
    public let ok: Bool
    public let result: JSONValue?
    public let error: SmushError?

    enum CodingKeys: String, CodingKey {
        case v
        case requestId
        case ok
        case result
        case error
    }

    public static func success(requestId: String, result: JSONValue = .null) -> BridgeResponse {
        BridgeResponse(v: 1, requestId: requestId, ok: true, result: result, error: nil)
    }

    public static func failure(requestId: String, error: SmushError) -> BridgeResponse {
        BridgeResponse(v: 1, requestId: requestId, ok: false, result: nil, error: error)
    }

    private init(v: Int, requestId: String, ok: Bool, result: JSONValue?, error: SmushError?) {
        self.v = v
        self.requestId = requestId
        self.ok = ok
        self.result = result
        self.error = error
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let v = try c.decode(Int.self, forKey: .v)
        let requestId = try c.decode(String.self, forKey: .requestId)
        let ok = try c.decode(Bool.self, forKey: .ok)
        if ok {
            let res = try c.decodeIfPresent(JSONValue.self, forKey: .result) ?? .null
            self.init(v: v, requestId: requestId, ok: true, result: res, error: nil)
        } else {
            let err = try c.decode(SmushError.self, forKey: .error)
            self.init(v: v, requestId: requestId, ok: false, result: nil, error: err)
        }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(v, forKey: .v)
        try c.encode(requestId, forKey: .requestId)
        try c.encode(ok, forKey: .ok)
        if ok {
            try c.encode(result ?? .null, forKey: .result)
        } else {
            try c.encode(error, forKey: .error)
        }
    }
}

// MARK: - Release Manifest & SignedRelease (manifest.v1.json, signed-release.v1.json)

public struct ReleaseAsset: Codable, Sendable, Equatable {
    public let path: String
    public let hash: String
    public let bytes: Int64

    public init(path: String, hash: String, bytes: Int64) {
        self.path = path
        self.hash = hash
        self.bytes = bytes
    }
}

public struct ReleaseBackend: Codable, Sendable, Equatable {
    public let kind: String
    public let object: String?
    public let image: String?

    public init(kind: String, object: String? = nil, image: String? = nil) {
        self.kind = kind
        self.object = object
        self.image = image
    }
}

public struct ReleaseManifest: Codable, Sendable, Equatable {
    public let schemaVersion: Int
    public let appId: String
    public let appUuid: String
    public let displayName: String?
    public let generation: Int
    public let parentGeneration: Int?
    public let runtimeRange: String
    public let sdkVersion: String
    public let uiProtocolVersion: Int
    public let targets: [String]
    public let entryKind: String
    public let entryObject: String
    public let entryBytes: Int64
    public let assets: [ReleaseAsset]
    public let requestedCapabilities: [String]
    public let storageSchemaVersion: Int
    public let configSchema: JSONValue?
    public let backend: ReleaseBackend?
    public let sourceObject: String?
    public let createdAt: String

    public init(
        schemaVersion: Int = 1,
        appId: String,
        appUuid: String,
        displayName: String? = nil,
        generation: Int,
        parentGeneration: Int? = nil,
        runtimeRange: String,
        sdkVersion: String,
        uiProtocolVersion: Int = 1,
        targets: [String],
        entryKind: String,
        entryObject: String,
        entryBytes: Int64,
        assets: [ReleaseAsset] = [],
        requestedCapabilities: [String] = [],
        storageSchemaVersion: Int = 0,
        configSchema: JSONValue? = nil,
        backend: ReleaseBackend? = nil,
        sourceObject: String? = nil,
        createdAt: String
    ) {
        self.schemaVersion = schemaVersion
        self.appId = appId
        self.appUuid = appUuid
        self.displayName = displayName
        self.generation = generation
        self.parentGeneration = parentGeneration
        self.runtimeRange = runtimeRange
        self.sdkVersion = sdkVersion
        self.uiProtocolVersion = uiProtocolVersion
        self.targets = targets
        self.entryKind = entryKind
        self.entryObject = entryObject
        self.entryBytes = entryBytes
        self.assets = assets
        self.requestedCapabilities = requestedCapabilities
        self.storageSchemaVersion = storageSchemaVersion
        self.configSchema = configSchema
        self.backend = backend
        self.sourceObject = sourceObject
        self.createdAt = createdAt
    }
}

public struct SignedRelease: Codable, Sendable, Equatable {
    public let manifest: String
    public let signature: String
    public let keyId: String
    public let alg: String

    public init(manifest: String, signature: String, keyId: String, alg: String = "Ed25519") {
        self.manifest = manifest
        self.signature = signature
        self.keyId = keyId
        self.alg = alg
    }
}

public struct TrustKey: Codable, Sendable, Equatable {
    public let keyId: String
    public let publicKey: String
    public let status: String

    public init(keyId: String, publicKey: String, status: String = "active") {
        self.keyId = keyId
        self.publicKey = publicKey
        self.status = status
    }
}

public struct RotationPayload: Codable, Sendable, Equatable {
    public let type: String
    public let newKeyId: String
    public let newPublicKey: String
    public let previousKeyId: String
    public let notBefore: String

    public init(
        type: String = "smush.key-rotation",
        newKeyId: String,
        newPublicKey: String,
        previousKeyId: String,
        notBefore: String
    ) {
        self.type = type
        self.newKeyId = newKeyId
        self.newPublicKey = newPublicKey
        self.previousKeyId = previousKeyId
        self.notBefore = notBefore
    }
}

public struct RotationStatement: Codable, Sendable, Equatable {
    public let statementBytes: Data
    public let signature: String

    enum CodingKeys: String, CodingKey {
        case statement
        case signature
    }

    public init(statementBytes: Data, signature: String) {
        self.statementBytes = statementBytes
        self.signature = signature
    }

    public init(statement: String, signature: String) {
        self.statementBytes = Data(statement.utf8)
        self.signature = signature
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.signature = try c.decode(String.self, forKey: .signature)
        if let rawString = try? c.decode(String.self, forKey: .statement) {
            self.statementBytes = Data(rawString.utf8)
        } else {
            let value = try c.decode(JSONValue.self, forKey: .statement)
            let encoder = JSONEncoder()
            encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
            self.statementBytes = try encoder.encode(value)
        }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(String(decoding: statementBytes, as: UTF8.self), forKey: .statement)
        try c.encode(signature, forKey: .signature)
    }
}

// MARK: - Guest <-> Host Envelope (§6.1)

public enum LifecyclePhase: String, Codable, Sendable, Equatable {
    case start
    case resume
    case suspend
    case stop
}

public enum GuestMessage: Sendable, Equatable {
    case uiCommit(UiTree)
    case bridgeRequest(BridgeRequest)
    case log(level: String, message: String)
    case ready(entryKind: String)
    case fatal(message: String, stack: String?)

    private struct EnvelopeHeader: Decodable {
        let type: String
    }

    private struct LogEnvelope: Decodable {
        let level: String
        let message: String
    }

    private struct ReadyEnvelope: Decodable {
        let entryKind: String
    }

    private struct FatalEnvelope: Decodable {
        let message: String
        let stack: String?
    }

    private struct WrappedTreeEnvelope: Decodable {
        let tree: UiTree?
        let payload: UiTree?
    }

    private struct WrappedBridgeEnvelope: Decodable {
        let request: BridgeRequest?
        let payload: BridgeRequest?
    }

    public static func decode(from jsonString: String) throws -> GuestMessage {
        let data = Data(jsonString.utf8)
        let decoder = JSONDecoder()
        let header = try decoder.decode(EnvelopeHeader.self, from: data)
        switch header.type {
        case "ui.commit":
            if let tree = try? decoder.decode(UiTree.self, from: data) {
                return .uiCommit(tree)
            }
            if let wrapped = try? decoder.decode(WrappedTreeEnvelope.self, from: data),
               let tree = wrapped.tree ?? wrapped.payload {
                return .uiCommit(tree)
            }
            // Re-decode directly to surface the exact schema mismatch error.
            let tree = try decoder.decode(UiTree.self, from: data)
            return .uiCommit(tree)

        case "bridge.request":
            if let req = try? decoder.decode(BridgeRequest.self, from: data) {
                return .bridgeRequest(req)
            }
            if let wrapped = try? decoder.decode(WrappedBridgeEnvelope.self, from: data),
               let req = wrapped.request ?? wrapped.payload {
                return .bridgeRequest(req)
            }
            let req = try decoder.decode(BridgeRequest.self, from: data)
            return .bridgeRequest(req)

        case "log":
            let log = try decoder.decode(LogEnvelope.self, from: data)
            return .log(level: log.level, message: log.message)

        case "ready":
            let ready = try decoder.decode(ReadyEnvelope.self, from: data)
            return .ready(entryKind: ready.entryKind)

        case "fatal":
            let fatal = try decoder.decode(FatalEnvelope.self, from: data)
            return .fatal(message: fatal.message, stack: fatal.stack)

        default:
            throw SmushError(
                code: .INVALID_ARGUMENT,
                message: "Unknown guest message type: \(header.type)"
            )
        }
    }
}

public enum HostMessage {
    private struct UiEventEnvelope: Encodable {
        let type = "ui.event"
        let instanceId: String
        let revision: Int
        let nodeId: String
        let eventType: UiEventType
        let handlerId: String
        let payload: UiEventPayload?
        // ARCHITECTURE §6.1 / protocol/fixtures/README.md: the event object is nested under `event` (what @smush/runtime
        // reads). The flat fields stay for hand-written guests, the same dual shape the browser preview host sends.
        let event: UiEvent
    }

    private struct BridgeResponseBody: Encodable {
        let v: Int
        let requestId: String
        let ok: Bool
        let result: JSONValue?
        let error: SmushError?

        func encode(to encoder: Encoder) throws {
            var c = encoder.container(keyedBy: CodingKeys.self)
            try c.encode(v, forKey: .v)
            try c.encode(requestId, forKey: .requestId)
            try c.encode(ok, forKey: .ok)
            if ok {
                try c.encode(result ?? .null, forKey: .result)
            } else {
                try c.encode(error, forKey: .error)
            }
        }

        enum CodingKeys: String, CodingKey {
            case v, requestId, ok, result, error
        }
    }

    private struct BridgeResponseEnvelope: Encodable {
        let type = "bridge.response"
        let v: Int
        let requestId: String
        let ok: Bool
        let result: JSONValue?
        let error: SmushError?

        func encode(to encoder: Encoder) throws {
            var c = encoder.container(keyedBy: CodingKeys.self)
            try c.encode(type, forKey: .type)
            try c.encode(v, forKey: .v)
            try c.encode(requestId, forKey: .requestId)
            try c.encode(ok, forKey: .ok)
            if ok {
                try c.encode(result ?? .null, forKey: .result)
            } else {
                try c.encode(error, forKey: .error)
            }
            // Nested `response` is the contract @smush/runtime reads; flat fields stay for hand-written guests.
            try c.encode(BridgeResponseBody(v: v, requestId: requestId, ok: ok, result: result, error: error), forKey: .response)
        }

        enum CodingKeys: String, CodingKey {
            case type, v, requestId, ok, result, error, response
        }
    }

    private struct LifecycleEnvelope: Encodable {
        let type = "lifecycle"
        let phase: LifecyclePhase
    }

    public static func encodeUiEvent(_ event: UiEvent) throws -> String {
        let env = UiEventEnvelope(
            instanceId: event.instanceId,
            revision: event.revision,
            nodeId: event.nodeId,
            eventType: event.eventType,
            handlerId: event.handlerId,
            payload: event.payload,
            event: event
        )
        let data = try JSONEncoder().encode(env)
        return String(decoding: data, as: UTF8.self)
    }

    public static func encodeBridgeResponse(_ response: BridgeResponse) throws -> String {
        let env = BridgeResponseEnvelope(
            v: response.v,
            requestId: response.requestId,
            ok: response.ok,
            result: response.result,
            error: response.error
        )
        let data = try JSONEncoder().encode(env)
        return String(decoding: data, as: UTF8.self)
    }

    public static func encodeLifecycle(_ phase: LifecyclePhase) throws -> String {
        let data = try JSONEncoder().encode(LifecycleEnvelope(phase: phase))
        return String(decoding: data, as: UTF8.self)
    }
}
