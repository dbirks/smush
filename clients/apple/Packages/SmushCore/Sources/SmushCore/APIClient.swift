import CryptoKit
import Foundation
import Security

// MARK: - Pairing DTOs (go-pairing-devices)

public struct ServerInfoResponse: Codable, Sendable, Equatable {
    public let protocolVersion: Int?
    public let serverId: String?
    public let version: String?
}

public struct EnrollmentStartRequest: Codable, Sendable, Equatable {
    public let publicJwk: ECJWK
    public let label: String
    public let platform: String
    public let runtimeVersion: String
    public let nonce: String
}

public struct EnrollmentStartResponse: Codable, Sendable, Equatable {
    public let enrollmentId: String
    public let deviceCode: String
    public let userPhrase: String
    public let expiresAt: String
    public let interval: Int
    public let serverId: String?
    public let verificationHint: String?

    enum CodingKeys: String, CodingKey {
        case enrollmentId
        case deviceCode
        case userPhrase
        case expiresAt
        case interval
        case pollIntervalSeconds
        case serverId
        case verificationHint
    }

    public init(
        enrollmentId: String,
        deviceCode: String,
        userPhrase: String,
        expiresAt: String,
        interval: Int = 5,
        serverId: String? = nil,
        verificationHint: String? = nil
    ) {
        self.enrollmentId = enrollmentId
        self.deviceCode = deviceCode
        self.userPhrase = userPhrase
        self.expiresAt = expiresAt
        self.interval = interval
        self.serverId = serverId
        self.verificationHint = verificationHint
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.enrollmentId = try c.decode(String.self, forKey: .enrollmentId)
        self.deviceCode = try c.decode(String.self, forKey: .deviceCode)
        self.userPhrase = try c.decode(String.self, forKey: .userPhrase)
        self.expiresAt = try c.decode(String.self, forKey: .expiresAt)
        if let iv = try c.decodeIfPresent(Int.self, forKey: .interval) {
            self.interval = iv
        } else if let legacy = try c.decodeIfPresent(Int.self, forKey: .pollIntervalSeconds) {
            self.interval = legacy
        } else {
            self.interval = 5
        }
        self.serverId = try c.decodeIfPresent(String.self, forKey: .serverId)
        self.verificationHint = try c.decodeIfPresent(String.self, forKey: .verificationHint)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(enrollmentId, forKey: .enrollmentId)
        try c.encode(deviceCode, forKey: .deviceCode)
        try c.encode(userPhrase, forKey: .userPhrase)
        try c.encode(expiresAt, forKey: .expiresAt)
        try c.encode(interval, forKey: .interval)
        try c.encodeIfPresent(serverId, forKey: .serverId)
        try c.encodeIfPresent(verificationHint, forKey: .verificationHint)
    }
}

public struct EnrollmentPollRequest: Codable, Sendable, Equatable {
    public let deviceCode: String
}

public struct EnrollmentApprovedResponse: Codable, Sendable, Equatable {
    public let deviceId: String
    public let accessToken: String
    public let refreshToken: String
    public let tokenType: String?
    public let expiresIn: Int?
    public let trustRoot: [TrustKey]
    public let serverId: String?

    enum CodingKeys: String, CodingKey {
        case deviceId
        case accessToken
        case refreshToken
        case tokenType
        case expiresIn
        case trustRoot
        case trustKeys
        case serverId
    }

    public init(
        deviceId: String,
        accessToken: String,
        refreshToken: String,
        tokenType: String? = "DPoP",
        expiresIn: Int? = 900,
        trustRoot: [TrustKey] = [],
        serverId: String? = nil
    ) {
        self.deviceId = deviceId
        self.accessToken = accessToken
        self.refreshToken = refreshToken
        self.tokenType = tokenType
        self.expiresIn = expiresIn
        self.trustRoot = trustRoot
        self.serverId = serverId
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.deviceId = try c.decode(String.self, forKey: .deviceId)
        self.accessToken = try c.decode(String.self, forKey: .accessToken)
        self.refreshToken = try c.decode(String.self, forKey: .refreshToken)
        self.tokenType = try c.decodeIfPresent(String.self, forKey: .tokenType)
        self.expiresIn = try c.decodeIfPresent(Int.self, forKey: .expiresIn)
        self.serverId = try c.decodeIfPresent(String.self, forKey: .serverId)

        if let keys = try? c.decodeIfPresent([TrustKey].self, forKey: .trustRoot) {
            self.trustRoot = keys
        } else if let single = try? c.decodeIfPresent(TrustKey.self, forKey: .trustRoot) {
            self.trustRoot = [single]
        } else if let legacy = try? c.decodeIfPresent([TrustKey].self, forKey: .trustKeys) {
            self.trustRoot = legacy
        } else {
            self.trustRoot = []
        }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(deviceId, forKey: .deviceId)
        try c.encode(accessToken, forKey: .accessToken)
        try c.encode(refreshToken, forKey: .refreshToken)
        try c.encodeIfPresent(tokenType, forKey: .tokenType)
        try c.encodeIfPresent(expiresIn, forKey: .expiresIn)
        try c.encode(trustRoot, forKey: .trustRoot)
        try c.encodeIfPresent(serverId, forKey: .serverId)
    }
}

public enum EnrollmentPollResult: Sendable, Equatable {
    case pending
    case slowDown
    case denied(String?)
    case expired(String?)
    case approved(EnrollmentApprovedResponse)
}

public struct TokenRefreshRequest: Codable, Sendable, Equatable {
    public let refreshToken: String
}

public struct TokenRefreshResponse: Codable, Sendable, Equatable {
    public let accessToken: String
    public let refreshToken: String
    public let tokenType: String?
    public let expiresIn: Int?

    public init(
        accessToken: String,
        refreshToken: String,
        tokenType: String? = "DPoP",
        expiresIn: Int? = 900
    ) {
        self.accessToken = accessToken
        self.refreshToken = refreshToken
        self.tokenType = tokenType
        self.expiresIn = expiresIn
    }
}

// MARK: - Device Sync & Ack DTOs (go-registry-deploy)

public struct DeviceSyncDeployment: Codable, Sendable, Equatable {
    public let sequence: Int
    public let desiredGeneration: Int
    public let isRollback: Bool
    public let status: String?

    public init(sequence: Int, desiredGeneration: Int, isRollback: Bool = false, status: String? = nil) {
        self.sequence = sequence
        self.desiredGeneration = desiredGeneration
        self.isRollback = isRollback
        self.status = status
    }
}

public struct DeviceSyncObject: Codable, Sendable, Equatable {
    public let hash: String
    public let bytes: Int64
    public let kind: String

    public init(hash: String, bytes: Int64, kind: String) {
        self.hash = hash
        self.bytes = bytes
        self.kind = kind
    }
}

