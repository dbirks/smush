import Foundation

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
    public let pollIntervalSeconds: Int
}

public struct EnrollmentPollRequest: Codable, Sendable, Equatable {
    public let deviceCode: String
}

public struct EnrollmentPollResponse: Codable, Sendable, Equatable {
    public let state: String
    public let deviceId: String?
    public let accessToken: String?
    public let refreshToken: String?
    public let trustKeys: [TrustKey]?
}

public struct TokenRefreshRequest: Codable, Sendable, Equatable {
    public let refreshToken: String
}

public struct TokenRefreshResponse: Codable, Sendable, Equatable {
    public let accessToken: String
    public let refreshToken: String
}

public struct DeviceAppDesiredState: Codable, Sendable, Equatable {
    public let appId: String
    public let deploymentSequence: Int
    public let grantedCapabilities: [String]
    public let release: SignedRelease?
}

public struct DeviceSyncResponse: Codable, Sendable, Equatable {
    public let deviceId: String
    public let trustKeys: [TrustKey]
    public let apps: [DeviceAppDesiredState]
    public let syncedAt: String
}

public struct DeviceAckAppState: Codable, Sendable, Equatable {
    public let appId: String
    public let activeGeneration: Int?
    public let deploymentSequence: Int?
    public let status: String
    public let error: String?

    public init(
        appId: String,
        activeGeneration: Int?,
        deploymentSequence: Int?,
        status: String,
        error: String? = nil
    ) {
        self.appId = appId
        self.activeGeneration = activeGeneration
        self.deploymentSequence = deploymentSequence
        self.status = status
        self.error = error
    }
}

public struct DeviceAckRequest: Codable, Sendable, Equatable {
    public let apps: [DeviceAckAppState]

    public init(apps: [DeviceAckAppState]) {
        self.apps = apps
    }
}

public enum APIClientError: Error, LocalizedError, Sendable, Equatable {
    case invalidBaseURL
    case httpError(statusCode: Int, problem: SmushError?)
    case responseTooLarge
    case objectHashMismatch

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
    ) async throws -> EnrollmentPollResponse {
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/enrollments/poll")
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        let proof = try DPoP.makeProof(key: key, method: "POST", url: url)
        req.setValue(proof, forHTTPHeaderField: "DPoP")
        req.httpBody = try JSONEncoder().encode(EnrollmentPollRequest(deviceCode: deviceCode))
        return try await sendJSON(req, decode: EnrollmentPollResponse.self)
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
        let (_, response) = try await session.data(for: req)
        try validateHTTP(response, data: Data())
    }

    public func downloadObject(
        baseURL: URL,
        key: DeviceKey,
        accessToken: String,
        hash: String,
        maxBytes: Int = 10_485_760
    ) async throws -> Data {
        let escaped = hash.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? hash
        let url = try endpointURL(baseURL: baseURL, path: "/api/v1/objects/\(escaped)")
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

    private func validateHTTP(_ response: URLResponse, data: Data) throws {
        guard let http = response as? HTTPURLResponse else {
            throw APIClientError.httpError(statusCode: -1, problem: nil)
        }
        guard (200...299).contains(http.statusCode) else {
            struct ProblemEnvelope: Decodable { let error: SmushError? }
            let problem = try? JSONDecoder().decode(ProblemEnvelope.self, from: data).error
            throw APIClientError.httpError(statusCode: http.statusCode, problem: problem)
        }
    }
}
