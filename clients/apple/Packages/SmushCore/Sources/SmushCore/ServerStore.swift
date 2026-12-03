import Foundation
import Security

public enum ServerStoreError: Error, LocalizedError, Sendable, Equatable {
    case keychainError(OSStatus)
    case encodingFailed
    case decodingFailed

    public var errorDescription: String? {
        switch self {
        case .keychainError(let status):
            return "Keychain session error status: \(status)"
        case .encodingFailed:
            return "Failed to encode server session"
        case .decodingFailed:
            return "Stored server session in Keychain is corrupt"
        }
    }
}

public struct ServerSession: Codable, Sendable, Equatable {
    public var serverURL: String
    public var serverId: String?
    public var deviceId: String?
    public var accessToken: String?
    public var refreshToken: String?
    public var accessTokenExpiresAt: Date?
    public var trustKeys: [TrustKey]
    public var serverSPKIPin: String?

    public init(
        serverURL: String,
        serverId: String? = nil,
        deviceId: String? = nil,
        accessToken: String? = nil,
        refreshToken: String? = nil,
        accessTokenExpiresAt: Date? = nil,
        trustKeys: [TrustKey] = [],
        serverSPKIPin: String? = nil
    ) {
        self.serverURL = serverURL
        self.serverId = serverId
        self.deviceId = deviceId
        self.accessToken = accessToken
        self.refreshToken = refreshToken
        self.accessTokenExpiresAt = accessTokenExpiresAt
        self.trustKeys = trustKeys
        self.serverSPKIPin = serverSPKIPin
    }

    public var isPaired: Bool {
        deviceId != nil && accessToken != nil
    }
}

public actor ServerStore {
    private let service: String
    private let account: String
    private let inMemoryOnly: Bool
    private let keychain: any KeychainAccessing
    private var memoryFallback: ServerSession?

    public init(
        service: String = "dev.smush.server-session",
        account: String = "default",
        inMemoryOnly: Bool = false,
        keychain: any KeychainAccessing = SystemKeychainAccess.shared
    ) {
        self.service = service
        self.account = account
        self.inMemoryOnly = inMemoryOnly
        self.keychain = keychain
    }

    public func load() throws -> ServerSession? {
        if inMemoryOnly {
            return memoryFallback
        }
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true
        ]

        let (status, item) = keychain.copyMatching(query)
        if status == errSecItemNotFound {
            return nil
        }
        guard status == errSecSuccess else {
            throw ServerStoreError.keychainError(status)
        }
        guard let data = item as? Data,
              let session = try? JSONDecoder().decode(ServerSession.self, from: data) else {
            throw ServerStoreError.decodingFailed
        }
        memoryFallback = session
        return session
    }

    public func save(_ session: ServerSession) throws {
        if inMemoryOnly {
            memoryFallback = session
            return
        }
        let data: Data
        do {
            data = try JSONEncoder().encode(session)
        } catch {
            throw ServerStoreError.encodingFailed
        }

        let matchQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account
        ]
        let updateAttributes: [String: Any] = [
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
            kSecValueData as String: data
        ]
        let updateStatus = keychain.update(matchQuery, attributesToUpdate: updateAttributes)
        if updateStatus == errSecSuccess {
            memoryFallback = session
            return
        }
        guard updateStatus == errSecItemNotFound else {
            throw ServerStoreError.keychainError(updateStatus)
        }

        var addQuery = matchQuery
        addQuery[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        addQuery[kSecValueData as String] = data
        let addStatus = keychain.add(addQuery)
        guard addStatus == errSecSuccess else {
            throw ServerStoreError.keychainError(addStatus)
        }
        memoryFallback = session
    }

    public func wipeCredentials() throws {
        memoryFallback = nil
        if inMemoryOnly {
            return
        }
        let deleteQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account
        ]
        let status = keychain.delete(deleteQuery)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            throw ServerStoreError.keychainError(status)
        }
    }
}