public struct DeviceAppConfig: Codable, Sendable, Equatable {
    public let version: Int
    public let values: [String: JSONValue]
    public let aliases: [String: String]

    public init(version: Int, values: [String: JSONValue], aliases: [String: String]) {
        self.version = version
        self.values = values
        self.aliases = aliases
    }
}

public struct DeviceSyncApp: Codable, Sendable, Equatable {
    public let appUuid: String
    public let appId: String
    public let name: String
    public let isLauncher: Bool
    public let deployment: DeviceSyncDeployment
    public let release: SignedRelease?
    public let objects: [DeviceSyncObject]
    public let config: DeviceAppConfig?

    public init(
        appUuid: String,
        appId: String,
        name: String,
        isLauncher: Bool = false,
        deployment: DeviceSyncDeployment,
        release: SignedRelease?,
        objects: [DeviceSyncObject] = [],
        config: DeviceAppConfig? = nil
    ) {
        self.appUuid = appUuid
        self.appId = appId
        self.name = name
        self.isLauncher = isLauncher
        self.deployment = deployment
        self.release = release
        self.objects = objects
        self.config = config
    }

    enum CodingKeys: String, CodingKey {
        case appUuid, appId, name, isLauncher, deployment, release, objects, config
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        appUuid = try c.decode(String.self, forKey: .appUuid)
        appId = try c.decode(String.self, forKey: .appId)
        name = try c.decode(String.self, forKey: .name)
        isLauncher = try c.decode(Bool.self, forKey: .isLauncher)
        deployment = try c.decode(DeviceSyncDeployment.self, forKey: .deployment)
        release = try c.decodeIfPresent(SignedRelease.self, forKey: .release)
        objects = try c.decode([DeviceSyncObject].self, forKey: .objects)
        config = try? c.decode(DeviceAppConfig.self, forKey: .config)
    }
}

public struct DeviceSyncResponse: Codable, Sendable, Equatable {
    public let protocolVersion: Int
    public let serverId: String
    public let serverTime: String
    public let trustRoot: [TrustKey]
    public let rotations: [RotationStatement]
    public let apps: [DeviceSyncApp]
    public let grants: [JSONValue]
    public let configVersion: Int

    enum CodingKeys: String, CodingKey {
        case protocolVersion = "protocol"
        case serverId
        case serverTime
        case trustRoot
        case trustRotations
        case rotations
        case rotationStatements
        case apps
        case grants
        case configVersion
    }

    public init(
        protocolVersion: Int = 1,
        serverId: String,
        serverTime: String,
        trustRoot: [TrustKey],
        apps: [DeviceSyncApp],
        grants: [JSONValue] = [],
        configVersion: Int = 0,
        rotations: [RotationStatement] = []
    ) {
        self.protocolVersion = protocolVersion
        self.serverId = serverId
        self.serverTime = serverTime
        self.trustRoot = trustRoot
        self.rotations = rotations
        self.apps = apps
        self.grants = grants
        self.configVersion = configVersion
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.protocolVersion = try c.decode(Int.self, forKey: .protocolVersion)
        self.serverId = try c.decode(String.self, forKey: .serverId)
        self.serverTime = try c.decode(String.self, forKey: .serverTime)
        self.trustRoot = try c.decodeIfPresent([TrustKey].self, forKey: .trustRoot) ?? []
        if let r = try c.decodeIfPresent([RotationStatement].self, forKey: .trustRotations) {
            self.rotations = r
        } else if let r = try c.decodeIfPresent([RotationStatement].self, forKey: .rotations) {
            self.rotations = r
        } else if let r = try c.decodeIfPresent([RotationStatement].self, forKey: .rotationStatements) {
            self.rotations = r
        } else {
            self.rotations = []
        }
        self.apps = try c.decodeIfPresent([DeviceSyncApp].self, forKey: .apps) ?? []
        self.grants = try c.decodeIfPresent([JSONValue].self, forKey: .grants) ?? []
        self.configVersion = try c.decodeIfPresent(Int.self, forKey: .configVersion) ?? 0
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(protocolVersion, forKey: .protocolVersion)
        try c.encode(serverId, forKey: .serverId)
        try c.encode(serverTime, forKey: .serverTime)
        try c.encode(trustRoot, forKey: .trustRoot)
        if !rotations.isEmpty {
            try c.encode(rotations, forKey: .trustRotations)
        }
        try c.encode(apps, forKey: .apps)
        try c.encode(grants, forKey: .grants)
        try c.encode(configVersion, forKey: .configVersion)
    }
}

public enum DeviceAckStatus: String, Codable, Sendable, Equatable, CaseIterable {
    case queued
    case downloading
    case activating
    case healthy
    case failed
    case blocked
    case rolledBack = "rolled_back"
}

public struct DeviceAckRequest: Codable, Sendable, Equatable {
    public let appUuid: String
    public let sequence: Int
    public let status: DeviceAckStatus
    public let observedGeneration: Int?
    public let detail: String?

    public init(
        appUuid: String,
        sequence: Int,
        status: DeviceAckStatus,
        observedGeneration: Int? = nil,
        detail: String? = nil
    ) {
        self.appUuid = appUuid
        self.sequence = sequence
        self.status = status
        self.observedGeneration = observedGeneration
        self.detail = detail
    }
}

// MARK: - Device Debug Session DTOs (internal/debugsess)

public struct DebugCommandEnvelope: Codable, Sendable, Equatable {
    public let id: String
    public let sessionId: String
    public let kind: String
    public let args: [String: JSONValue]
    public let appId: String?

    enum CodingKeys: String, CodingKey {
        case id
        case sessionId
        case kind
        case args
        case appId
    }

    public init(
        id: String,
        sessionId: String,
        kind: String,
        args: [String: JSONValue] = [:],
        appId: String? = nil
    ) {
        self.id = id
        self.sessionId = sessionId
        self.kind = kind
        self.args = args
        self.appId = appId
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.id = try c.decode(String.self, forKey: .id)
        self.sessionId = try c.decode(String.self, forKey: .sessionId)
        self.kind = try c.decode(String.self, forKey: .kind)
        if c.contains(.args), (try? c.decodeNil(forKey: .args)) == false {
            self.args = try c.decode([String: JSONValue].self, forKey: .args)
        } else {
            self.args = [:]
        }
        self.appId = try c.decodeIfPresent(String.self, forKey: .appId)
    }
}

public struct DebugCommandResultPayload: Codable, Sendable, Equatable {
    public let commandId: String
    public let ok: Bool
    public let result: JSONValue?
    public let error: SmushError?

    enum CodingKeys: String, CodingKey {
        case commandId
        case ok
        case result
        case error
    }

