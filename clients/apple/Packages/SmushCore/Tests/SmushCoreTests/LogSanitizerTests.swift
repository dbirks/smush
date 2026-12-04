// LogSanitizerTests.swift — the Apple half of the log privacy fix (audit F-1/F-5,
// docs/research/log-privacy-audit.md): guest `log.*` and `console.*` text must be redacted and
// clamped before the host log ring keeps it.
//
// The secret vectors and the expected shapes are copied from the Android suite
// (`clients/android/app/src/test/kotlin/com/smush/app/AndroidLogSinkTest.kt`) so both native hosts
// are held to the same behaviour. Two Android cases have no Apple analogue: `lineOf` is asserted
// through `truncateUtf8` because the Apple ring never mirrored `data`, and
// `sinkWithoutADebuggableContextNeverTouchesLogcat` is moot — the Apple hosts never mirror guest text
// outside the ring (audit: "Verified clean"), so there is no Logcat-style second sink to gate.

import Foundation
import XCTest
@testable import SmushCore

final class LogSanitizerTests: XCTestCase {
    /// The same fake token material as the Android test: real bodies are 43 base64url characters.
    /// These are synthetic, not credentials.
    private let access = "smush_dat_" + String(repeating: "a", count: 43)
    private let refresh = "smush_drt_" + String(repeating: "B", count: 43)
    private let admin = "smush_adm_" + String(repeating: "C", count: 43)
    private let jwt = "eyJhbGciOiJIUzI1NiJ9"
        + ".eyJzdWIiOiJkZXZpY2UtdXNlci0xMjM0Iiwibm9uY2UiOiJkZWFkYmVlZjAwMDAifQ"
        + ".dTn9X2r9Q0sCJ6Zr6D3vLzYwKkVjTHFEYQ8d3Xw9Zq"

    // MARK: - sanitize (Android: sanitizeRedactsPlatformTokenPrefixes and friends)

    func testSanitizeRedactsPlatformTokenPrefixes() {
        let out = LogSanitizer.sanitize("admin \(admin) access \(access) refresh \(refresh)")
        XCTAssertFalse(out.contains("aaaa"), "out: \(out)")
        XCTAssertFalse(out.contains("BBBB"), "out: \(out)")
        XCTAssertFalse(out.contains("CCCC"), "out: \(out)")
        XCTAssertEqual(
            "admin smush_adm_[redacted] access smush_dat_[redacted] refresh smush_drt_[redacted]",
            out
        )
    }

    func testSanitizeKeepsProseThatOnlyNamesAPrefix() {
        // A bare prefix in prose stays readable: the pattern floor is 16 body characters.
        let text = "rotate smush_dat_ and smush_drt_ on renewal"
        XCTAssertEqual(text, LogSanitizer.sanitize(text))
    }

    func testSanitizeRedactsAuthSchemeCredentials() {
        let out = LogSanitizer.sanitize("header Bearer fakefakefakefake and DPoP fakefakefakefake too")
        XCTAssertEqual("header [redacted] and [redacted] too", out)
    }

    func testSanitizeRedactsJwtShapedStrings() {
        let out = LogSanitizer.sanitize("assertion \(jwt) accepted")
        XCTAssertFalse(out.contains("eyJ"), "out: \(out)")
        XCTAssertEqual("assertion [redacted] accepted", out)
    }

    func testSanitizeMatchesTokenPrefixesCaseInsensitively() {
        // Kotlin uses `(?i)` on the token and scheme patterns only; the JWT header must stay lowercase.
        let upper = "SMUSH_DAT_" + String(repeating: "A", count: 43)
        let out = LogSanitizer.sanitize("header \(upper) and EYJYWVlZHVlZHVlZ.x")
        XCTAssertEqual("header SMUSH_DAT_[redacted] and EYJYWVlZHVlZHVlZ.x", out)
    }

