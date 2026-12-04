import Foundation

public protocol ServerCapabilityClient: Sendable {
    func call(
        method: String,
        args: JSONValue,
        appId: String,
        appUuid: String,
        idempotencyKey: String?
    ) async throws -> JSONValue
    func transcribe(audio: Data, provider: String, appUuid: String) async throws -> JSONValue
}

public extension ServerCapabilityClient {
    func transcribe(audio: Data, provider: String, appUuid: String) async throws -> JSONValue {
        throw SmushError(code: .UNAVAILABLE, message: "Transcription is unavailable")
    }
}

/// Authenticated DPoP HTTP client for direct (online) server-backed capability methods.
public struct DPoPServerCapabilityClient: ServerCapabilityClient, Sendable {
    private enum AuthSource: Sendable {
        case direct(baseURL: URL, accessTokenProvider: @Sendable () async throws -> String)
        case coordinated(serverStore: ServerStore, tokenCoordinator: TokenRefreshCoordinator)
    }

    struct RequestSpec: Sendable, Equatable {
        let method: String
        let path: String
        let queryItems: [URLQueryItem]
        let idempotencyKey: String?
        let body: Data?
    }

    private let authSource: AuthSource
    private let deviceKey: DeviceKey
    private let apiClient: APIClient

    public init(
        baseURL: URL,
        accessTokenProvider: @escaping @Sendable () async throws -> String,
        deviceKey: DeviceKey,
        apiClient: APIClient
    ) {
        self.authSource = .direct(baseURL: baseURL, accessTokenProvider: accessTokenProvider)
        self.deviceKey = deviceKey
        self.apiClient = apiClient
    }

    public init(
        apiClient: APIClient,
        serverStore: ServerStore,
        tokenCoordinator: TokenRefreshCoordinator,
        deviceKey: DeviceKey
    ) {
        self.authSource = .coordinated(serverStore: serverStore, tokenCoordinator: tokenCoordinator)
        self.deviceKey = deviceKey
        self.apiClient = apiClient
    }

    public func call(
        method: String,
        args: JSONValue,
        appId: String,
        appUuid: String,
        idempotencyKey: String?
    ) async throws -> JSONValue {
        _ = appId
        do {
            let spec = try Self.buildRequestSpec(
                method: method,
                args: args,
                appUuid: appUuid,
                idempotencyKey: idempotencyKey
            )

            let rawResponse: JSONValue
            switch authSource {
            case .direct(let baseURL, let accessTokenProvider):
                let accessToken = try await accessTokenProvider()
                rawResponse = try await apiClient.sendAuthenticatedDPoPRequestReturningJSON(
                    method: spec.method,
                    path: spec.path,
                    queryItems: spec.queryItems,
                    baseURL: baseURL,
                    key: deviceKey,
                    accessToken: accessToken,
                    idempotencyKey: spec.idempotencyKey,
                    body: spec.body
                )
            case .coordinated(let serverStore, let tokenCoordinator):
                rawResponse = try await tokenCoordinator.executeWithRefresh(
                    apiClient: apiClient,
                    serverStore: serverStore,
                    key: deviceKey
                ) { [apiClient, deviceKey] baseURL, accessToken in
                    try await apiClient.sendAuthenticatedDPoPRequestReturningJSON(
                        method: spec.method,
                        path: spec.path,
                        queryItems: spec.queryItems,
                        baseURL: baseURL,
                        key: deviceKey,
                        accessToken: accessToken,
                        idempotencyKey: spec.idempotencyKey,
                        body: spec.body
                    )
                }
            }

            return try Self.mapResponse(method: method, raw: rawResponse)
        } catch {
            throw Self.mapError(error)
        }
    }