    public static func success(commandId: String, result: JSONValue = .object([:])) -> DebugCommandResultPayload {
        DebugCommandResultPayload(commandId: commandId, ok: true, result: result, error: nil)
    }

    public static func failure(commandId: String, error: SmushError) -> DebugCommandResultPayload {
        DebugCommandResultPayload(commandId: commandId, ok: false, result: nil, error: error)
    }

    private init(commandId: String, ok: Bool, result: JSONValue?, error: SmushError?) {
        self.commandId = commandId
        self.ok = ok
        self.result = result
        self.error = error
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let commandId = try c.decode(String.self, forKey: .commandId)
        let ok = try c.decode(Bool.self, forKey: .ok)
        if ok {
            let res = try c.decodeIfPresent(JSONValue.self, forKey: .result) ?? .null
            self.init(commandId: commandId, ok: true, result: res, error: nil)
        } else {
            let err = try c.decode(SmushError.self, forKey: .error)
            self.init(commandId: commandId, ok: false, result: nil, error: err)
        }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(commandId, forKey: .commandId)
        try c.encode(ok, forKey: .ok)
        if ok {
            try c.encode(result ?? .null, forKey: .result)
        } else {
            try c.encode(error, forKey: .error)
        }
    }
}

public struct DebugResultAcceptedResponse: Codable, Sendable, Equatable {
    public let accepted: Bool

    public init(accepted: Bool) {
        self.accepted = accepted
    }
}

// MARK: - Errors, TLS SPKI Pinning & Redirect Guard

public enum APIClientError: Error, LocalizedError, Sendable, Equatable {
    case invalidBaseURL
    case insecureBaseURL(String)
    case untrustedServerCertificate(String)
    case clockSkewTooLarge(offsetSeconds: Int)
    case httpError(statusCode: Int, problem: SmushError?)
    case responseTooLarge
    case objectHashMismatch
    case unauthenticated(String)

    public var errorDescription: String? {
        switch self {
        case .invalidBaseURL:
            return "Invalid server URL"
        case .insecureBaseURL(let msg):
            return msg
        case .untrustedServerCertificate(let msg):
            return msg
        case .clockSkewTooLarge(let offsetSeconds):
            return "Server clock differs by \(offsetSeconds)s (exceeds maximum 300s skew)"
        case .httpError(let statusCode, let problem):
            if let problem {
                return "HTTP \(statusCode) [\(problem.code.rawValue)]: \(problem.message)"
            }
            return "HTTP \(statusCode)"
        case .responseTooLarge:
            return "Response exceeded maximum allowed byte size"
        case .objectHashMismatch:
            return "Downloaded object failed SHA-256 verification"
        case .unauthenticated(let msg):
            return msg
        }
    }

    public var isUnauthenticated: Bool {
        switch self {
        case .unauthenticated:
            return true
        case .httpError(let statusCode, let problem):
            return statusCode == 401 || problem?.code == .UNAUTHENTICATED
        default:
            return false
        }
    }
}

public enum ServerTrustEvaluationResult: Sendable, Equatable {
    case allow(observedPin: String)
    case performDefaultHandling
    case reject(String)
}

public enum CertificateSPKI {
    /// Extracts the SHA-256 of the X.509 SubjectPublicKeyInfo from a `SecCertificate`,
    /// formatted as `sha256:<base64>`.
    public static func pin(for certificate: SecCertificate) -> String? {
        guard let digest = digest(for: certificate) else { return nil }
        return formatPin(digest: digest)
    }

    public static func digest(for certificate: SecCertificate) -> Data? {
        let certDER = SecCertificateCopyData(certificate) as Data
        guard let spkiDER = extractSPKIDER(fromCertificateDER: certDER) else {
            return nil
        }
        return Data(SHA256.hash(data: spkiDER))
    }

    public static func formatPin(digest: Data) -> String {
        "sha256:" + digest.base64EncodedString()
    }

    public static func digest(fromPin pin: String) -> Data? {
        let trimmed = pin.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        let value: String
        if trimmed.lowercased().hasPrefix("sha256:") {
            value = String(trimmed.dropFirst("sha256:".count)).trimmingCharacters(in: .whitespacesAndNewlines)
        } else {
            value = trimmed
        }
        if value.count == 64, let hexData = decodeHex(value), hexData.count == 32 {
            return hexData
        }
        if let b64Data = Data(base64Encoded: value), b64Data.count == 32 {
            return b64Data
        }
        if let b64URLData = Data(base64URLEncoded: value), b64URLData.count == 32 {
            return b64URLData
        }
        return nil
    }

    /// Extracts the raw DER SubjectPublicKeyInfo TLV from a DER-encoded X.509 Certificate.
    static func extractSPKIDER(fromCertificateDER data: Data) -> Data? {
        let bytes = [UInt8](data)
        guard let certTLV = readTLV(in: bytes, at: 0), certTLV.tag == 0x30 else {
            return nil
        }
        guard let tbsTLV = readTLV(in: bytes, at: certTLV.contentRange.lowerBound), tbsTLV.tag == 0x30 else {
            return nil
        }

        var cursor = tbsTLV.contentRange.lowerBound
        let tbsEnd = tbsTLV.contentRange.upperBound

        // Optional explicit version [0] (tag 0xA0)
        if cursor < tbsEnd, let first = readTLV(in: bytes, at: cursor), first.tag == 0xA0 {
            cursor = first.totalRange.upperBound
        }

        // Skip serialNumber, signature, issuer, validity, subject (5 fields).
        for _ in 0..<5 {
            guard cursor < tbsEnd, let element = readTLV(in: bytes, at: cursor) else {
                return nil
            }
            cursor = element.totalRange.upperBound
        }

        // 6th element is SubjectPublicKeyInfo (SEQUENCE 0x30).
        guard cursor < tbsEnd,
              let spki = readTLV(in: bytes, at: cursor),
              spki.tag == 0x30,
              spki.totalRange.upperBound <= tbsEnd else {
            return nil
        }
        return data.subdata(in: spki.totalRange)
    }

    private struct DER_TLV {
        let tag: UInt8
        let totalRange: Range<Int>
        let contentRange: Range<Int>
    }

    private static func readTLV(in bytes: [UInt8], at offset: Int) -> DER_TLV? {
        guard offset >= 0, offset < bytes.count else { return nil }
        let tag = bytes[offset]
        var idx = offset + 1
        guard idx < bytes.count else { return nil }

        let lenByte = bytes[idx]
        idx += 1
        let length: Int
        if lenByte & 0x80 == 0 {
            length = Int(lenByte)
        } else {
            let numBytes = Int(lenByte & 0x7F)
            guard numBytes >= 1, numBytes <= 4, numBytes <= bytes.count - idx else {
                return nil
            }
            var acc = 0
            for _ in 0..<numBytes {
                acc = (acc << 8) | Int(bytes[idx])
                idx += 1
            }
            length = acc
        }
        guard length >= 0, length <= bytes.count - idx else { return nil }
        return DER_TLV(
            tag: tag,
            totalRange: offset..<(idx + length),
            contentRange: idx..<(idx + length)
        )
    }

