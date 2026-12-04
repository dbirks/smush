// LogSanitizer.swift — credential scrubbing and size limits for guest-authored log text.
//
// Closes the Apple half of the client log privacy audit (findings F-1/F-5,
// docs/research/log-privacy-audit.md): the host log ring kept guest `log.*` and `console.*` text
// verbatim, so an app could put a device token, an `Authorization` value or a JWT into a log line and
// read it back through `CapabilityBroker.recentLogs()` / `AppInstance.logs` (shell UI plus the debug
// `logs` command). `protocol/capabilities/log.json` already promises "bounded, sanitized, app-scoped"
// logging; this is the sanitization behind that promise.
//
// The rules are the client mirror of the server (`internal/obs/log.go`, `secretValue`) and of the
// Android host (`AndroidLogSink` in clients/android/app/src/main/kotlin/com/smush/app/HostBridge.kt):
// same patterns, same replacement marker, same order of application, same UTF-8 truncation.
// `LogSanitizerTests` reuses the Android vectors so the two platforms agree line for line.

import Foundation

/// Redacts credential-shaped runs from guest-authored text, and clamps log text to the byte bounds
/// `log.json` states before a host log sink keeps it.
enum LogSanitizer {
    /// Replacement marker — the same text the server and the Android host write.
    static let redacted = "[redacted]"
    /// `protocol/capabilities/log.json` `limits.maxMessageBytes`: the most UTF-8 bytes one log entry
    /// keeps. Guest output past the cap is cut, never dropped (`AndroidLogSink.lineOf`). The Android
    /// ring clamps its entries tighter still (2048 bytes, `LogRing.MAX_ENTRY_BYTES`), which is a host
    /// memory budget rather than a contract limit.
    static let maxMessageBytes = 4096
    /// `protocol/capabilities/log.json` `limits.maxDataBytes`: the cap the Android host puts on the
    /// serialized `data` half of a `log.*` line. The Apple ring records the message only —
    /// `CapabilityBroker.handleLog` never mirrored `data` — so this is the shared contract constant
    /// `truncateUtf8` is specified against, not an applied limit.
    static let maxDataBytes = 8192

    /// Redacts platform tokens, `Bearer`/`DPoP` credentials and JWT-shaped runs in guest text,
    /// keeping the token prefix so a reader can still tell which kind of secret was hidden (as
    /// `internal/obs` and `AndroidLogSink` do). The rules apply in the Android order: tokens, then
    /// schemes, then JWTs.
    ///
    /// Callers sanitize before the ring clamps the line (`CapabilityBroker.appendHostLog`,
    /// `AppInstance.appendLog`): cutting first can leave a token shorter than the pattern floor, i.e.
    /// an unredacted fragment of secret material, while cutting after can only ever shorten the
    /// `[redacted]` marker itself.
    static func sanitize(_ text: String) -> String {
        // The patterns are fixed constants, so a nil set means a broken build rather than bad input.
        // Even so the control fails closed: the line becomes the marker instead of passing through
        // unredacted.
        guard let patterns = LogPatterns.shared else { return redacted }
        // Only the first ring limit bytes can survive the final cut. The extra 1024 bytes
        // let patterns recognize ordinary credentials crossing that cut before truncation.
        // A JWT header cut by this window is still redacted by the dotless JWT branch.
        let bounded = truncateUtf8(text, maxBytes: maxMessageBytes + 1024)
        let tokens = bounded.redacting(patterns.token, withTemplate: "$1\(redacted)")
        let schemes = tokens.redacting(patterns.scheme, withTemplate: redacted)
        return schemes.redacting(patterns.jwt, withTemplate: redacted)
    }

    /// Byte-bounded truncation that never splits a Unicode scalar, so it cannot cut a character that
    /// Kotlin's surrogate-pair-aware `AndroidLogSink.truncateUtf8` would keep whole. Mirrors that
    /// function's outcome: the longest whole-scalar prefix that fits, or the empty string.
    static func truncateUtf8(_ value: String, maxBytes: Int) -> String {
        if value.isEmpty || maxBytes <= 0 { return "" }
        var bytes = 0
        // `utf8` yields continuation bytes too; only a leading byte starts a scalar, so skip the rest
        // to keep the cut on a scalar boundary.
        for byte in value.utf8 where (byte & 0xC0) != 0x80 {
            let width = utf8Width(ofLeadingByte: byte)
            if bytes + width > maxBytes { break }
            bytes += width
        }
        return String(decoding: value.utf8.prefix(bytes), as: UTF8.self)
    }

    /// UTF-8 width of the scalar that starts at `byte`. Callers skip continuation bytes, so only
    /// leading bytes reach this; a 4-byte scalar is what Kotlin counts as one high+low surrogate pair.
    private static func utf8Width(ofLeadingByte byte: UInt8) -> Int {
        switch byte {
        case 0x00...0x7F: return 1
        case 0xC0...0xDF: return 2
        case 0xE0...0xEF: return 3
        default: return 4
        }
    }
}

/// Immutable, precompiled redaction patterns.
///
/// Platform tokens and Authorization schemes match case-insensitively (Kotlin sets `(?i)` on those
/// two only); the JWT header prefix `eyJ` does not. A `smush_` body must be at least 16 characters so
/// prose that merely names a prefix stays readable — real bodies are 43 base64url characters
/// (`internal/devices/tokens.go`), and the CI filter in `scripts/verify.sh` uses the same shape.
///
/// `NSRegularExpression` instances are immutable and documented as thread-safe, so one compiled set
/// serves every host actor; `@unchecked Sendable` makes that assertion the way this package does
/// elsewhere (`Engine`, `DeviceKey`, `AppStorageReservations`).
private final class LogPatterns: @unchecked Sendable {
    static let tokenPattern = "(?<![A-Za-z0-9_-])(smush_[a-z]++_)[A-Za-z0-9_-]{16,}+"
    static let schemePattern = "(?<![A-Za-z0-9_-])(Bearer|DPoP)\\s++\\S++"
    // Second branch: a dotless eyJ run of 16+ chars is redacted too, so a header cut by the
    // bounding window fails closed. Possessive runs plus the lookbehind keep it linear (RR29-001).
    static let jwtPattern = "(?<![A-Za-z0-9_-])(?:eyJ[A-Za-z0-9_-]{4,}+\\.[A-Za-z0-9._+/=-]{4,}+|eyJ[A-Za-z0-9_-]{13,}+)"

    let token: NSRegularExpression
    let scheme: NSRegularExpression
    let jwt: NSRegularExpression

    /// All three patterns or nothing: a half-compiled set would redact less than the contract says.
    static let shared: LogPatterns? = LogPatterns()

    private init?() {
        let ignoreCase: NSRegularExpression.Options = [.caseInsensitive]
        guard let token = try? NSRegularExpression(pattern: LogPatterns.tokenPattern, options: ignoreCase),
              let scheme = try? NSRegularExpression(pattern: LogPatterns.schemePattern, options: ignoreCase),
              let jwt = try? NSRegularExpression(pattern: LogPatterns.jwtPattern, options: [])
        else { return nil }
        self.token = token
        self.scheme = scheme
        self.jwt = jwt
    }
}

private extension String {
    /// One ICU-regex pass of the redaction chain, over the whole string. `NSRegularExpression`
    /// templates read `$1` as group 1, so the `smush_` prefix survives the substitution.
    func redacting(_ expression: NSRegularExpression, withTemplate template: String) -> String {
        expression.stringByReplacingMatches(
            in: self,
            options: [],
            range: NSRange(location: 0, length: (self as NSString).length),
            withTemplate: template
        )
    }
}
