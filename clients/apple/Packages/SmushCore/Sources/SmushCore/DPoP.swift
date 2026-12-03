import CryptoKit
import Foundation

public enum DPoPError: Error, LocalizedError, Sendable, Equatable {
    case invalidURL
    case invalidTokenFormat
    case unsupportedHeader(String)
    case invalidSignature
    case claimMismatch(String)

    public var errorDescription: String? {
        switch self {
        case .invalidURL:
            return "Invalid URL for DPoP htu claim"
        case .invalidTokenFormat:
            return "Malformed DPoP JWS"
        case .unsupportedHeader(let msg):
            return "Unsupported DPoP header: \(msg)"
        case .invalidSignature:
            return "Invalid DPoP ES256 signature"
        case .claimMismatch(let msg):
            return "DPoP claim mismatch: \(msg)"
        }
    }
}

public enum DPoP {
    public struct Header: Codable, Sendable, Equatable {
        public let typ: String
        public let alg: String
        public let jwk: ECJWK

        public init(typ: String = "dpop+jwt", alg: String = "ES256", jwk: ECJWK) {
            self.typ = typ
            self.alg = alg
            self.jwk = jwk
        }
    }

    public struct Claims: Codable, Sendable, Equatable {
        public let jti: String
        public let htm: String
        public let htu: String
        public let iat: Int
        public let ath: String?
        public let nonce: String?

        public init(
            jti: String,
            htm: String,
            htu: String,
            iat: Int,
            ath: String? = nil,
            nonce: String? = nil
        ) {
            self.jti = jti
            self.htm = htm
            self.htu = htu
            self.iat = iat
            self.ath = ath
            self.nonce = nonce
        }
    }

    public struct VerifiedProof: Sendable, Equatable {
        public let header: Header
        public let claims: Claims
        public let thumbprint: String
    }

    /// Normalizes a URL to the RFC 9449 `htu` claim (scheme, authority, path without query or fragment).
    public static func normalizeHTU(_ url: URL) throws -> String {
        guard var components = URLComponents(url: url, resolvingAgainstBaseURL: false),
              let scheme = components.scheme?.lowercased(),
              let host = components.host?.lowercased(),
              !scheme.isEmpty, !host.isEmpty else {
            throw DPoPError.invalidURL
        }
        components.scheme = scheme
        components.host = host
        components.query = nil
        components.fragment = nil
        if components.path.isEmpty {
            components.path = "/"
        }
        guard let normalized = components.string else {
            throw DPoPError.invalidURL
        }
        return normalized
    }

    public static func accessTokenHash(_ accessToken: String) -> String {
        let digest = Data(SHA256.hash(data: Data(accessToken.utf8)))
        return digest.base64URLEncodedString()
    }

    public static func makeProof(
        key: DeviceKey,
        method: String,
        url: URL,
        accessToken: String? = nil,
        nonce: String? = nil,
        issuedAt: Date = Date(),
        jti: String = UUID().uuidString.lowercased()
    ) throws -> String {
        let header = Header(typ: "dpop+jwt", alg: "ES256", jwk: key.publicJWK)
        let htu = try normalizeHTU(url)
        let ath = accessToken.map(accessTokenHash)
        let claims = Claims(
            jti: jti,
            htm: method.uppercased(),
            htu: htu,
            iat: Int(issuedAt.timeIntervalSince1970),
            ath: ath,
            nonce: nonce
        )

        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        let headerB64 = try encoder.encode(header).base64URLEncodedString()
        let claimsB64 = try encoder.encode(claims).base64URLEncodedString()
        let signingInput = "\(headerB64).\(claimsB64)"
        let rawSignature = try key.sign(Data(signingInput.utf8))
        let sigB64 = rawSignature.base64URLEncodedString()
        return "\(signingInput).\(sigB64)"
    }

    public static func verifyProof(
        _ jwt: String,
        expectedMethod: String? = nil,
        expectedURL: URL? = nil,
        expectedAccessToken: String? = nil
    ) throws -> VerifiedProof {
        let parts = jwt.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 3,
              let headerData = Data(base64URLEncoded: String(parts[0])),
              let claimsData = Data(base64URLEncoded: String(parts[1])),
              let sigData = Data(base64URLEncoded: String(parts[2])) else {
            throw DPoPError.invalidTokenFormat
        }

        let decoder = JSONDecoder()
        let header = try decoder.decode(Header.self, from: headerData)
        guard header.typ == "dpop+jwt" else {
            throw DPoPError.unsupportedHeader("typ must be dpop+jwt")
        }
        guard header.alg == "ES256" else {
            throw DPoPError.unsupportedHeader("alg must be ES256")
        }

        let pubKey = try header.jwk.publicKey()
        guard sigData.count == 64 else {
            throw DPoPError.invalidSignature
        }
        let signature = try P256.Signing.ECDSASignature(rawRepresentation: sigData)
        let signingInput = Data("\(parts[0]).\(parts[1])".utf8)
        guard pubKey.isValidSignature(signature, for: signingInput) else {
            throw DPoPError.invalidSignature
        }

        let claims = try decoder.decode(Claims.self, from: claimsData)
        if let expectedMethod, claims.htm != expectedMethod.uppercased() {
            throw DPoPError.claimMismatch("htm expected \(expectedMethod.uppercased()), got \(claims.htm)")
        }
        if let expectedURL {
            let expectedHTU = try normalizeHTU(expectedURL)
            if claims.htu != expectedHTU {
                throw DPoPError.claimMismatch("htu expected \(expectedHTU), got \(claims.htu)")
            }
        }
        if let expectedAccessToken {
            let expectedATH = accessTokenHash(expectedAccessToken)
            if claims.ath != expectedATH {
                throw DPoPError.claimMismatch("ath mismatch")
            }
        }

        return VerifiedProof(
            header: header,
            claims: claims,
            thumbprint: header.jwk.thumbprint()
        )
    }
}