    private static func decodeHex(_ hex: String) -> Data? {
        let chars = Array(hex)
        guard chars.count % 2 == 0 else { return nil }
        var out = Data()
        out.reserveCapacity(chars.count / 2)
        var i = 0
        while i < chars.count {
            let pair = String(chars[i..<(i + 2)])
            guard let byte = UInt8(pair, radix: 16) else { return nil }
            out.append(byte)
            i += 2
        }
        return out
    }
}

private final class APIClientState: @unchecked Sendable {
    static let maxClockSkewSeconds: TimeInterval = 300

    private let lock = NSLock()
    private let platformTrustEvaluator: @Sendable (SecTrust) -> String?
    private var pinnedDigests: [String: Data] = [:]
    private var bootstrapOrigins: Set<String> = []
    private var lastTrustErrors: [String: String] = [:]
    private var clockOffsetSeconds: TimeInterval = 0
    private var latestNonces: [String: String] = [:]

    init(platformTrustEvaluator: @escaping @Sendable (SecTrust) -> String?) {
        self.platformTrustEvaluator = platformTrustEvaluator
    }

    func originKey(for url: URL) -> String? {
        guard let comps = URLComponents(url: url, resolvingAgainstBaseURL: false),
              let scheme = comps.scheme?.lowercased(),
              scheme == "https",
              let host = comps.host?.lowercased(),
              !host.isEmpty else {
            return nil
        }
        let port = comps.port ?? 443
        return "https://\(host):\(port)"
    }

    func originKey(host: String, port: Int) -> String {
        let effectivePort = port > 0 ? port : 443
        return "https://\(host.lowercased()):\(effectivePort)"
    }

    func pinServerSPKI(_ pin: String, for baseURL: URL) throws {
        guard let origin = originKey(for: baseURL) else {
            throw APIClientError.invalidBaseURL
        }
        guard let digest = CertificateSPKI.digest(fromPin: pin) else {
            throw APIClientError.untrustedServerCertificate("Invalid SPKI SHA-256 pin format")
        }
        lock.lock()
        pinnedDigests[origin] = digest
        bootstrapOrigins.remove(origin)
        lastTrustErrors.removeValue(forKey: origin)
        lock.unlock()
    }

    func clearPinnedServerSPKI(for baseURL: URL?) {
        lock.lock()
        if let baseURL, let origin = originKey(for: baseURL) {
            pinnedDigests.removeValue(forKey: origin)
            bootstrapOrigins.remove(origin)
            lastTrustErrors.removeValue(forKey: origin)
        } else if baseURL == nil {
            pinnedDigests.removeAll()
            bootstrapOrigins.removeAll()
            lastTrustErrors.removeAll()
        }
        lock.unlock()
    }

    func pinnedServerSPKI(for baseURL: URL) -> String? {
        guard let origin = originKey(for: baseURL) else { return nil }
        lock.lock()
        let digest = pinnedDigests[origin]
        lock.unlock()
        return digest.map(CertificateSPKI.formatPin(digest:))
    }

    func beginPairingBootstrap(for baseURL: URL, expectedPin: String?) throws {
        guard let origin = originKey(for: baseURL) else {
            throw APIClientError.invalidBaseURL
        }
        if let expectedPin, !expectedPin.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            try pinServerSPKI(expectedPin, for: baseURL)
            return
        }
        lock.lock()
        pinnedDigests.removeValue(forKey: origin)
        bootstrapOrigins.insert(origin)
        lastTrustErrors.removeValue(forKey: origin)
        lock.unlock()
    }

    func clearTrustError(for url: URL) {
        guard let origin = originKey(for: url) else { return }
        lock.lock()
        lastTrustErrors.removeValue(forKey: origin)
        lock.unlock()
    }

    func takeTrustError(for url: URL) -> String? {
        guard let origin = originKey(for: url) else { return nil }
        lock.lock()
        let err = lastTrustErrors.removeValue(forKey: origin)
        lock.unlock()
        return err
    }

    func evaluateServerTrust(_ trust: SecTrust, host: String, port: Int) -> ServerTrustEvaluationResult {
        let origin = originKey(host: host, port: port)
        let chain = (SecTrustCopyCertificateChain(trust) as? [SecCertificate]) ?? []
        guard let leaf = chain.first,
              let actualDigest = CertificateSPKI.digest(for: leaf) else {
            let msg = "Unable to extract server certificate SPKI for \(host)"
            lock.lock()
            lastTrustErrors[origin] = msg
            lock.unlock()
            return .reject(msg)
        }

        let actualPin = CertificateSPKI.formatPin(digest: actualDigest)

        lock.lock()
        if let expectedDigest = pinnedDigests[origin] {
            if expectedDigest == actualDigest {
                lastTrustErrors.removeValue(forKey: origin)
                lock.unlock()
                return .allow(observedPin: actualPin)
            } else {
                let expectedPin = CertificateSPKI.formatPin(digest: expectedDigest)
                let msg = "Server certificate SPKI mismatch for \(host): expected \(expectedPin), got \(actualPin)"
                lastTrustErrors[origin] = msg
                lock.unlock()
                return .reject(msg)
            }
        }

        let isBootstrapping = bootstrapOrigins.remove(origin) != nil
        lock.unlock()

        if isBootstrapping {
            if let trustFailure = platformTrustEvaluator(trust) {
                let msg = "Server certificate failed platform trust evaluation for \(host): \(trustFailure)"
                lock.lock()
                lastTrustErrors[origin] = msg
                lock.unlock()
                return .reject(msg)
            }
            lock.lock()
            pinnedDigests[origin] = actualDigest
            lastTrustErrors.removeValue(forKey: origin)
            lock.unlock()
            return .allow(observedPin: actualPin)
        }

        return .performDefaultHandling
    }

    func dpopContext(for url: URL) -> (clockOffset: TimeInterval, nonce: String?) {
        let origin = originKey(for: url)
        lock.lock()
        let offset = clockOffsetSeconds
        let nonce = origin.flatMap { latestNonces[$0] }
        lock.unlock()
        return (offset, nonce)
    }

    func currentOffset() -> TimeInterval {
        lock.lock()
        let offset = clockOffsetSeconds
        lock.unlock()
        return offset
    }

    func setNonce(_ nonce: String, for url: URL) {
        guard let origin = originKey(for: url), !nonce.isEmpty else { return }
        lock.lock()
        latestNonces[origin] = nonce
        lock.unlock()
    }

    func updateClockOffset(serverDate: Date, localNow: Date) throws -> Bool {
        let offset = serverDate.timeIntervalSince(localNow)
        guard abs(offset) <= Self.maxClockSkewSeconds else {
            throw APIClientError.clockSkewTooLarge(offsetSeconds: Int(offset.rounded()))
        }
        lock.lock()
        let previous = clockOffsetSeconds
        clockOffsetSeconds = offset
        lock.unlock()
        return abs(offset - previous) > 15
    }
}

