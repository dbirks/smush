import Foundation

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

    public init(sequence: Int, desiredGeneration: Int, isRollback: Bool = false) {
        self.sequence = sequence
        self.desiredGeneration = desiredGeneration
        self.isRollback = isRollback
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

public struct DeviceSyncApp: Codable, Sendable, Equatable {
    public let appUuid: String
    public let appId: String
    public let name: String
    public let isLauncher: Bool
    public let deployment: DeviceSyncDeployment
    public let release: SignedRelease?
    public let objects: [DeviceSyncObject]

    public init(
        appUuid: String,
        appId: String,
        name: String,
        isLauncher: Bool = false,
        deployment: DeviceSyncDeployment,
        release: SignedRelease?,
        objects: [DeviceSyncObject] = []
    ) {
        self.appUuid = appUuid
        self.appId = appId
        self.name = name
        self.isLauncher = isLauncher
        self.deployment = deployment
        self.release = release
        self.objects = objects
    }
}

public struct DeviceSyncResponse: Codable, Sendable, Equatable {
    public let protocolVersion: Int
    public let serverId: String
    public let serverTime: String
    public let trustRoot: [TrustKey]
    public let apps: [DeviceSyncApp]
    public let grants: [JSONValue]
    public let configVersion: Int

    enum CodingKeys: String, CodingKey {
        case protocolVersion = "protocol"
        case serverId
        case serverTime
        case trustRoot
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
        configVersion: Int = 0
    ) {
        self.protocolVersion = protocolVersion
        self.serverId = serverId
        self.serverTime = serverTime
        self.trustRoot = trustRoot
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
        self.apps = try c.decodeIfPresent([DeviceSyncApp].self, forKey: .apps) ?? []
        self.grants = try c.decodeIfPresent([JSONValue].self, forKey: .grants) ?? []
        self.configVersion = try c.decodeIfPresent(Int.self, forKey: .configVersion) ?? 0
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

// MARK: - Errors & Redirect Guard

public enum APIClientError: Error, LocalizedError, Sendable, Equatable {
    case invalidBaseURL
    case httpError(statusCode: Int, problem: SmushError?)
    case responseTooLarge
    case objectHashMismatch
    case unauthenticated(String)

    public var errorDescription: String? {
        switch self {
        case .invalidBaseURL:
            return "Invalid server URL"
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

/// Blocks cross-origin redirects so DPoP credentials are never sent to another origin (A-02).
private final class SameOriginRedirectDelegate: NSObject, URLSessionTaskDelegate, Sendable {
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

    static func isSameOrigin(_ a: URL, _ b: URL) -> Bool {
        guard let ca = URLComponents(url: a, resolvingAgainstBaseURL: false),
              let cb = URLComponents(url: b, resolvingAgainstBaseURL: false),
              let sa = ca.scheme?.lowercased(),
              let sb = cb.scheme?.lowercased(),
              let ha = ca.host?.lowercased(),
              let hb = cb.host?.lowercased() else {
            return false
        }
        let pa = ca.port ?? (sa == "https" ? 443 : 80)
        let pb = cb.port ?? (sb == "https" ? 443 : 80)
        return sa == sb && ha == hb && pa == pb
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
        guard var session = await serverStore.load(),
              let baseURL = URL(string: session.serverURL),
              var accessToken = session.accessToken else {
            throw APIClientError.unauthenticated("Not paired with a server")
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
            guard let latest = await serverStore.load(),
                  let latestBase = URL(string: latest.serverURL) else {
                throw err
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
            await serverStore.save(updated)
            return updated
        } catch let err as APIClientError where err.isUnauthenticated {
            var cleared = session
            cleared.accessToken = nil
            cleared.refreshToken = nil
            cleared.accessTokenExpiresAt = nil
            await serverStore.save(cleared)
            throw APIClientError.unauthenticated("Device session revoked or expired; please re-pair")
        }
    }
}

// MARK: - APIClient

public final class APIClient: @unchecked Sendable {
    private let session: URLSession
    private let redirectDelegate: SameOriginRedirectDelegate

    public init(configuration: URLSessionConfiguration = .ephemeral) {
        let delegate = SameOriginRedirectDelegate()
        self.redirectDelegate = delegate
        self.session = URLSession(configuration: configuration, delegate: delegate, delegateQueue: nil)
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
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        let proof = try DPoP.makeProof(key: key, method: "POST", url: url)
        req.setValue(proof, forHTTPHeaderField: "DPoP")
        req.httpBody = try JSONEncoder().encode(EnrollmentPollRequest(deviceCode: deviceCode))

        let (data, response) = try await session.data(for: req)
        guard let http = response as? HTTPURLResponse else {
            throw APIClientError.httpError(statusCode: -1, problem: nil)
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
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        let proof = try DPoP.makeProof(key: key, method: "POST", url: url)
        req.setValue(proof, forHTTPHeaderField: "DPoP")
        req.httpBody = try JSONEncoder().encode(TokenRefreshRequest(refreshToken: refreshToken))
        return try await sendJSON(req, decode: TokenRefreshResponse.self)
    }

    public func syncDevice(
        baseURL: URL,
        key: DeviceKey,
        accessToken: String
    ) async throws -> DeviceSyncResponse {
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/device/sync")
        var req = URLRequest(url: url)
        req.httpMethod = "GET"
        try attachDPoPAuth(to: &req, key: key, method: "GET", url: url, accessToken: accessToken)
        return try await sendJSON(req, decode: DeviceSyncResponse.self)
    }

    public func ackDevice(
        baseURL: URL,
        key: DeviceKey,
        accessToken: String,
        ack: DeviceAckRequest
    ) async throws {
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/device/ack")
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        try attachDPoPAuth(to: &req, key: key, method: "POST", url: url, accessToken: accessToken)
        req.httpBody = try JSONEncoder().encode(ack)
        let (data, response) = try await session.data(for: req)
        try validateHTTP(response, data: data)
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
        var req = URLRequest(url: url)
        req.httpMethod = "GET"
        try attachDPoPAuth(to: &req, key: key, method: "GET", url: url, accessToken: accessToken)
        let (data, response) = try await session.data(for: req)
        try validateHTTP(response, data: data)
        guard data.count <= maxBytes else {
            throw APIClientError.responseTooLarge
        }
        let actualHash = "sha256:" + data.sha256Hex()
        guard actualHash == hash else {
            throw APIClientError.objectHashMismatch
        }
        return data
    }

    private func attachDPoPAuth(
        to req: inout URLRequest,
        key: DeviceKey,
        method: String,
        url: URL,
        accessToken: String
    ) throws {
        let proof = try DPoP.makeProof(key: key, method: method, url: url, accessToken: accessToken)
        req.setValue("DPoP \(accessToken)", forHTTPHeaderField: "Authorization")
        req.setValue(proof, forHTTPHeaderField: "DPoP")
    }

    private func endpointURL(baseURL: URL, path: String) throws -> URL {
        guard var comps = URLComponents(url: baseURL, resolvingAgainstBaseURL: false),
              comps.scheme != nil, comps.host != nil else {
            throw APIClientError.invalidBaseURL
        }
        let basePath = comps.path.hasSuffix("/") ? String(comps.path.dropLast()) : comps.path
        comps.path = basePath + path
        comps.query = nil
        comps.fragment = nil
        guard let url = comps.url else {
            throw APIClientError.invalidBaseURL
        }
        return url
    }

    private func sendJSON<T: Decodable>(_ request: URLRequest, decode type: T.Type) async throws -> T {
        let (data, response) = try await session.data(for: request)
        try validateHTTP(response, data: data)
        return try JSONDecoder().decode(T.self, from: data)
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
