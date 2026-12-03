import Foundation
import Security

public struct ServerSession: Codable, Sendable, Equatable {
    public var serverURL: String
    public var deviceId: String?
    public var accessToken: String?
    public var refreshToken: String?
    public var trustKeys: [TrustKey]

    public init(
        serverURL: String,
        deviceId: String? = nil,
        accessToken: String? = nil,
        refreshToken: String? = nil,
        trustKeys: [TrustKey] = []
    ) {
        self.serverURL = serverURL
        self.deviceId = deviceId
        self.accessToken = accessToken
        self.refreshToken = refreshToken
        self.trustKeys = trustKeys
    }

    public var isPaired: Bool {
        deviceId != nil && accessToken != nil
    }
}

public actor ServerStore {
    private let service: String
    private let account: String
    private var memoryFallback: ServerSession?

    public init(service: String = "dev.smush.server-session", account: String = "default") {
        self.service = service
        self.account = account
    }

    public func load() -> ServerSession? {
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
        let deleteQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account
        ]
        SecItemDelete(deleteQuery as CFDictionary)
    }
}