/// Blocks cross-origin/non-HTTPS redirects and enforces pinned server SPKI SHA-256 certificates (A-02, NATIVE-002).
private final class APIClientDelegate: NSObject, URLSessionDelegate, URLSessionTaskDelegate, Sendable {
    private let state: APIClientState

    init(state: APIClientState) {
        self.state = state
    }

    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest,
        completionHandler: @escaping (URLRequest?) -> Void
    ) {
        guard let originalURL = task.originalRequest?.url,
              let targetURL = request.url,
              Self.isSameOrigin(originalURL, targetURL) else {
            completionHandler(nil)
            return
        }
        completionHandler(request)
    }

    func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        didReceive challenge: URLAuthenticationChallenge,
        completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void
    ) {
        handleChallenge(
            challenge,
            requestURL: task.currentRequest?.url ?? task.originalRequest?.url,
            completionHandler: completionHandler
        )
    }

    func urlSession(
        _ session: URLSession,
        didReceive challenge: URLAuthenticationChallenge,
        completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void
    ) {
        handleChallenge(challenge, requestURL: nil, completionHandler: completionHandler)
    }

    private func handleChallenge(
        _ challenge: URLAuthenticationChallenge,
        requestURL: URL?,
        completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void
    ) {
        guard challenge.protectionSpace.authenticationMethod == NSURLAuthenticationMethodServerTrust,
              let serverTrust = challenge.protectionSpace.serverTrust else {
            completionHandler(.performDefaultHandling, nil)
            return
        }

        let host = requestURL?.host ?? challenge.protectionSpace.host
        let port = requestURL?.port ?? (challenge.protectionSpace.port > 0 ? challenge.protectionSpace.port : 443)
        switch state.evaluateServerTrust(serverTrust, host: host, port: port) {
        case .allow:
            completionHandler(.useCredential, URLCredential(trust: serverTrust))
        case .performDefaultHandling:
            completionHandler(.performDefaultHandling, nil)
        case .reject:
            completionHandler(.cancelAuthenticationChallenge, nil)
        }
    }

    static func isSameOrigin(_ a: URL, _ b: URL) -> Bool {
        guard let ca = URLComponents(url: a, resolvingAgainstBaseURL: false),
              let cb = URLComponents(url: b, resolvingAgainstBaseURL: false),
              let sa = ca.scheme?.lowercased(),
              let sb = cb.scheme?.lowercased(),
              sa == "https",
              sb == "https",
              let ha = ca.host?.lowercased(),
              let hb = cb.host?.lowercased(),
              !ha.isEmpty, !hb.isEmpty else {
            return false
        }
        let pa = ca.port ?? 443
        let pb = cb.port ?? 443
        return ha == hb && pa == pb
    }
}

// MARK: - Serialized Token Refresh Coordinator

/// Serializes refresh-token rotation across concurrent requests so a rotated refresh token
/// is never replayed (which would revoke the token family on the server).
public actor TokenRefreshCoordinator {
    public init() {}

    public func executeWithRefresh<T: Sendable>(
        apiClient: APIClient,
        serverStore: ServerStore,
        key: DeviceKey,
        operation: @Sendable (_ baseURL: URL, _ accessToken: String) async throws -> T
    ) async throws -> T {
        guard var session = try await serverStore.load(),
              let baseURL = URL(string: session.serverURL),
              var accessToken = session.accessToken else {
            throw APIClientError.unauthenticated("Not paired with a server")
        }

        if let pin = session.serverSPKIPin, !pin.isEmpty {
            try apiClient.pinServerSPKI(pin, for: baseURL)
        }

        if let expiresAt = session.accessTokenExpiresAt,
           expiresAt <= Date().addingTimeInterval(30),
           session.refreshToken != nil {
            session = try await rotateSession(session, baseURL: baseURL, apiClient: apiClient, serverStore: serverStore, key: key)
            accessToken = session.accessToken ?? accessToken
        }

        do {
            return try await operation(baseURL, accessToken)
        } catch let err as APIClientError where err.isUnauthenticated {
            guard let latest = try await serverStore.load(),
                  let latestBase = URL(string: latest.serverURL) else {
                throw err
            }
            if let pin = latest.serverSPKIPin, !pin.isEmpty {
                try apiClient.pinServerSPKI(pin, for: latestBase)
            }
            // If another task already rotated while we were in flight, retry with the new token first.
            if let newerToken = latest.accessToken, newerToken != accessToken {
                return try await operation(latestBase, newerToken)
            }
            let refreshed = try await rotateSession(
                latest,
                baseURL: latestBase,
                apiClient: apiClient,
                serverStore: serverStore,
                key: key
            )
            guard let newAccess = refreshed.accessToken else {
                throw APIClientError.unauthenticated("Missing access token after refresh")
            }
            return try await operation(latestBase, newAccess)
        }
    }

    private func rotateSession(
        _ session: ServerSession,
        baseURL: URL,
        apiClient: APIClient,
        serverStore: ServerStore,
        key: DeviceKey
    ) async throws -> ServerSession {
        guard let refreshToken = session.refreshToken, !refreshToken.isEmpty else {
            throw APIClientError.unauthenticated("Session expired and no refresh token is available; re-pair device")
        }
        do {
            let rotated = try await apiClient.refreshTokens(baseURL: baseURL, key: key, refreshToken: refreshToken)
            var updated = session
            updated.accessToken = rotated.accessToken
            updated.refreshToken = rotated.refreshToken
            if let expiresIn = rotated.expiresIn {
                updated.accessTokenExpiresAt = Date().addingTimeInterval(TimeInterval(expiresIn))
            } else {
                updated.accessTokenExpiresAt = nil
            }
            try await serverStore.save(updated)
            return updated
        } catch let err as APIClientError where err.isUnauthenticated {
            var cleared = session
            cleared.accessToken = nil
            cleared.refreshToken = nil
            cleared.accessTokenExpiresAt = nil
            try await serverStore.save(cleared)
            throw APIClientError.unauthenticated("Device session revoked or expired; please re-pair")
        }
    }
}

// MARK: - APIClient

public final class APIClient: @unchecked Sendable {
    private let session: URLSession
    private let delegate: APIClientDelegate
    private let state: APIClientState
    private let nowProvider: @Sendable () -> Date