    public func transcribe(audio: Data, provider: String, appUuid: String) async throws -> JSONValue {
        guard let uuid = UUID(uuidString: appUuid),
              Self.matchesFullRegex(provider, pattern: "^[a-z][a-z0-9-]{0,63}$") else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid provider or app UUID")
        }
        guard audio.count <= 10_485_760 else {
            throw SmushError(code: .QUOTA, message: "Audio exceeds transcription limit")
        }
        let boundary = "smush-\(UUID().uuidString)"
        var body = Data("--\(boundary)\r\nContent-Disposition: form-data; name=\"file\"; filename=\"recording.m4a\"\r\nContent-Type: audio/mp4\r\n\r\n".utf8)
        body.append(audio)
        body.append(Data("\r\n--\(boundary)--\r\n".utf8))
        let payload = body
        let path = "/api/v1/providers/\(provider)/transcribe"
        let query = [URLQueryItem(name: "app", value: uuid.uuidString.lowercased())]
        let contentType = "multipart/form-data; boundary=\(boundary)"
        do {
            let response: JSONValue
            switch authSource {
            case .direct(let baseURL, let tokenProvider):
                let token = try await tokenProvider()
                response = try await apiClient.sendAuthenticatedDPoPRequestReturningJSON(
                    method: "POST", path: path, queryItems: query, baseURL: baseURL,
                    key: deviceKey, accessToken: token, body: payload, contentType: contentType
                )
            case .coordinated(let serverStore, let coordinator):
                response = try await coordinator.executeWithRefresh(
                    apiClient: apiClient, serverStore: serverStore, key: deviceKey
                ) { [apiClient, deviceKey] baseURL, token in
                    try await apiClient.sendAuthenticatedDPoPRequestReturningJSON(
                        method: "POST", path: path, queryItems: query, baseURL: baseURL,
                        key: deviceKey, accessToken: token, body: payload, contentType: contentType
                    )
                }
            }
            guard let object = response.objectValue, let text = object["text"]?.stringValue,
                  text.count <= 262_144 else {
                throw SmushError(code: .INTERNAL, message: "Malformed transcription response")
            }
            var result: [String: JSONValue] = ["text": .string(text)]
            if let duration = object["durationMs"]?.intValue, duration >= 0 {
                result["durationMs"] = .number(Double(duration))
            }
            if let language = object["language"]?.stringValue, language.count <= 35 {
                result["language"] = .string(language)
            }
            return .object(result)
        } catch {
            throw Self.mapError(error)
        }
    }

    // MARK: - Validation & Request Building

    static func validateArgs(method: String, args: JSONValue) throws {
        _ = try parseArgs(method: method, args: args)
    }

    static func resolvedIdempotencyKey(
        method: String,
        args: JSONValue,
        explicit: String?
    ) -> String? {
        switch method {
        case "jobs.submit":
            if let explicit, !explicit.isEmpty {
                return explicit
            }
            return args.objectValue?["idempotencyKey"]?.stringValue
        case "backend.request":
            if let fromArgs = args.objectValue?["idempotencyKey"]?.stringValue, !fromArgs.isEmpty {
                return fromArgs
            }
            if let explicit, !explicit.isEmpty {
                return explicit
            }
            let httpMethod = args.objectValue?["method"]?.stringValue ?? "POST"
            return httpMethod == "GET" ? nil : UUID().uuidString.lowercased()
        case "jobs.cancel", "connections.request", "ai.chat":
            if let explicit, !explicit.isEmpty {
                return explicit
            }
            return UUID().uuidString.lowercased()
        default:
            return nil
        }
    }

    static func buildRequestSpec(
        method: String,
        args: JSONValue,
        appUuid: String,
        idempotencyKey: String?
    ) throws -> RequestSpec {
        guard !appUuid.isEmpty,
              !appUuid.contains("\n"),
              let parsedUuid = UUID(uuidString: appUuid) else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Missing or invalid appUuid")
        }
        let app = parsedUuid.uuidString.lowercased()
        let parsed = try parseArgs(method: method, args: args)

        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]

        switch parsed {
        case .jobsSubmit(let type, let input, let keyFromArgs):
            let effectiveKey = (idempotencyKey?.isEmpty == false ? idempotencyKey : nil) ?? keyFromArgs
            let bodyObj: JSONValue = .object([
                "type": .string(type),
                "payload": input,
                "idempotencyKey": .string(keyFromArgs)
            ])
            return RequestSpec(
                method: "POST",
                path: "/api/v1/apps/\(app)/jobs",
                queryItems: [],
                idempotencyKey: effectiveKey,
                body: try encoder.encode(bodyObj)
            )

        case .jobsGet(let jobId):
            return RequestSpec(
                method: "GET",
                path: "/api/v1/jobs/\(jobId)",
                queryItems: [URLQueryItem(name: "app", value: app)],
                idempotencyKey: nil,
                body: nil
            )

        case .jobsList(let state, let limit, let cursor):
            var queryItems: [URLQueryItem] = []
            if let state {
                queryItems.append(URLQueryItem(name: "state", value: state))
            }
            if let limit {
                queryItems.append(URLQueryItem(name: "limit", value: String(limit)))
            }
            if let cursor {
                queryItems.append(URLQueryItem(name: "cursor", value: cursor))
            }
            return RequestSpec(
                method: "GET",
                path: "/api/v1/apps/\(app)/jobs",
                queryItems: queryItems,
                idempotencyKey: nil,
                body: nil
            )

        case .jobsCancel(let jobId):
            let effectiveKey = (idempotencyKey?.isEmpty == false ? idempotencyKey : nil)
                ?? UUID().uuidString.lowercased()
            return RequestSpec(
                method: "POST",
                path: "/api/v1/jobs/\(jobId)/cancel",
                queryItems: [URLQueryItem(name: "app", value: app)],
                idempotencyKey: effectiveKey,
                body: nil
            )

        case .connectionsList:
            return RequestSpec(
                method: "GET",
                path: "/api/v1/apps/\(app)/connections",
                queryItems: [],
                idempotencyKey: nil,
                body: nil
            )

        case .connectionsRequest(let alias, let forwardBody):
            let effectiveKey = (idempotencyKey?.isEmpty == false ? idempotencyKey : nil)
                ?? UUID().uuidString.lowercased()
            return RequestSpec(
                method: "POST",
                path: "/api/v1/apps/\(app)/connections/\(alias)/request",
                queryItems: [],
                idempotencyKey: effectiveKey,
                body: try encoder.encode(JSONValue.object(forwardBody))
            )

        case .aiChat(let provider, let forwardBody):
            let effectiveKey = (idempotencyKey?.isEmpty == false ? idempotencyKey : nil)
                ?? UUID().uuidString.lowercased()
            return RequestSpec(
                method: "POST",
                path: "/api/v1/providers/\(provider)/chat",
                queryItems: [URLQueryItem(name: "app", value: app)],
                idempotencyKey: effectiveKey,
                body: try encoder.encode(JSONValue.object(forwardBody))
            )

        case .backendRequest(let httpMethod, let subPath, let body, let argIdemKey):
            let effectiveKey: String?
            if let argIdemKey {
                effectiveKey = argIdemKey
            } else if let idempotencyKey, !idempotencyKey.isEmpty {
                effectiveKey = idempotencyKey
            } else if httpMethod != "GET" {
                effectiveKey = UUID().uuidString.lowercased()
            } else {
                effectiveKey = nil
            }
            let bodyData: Data?
            if httpMethod != "GET", let body {
                bodyData = try encoder.encode(body)
            } else {
                bodyData = nil
            }
            return RequestSpec(
                method: httpMethod,
                path: "/api/v1/apps/\(app)/backend\(subPath)",
                queryItems: [],
                idempotencyKey: effectiveKey,
                body: bodyData
            )
        }
    }

    private enum ParsedArgs {
        case jobsSubmit(type: String, input: JSONValue, idempotencyKey: String)
        case jobsGet(id: String)
        case jobsList(state: String?, limit: Int?, cursor: String?)
        case jobsCancel(id: String)
        case connectionsList
        case connectionsRequest(alias: String, forwardBody: [String: JSONValue])
        case aiChat(provider: String, forwardBody: [String: JSONValue])
        case backendRequest(method: String, path: String, body: JSONValue?, idempotencyKey: String?)
    }

    private static let allowedHTTPMethods: Set<String> = ["GET", "POST", "PUT", "PATCH", "DELETE"]
    private static let allowedJobStates: Set<String> = [
        "queued", "queued_local", "running", "succeeded", "failed", "cancelled", "blocked"
    ]
    private static let allowedChatRoles: Set<String> = ["system", "user", "assistant"]
    private static let allowedFinishReasons: Set<String> = ["stop", "length", "content_filter", "error"]

    private static func parseArgs(method: String, args: JSONValue) throws -> ParsedArgs {
        guard let obj = args.objectValue else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "\(method) arguments must be a JSON object")
        }

        switch method {
        case "jobs.submit":
            let allowedKeys: Set<String> = ["type", "input", "idempotencyKey"]
            guard Set(obj.keys).isSubset(of: allowedKeys) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Unexpected argument in jobs.submit")
            }
            guard let jobType = obj["type"]?.stringValue,
                  matchesFullRegex(jobType, pattern: "^[a-z][a-z0-9_.:-]{0,63}$") else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "jobs.submit requires valid 'type'")
            }
            guard let jobInput = obj["input"] else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "jobs.submit requires 'input'")
            }
            guard let idemKey = obj["idempotencyKey"]?.stringValue,
                  matchesFullRegex(idemKey, pattern: "^[A-Za-z0-9_-]{8,64}$") else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "jobs.submit requires valid 'idempotencyKey'")
            }
            return .jobsSubmit(type: jobType, input: jobInput, idempotencyKey: idemKey)

        case "jobs.get":
            let allowedKeys: Set<String> = ["id"]
            guard Set(obj.keys).isSubset(of: allowedKeys),
                  let jobId = obj["id"]?.stringValue,
                  isValidLowercaseUUID(jobId) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "jobs.get requires valid UUID 'id'")
            }
            return .jobsGet(id: jobId)

        case "jobs.list":
            let allowedKeys: Set<String> = ["state", "limit", "cursor"]
            guard Set(obj.keys).isSubset(of: allowedKeys) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Unexpected argument in jobs.list")
            }
            let state: String?
            if let rawState = obj["state"], rawState != .null {
                guard let s = rawState.stringValue, allowedJobStates.contains(s) else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid job state filter")
                }
                state = s
            } else {
                state = nil
            }
            let limit: Int?
            if let rawLimit = obj["limit"], rawLimit != .null {
                guard let n = rawLimit.intValue, (1...200).contains(n) else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "jobs.list limit must be an integer in 1..200")
                }
                limit = n
            } else {
                limit = nil
            }
            let cursor: String?
            if let rawCursor = obj["cursor"], rawCursor != .null {
                guard let c = rawCursor.stringValue, c.count <= 256 else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "jobs.list cursor must be a string <= 256 chars")
                }
                cursor = c
            } else {
                cursor = nil
            }
            return .jobsList(state: state, limit: limit, cursor: cursor)

        case "jobs.cancel":
            let allowedKeys: Set<String> = ["id"]
            guard Set(obj.keys).isSubset(of: allowedKeys),
                  let jobId = obj["id"]?.stringValue,
                  isValidLowercaseUUID(jobId) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "jobs.cancel requires valid UUID 'id'")
            }
            return .jobsCancel(id: jobId)

        case "connections.list":
            guard obj.isEmpty else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "connections.list takes no arguments")
            }
            return .connectionsList

        case "connections.request":
            let allowedKeys: Set<String> = ["alias", "method", "path", "query", "body"]
            guard Set(obj.keys).isSubset(of: allowedKeys) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Unexpected argument in connections.request")
            }
            guard let alias = obj["alias"]?.stringValue,
                  matchesFullRegex(alias, pattern: "^[a-z][a-z0-9-]{0,63}$") else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "connections.request requires valid 'alias'")
            }
            guard let httpMethod = obj["method"]?.stringValue,
                  allowedHTTPMethods.contains(httpMethod) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "connections.request requires valid 'method'")
            }
            guard let reqPath = obj["path"]?.stringValue,
                  reqPath.count <= 512,
                  !reqPath.contains(".."),
                  matchesFullRegex(reqPath, pattern: "^/[A-Za-z0-9._~%:@+/]{0,512}$") else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "connections.request requires valid 'path'")
            }
            var forwardBody: [String: JSONValue] = [
                "method": .string(httpMethod),
                "path": .string(reqPath)
            ]
            if let rawQuery = obj["query"], rawQuery != .null {
                guard let queryObj = rawQuery.objectValue, queryObj.count <= 32 else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "connections.request 'query' must be an object with at most 32 keys")
                }
                for (qKey, qVal) in queryObj {
                    guard matchesFullRegex(qKey, pattern: "^[A-Za-z0-9_.-]{1,64}$"),
                          let qStr = qVal.stringValue,
                          qStr.count <= 1024 else {
                        throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid query parameter '\(qKey)' in connections.request")
                    }
                }
                forwardBody["query"] = .object(queryObj)
            }
            if let bodyVal = obj["body"] {
                forwardBody["body"] = bodyVal
            }
            return .connectionsRequest(alias: alias, forwardBody: forwardBody)

        case "ai.chat":
            let allowedKeys: Set<String> = ["provider", "messages", "maxTokens"]
            guard Set(obj.keys).isSubset(of: allowedKeys) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Unexpected argument in ai.chat")
            }
            let provider: String
            if let rawProvider = obj["provider"], rawProvider != .null {
                guard let p = rawProvider.stringValue,
                      matchesFullRegex(p, pattern: "^[a-z][a-z0-9-]{0,63}$") else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "ai.chat 'provider' is invalid")
                }
                provider = p
            } else {
                provider = "default"
            }
            guard let messages = obj["messages"]?.arrayValue,
                  (1...50).contains(messages.count) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "ai.chat requires 1..50 messages")
            }
            let allowedMsgKeys: Set<String> = ["role", "content"]
            for msg in messages {
                guard let msgObj = msg.objectValue,
                      Set(msgObj.keys).isSubset(of: allowedMsgKeys),
                      let role = msgObj["role"]?.stringValue,
                      allowedChatRoles.contains(role),
                      let content = msgObj["content"]?.stringValue,
                      (1...16384).contains(content.count) else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid message entry in ai.chat")
                }
            }
            var forwardBody: [String: JSONValue] = [
                "messages": .array(messages)
            ]
            if let rawMaxTokens = obj["maxTokens"], rawMaxTokens != .null {
                guard let maxTokens = rawMaxTokens.intValue,
                      (1...4096).contains(maxTokens) else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "ai.chat maxTokens must be an integer in 1..4096")
                }
                forwardBody["maxTokens"] = .number(Double(maxTokens))
            }
            return .aiChat(provider: provider, forwardBody: forwardBody)

        case "backend.request":
            let allowedKeys: Set<String> = ["method", "path", "body", "idempotencyKey"]
            guard Set(obj.keys).isSubset(of: allowedKeys) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Unexpected argument in backend.request")
            }
            guard let httpMethod = obj["method"]?.stringValue,
                  allowedHTTPMethods.contains(httpMethod) else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "backend.request requires valid 'method'")
            }
            guard let subPath = obj["path"]?.stringValue,
                  subPath.count <= 256,
                  !subPath.contains(".."),
                  matchesFullRegex(subPath, pattern: "^/[A-Za-z0-9._~%:@+/]{0,256}$") else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "backend.request requires valid 'path'")
            }
            let argIdemKey: String?
            if let rawKey = obj["idempotencyKey"], rawKey != .null {
                guard let k = rawKey.stringValue,
                      matchesFullRegex(k, pattern: "^[A-Za-z0-9_-]{8,64}$") else {
                    throw SmushError(code: .INVALID_ARGUMENT, message: "backend.request 'idempotencyKey' is invalid")
                }
                argIdemKey = k
            } else {
                argIdemKey = nil
            }
            return .backendRequest(
                method: httpMethod,
                path: subPath,
                body: obj["body"],
                idempotencyKey: argIdemKey
            )

        default:
            throw SmushError(code: .UNAVAILABLE, message: "Unsupported server capability method: \(method)")
        }
    }

    // MARK: - Response Mapping

    static func mapResponse(method: String, raw: JSONValue) throws -> JSONValue {
        switch method {
        case "jobs.submit":
            guard let obj = raw.objectValue,
                  let id = obj["id"]?.stringValue,
                  let rawState = obj["state"]?.stringValue else {
                throw SmushError(code: .INTERNAL, message: "Malformed server response for jobs.submit")
            }
            var mapped: [String: JSONValue] = [
                "id": .string(id),
                "state": .string(mapJobState(rawState))
            ]
            if let duplicate = obj["duplicate"]?.boolValue {
                mapped["duplicate"] = .bool(duplicate)
            }
            return .object(mapped)

        case "jobs.get":
            guard let obj = raw.objectValue else {
                throw SmushError(code: .INTERNAL, message: "Malformed server response for jobs.get")
            }
            return try mapJobRecord(obj)

        case "jobs.list":
            guard let obj = raw.objectValue else {
                throw SmushError(code: .INTERNAL, message: "Malformed server response for jobs.list")
            }
            let rawItems: [JSONValue]
            if let items = obj["items"]?.arrayValue {
                rawItems = items
            } else if let jobs = obj["jobs"]?.arrayValue {
                rawItems = jobs
            } else if obj["items"] == .null || (obj["items"] == nil && obj["jobs"] == nil) {
                rawItems = []
            } else {
                throw SmushError(code: .INTERNAL, message: "Malformed jobs list in server response")
            }
            let mappedJobs = try rawItems.map { item -> JSONValue in
                guard let jobObj = item.objectValue else {
                    throw SmushError(code: .INTERNAL, message: "Malformed job item in server response")
                }
                return try mapJobRecord(jobObj)
            }
            var mapped: [String: JSONValue] = ["jobs": .array(mappedJobs)]
            if let nextCursor = obj["nextCursor"]?.stringValue, !nextCursor.isEmpty {
                mapped["nextCursor"] = .string(nextCursor)
            }
            return .object(mapped)

        case "jobs.cancel":
            guard let obj = raw.objectValue,
                  let id = obj["id"]?.stringValue,
                  let rawState = obj["state"]?.stringValue else {
                throw SmushError(code: .INTERNAL, message: "Malformed server response for jobs.cancel")
            }
            return .object([
                "id": .string(id),
                "state": .string(mapJobState(rawState))
            ])

        case "connections.list":
            let rawItems: [JSONValue]
            if let items = raw.objectValue?["items"]?.arrayValue {
                rawItems = items
            } else if raw.objectValue?["items"] == .null {
                rawItems = []
            } else if let arr = raw.arrayValue {
                rawItems = arr
            } else {
                throw SmushError(code: .INTERNAL, message: "Malformed server response for connections.list")
            }
            let mapped = try rawItems.map { item -> JSONValue in
                guard let obj = item.objectValue,
                      let alias = obj["alias"]?.stringValue,
                      let methods = obj["methods"]?.arrayValue,
                      let pathPrefixes = obj["pathPrefixes"]?.arrayValue else {
                    throw SmushError(code: .INTERNAL, message: "Malformed connection entry in server response")
                }
                return .object([
                    "alias": .string(alias),
                    "methods": .array(methods),
                    "pathPrefixes": .array(pathPrefixes)
                ])
            }
            return .array(mapped)

        case "connections.request":
            guard let obj = raw.objectValue,
                  let status = obj["status"]?.intValue else {
                throw SmushError(code: .INTERNAL, message: "Malformed server response for connections.request")
            }
            let headers = obj["headers"]?.objectValue ?? [:]
            let truncated = obj["truncated"]?.boolValue ?? false
            var mapped: [String: JSONValue] = [
                "status": .number(Double(status)),
                "headers": .object(headers),
                "truncated": .bool(truncated)
            ]
            if let body = obj["body"], body != .null {
                mapped["body"] = body
            } else if obj["body"] == .null && obj["bodyText"] == nil {
                mapped["body"] = .null
            }
            if let bodyText = obj["bodyText"]?.stringValue {
                mapped["bodyText"] = .string(bodyText)
            }
            return .object(mapped)

        case "ai.chat":
            guard let obj = raw.objectValue,
                  let content = obj["content"]?.stringValue,
                  let model = obj["model"]?.stringValue,
                  let finishReason = obj["finishReason"]?.stringValue else {
                throw SmushError(code: .INTERNAL, message: "Malformed server response for ai.chat")
            }
            let normalizedFinish = allowedFinishReasons.contains(finishReason) ? finishReason : "stop"
            return .object([
                "content": .string(content),
                "model": .string(model),
                "finishReason": .string(normalizedFinish)
            ])

        case "backend.request":
            guard let obj = raw.objectValue,
                  let status = obj["status"]?.intValue else {
                throw SmushError(code: .INTERNAL, message: "Malformed server response for backend.request")
            }
            let headers = obj["headers"]?.objectValue ?? [:]
            let body = obj["body"] ?? .null
            return .object([
                "status": .number(Double(status)),
                "headers": .object(headers),
                "body": body
            ])

        default:
            throw SmushError(code: .UNAVAILABLE, message: "Unsupported server capability method: \(method)")
        }
    }

    private static func mapJobRecord(_ obj: [String: JSONValue]) throws -> JSONValue {
        guard let id = obj["id"]?.stringValue,
              let type = obj["type"]?.stringValue,
              let rawState = obj["state"]?.stringValue,
              let createdAt = obj["createdAt"]?.stringValue,
              let updatedAt = obj["updatedAt"]?.stringValue else {
            throw SmushError(code: .INTERNAL, message: "Malformed job record in server response")
        }
        let attempts = obj["attempts"]?.intValue ?? obj["attempt"]?.intValue ?? 0
        var mapped: [String: JSONValue] = [
            "id": .string(id),
            "type": .string(type),
            "state": .string(mapJobState(rawState)),
            "attempts": .number(Double(max(0, attempts))),
            "createdAt": .string(createdAt),
            "updatedAt": .string(updatedAt)
        ]
        if let nextAttemptAt = obj["nextAttemptAt"]?.stringValue, !nextAttemptAt.isEmpty {
            mapped["nextAttemptAt"] = .string(nextAttemptAt)
        }
        if let errStr = obj["error"]?.stringValue, !errStr.isEmpty {
            mapped["error"] = .string(String(errStr.prefix(2048)))
        } else if let errObj = obj["error"]?.objectValue {
            let code = errObj["code"]?.stringValue
            let msg = errObj["message"]?.stringValue
            let combined: String?
            if let code, let msg {
                combined = "\(code): \(msg)"
            } else {
                combined = msg ?? code
            }
            if let combined, !combined.isEmpty {
                mapped["error"] = .string(String(combined.prefix(2048)))
            }
        }
        return .object(mapped)
    }

    private static func mapJobState(_ rawState: String) -> String {
        switch rawState {
        case "queued", "queued_local", "running", "succeeded", "failed", "cancelled", "blocked":
            return rawState
        case "cancel_requested":
            return "running"
        case "unknown_outcome":
            return "failed"
        default:
            return "failed"
        }
    }

    // MARK: - Error Mapping

    static func mapError(_ error: Error) -> SmushError {
        if let smushError = error as? SmushError {
            return smushError
        }
        if error is CancellationError {
            return SmushError(code: .CANCELLED, message: "Request cancelled", retryable: false)
        }
        if let apiError = error as? APIClientError {
            switch apiError {
            case .httpError(let statusCode, let problem):
                return mapHTTPError(statusCode: statusCode, problem: problem)
            case .unauthenticated(let msg):
                return SmushError(code: .DENIED, message: msg, retryable: false)
            case .responseTooLarge:
                return SmushError(code: .QUOTA, message: apiError.localizedDescription, retryable: false)
            case .invalidBaseURL, .insecureBaseURL, .untrustedServerCertificate, .clockSkewTooLarge:
                return SmushError(code: .UNAVAILABLE, message: apiError.localizedDescription, retryable: false)
            case .objectHashMismatch:
                return SmushError(code: .INTERNAL, message: apiError.localizedDescription, retryable: false)
            }
        }
        if let urlError = error as? URLError {
            return mapURLError(urlError)
        }
        let nsError = error as NSError
        if nsError.domain == NSURLErrorDomain {
            return mapURLError(URLError(URLError.Code(rawValue: nsError.code), userInfo: nsError.userInfo))
        }
        return SmushError(code: .INTERNAL, message: error.localizedDescription, retryable: false)
    }

    private static func mapHTTPError(statusCode: Int, problem: SmushError?) -> SmushError {
        let message = problem?.message ?? "HTTP \(statusCode)"
        switch statusCode {
        case 401, 403:
            return SmushError(code: .DENIED, message: message, retryable: false, details: problem?.details)
        case 404:
            return SmushError(code: .NOT_FOUND, message: message, retryable: false, details: problem?.details)
        case 409:
            return SmushError(code: .CONFLICT, message: message, retryable: false, details: problem?.details)
        case 413, 429:
            return SmushError(code: .QUOTA, message: message, retryable: statusCode == 429, details: problem?.details)
        case 400:
            return SmushError(code: .INVALID_ARGUMENT, message: message, retryable: false, details: problem?.details)
        case 422:
            let code: SmushErrorCode = problem?.code == .INCOMPATIBLE ? .INCOMPATIBLE : .INVALID_ARGUMENT
            return SmushError(code: code, message: message, retryable: false, details: problem?.details)
        case 408:
            return SmushError(code: .TIMEOUT, message: message, retryable: true, details: problem?.details)
        case 500...599:
            if let problem {
                switch problem.code {
                case .TIMEOUT:
                    return SmushError(code: .TIMEOUT, message: message, retryable: true, details: problem.details)
                case .UNAVAILABLE:
                    return SmushError(code: .UNAVAILABLE, message: message, retryable: true, details: problem.details)
                case .OFFLINE:
                    return SmushError(code: .OFFLINE, message: message, retryable: true, details: problem.details)
                default:
                    break
                }
            }
            return SmushError(code: .INTERNAL, message: message, retryable: false, details: problem?.details)
        default:
            if let problem {
                return problem
            }
            return SmushError(code: .INTERNAL, message: message, retryable: false)
        }
    }

    private static func mapURLError(_ urlError: URLError) -> SmushError {
        switch urlError.code {
        case .timedOut:
            return SmushError(code: .TIMEOUT, message: urlError.localizedDescription, retryable: true)
        case .notConnectedToInternet,
             .networkConnectionLost,
             .cannotFindHost,
             .cannotConnectToHost,
             .dnsLookupFailed,
             .internationalRoamingOff,
             .callIsActive,
             .dataNotAllowed,
             .resourceUnavailable:
            return SmushError(code: .OFFLINE, message: urlError.localizedDescription, retryable: true)
        case .cancelled:
            return SmushError(code: .CANCELLED, message: urlError.localizedDescription, retryable: false)
        default:
            return SmushError(code: .INTERNAL, message: urlError.localizedDescription, retryable: false)
        }
    }

    private static func isValidLowercaseUUID(_ value: String) -> Bool {
        matchesFullRegex(value, pattern: "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
    }

    private static func matchesFullRegex(_ value: String, pattern: String) -> Bool {
        guard !value.contains("\n"), !value.contains("\r"), !value.contains("\0") else {
            return false
        }
        guard let range = value.range(of: pattern, options: .regularExpression) else {
            return false
        }
        return range == value.startIndex..<value.endIndex
    }
}
