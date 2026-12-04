import Foundation
import XCTest
@testable import SmushCore

/// RR7-001: the test-only launch flags (`-SmushFixtureApps`, `-SmushOutboxProbe`) must parse in
/// DEBUG builds (UI tests rely on this) and must always parse to empty in Release builds, so a
/// Release app can never honour them.
final class LaunchOptionsTests: XCTestCase {
    /// A throwaway defaults store so the parse result never depends on the host's standard defaults.
    private func emptyDefaults() -> UserDefaults {
        UserDefaults(suiteName: "smush.launch-options-tests.\(UUID().uuidString)")!
    }

    func testFixtureAppsFlagIsParsedInDebugAndEmptyInRelease() {
        let options = LaunchOptions.fromEnvironment(
            arguments: ["SmushPhone", "-SmushFixtureApps", "app-a, app-b"],
            defaults: emptyDefaults()
        )
        #if DEBUG
        XCTAssertEqual(options.fixtureApps, ["app-a", "app-b"])
        #else
        XCTAssertTrue(options.fixtureApps.isEmpty)
        #endif
        XCTAssertTrue(options.outboxProbe.isEmpty)
    }

    func testOutboxProbeFlagIsParsedInDebugAndEmptyInRelease() {
        let options = LaunchOptions.fromEnvironment(
            arguments: ["SmushPhone", "-SmushOutboxProbe", "enqueue"],
            defaults: emptyDefaults()
        )
        #if DEBUG
        XCTAssertEqual(options.outboxProbe, "enqueue")
        #else
        XCTAssertTrue(options.outboxProbe.isEmpty)
        #endif
        XCTAssertTrue(options.fixtureApps.isEmpty)
    }

    func testTestOnlyFlagWithoutValueIsIgnored() {
        // A flag as the final argument (no value) must neither crash nor produce a value.
        let options = LaunchOptions.fromEnvironment(
            arguments: ["SmushPhone", "-SmushFixtureApps", "-SmushOutboxProbe"],
            defaults: emptyDefaults()
        )
        XCTAssertTrue(options.fixtureApps.isEmpty)
        XCTAssertTrue(options.outboxProbe.isEmpty)
    }

    func testReleaseSafeModeAndDemoFlagsAreUnaffected() {
        let options = LaunchOptions.fromEnvironment(
            arguments: ["SmushPhone", "-SmushSafeMode", "yes", "-SmushDemo", "counter", "-SmushFixtureApps", "app-a"],
            defaults: emptyDefaults()
        )
        XCTAssertTrue(options.safeMode)
        XCTAssertEqual(options.demoName, "counter")
        #if DEBUG
        XCTAssertEqual(options.fixtureApps, ["app-a"])
        #else
        XCTAssertTrue(options.fixtureApps.isEmpty)
        #endif
    }
}