    func testSanitizeIsIdempotentAndLeavesCleanTextAlone() {
        let text = "app started, 3 rows, quota=100"
        XCTAssertEqual(text, LogSanitizer.sanitize(text))
        let once = LogSanitizer.sanitize("sync with \(access)")
        XCTAssertEqual(once, LogSanitizer.sanitize(once))
    }

    func testBoundariesAndCrossingCredentials() {
        let embedded = "x\(access) xBearer fake xeyJabcdef.abcdefgh"
        XCTAssertEqual(embedded, LogSanitizer.sanitize(embedded))
        let prefix = String(repeating: "y", count: LogSanitizer.maxMessageBytes - 15) + " "
        for credential in [access, "Bearer " + String(repeating: "a", count: 43), jwt] {
            let out = LogSanitizer.truncateUtf8(
                LogSanitizer.sanitize(prefix + credential), maxBytes: LogSanitizer.maxMessageBytes
            )
            XCTAssertFalse(out.contains("aaaa"))
            XCTAssertFalse(out.contains("eyJ"))
            XCTAssertFalse(out.contains("Bearer"))
        }
    }

    func testAdversarialInputsAreBounded() {
        _ = LogSanitizer.sanitize("warmup")
        let size = 1024 * 1024
        let limit = LogSanitizer.maxMessageBytes + 1024
        let jwtInput = String(String(repeating: "eyJ", count: (size + 2) / 3).prefix(size))
        let tokenInput = String(String(repeating: "smush_dat_", count: (size + 9) / 10).prefix(size))
        // A header longer than the bounding window has no dot inside it; the dotless branch still
        // redacts it (fail closed).
        let cutHeader = "eyJ" + String(repeating: "a", count: limit) + ".sig"
        for (input, output) in [
            (jwtInput, "[redacted]"), (cutHeader, "[redacted]"), (tokenInput, "smush_dat_[redacted]"),
        ] {
            let start = Date()
            XCTAssertEqual(output, LogSanitizer.sanitize(input))
            XCTAssertLessThan(Date().timeIntervalSince(start), 1.0) // linear: ~10 ms; the old quadratic took ~1.4 s at 24 KiB
        }
    }

    // MARK: - truncation (Android: lineOfKeepsProtocolSizeLimits)

    func testTruncateUtf8KeepsProtocolSizeLimits() {
        // Android's `lineOf` clamps the message to maxMessageBytes and the serialized `data` to
        // maxDataBytes. The Apple ring mirrors only the message today, so assert the shared clamp at
        // both contract sizes rather than porting `lineOf` as dead code.
        let long = String(repeating: "x", count: 5000)
        XCTAssertEqual(
            LogSanitizer.maxMessageBytes,
            LogSanitizer.truncateUtf8(long, maxBytes: LogSanitizer.maxMessageBytes).utf8.count
        )
        let data = "\"\(long)\(long)\""
        XCTAssertEqual(
            LogSanitizer.maxDataBytes,
            LogSanitizer.truncateUtf8(data, maxBytes: LogSanitizer.maxDataBytes).utf8.count
        )
    }

    func testTruncateUtf8NeverSplitsAScalarPair() {
        // Kotlin walks UTF-16 units and skips the low surrogate; here the 4-byte emoji is one unit,
        // so a cut inside it is not possible.
        XCTAssertEqual("ab", LogSanitizer.truncateUtf8("ab😀c", maxBytes: 3))
        XCTAssertEqual("😀", LogSanitizer.truncateUtf8("😀😀", maxBytes: 5))
        XCTAssertEqual("ä", LogSanitizer.truncateUtf8("ä·x", maxBytes: 3))
        XCTAssertEqual("", LogSanitizer.truncateUtf8("anything", maxBytes: 0))
        XCTAssertEqual("", LogSanitizer.truncateUtf8("", maxBytes: 10))
        let short = "keeps as is"
        XCTAssertEqual(short, LogSanitizer.truncateUtf8(short, maxBytes: LogSanitizer.maxMessageBytes))
    }

