import CryptoKit
import Foundation
import Security

public enum KeyStorageKind: String, Codable, Sendable, Equatable {
    case secureEnclave
    case keychainSoftware
    case ephemeralSoftware

    public var isHardwareBacked: Bool {
        self == .secureEnclave
    }
}

public struct ECJWK: Codable, Sendable, Equatable {
    public let kty: String
    public let crv: String
    public let x: String
    public let y: String

    private enum CodingKeys: String, CodingKey {
        case kty, crv, x, y
    }

    private struct DynamicCodingKey: CodingKey {
        let stringValue: String
        let intValue: Int?
        init?(stringValue: String) {
            self.stringValue = stringValue
            self.intValue = nil
        }
        init?(intValue: Int) {
            return nil
        }
    }

    public init(kty: String = "EC", crv: String = "P-256", x: String, y: String) {
        self.kty = kty
        self.crv = crv
        self.x = x
        self.y = y
    }

    public init(from decoder: Decoder) throws {
        let rawContainer = try decoder.container(keyedBy: DynamicCodingKey.self)
        let allowed: Set<String> = ["kty", "crv", "x", "y"]
        for key in rawContainer.allKeys where !allowed.contains(key.stringValue) {
            throw DeviceKeyError.invalidPublicKey
        }
        let container = try decoder.container(keyedBy: CodingKeys.self)
        self.kty = try container.decode(String.self, forKey: .kty)
        self.crv = try container.decode(String.self, forKey: .crv)
        self.x = try container.decode(String.self, forKey: .x)
        self.y = try container.decode(String.self, forKey: .y)
    }

    /// RFC 7638 JWK SHA-256 thumbprint for EC P-256 (`crv`, `kty`, `x`, `y` sorted).
    public func thumbprint() -> String {
        let canonical = "{\"crv\":\"\(crv)\",\"kty\":\"\(kty)\",\"x\":\"\(x)\",\"y\":\"\(y)\"}"
        let digest = Data(SHA256.hash(data: Data(canonical.utf8)))
        return digest.base64URLEncodedString()
    }

    public func publicKey() throws -> P256.Signing.PublicKey {
        guard kty == "EC", crv == "P-256",
              let xData = Data(base64URLEncoded: x), xData.count == 32,
              let yData = Data(base64URLEncoded: y), yData.count == 32 else {
            throw DeviceKeyError.invalidPublicKey
        }
        var x963 = Data([0x04])
        x963.append(xData)
        x963.append(yData)
        return try P256.Signing.PublicKey(x963Representation: x963)
    }
}

public enum DeviceKeyError: Error, LocalizedError, Sendable, Equatable {
    case invalidPublicKey
    case invalidPrivateKey
    case signingFailed(String)
    case keychainError(OSStatus)
    case persistenceUnavailable(String)

    public var errorDescription: String? {
        switch self {
        case .invalidPublicKey:
            return "Invalid P-256 public key"
        case .invalidPrivateKey:
            return "Stored P-256 device identity key is invalid"
        case .signingFailed(let msg):
            return "P-256 signing failed: \(msg)"
        case .keychainError(let status):
            return "Keychain error status: \(status)"
        case .persistenceUnavailable(let msg):
            return "Persistent device identity unavailable: \(msg)"
        }
    }
}

public protocol KeychainAccessing: Sendable {
    func copyMatching(_ query: [String: Any]) -> (status: OSStatus, item: AnyObject?)
    func add(_ attributes: [String: Any]) -> OSStatus
    func update(_ query: [String: Any], attributesToUpdate: [String: Any]) -> OSStatus
    func delete(_ query: [String: Any]) -> OSStatus
}

public struct SystemKeychainAccess: KeychainAccessing {
    public static let shared = SystemKeychainAccess()

    public init() {}

    public func copyMatching(_ query: [String: Any]) -> (status: OSStatus, item: AnyObject?) {
        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        return (status, item as AnyObject?)
    }

    public func add(_ attributes: [String: Any]) -> OSStatus {
        SecItemAdd(attributes as CFDictionary, nil)
    }

