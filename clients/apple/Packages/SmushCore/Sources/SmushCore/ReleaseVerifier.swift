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
    case invalidRotationStatement(String)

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
        case .invalidRotationStatement(let msg):
            return "Invalid key rotation statement: \(msg)"
        }
    }
}

public enum ReleaseVerifier {
    public static let rotationStatementType = "smush.key-rotation"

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

    /// Verifies an ordered chain of old-key-signed rotation statements (A-03) against `pinnedKeys`,
    /// returning the updated pinned `TrustKey` list on full chain success.
    /// Rejects the entire chain if any statement fails signature, key-ID, schema, or timestamp checks.
    public static func applyRotationChain(
        _ statements: [RotationStatement],
        to pinnedKeys: [TrustKey],
        now: Date = Date()
    ) throws -> [TrustKey] {
        guard !statements.isEmpty else {
            return pinnedKeys
        }

        var orderedIds: [String] = []
        var keysById: [String: TrustKey] = [:]
        var publicKeys: [String: Curve25519.Signing.PublicKey] = [:]

        for key in pinnedKeys {
            if keysById[key.keyId] == nil {
                orderedIds.append(key.keyId)
            }
            keysById[key.keyId] = key
            if key.status != "revoked" {
                publicKeys[key.keyId] = try publicKey(fromBase64: key.publicKey)
            }
        }

        let allowedFields: Set<String> = ["type", "newKeyId", "newPublicKey", "previousKeyId", "notBefore"]
        for stmt in statements {
            guard !stmt.statementBytes.isEmpty else {
                throw ReleaseVerificationError.invalidRotationStatement("empty rotation statement")
            }
            guard let sigData = Data(base64Encoded: stmt.signature), sigData.count == 64 else {
                throw ReleaseVerificationError.invalidSignatureEncoding
            }

            let rawObject: [String: JSONValue]
            let payload: RotationPayload
            do {
                rawObject = try JSONDecoder().decode([String: JSONValue].self, from: stmt.statementBytes)
                for field in rawObject.keys where !allowedFields.contains(field) {
                    throw ReleaseVerificationError.invalidRotationStatement("unexpected field '\(field)'")
                }
                payload = try JSONDecoder().decode(RotationPayload.self, from: stmt.statementBytes)
            } catch let err as ReleaseVerificationError {
                throw err
            } catch {
                throw ReleaseVerificationError.invalidRotationStatement(error.localizedDescription)
            }

            guard payload.type == rotationStatementType else {
                throw ReleaseVerificationError.invalidRotationStatement("unsupported type '\(payload.type)'")
            }
            guard !payload.previousKeyId.isEmpty, !payload.newKeyId.isEmpty else {
                throw ReleaseVerificationError.invalidRotationStatement("missing keyId")
            }
            guard payload.newKeyId != payload.previousKeyId else {
                throw ReleaseVerificationError.invalidRotationStatement("newKeyId must differ from previousKeyId")
            }
            guard let notBeforeDate = parseRFC3339Timestamp(payload.notBefore) else {
                throw ReleaseVerificationError.invalidRotationStatement("invalid notBefore timestamp '\(payload.notBefore)'")
            }
            guard notBeforeDate <= now else {
                throw ReleaseVerificationError.invalidRotationStatement("rotation notBefore '\(payload.notBefore)' is in the future")
            }

            guard let previousPub = publicKeys[payload.previousKeyId] else {
                throw ReleaseVerificationError.untrustedKey(keyId: payload.previousKeyId)
            }
            guard previousPub.isValidSignature(sigData, for: stmt.statementBytes) else {
                throw ReleaseVerificationError.invalidSignature
            }

            let newPub = try publicKey(fromBase64: payload.newPublicKey)
            let derivedId = keyId(for: newPub)
            guard payload.newKeyId == derivedId else {
                throw ReleaseVerificationError.invalidRotationStatement(
                    "newKeyId '\(payload.newKeyId)' does not match newPublicKey thumbprint '\(derivedId)'"
                )
            }

            if let existingNew = keysById[payload.newKeyId], existingNew.status == "revoked" {
                throw ReleaseVerificationError.invalidRotationStatement("cannot rotate to revoked key '\(payload.newKeyId)'")
            }
            if let existingNew = keysById[payload.newKeyId], existingNew.publicKey != payload.newPublicKey {
                throw ReleaseVerificationError.invalidRotationStatement("conflicting public key for '\(payload.newKeyId)'")
            }

            if let prev = keysById[payload.previousKeyId], prev.status != "revoked" {
                keysById[payload.previousKeyId] = TrustKey(
                    keyId: prev.keyId,
                    publicKey: prev.publicKey,
                    status: "retired"
                )
            }

            if let existingNew = keysById[payload.newKeyId] {
                if existingNew.status != "retired" {
                    keysById[payload.newKeyId] = TrustKey(
                        keyId: payload.newKeyId,
                        publicKey: payload.newPublicKey,
                        status: "active"
                    )
                }
            } else {
                orderedIds.append(payload.newKeyId)
                keysById[payload.newKeyId] = TrustKey(
                    keyId: payload.newKeyId,
                    publicKey: payload.newPublicKey,
                    status: "active"
                )
            }
            publicKeys[payload.newKeyId] = newPub
        }

        return orderedIds.compactMap { keysById[$0] }
    }

    private static func parseRFC3339Timestamp(_ value: String) -> Date? {
        let withFrac = ISO8601DateFormatter()
        withFrac.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = withFrac.date(from: value) {
            return date
        }
        let plain = ISO8601DateFormatter()
        plain.formatOptions = [.withInternetDateTime]
        return plain.date(from: value)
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