    func testSanitizedLineTruncatesAtTheMessageCapWithoutLeakingTheTail() {
        // Same vector as Android: sanitizing before the cut leaves room for the marker, so the kept
        // prefix ends inside "[redacted]" and no token material survives.
        let text = String(repeating: "y", count: LogSanitizer.maxMessageBytes - 60) + " " + access
        let out = LogSanitizer.truncateUtf8(
            LogSanitizer.sanitize(text),
            maxBytes: LogSanitizer.maxMessageBytes
        )
        XCTAssertTrue(out.hasSuffix(LogSanitizer.redacted), "out: \(out)")
        XCTAssertLessThanOrEqual(out.utf8.count, LogSanitizer.maxMessageBytes)
        XCTAssertFalse(out.contains("aaaa"), "out: \(out)")
    }

    // MARK: - the log ring funnels

    /// Android's equivalent is `bridgeRingRecordsSanitizedGuestText` (there the sink chain is the
    /// `HostBridge`); here the same contract sits on the broker.
    func testBrokerRingRecordsSanitizedGuestText() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-log-sanitizer-\(UUID().uuidString)", isDirectory: true)
        let broker = CapabilityBroker(baseDirectory: dir)
        defer { try? FileManager.default.removeItem(at: dir) }

        let context = CapabilityBroker.AppContext(appId: "dev.smush.log-sanitizer")
        let response = await broker.handle(
            BridgeRequest(
                requestId: "r1",
                method: "log.info",
                args: ["message": .string("sync with \(access) and \(jwt)")]
            ),
            context: context
        )
        XCTAssertTrue(response.ok, "\(response.error?.message ?? "ok")")