    public init(
        configuration: URLSessionConfiguration = .ephemeral,
        nowProvider: @escaping @Sendable () -> Date = { Date() },
        platformTrustEvaluator: @escaping @Sendable (SecTrust) -> String? = APIClient.defaultPlatformTrustEvaluator
    ) {
        let state = APIClientState(platformTrustEvaluator: platformTrustEvaluator)
        let delegate = APIClientDelegate(state: state)
        self.state = state
        self.delegate = delegate
        self.nowProvider = nowProvider
        self.session = URLSession(configuration: configuration, delegate: delegate, delegateQueue: nil)
    }

    public static func defaultPlatformTrustEvaluator(_ trust: SecTrust) -> String? {
        var cfError: CFError?
        guard SecTrustEvaluateWithError(trust, &cfError) else {
            return (cfError as Error?)?.localizedDescription ?? "Platform TLS certificate trust evaluation failed"
        }
        return nil
    }

    deinit {
        session.finishTasksAndInvalidate()
    }

    public var currentClockOffsetSeconds: TimeInterval {
        state.currentOffset()
    }

    public func pinServerSPKI(_ pin: String, for baseURL: URL) throws {
        try state.pinServerSPKI(pin, for: baseURL)
    }

    public func clearPinnedServerSPKI(for baseURL: URL? = nil) {
        state.clearPinnedServerSPKI(for: baseURL)
    }

    public func pinnedServerSPKI(for baseURL: URL) -> String? {
        state.pinnedServerSPKI(for: baseURL)
    }

    public func beginPairingBootstrap(for baseURL: URL, expectedPin: String? = nil) throws {
        _ = try endpointURL(baseURL: baseURL, path: "/api/v1/enrollments")
        try state.beginPairingBootstrap(for: baseURL, expectedPin: expectedPin)
    }

    public func evaluateServerTrust(_ trust: SecTrust, host: String, port: Int = 443) -> ServerTrustEvaluationResult {
        state.evaluateServerTrust(trust, host: host, port: port)
    }

    public func fetchServerInfo(baseURL: URL) async throws -> ServerInfoResponse {
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/info")
        let req = URLRequest(url: url)
        return try await sendJSON(req, decode: ServerInfoResponse.self)
    }

    public func startEnrollment(
        baseURL: URL,
        key: DeviceKey,
        label: String,
        platform: String,
        runtimeVersion: String = "1.0.0"
    ) async throws -> EnrollmentStartResponse {
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/enrollments")
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        let body = EnrollmentStartRequest(
            publicJwk: key.publicJWK,
            label: label,
            platform: platform,
            runtimeVersion: runtimeVersion,
            nonce: UUID().uuidString.lowercased()
        )
        req.httpBody = try JSONEncoder().encode(body)
        return try await sendJSON(req, decode: EnrollmentStartResponse.self)
    }

    public func pollEnrollment(
        baseURL: URL,
        key: DeviceKey,
        deviceCode: String
    ) async throws -> EnrollmentPollResult {
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/enrollments/poll")
        let encodedBody = try JSONEncoder().encode(EnrollmentPollRequest(deviceCode: deviceCode))
        let (data, http) = try await executeWithDPoP(
            method: "POST",
            url: url,
            key: key,
            accessToken: nil
        ) { proof in
            var req = URLRequest(url: url)
            req.httpMethod = "POST"
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.setValue(proof, forHTTPHeaderField: "DPoP")
            req.httpBody = encodedBody
            return req
        }

        if (200...299).contains(http.statusCode) {
            if let approved = try? JSONDecoder().decode(EnrollmentApprovedResponse.self, from: data),
               !approved.deviceId.isEmpty, !approved.accessToken.isEmpty {
                return .approved(approved)
            }
            struct LegacyPollEnvelope: Decodable { let state: String? }
            if let legacy = try? JSONDecoder().decode(LegacyPollEnvelope.self, from: data),
               let state = legacy.state {
                switch state {
                case "slow_down": return .slowDown
                case "denied": return .denied(nil)
                case "expired", "expired_token": return .expired(nil)
                default: return .pending
                }
            }
            let approved = try JSONDecoder().decode(EnrollmentApprovedResponse.self, from: data)
            return .approved(approved)
        }

        let problem = decodeProblem(from: data)
        if let problem {
            let detailState = problem.details?["state"]?.stringValue
            switch (problem.code, detailState) {
            case (.CONFLICT, "authorization_pending"):
                return .pending
            case (.CONFLICT, "slow_down"):
                return .slowDown
            case (.INVALID_ARGUMENT, "expired_token"):
                return .expired(problem.message)
            case (.DENIED, _):
                return .denied(problem.message)
            default:
                break
            }
        }
        throw APIClientError.httpError(statusCode: http.statusCode, problem: problem)
    }

    public func refreshTokens(
        baseURL: URL,
        key: DeviceKey,
        refreshToken: String
    ) async throws -> TokenRefreshResponse {
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/auth/refresh")
        let encodedBody = try JSONEncoder().encode(TokenRefreshRequest(refreshToken: refreshToken))
        let (data, http) = try await executeWithDPoP(
            method: "POST",
            url: url,
            key: key,
            accessToken: nil
        ) { proof in
            var req = URLRequest(url: url)
            req.httpMethod = "POST"
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.setValue(proof, forHTTPHeaderField: "DPoP")
            req.httpBody = encodedBody
            return req
        }
        try validateHTTP(http, data: data)
        return try JSONDecoder().decode(TokenRefreshResponse.self, from: data)
    }

    public func syncDevice(
        baseURL: URL,
        key: DeviceKey,
        accessToken: String
    ) async throws -> DeviceSyncResponse {
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/device/sync")
        let (data, http) = try await executeWithDPoP(
            method: "GET",
            url: url,
            key: key,
            accessToken: accessToken
        ) { proof in
            var req = URLRequest(url: url)
            req.httpMethod = "GET"
            req.setValue("DPoP \(accessToken)", forHTTPHeaderField: "Authorization")
            req.setValue(proof, forHTTPHeaderField: "DPoP")
            return req
        }
        try validateHTTP(http, data: data)
        return try JSONDecoder().decode(DeviceSyncResponse.self, from: data)
    }

    public func ackDevice(
        baseURL: URL,
        key: DeviceKey,
        accessToken: String,
        ack: DeviceAckRequest
    ) async throws {
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/device/ack")
        let encodedBody = try JSONEncoder().encode(ack)
        let (data, http) = try await executeWithDPoP(
            method: "POST",
            url: url,
            key: key,
            accessToken: accessToken
        ) { proof in
            var req = URLRequest(url: url)
            req.httpMethod = "POST"
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.setValue("DPoP \(accessToken)", forHTTPHeaderField: "Authorization")
            req.setValue(proof, forHTTPHeaderField: "DPoP")
            req.httpBody = encodedBody
            return req
        }
        try validateHTTP(http, data: data)
    }