    public func update(_ query: [String: Any], attributesToUpdate: [String: Any]) -> OSStatus {
        SecItemUpdate(query as CFDictionary, attributesToUpdate as CFDictionary)
    }

    public func delete(_ query: [String: Any]) -> OSStatus {
        SecItemDelete(query as CFDictionary)
    }
}

/// P-256 device identity key backed by Secure Enclave when available,
/// falling back to Keychain software storage (or ephemeral in unentitled tests)
/// with `storageKind` explicitly recorded (A-01).
public final class DeviceKey: @unchecked Sendable {
    private enum Backing {
        case secureEnclave(SecKey)
        case software(P256.Signing.PrivateKey)
    }

    public let storageKind: KeyStorageKind
    public let publicJWK: ECJWK
    public let thumbprint: String

    private let backing: Backing
    private let lock = NSLock()

    public var isHardwareBacked: Bool {
        storageKind.isHardwareBacked
    }

    /// First 16 characters of the RFC 7638 thumbprint grouped in 4s (`xxxx-xxxx-xxxx-xxxx`)
    /// to match admin enrollment listings (`GET /admin/enrollments`).
    public var formattedFingerprint: String {
        let prefix16 = String(thumbprint.prefix(16))
        var groups: [String] = []
        var idx = prefix16.startIndex
        while idx < prefix16.endIndex {
            let next = prefix16.index(idx, offsetBy: 4, limitedBy: prefix16.endIndex) ?? prefix16.endIndex
            groups.append(String(prefix16[idx..<next]))
            idx = next
        }
        return groups.joined(separator: "-")
    }

    private init(backing: Backing, storageKind: KeyStorageKind, publicKey: P256.Signing.PublicKey) throws {
        self.backing = backing
        self.storageKind = storageKind
        let jwk = try Self.makeJWK(from: publicKey)
        self.publicJWK = jwk
        self.thumbprint = jwk.thumbprint()
    }

    public static func ephemeralForTesting() -> DeviceKey {
        let priv = P256.Signing.PrivateKey()
        // Forced try is safe because P256.Signing.PrivateKey always yields a valid 65-byte x963 key.
        return try! DeviceKey(backing: .software(priv), storageKind: .ephemeralSoftware, publicKey: priv.publicKey)
    }

    public static func loadOrCreate(
        tag: String = "dev.smush.device-key",
        keychain: any KeychainAccessing = SystemKeychainAccess.shared
    ) throws -> DeviceKey {
        #if !targetEnvironment(simulator)
        if SecureEnclave.isAvailable {
            do {
                return try loadOrCreateSecureEnclaveKey(tag: tag, keychain: keychain)
            } catch let error as DeviceKeyError {
                if case .keychainError(let status) = error, status == errSecInteractionNotAllowed {
                    throw error
                }
                // Fall back to Keychain-backed software key if Secure Enclave is unavailable/unentitled,
                // never to an ephemeral key.
            }
        }
        #endif

        return try loadOrCreateKeychainSoftwareKey(account: tag, keychain: keychain)
    }

    /// Signs `data` with ES256 (ECDSA P-256 + SHA-256) and returns the 64-byte raw `r || s` signature.
    public func sign(_ data: Data) throws -> Data {
        lock.lock()
        defer { lock.unlock() }

        switch backing {
        case .software(let privKey):
            let sig = try privKey.signature(for: data)
            return sig.rawRepresentation

        case .secureEnclave(let secKey):
            var cfError: Unmanaged<CFError>?
            guard let derData = SecKeyCreateSignature(
                secKey,
                .ecdsaSignatureMessageX962SHA256,
                data as CFData,
                &cfError
            ) as Data? else {
                let message = cfError?.takeRetainedValue().localizedDescription ?? "SecKeyCreateSignature failed"
                throw DeviceKeyError.signingFailed(message)
            }
            let sig = try P256.Signing.ECDSASignature(derRepresentation: derData)
            return sig.rawRepresentation
        }
    }