        let entries = await broker.recentLogs()
        XCTAssertEqual(1, entries.count)
        let recorded = try XCTUnwrap(entries.first?.message)
        XCTAssertTrue(recorded.contains("smush_dat_\(LogSanitizer.redacted)"), recorded)
        XCTAssertFalse(recorded.contains("aaaa"), recorded)
        XCTAssertFalse(recorded.contains("eyJ"), recorded)
    }

    /// `log.json` caps the message at 4096 bytes and the broker rejects longer input; the ring funnel
    /// clamps independently so no other writer can blow the entry budget either.
    func testBrokerHostLogClampsEntriesToTheMessageCap() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-log-clamp-\(UUID().uuidString)", isDirectory: true)
        let broker = CapabilityBroker(baseDirectory: dir)
        defer { try? FileManager.default.removeItem(at: dir) }

        await broker.appendHostLog(
            appId: "dev.smush.log-sanitizer",
            level: "error",
            message: String(repeating: "z", count: 9000)
        )
        let entries = await broker.recentLogs()
        let recorded = try XCTUnwrap(entries.first?.message)
        XCTAssertEqual(LogSanitizer.maxMessageBytes, recorded.utf8.count)
    }

    /// The QuickJS `console.*` mirror: guest text posted by the engine must reach `AppInstance.logs`
    /// redacted, the same rule the broker applies to `log.*`.
    @MainActor
    func testGuestConsoleTextReachesTheInstanceRingRedacted() async throws {
        let js = """
        (function () {
          globalThis.__smushGuest = {
            start: function () {
              console.log("sync with smush_dat_" + "a".repeat(43) + " and Bearer fakefakefakefake");
            },
            receive: function (_json) {}
          };
        })();
        """
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-console-sanitizer-\(UUID().uuidString)", isDirectory: true)
        let instance = AppInstance(broker: CapabilityBroker(baseDirectory: dir))
        defer { try? FileManager.default.removeItem(at: dir) }
        instance.load(
            bundleSource: js,
            filename: "console.js",
            context: CapabilityBroker.AppContext(appId: "dev.smush.console-sanitizer"),
            profile: .watch
        )

        // The engine delivers on a MainActor task, so poll until the redacted line shows up rather
        // than assuming an entry count: host-side lines may legitimately precede it.
        let expected = "smush_dat_\(LogSanitizer.redacted)"
        var logged: [String] = []
        let deadline = Date().addingTimeInterval(5)
        while Date() < deadline {
            logged = instance.logs.map(\.message)
            if logged.contains(where: { $0.contains(expected) }) { break }
            try await Task.sleep(for: .milliseconds(20))
        }
        XCTAssertTrue(
            logged.contains(where: { $0.contains(expected) }),
            "no redacted console line in the instance log ring; logged: \(logged)"
        )
        // The whole "Bearer <credential>" run is replaced, scheme word included (as on Android).
        XCTAssertTrue(
            logged.contains(where: { $0.contains("and \(LogSanitizer.redacted)") }),
            "logged: \(logged)"
        )
        XCTAssertFalse(logged.contains(where: { $0.contains("aaaa") }), "logged: \(logged)")
        XCTAssertFalse(logged.contains(where: { $0.contains("fakefake") }), "logged: \(logged)")
        instance.stop()
    }

    /// The `fatal` half of the same rule (audit F-1/F-5 follow-up): the guest runtime posts
    /// `{type:"fatal",message,stack}` with guest-authored text, so the detail must reach the instance
    /// log ring, `lastError` and `state` redacted, not verbatim. Android's equivalent is the `fail()`
    /// path in `MainActivity` (`recordFailureLog`).
    @MainActor
    func testGuestFatalDetailReachesTheInstanceRingRedacted() async throws {
        let js = """
        (function () {
          globalThis.__smushGuest = {
            start: function () {
              __smushHost.post(JSON.stringify({
                type: "fatal",
                message: "sync failed with smush_dat_" + "a".repeat(43),
                stack: "    at run (bundle.js:7:3) header Bearer fakefakefakefake"
              }));
            },
            receive: function (_json) {}
          };
        })();
        """
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-fatal-sanitizer-\(UUID().uuidString)", isDirectory: true)
        let instance = AppInstance(broker: CapabilityBroker(baseDirectory: dir))
        defer { try? FileManager.default.removeItem(at: dir) }
        instance.load(
            bundleSource: js,
            filename: "fatal.js",
            context: CapabilityBroker.AppContext(appId: "dev.smush.fatal-sanitizer"),
            profile: .watch
        )

        // The engine delivers the fatal on a MainActor task, so wait for the failure to land rather
        // than assuming how many host-side lines precede it.
        let expected = "smush_dat_\(LogSanitizer.redacted)"
        var failure: String?
        var logged: [String] = []
        let deadline = Date().addingTimeInterval(5)
        while Date() < deadline {
            logged = instance.logs.map(\.message)
            if case .failed(let detail) = instance.state {
                failure = detail
                break
            }
            try await Task.sleep(for: .milliseconds(20))
        }

        let detail = try XCTUnwrap(failure, "instance never failed; logged: \(logged)")
        XCTAssertEqual(detail, instance.lastError ?? "", "state and lastError must carry the same text")
        XCTAssertFalse(logged.isEmpty, "the failure never reached the instance log ring")
        let recorded = try XCTUnwrap(logged.last)
        // The entry is the host's own failure line, scoped to this install.
        XCTAssertEqual("error", instance.logs.last?.level ?? "")
        XCTAssertEqual("dev.smush.fatal-sanitizer", instance.logs.last?.appId ?? "")
        // Message and stack both survive the sanitizer; only the credential runs are replaced.
        XCTAssertTrue(detail.contains(expected), "detail: \(detail)")
        XCTAssertTrue(detail.contains("at run (bundle.js:7:3)"), "detail: \(detail)")
        XCTAssertTrue(recorded.contains(expected), recorded)
        XCTAssertTrue(recorded.contains(LogSanitizer.redacted), recorded)
        XCTAssertFalse(detail.contains("aaaa"), "detail: \(detail)")
        XCTAssertFalse(detail.contains("fakefake"), "detail: \(detail)")
        XCTAssertFalse(logged.contains(where: { $0.contains("aaaa") }), "logged: \(logged)")
        XCTAssertFalse(logged.contains(where: { $0.contains("fakefake") }), "logged: \(logged)")
        instance.stop()
    }
}
