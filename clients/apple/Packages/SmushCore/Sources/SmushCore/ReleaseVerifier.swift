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
        for key in trustKeys where key.status == "active" {
            map[key.keyId] = try publicKey(fromBase64: key.publicKey)
        }
        return map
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
        guard manifest.generation >= 1 else {
            throw ReleaseVerificationError.invalidManifestFields("generation must be >= 1")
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
        if let expectedTarget, !manifest.targets.contains(expectedTarget) {
            throw ReleaseVerificationError.incompatibleTarget(
                expected: expectedTarget,
                actual: manifest.targets
            )
        }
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