    private static func makeJWK(from publicKey: P256.Signing.PublicKey) throws -> ECJWK {
        let x963 = publicKey.x963Representation
        guard x963.count == 65, x963.first == 0x04 else {
            throw DeviceKeyError.invalidPublicKey
        }
        let x = x963.subdata(in: 1..<33).base64URLEncodedString()
        let y = x963.subdata(in: 33..<65).base64URLEncodedString()
        return ECJWK(x: x, y: y)
    }

    private static func loadOrCreateSecureEnclaveKey(
        tag: String,
        keychain: any KeychainAccessing
    ) throws -> DeviceKey {
        let tagData = Data(tag.utf8)
        let query: [String: Any] = [
            kSecClass as String: kSecClassKey,
            kSecAttrApplicationTag as String: tagData,
            kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
            kSecReturnRef as String: true
        ]

        let (status, item) = keychain.copyMatching(query)
        let secKey: SecKey
        if status == errSecSuccess,
           let existing = item,
           CFGetTypeID(existing) == SecKeyGetTypeID() {
            // Safe cast guarded by CoreFoundation SecKeyGetTypeID check.
            secKey = (existing as! SecKey)
        } else if status == errSecItemNotFound {
            var accessError: Unmanaged<CFError>?
            guard let access = SecAccessControlCreateWithFlags(
                kCFAllocatorDefault,
                kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
                .privateKeyUsage,
                &accessError
            ) else {
                throw DeviceKeyError.signingFailed(
                    accessError?.takeRetainedValue().localizedDescription ?? "SecAccessControl failed"
                )
            }

            let attrs: [String: Any] = [
                kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
                kSecAttrKeySizeInBits as String: 256,
                kSecAttrTokenID as String: kSecAttrTokenIDSecureEnclave,
                kSecPrivateKeyAttrs as String: [
                    kSecAttrIsPermanent as String: true,
                    kSecAttrApplicationTag as String: tagData,
                    kSecAttrAccessControl as String: access
                ] as [String: Any]
            ]

            var createError: Unmanaged<CFError>?
            guard let created = SecKeyCreateRandomKey(attrs as CFDictionary, &createError) else {
                throw DeviceKeyError.signingFailed(
                    createError?.takeRetainedValue().localizedDescription ?? "SecKeyCreateRandomKey failed"
                )
            }
            secKey = created
        } else {
            throw DeviceKeyError.keychainError(status)
        }

        var pubError: Unmanaged<CFError>?
        guard let pubSecKey = SecKeyCopyPublicKey(secKey),
              let x963 = SecKeyCopyExternalRepresentation(pubSecKey, &pubError) as Data? else {
            throw DeviceKeyError.invalidPublicKey
        }
        let p256Pub = try P256.Signing.PublicKey(x963Representation: x963)
        return try DeviceKey(backing: .secureEnclave(secKey), storageKind: .secureEnclave, publicKey: p256Pub)
    }

    private static func loadOrCreateKeychainSoftwareKey(
        account: String,
        keychain: any KeychainAccessing
    ) throws -> DeviceKey {
        let service = "dev.smush.device-key.software"
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true
        ]

        let (status, item) = keychain.copyMatching(query)
        if status == errSecSuccess {
            guard let rawData = item as? Data,
                  let privKey = try? P256.Signing.PrivateKey(rawRepresentation: rawData) else {
                throw DeviceKeyError.invalidPrivateKey
            }
            return try DeviceKey(backing: .software(privKey), storageKind: .keychainSoftware, publicKey: privKey.publicKey)
        }
        guard status == errSecItemNotFound else {
            throw DeviceKeyError.keychainError(status)
        }

        let privKey = P256.Signing.PrivateKey()
        let rawData = privKey.rawRepresentation
        let addQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
            kSecValueData as String: rawData
        ]
        let addStatus = keychain.add(addQuery)
        guard addStatus == errSecSuccess else {
            throw DeviceKeyError.keychainError(addStatus)
        }
        return try DeviceKey(backing: .software(privKey), storageKind: .keychainSoftware, publicKey: privKey.publicKey)
    }
}