    public func fetchNextDebugCommand(
        baseURL: URL,
        key: DeviceKey,
        accessToken: String,
        waitSeconds: Int? = nil
    ) async throws -> DebugCommandEnvelope? {
        var queryItems: [URLQueryItem] = []
        if let waitSeconds {
            let bounded = min(max(waitSeconds, 0), 25)
            queryItems.append(URLQueryItem(name: "wait", value: String(bounded)))
        }
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/device/debug/next", queryItems: queryItems)
        let (data, http) = try await executeWithDPoP(
            method: "GET",
            url: url,
            key: key,
            accessToken: accessToken
        ) { proof in
            var req = URLRequest(url: url)
            req.httpMethod = "GET"
            req.setValue("DPoP \(accessToken)", forHTTPHeaderField: "Authorization")
            req.setValue(proof, forHTTPHeaderField: "DPoP")
            return req
        }
        if http.statusCode == 404 {
            return nil
        }
        try validateHTTP(http, data: data)
        return try JSONDecoder().decode(DebugCommandEnvelope.self, from: data)
    }

    @discardableResult
    public func postDebugCommandResult(
        baseURL: URL,
        key: DeviceKey,
        accessToken: String,
        sessionId: String,
        payload: DebugCommandResultPayload
    ) async throws -> DebugResultAcceptedResponse {
        guard Self.isSafePathSegment(sessionId) else {
            throw APIClientError.invalidBaseURL
        }
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/debug/sessions/\(sessionId)/results")
        let encodedBody = try JSONEncoder().encode(payload)
        guard encodedBody.count <= 2 * 1024 * 1024 else {
            throw APIClientError.httpError(
                statusCode: 413,
                problem: SmushError(code: .QUOTA, message: "Debug result exceeds 2 MiB limit", retryable: false)
            )
        }
        let (data, http) = try await executeWithDPoP(
            method: "POST",
            url: url,
            key: key,
            accessToken: accessToken
        ) { proof in
            var req = URLRequest(url: url)
            req.httpMethod = "POST"
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.setValue("DPoP \(accessToken)", forHTTPHeaderField: "Authorization")
            req.setValue(proof, forHTTPHeaderField: "DPoP")
            req.httpBody = encodedBody
            return req
        }
        try validateHTTP(http, data: data)
        return try JSONDecoder().decode(DebugResultAcceptedResponse.self, from: data)
    }

    private static func isSafePathSegment(_ segment: String) -> Bool {
        !segment.isEmpty
            && !segment.contains("/")
            && !segment.contains("\\")
            && !segment.contains("..")
            && !segment.contains("?")
            && !segment.contains("#")
    }

    public func downloadObject(
        baseURL: URL,
        key: DeviceKey,
        accessToken: String,
        hash: String,
        maxBytes: Int = 10_485_760
    ) async throws -> Data {
        guard !hash.isEmpty, !hash.contains("/"), !hash.contains("..") else {
            throw APIClientError.invalidBaseURL
        }
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/objects/\(hash)")
        let (data, http) = try await executeWithDPoP(
            method: "GET",
            url: url,
            key: key,
            accessToken: accessToken
        ) { proof in
            var req = URLRequest(url: url)
            req.httpMethod = "GET"
            req.setValue("DPoP \(accessToken)", forHTTPHeaderField: "Authorization")
            req.setValue(proof, forHTTPHeaderField: "DPoP")
            return req
        }
        try validateHTTP(http, data: data)
        guard data.count <= maxBytes else {
            throw APIClientError.responseTooLarge
        }
        let actualHash = "sha256:" + data.sha256Hex()
        guard actualHash == hash else {
            throw APIClientError.objectHashMismatch
        }
        return data
    }

    func sendAuthenticatedDPoPRequest(
        method: String,
        path: String,
        queryItems: [URLQueryItem] = [],
        baseURL: URL,
        key: DeviceKey,
        accessToken: String,
        idempotencyKey: String? = nil,
        body: Data? = nil
    ) async throws {
        _ = try await performAuthenticatedDPoPRequest(
            method: method,
            path: path,
            queryItems: queryItems,
            baseURL: baseURL,
            key: key,
            accessToken: accessToken,
            idempotencyKey: idempotencyKey,
            body: body
        )
    }

    func sendAuthenticatedDPoPRequestReturningJSON(
        method: String,
        path: String,
        queryItems: [URLQueryItem] = [],
        baseURL: URL,
        key: DeviceKey,
        accessToken: String,
        idempotencyKey: String? = nil,
        body: Data? = nil,
        contentType: String = "application/json"
    ) async throws -> JSONValue {
        let data = try await performAuthenticatedDPoPRequest(
            method: method,
            path: path,
            queryItems: queryItems,
            baseURL: baseURL,
            key: key,
            accessToken: accessToken,
            idempotencyKey: idempotencyKey,
            body: body,
            contentType: contentType
        )
        let trimmed = data.drop { byte in
            byte == 0x20 || byte == 0x09 || byte == 0x0A || byte == 0x0D
        }
        if trimmed.isEmpty {
            return .null
        }
        return try JSONDecoder().decode(JSONValue.self, from: Data(trimmed))
    }

    private func performAuthenticatedDPoPRequest(
        method: String,
        path: String,
        queryItems: [URLQueryItem],
        baseURL: URL,
        key: DeviceKey,
        accessToken: String,
        idempotencyKey: String?,
        body: Data?,
        contentType: String = "application/json"
    ) async throws -> Data {
        let url = try endpointURL(baseURL: baseURL, path: path, queryItems: queryItems)
        let (data, http) = try await executeWithDPoP(
            method: method,
            url: url,
            key: key,
            accessToken: accessToken
        ) { proof in
            var req = URLRequest(url: url)
            req.httpMethod = method
            req.setValue("DPoP \(accessToken)", forHTTPHeaderField: "Authorization")
            req.setValue(proof, forHTTPHeaderField: "DPoP")
            if let idempotencyKey {
                req.setValue(idempotencyKey, forHTTPHeaderField: "Idempotency-Key")
            }
            if let body {
                req.setValue(contentType, forHTTPHeaderField: "Content-Type")
                req.httpBody = body
            }
            return req
        }
        try validateHTTP(http, data: data)
        return data
    }

