import Foundation
import Security

public struct ServerSession: Codable, Sendable, Equatable {
    public var serverURL: String
    public var serverId: String?
    public var deviceId: String?
    public var accessToken: String?
    public var refreshToken: String?
    public var accessTokenExpiresAt: Date?
    public var trustKeys: [TrustKey]

    public init(
        serverURL: String,
        serverId: String? = nil,
        deviceId: String? = nil,
        accessToken: String? = nil,
        refreshToken: String? = nil,
        accessTokenExpiresAt: Date? = nil,
        trustKeys: [TrustKey] = []
    ) {
        self.serverURL = serverURL
        self.serverId = serverId
        self.deviceId = deviceId
        self.accessToken = accessToken
        self.refreshToken = refreshToken
        self.accessTokenExpiresAt = accessTokenExpiresAt
        self.trustKeys = trustKeys
    }

    public var isPaired: Bool {
        deviceId != nil && accessToken != nil
    }
}

public actor ServerStore {
    private let service: String
    private let account: String
    private let inMemoryOnly: Bool
    private var memoryFallback: ServerSession?

    public init(
        service: String = "dev.smush.server-session",
        account: String = "default",
        inMemoryOnly: Bool = false
    ) {
        self.service = service
        self.account = account
        self.inMemoryOnly = inMemoryOnly
    }

    public func load() -> ServerSession? {
        if inMemoryOnly {
            return memoryFallback
        }
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true
        ]

        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        if status == errSecSuccess, let data = item as? Data,
           let session = try? JSONDecoder().decode(ServerSession.self, from: data) {
            return session
        }
        return memoryFallback
    }

    public func save(_ session: ServerSession) {
        memoryFallback = session
        if inMemoryOnly {
            return
        }
        guard let data = try? JSONEncoder().encode(session) else { return }

        let deleteQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account
        ]
        SecItemDelete(deleteQuery as CFDictionary)

        let addQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
            kSecValueData as String: data
        ]
        _ = SecItemAdd(addQuery as CFDictionary, nil)
    }

    public func wipeCredentials() {
        memoryFallback = nil
        if inMemoryOnly {
            return
        }
        let deleteQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account
        ]
        SecItemDelete(deleteQuery as CFDictionary)
    }
}
