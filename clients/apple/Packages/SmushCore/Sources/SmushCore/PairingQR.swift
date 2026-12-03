import Foundation

public enum PairingQRError: Error, LocalizedError, Sendable, Equatable {
    case emptyInput
    case inputTooLong(maxBytes: Int)
    case invalidScheme
    case invalidHost
    case invalidPath
    case unexpectedUserInfo
    case unexpectedFragment
    case missingQueryParameters
    case duplicateQueryParameter(String)
    case unexpectedQueryParameter(String)
    case unsupportedVersion(String?)
    case missingURL
    case invalidURL
    case insecureURL(String)
    case missingSPKI
    case invalidSPKI

    public var errorDescription: String? {
        switch self {
        case .emptyInput:
            return "Pairing link is empty."
        case .inputTooLong(let maxBytes):
            return "Pairing link exceeds maximum length of \(maxBytes) bytes."
        case .invalidScheme:
            return "Pairing link must use the smush:// scheme."
        case .invalidHost:
            return "Pairing link must target smush://pair."
        case .invalidPath:
            return "Pairing link must not include a path."
        case .unexpectedUserInfo:
            return "Pairing link must not contain credentials."
        case .unexpectedFragment:
            return "Pairing link must not contain a fragment."
        case .missingQueryParameters:
            return "Pairing link is missing required parameters."
        case .duplicateQueryParameter(let name):
            return "Pairing link contains duplicate parameter '\(name)'."
        case .unexpectedQueryParameter(let name):
            return "Pairing link contains unsupported parameter '\(name)'."
        case .unsupportedVersion(let version):
            if let version {
                return "Unsupported pairing link version '\(version)'."
            }
            return "Pairing link is missing version."
        case .missingURL:
            return "Pairing link is missing server URL."
        case .invalidURL:
            return "Pairing link contains an invalid server URL."
        case .insecureURL(let scheme):
            return "Pairing link requires an https:// server URL (got \(scheme)://)."
        case .missingSPKI:
            return "Pairing link is missing required SPKI certificate pin."
        case .invalidSPKI:
            return "Pairing link contains an invalid SHA-256 SPKI pin."
        }
    }
}

public enum PairingQR: Sendable {
    public static let maxInputBytes = 2048

    private static let allowedQueryKeys: Set<String> = ["v", "url", "spki"]

    public static func parse(_ text: String) throws -> (url: URL, spkiPin: String) {
        guard text.utf8.count <= maxInputBytes else {
            throw PairingQRError.inputTooLong(maxBytes: maxInputBytes)
        }
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw PairingQRError.emptyInput
        }

        guard let outer = URLComponents(string: trimmed) else {
            throw PairingQRError.invalidURL
        }
        guard outer.user == nil && outer.password == nil else {
            throw PairingQRError.unexpectedUserInfo
        }
        guard outer.scheme?.lowercased() == "smush" else {
            throw PairingQRError.invalidScheme
        }
        guard outer.host?.lowercased() == "pair", outer.port == nil else {
            throw PairingQRError.invalidHost
        }
        guard outer.path.isEmpty else {
            throw PairingQRError.invalidPath
        }
        guard outer.fragment == nil else {
            throw PairingQRError.unexpectedFragment
        }
        guard let queryItems = outer.queryItems, !queryItems.isEmpty else {
            throw PairingQRError.missingQueryParameters
        }

        var params: [String: String] = [:]
        for item in queryItems {
            guard allowedQueryKeys.contains(item.name) else {
                throw PairingQRError.unexpectedQueryParameter(item.name)
            }
            if params[item.name] != nil {
                throw PairingQRError.duplicateQueryParameter(item.name)
            }
            params[item.name] = item.value ?? ""
        }

        guard let version = params["v"], !version.isEmpty else {
            throw PairingQRError.unsupportedVersion(nil)
        }
        guard version == "1" else {
            throw PairingQRError.unsupportedVersion(version)
        }

        guard let rawURL = params["url"], !rawURL.isEmpty else {
            throw PairingQRError.missingURL
        }
        guard let urlComps = URLComponents(string: rawURL),
              let urlScheme = urlComps.scheme?.lowercased(), !urlScheme.isEmpty else {
            throw PairingQRError.invalidURL
        }
        guard urlScheme == "https" else {
            throw PairingQRError.insecureURL(urlScheme)
        }
        guard urlComps.user == nil && urlComps.password == nil else {
            throw PairingQRError.unexpectedUserInfo
        }
        guard let host = urlComps.host, !host.isEmpty else {
            throw PairingQRError.invalidURL
        }
        if let port = urlComps.port, !(1...65535).contains(port) {
            throw PairingQRError.invalidURL
        }
        guard urlComps.query == nil && urlComps.fragment == nil else {
            throw PairingQRError.invalidURL
        }

        var normalizedComps = urlComps
        normalizedComps.scheme = "https"
        if normalizedComps.path == "/" {
            normalizedComps.path = ""
        }
        guard let url = normalizedComps.url else {
            throw PairingQRError.invalidURL
        }

        guard let rawSPKI = params["spki"], !rawSPKI.isEmpty else {
            throw PairingQRError.missingSPKI
        }
        guard isUnpaddedBase64URLCharset(rawSPKI),
              let spkiDigest = Data(base64URLEncoded: rawSPKI),
              spkiDigest.count == 32,
              spkiDigest.base64URLEncodedString() == rawSPKI else {
            throw PairingQRError.invalidSPKI
        }

        return (url: url, spkiPin: CertificateSPKI.formatPin(digest: spkiDigest))
    }

    private static func isUnpaddedBase64URLCharset(_ value: String) -> Bool {
        value.unicodeScalars.allSatisfy { scalar in
            (scalar.value >= 0x41 && scalar.value <= 0x5A) || // A-Z
            (scalar.value >= 0x61 && scalar.value <= 0x7A) || // a-z
            (scalar.value >= 0x30 && scalar.value <= 0x39) || // 0-9
            scalar == "-" || scalar == "_"
        }
    }
}