    private func executeWithDPoP(
        method: String,
        url: URL,
        key: DeviceKey,
        accessToken: String?,
        buildRequest: (_ proof: String) throws -> URLRequest
    ) async throws -> (Data, HTTPURLResponse) {
        let initialCtx = state.dpopContext(for: url)
        let firstProof = try DPoP.makeProof(
            key: key,
            method: method,
            url: url,
            accessToken: accessToken,
            nonce: initialCtx.nonce,
            issuedAt: nowProvider().addingTimeInterval(initialCtx.clockOffset)
        )
        let firstReq = try buildRequest(firstProof)
        let (data, http) = try await performRequest(firstReq)
        let clockAdjusted = try updateClockOffset(from: http)

        let challengeNonce = http.value(forHTTPHeaderField: "DPoP-Nonce")?
            .trimmingCharacters(in: .whitespacesAndNewlines)
        if let challengeNonce, !challengeNonce.isEmpty {
            state.setNonce(challengeNonce, for: url)
        }

        // internal/devices/dpop.go returns 401 use_dpop_nonce (with DPoP-Nonce + WWW-Authenticate)
        // for missing/stale nonces, and either 401 "invalid DPoP proof" (AuthenticateRequest) or
        // 400 INVALID_ARGUMENT "DPoP proof iat outside allowed skew" (VerifyRequest / verifyProofCore)
        // for iat skew. Retry once (without looping) when a nonce challenge or bounded Date skew
        // adjustment applies.
        let isNonceChallenge = http.statusCode == 401
            && isDPoPNonceChallenge(http: http, data: data)
            && challengeNonce != nil
            && !(challengeNonce?.isEmpty ?? true)
        let isClockSkewChallenge = clockAdjusted && (
            http.statusCode == 401
                || (http.statusCode == 400 && isDPoPIatSkewError(data: data))
        )
        if isNonceChallenge || isClockSkewChallenge {
            let retryCtx = state.dpopContext(for: url)
            let retryProof = try DPoP.makeProof(
                key: key,
                method: method,
                url: url,
                accessToken: accessToken,
                nonce: challengeNonce ?? retryCtx.nonce,
                issuedAt: nowProvider().addingTimeInterval(retryCtx.clockOffset)
            )
            let retryReq = try buildRequest(retryProof)
            let (retryData, retryHttp) = try await performRequest(retryReq)
            _ = try updateClockOffset(from: retryHttp)
            if let nextNonce = retryHttp.value(forHTTPHeaderField: "DPoP-Nonce")?
                .trimmingCharacters(in: .whitespacesAndNewlines),
               !nextNonce.isEmpty {
                state.setNonce(nextNonce, for: url)
            }
            return (retryData, retryHttp)
        }

        return (data, http)
    }

    private func endpointURL(baseURL: URL, path: String, queryItems: [URLQueryItem] = []) throws -> URL {
        guard var comps = URLComponents(url: baseURL, resolvingAgainstBaseURL: false),
              let scheme = comps.scheme?.lowercased(),
              let host = comps.host, !host.isEmpty else {
            throw APIClientError.invalidBaseURL
        }
        guard scheme == "https" else {
            throw APIClientError.insecureBaseURL("HTTPS is required for all server endpoints (got \(scheme)://)")
        }
        guard comps.user == nil && comps.password == nil else {
            throw APIClientError.invalidBaseURL
        }
        let basePath = comps.path.hasSuffix("/") ? String(comps.path.dropLast()) : comps.path
        comps.path = basePath + path
        comps.queryItems = queryItems.isEmpty ? nil : queryItems
        comps.fragment = nil
        guard let url = comps.url else {
            throw APIClientError.invalidBaseURL
        }
        return url
    }

    private func performRequest(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        if let url = request.url {
            state.clearTrustError(for: url)
        }
        do {
            let (data, response) = try await session.data(for: request)
            guard let http = response as? HTTPURLResponse else {
                throw APIClientError.httpError(statusCode: -1, problem: nil)
            }
            return (data, http)
        } catch {
            if let url = request.url, let trustErr = state.takeTrustError(for: url) {
                throw APIClientError.untrustedServerCertificate(trustErr)
            }
            throw error
        }
    }

    private func sendJSON<T: Decodable>(_ request: URLRequest, decode type: T.Type) async throws -> T {
        let (data, http) = try await performRequest(request)
        _ = try updateClockOffset(from: http)
        try validateHTTP(http, data: data)
        return try JSONDecoder().decode(T.self, from: data)
    }

    @discardableResult
    private func updateClockOffset(from response: HTTPURLResponse) throws -> Bool {
        guard let dateHeader = response.value(forHTTPHeaderField: "Date"),
              let serverDate = Self.parseHTTPDate(dateHeader) else {
            return false
        }
        return try state.updateClockOffset(serverDate: serverDate, localNow: nowProvider())
    }

    private static func parseHTTPDate(_ value: String) -> Date? {
        let trimmed = value.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        let formats = [
            "EEE, dd MMM yyyy HH:mm:ss zzz",
            "EEEE, dd-MMM-yy HH:mm:ss zzz",
            "EEE MMM d HH:mm:ss yyyy"
        ]
        for format in formats {
            let formatter = DateFormatter()
            formatter.locale = Locale(identifier: "en_US_POSIX")
            formatter.timeZone = TimeZone(secondsFromGMT: 0)
            formatter.dateFormat = format
            if let date = formatter.date(from: trimmed) {
                return date
            }
        }
        return nil
    }

    private func isDPoPNonceChallenge(http: HTTPURLResponse, data: Data) -> Bool {
        if let wwwAuth = http.value(forHTTPHeaderField: "WWW-Authenticate"),
           wwwAuth.localizedCaseInsensitiveContains("use_dpop_nonce") {
            return true
        }
        if let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
           let err = obj["error"] as? [String: Any] {
            if let code = err["code"] as? String,
               code.caseInsensitiveCompare("use_dpop_nonce") == .orderedSame {
                return true
            }
            if let details = err["details"] as? [String: Any] {
                if let subError = details["error"] as? String,
                   subError.caseInsensitiveCompare("use_dpop_nonce") == .orderedSame {
                    return true
                }
                if let reason = details["reason"] as? String,
                   reason.caseInsensitiveCompare("use_dpop_nonce") == .orderedSame {
                    return true
                }
            }
        }
        return false
    }

    private func isDPoPIatSkewError(data: Data) -> Bool {
        guard let problem = decodeProblem(from: data) else {
            return false
        }
        return problem.code == .INVALID_ARGUMENT
            && problem.message.localizedCaseInsensitiveContains("iat outside allowed skew")
    }

    private func decodeProblem(from data: Data) -> SmushError? {
        struct ProblemEnvelope: Decodable { let error: SmushError? }
        return try? JSONDecoder().decode(ProblemEnvelope.self, from: data).error
    }

    private func validateHTTP(_ response: URLResponse, data: Data) throws {
        guard let http = response as? HTTPURLResponse else {
            throw APIClientError.httpError(statusCode: -1, problem: nil)
        }
        guard (200...299).contains(http.statusCode) else {
            throw APIClientError.httpError(statusCode: http.statusCode, problem: decodeProblem(from: data))
        }
    }
}
