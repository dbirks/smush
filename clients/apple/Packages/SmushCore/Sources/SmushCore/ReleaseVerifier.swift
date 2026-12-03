import CryptoKit
import Foundation

public enum ReleaseVerificationError: Error, LocalizedError, Sendable, Equatable {
    case unsupportedAlgorithm(String)
    case untrustedKey(keyId: String)
    case invalidPublicKey
    case invalidSignatureEncoding
    case invalidSignature
    case invalidManifestJSON(String)
    case invalidManifestFields(String)
    case incompatibleTarget(expected: String, actual: [String])
    case objectHashMismatch(expected: String, actual: String)
    case objectSizeMismatch(expected: Int64, actual: Int64)

    public var errorDescription: String? {
        switch self {
        case .unsupportedAlgorithm(let alg):
            return "Unsupported release signature algorithm: \(alg)"
        case .untrustedKey(let keyId):
            return "Release signed by untrusted keyId: \(keyId)"
        case .invalidPublicKey:
            return "Invalid Ed25519 public key"
        case .invalidSignatureEncoding:
            return "Invalid base64 Ed25519 signature"
        case .invalidSignature:
            return "Ed25519 manifest signature verification failed"
        case .invalidManifestJSON(let msg):
            return "Invalid manifest JSON: \(msg)"
        case .invalidManifestFields(let msg):
            return "Invalid manifest fields: \(msg)"
        case .incompatibleTarget(let expected, let actual):
            return "Release targets \(actual) do not include \(expected)"
        case .objectHashMismatch(let expected, let actual):
            return "Object hash mismatch: expected \(expected), got \(actual)"
        case .objectSizeMismatch(let expected, let actual):
            return "Object byte count mismatch: expected \(expected), got \(actual)"
        }
    }
}

public enum ReleaseVerifier {
    public static func publicKey(fromBase64 base64: String) throws -> Curve25519.Signing.PublicKey {
        guard let raw = Data(base64Encoded: base64), raw.count == 32 else {
            throw ReleaseVerificationError.invalidPublicKey
        }
        return try Curve25519.Signing.PublicKey(rawRepresentation: raw)
    }

    /// Computes keyId matching internal/store/migrations/001_init.sql:
    /// base64url(sha256(rawPublicKey)[0..<16]).
    public static func keyId(for publicKey: Curve25519.Signing.PublicKey) -> String {
        let digest = Data(SHA256.hash(data: publicKey.rawRepresentation))
        return digest.prefix(16).base64URLEncodedString()
    }

    public static func buildKeyMap(from trustKeys: [TrustKey]) throws -> [String: Curve25519.Signing.PublicKey] {
        var map: [String: Curve25519.Signing.PublicKey] = [:]
        // Include both active and retired pinned keys so previously signed generations remain verifiable (A-03),
        // while excluding explicitly revoked keys.
        for key in trustKeys where key.status != "revoked" {
            map[key.keyId] = try publicKey(fromBase64: key.publicKey)
        }
        return map
    }

    /// Resolves trusted keys strictly from the pinned trust root established during pairing (A-03).
    /// Never silently trusts new keys from sync responses once keys are pinned.
    public static func pinnedKeyMap(pinned: [TrustKey]) throws -> [String: Curve25519.Signing.PublicKey] {
        guard !pinned.isEmpty else {
            return [:]
        }
        return try buildKeyMap(from: pinned)
    }

    /// Verifies the detached Ed25519 signature over the raw UTF-8 bytes of `signedRelease.manifest`
    /// BEFORE parsing the JSON manifest.
    public static func verify(
        signedRelease: SignedRelease,
        trustedKeys: [String: Curve25519.Signing.PublicKey],
        expectedTarget: String? = nil
    ) throws -> ReleaseManifest {
        guard signedRelease.alg == "Ed25519" else {
            throw ReleaseVerificationError.unsupportedAlgorithm(signedRelease.alg)
        }
        guard let publicKey = trustedKeys[signedRelease.keyId] else {
            throw ReleaseVerificationError.untrustedKey(keyId: signedRelease.keyId)
        }
        guard let sigData = Data(base64Encoded: signedRelease.signature), sigData.count == 64 else {
            throw ReleaseVerificationError.invalidSignatureEncoding
        }

        let manifestBytes = Data(signedRelease.manifest.utf8)
        guard publicKey.isValidSignature(sigData, for: manifestBytes) else {
            throw ReleaseVerificationError.invalidSignature
        }

        let manifest: ReleaseManifest
        do {
            manifest = try JSONDecoder().decode(ReleaseManifest.self, from: manifestBytes)
        } catch {
            throw ReleaseVerificationError.invalidManifestJSON(error.localizedDescription)
        }

        try validateManifest(manifest, expectedTarget: expectedTarget)
        return manifest
    }

    public static func validateManifest(
        _ manifest: ReleaseManifest,
        expectedTarget: String? = nil
    ) throws {
        guard manifest.schemaVersion == 1 else {
            throw ReleaseVerificationError.invalidManifestFields("schemaVersion must be 1")
        }
        guard manifest.uiProtocolVersion == 1 else {
            throw ReleaseVerificationError.invalidManifestFields("uiProtocolVersion must be 1")
        }
        guard manifest.appId.count <= 128, matches(manifest.appId, pattern: "^[a-z0-9]+(\\.[a-z0-9-]+)+$") else {
            throw ReleaseVerificationError.invalidManifestFields("invalid appId")
        }
        guard manifest.generation >= 1 else {
            throw ReleaseVerificationError.invalidManifestFields("generation must be >= 1")
        }
        guard matches(manifest.entryObject, pattern: "^sha256:[0-9a-f]{64}$") else {
            throw ReleaseVerificationError.invalidManifestFields("invalid entryObject hash")
        }
        guard manifest.entryBytes >= 1 && manifest.entryBytes <= 10_485_760 else {
            throw ReleaseVerificationError.invalidManifestFields("entryBytes out of bounds")
        }
        guard manifest.entryKind == "script" || manifest.entryKind == "react" else {
            throw ReleaseVerificationError.invalidManifestFields("invalid entryKind")
        }
        guard !manifest.targets.isEmpty else {
            throw ReleaseVerificationError.invalidManifestFields("targets cannot be empty")
        }
        guard manifest.assets.count <= 256 else {
            throw ReleaseVerificationError.invalidManifestFields("too many assets")
        }
        for asset in manifest.assets {
            guard asset.path.count <= 128,
                  !asset.path.contains(".."),
                  matches(asset.path, pattern: "^[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)*$") else {
                throw ReleaseVerificationError.invalidManifestFields("invalid asset path: \(asset.path)")
            }
            guard matches(asset.hash, pattern: "^sha256:[0-9a-f]{64}$") else {
                throw ReleaseVerificationError.invalidManifestFields("invalid asset hash for \(asset.path)")
            }
            guard asset.bytes >= 0 && asset.bytes <= 10_485_760 else {
                throw ReleaseVerificationError.invalidManifestFields("asset bytes out of bounds for \(asset.path)")
            }
        }
        guard manifest.requestedCapabilities.count <= 64 else {
            throw ReleaseVerificationError.invalidManifestFields("too many requestedCapabilities")
        }
        for cap in manifest.requestedCapabilities {
            guard matches(cap, pattern: "^[a-z][a-zA-Z]*(\\.[a-z][a-zA-Z]*)?$") else {
                throw ReleaseVerificationError.invalidManifestFields("invalid capability id: \(cap)")
            }
        }
        if let expectedTarget, !manifest.targets.contains(expectedTarget) {
            throw ReleaseVerificationError.incompatibleTarget(
                expected: expectedTarget,
                actual: manifest.targets
            )
        }
    }

    private static func matches(_ value: String, pattern: String) -> Bool {
        guard let range = value.range(of: pattern, options: .regularExpression) else {
            return false
        }
        return range == value.startIndex..<value.endIndex
    }

    public static func verifyObject(
        data: Data,
        expectedHash: String,
        expectedBytes: Int64? = nil
    ) throws {
        if let expectedBytes {
            let actualBytes = Int64(data.count)
            guard actualBytes == expectedBytes else {
                throw ReleaseVerificationError.objectSizeMismatch(expected: expectedBytes, actual: actualBytes)
            }
        }
        let actualHash = "sha256:" + data.sha256Hex()
        guard actualHash == expectedHash else {
            throw ReleaseVerificationError.objectHashMismatch(expected: expectedHash, actual: actualHash)
        }
    }
}
