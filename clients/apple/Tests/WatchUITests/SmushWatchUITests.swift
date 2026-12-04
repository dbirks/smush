import XCTest

final class SmushWatchUITests: XCTestCase {
    override func setUpWithError() throws {
        continueAfterFailure = false
    }

    @MainActor
    func testCaptureDeepLinkWithoutInstalledInbox() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-smushOpenURL", "smush://capture"]
        app.launch()

        XCTAssertTrue(app.staticTexts["capture-not-installed"].waitForExistence(timeout: 5),
                      "Capture entry should appear within 5 seconds, with 0 taps from launch")
    }

    @MainActor
    func testA2uiStarterRendersSupportedSubset() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-SmushDemo", "a2ui"]
        app.launch()

        let prompt = app.staticTexts["prompt"]
        XCTAssertTrue(prompt.waitForExistence(timeout: 15), "A2UI prompt should render")
        XCTAssertEqual(prompt.label, "Pick the next thing to do, then press Submit.")

        let answerLabel = app.staticTexts["answer-label"]
        XCTAssertTrue(answerLabel.waitForExistence(timeout: 10), "A2UI answer label should render")
        XCTAssertEqual(answerLabel.label, "Your answer")

        let answerField = app.descendants(matching: .any)["answer-field"]
        XCTAssertTrue(scrollUntilVisible(answerField, in: app), "A2UI answer field should render")

        let submitButton = app.buttons["submit-button"]
        XCTAssertTrue(scrollUntilVisible(submitButton, in: app), "A2UI submit button should render")
        XCTAssertEqual(submitButton.label, "Submit")
        attachScreenshot(named: "watch-a2ui-starter")

        let unsupported = app.staticTexts["about-tabs"]
        XCTAssertTrue(scrollUntilVisible(unsupported, in: app), "Unsupported Tabs placeholder should render")
        XCTAssertEqual(unsupported.label, "Unsupported component: Tabs")
        attachScreenshot(named: "watch-a2ui-unsupported")
    }

    @MainActor
    func testReactCounterIncrements() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-SmushDemo", "react-counter"]
        app.launch()

        let countLabel = app.staticTexts["count"]
        let incrementButton = app.buttons["increment"]
        XCTAssertTrue(countLabel.waitForExistence(timeout: 15), "React count should render")
        XCTAssertTrue(waitForLabel("0", on: countLabel, timeout: 15), "React count should load")
        XCTAssertTrue(incrementButton.waitForExistence(timeout: 10), "React button should render")
        attachScreenshot(named: "watch-react-counter-initial")
        incrementButton.tap()
        XCTAssertTrue(waitForLabel("1", on: countLabel, timeout: 10), "React count should increment")
        attachScreenshot(named: "watch-react-counter-incremented")
    }

    @MainActor
    func testCounterDemoIncrementsAndTrustedMenuIsReachable() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-SmushDemo", "counter"]
        app.launch()

        let incrementButton = app.buttons["increment"]
        XCTAssertTrue(incrementButton.waitForExistence(timeout: 15), "Increment button should render")

        let countLabel = app.staticTexts["count-value"]
        XCTAssertTrue(countLabel.waitForExistence(timeout: 10), "Count label should render")
        XCTAssertEqual(countLabel.label, "0")
        attachScreenshot(named: "watch-counter-initial")

        incrementButton.tap()

        XCTAssertTrue(waitForLabel("1", on: countLabel, timeout: 10), "Count label should update to 1")
        attachScreenshot(named: "watch-counter-incremented")

        let menuButton = app.buttons.matching(identifier: "smush-trusted-menu-button").firstMatch
        XCTAssertTrue(menuButton.waitForExistence(timeout: 5), "Trusted native menu button should persist")
        menuButton.tap()

        let safeModeItem = app.buttons["menu-safe-mode"]
        XCTAssertTrue(safeModeItem.waitForExistence(timeout: 5), "Trusted menu should show Safe Mode item")
        attachScreenshot(named: "watch-trusted-menu")
    }

    @MainActor
    func testSafeModeLaunchRendersNativeAppListWithoutJS() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-SmushSafeMode", "YES"]
        app.launch()

        let banner = app.staticTexts["safe-mode-banner"]
        XCTAssertTrue(banner.waitForExistence(timeout: 15), "Safe mode banner should be visible")

        let appList = app.descendants(matching: .any)["native-app-list"]
        XCTAssertTrue(appList.waitForExistence(timeout: 5), "Native app list should be visible in safe mode")
        XCTAssertFalse(app.buttons["increment"].exists, "JS counter UI must not run in safe mode")
        attachScreenshot(named: "watch-safe-mode")
    }

    // MARK: - Launcher navigation and crash recovery (AC-08, P-12)

    /// Host seeded with two fixture releases (`clients/apple/Fixtures/launcher`): the native launcher lists both,
    /// each app opens its own UI, and a running app keeps its state across navigation (mirrors Android's
    /// `LauncherTwoAppsTest`).
    @MainActor
    func testTwoInstalledAppsLauncherNavigation() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-SmushFixtureApps", "app-a,app-b"]
        app.launch()

        XCTAssertTrue(app.descendants(matching: .any)["native-app-list"].waitForExistence(timeout: 20),
                      "Launcher surface should be on screen")
        let rowA = app.buttons["Test App A"].firstMatch
        let rowB = app.buttons["Test App B"].firstMatch
        XCTAssertTrue(rowA.waitForExistence(timeout: 20), "Launcher should list the first installed app")
        XCTAssertTrue(scrollUntilVisible(rowB, in: app), "Launcher should list the second installed app")
        attachScreenshot(named: "watch-launcher-two-apps")

        // Open app A and use its own UI.
        XCTAssertTrue(scrollUntilVisible(rowA, in: app), "App A row should be reachable in the launcher")
        rowA.tap()
        let incrementA = app.buttons["increment"]
        XCTAssertTrue(incrementA.waitForExistence(timeout: 20), "App A should render its own tree (testId increment); launcher status: \(launcherStatus(app))")
        let countA = app.staticTexts["count-value"].firstMatch
        XCTAssertTrue(countA.waitForExistence(timeout: 10), "App A should render its count")
        XCTAssertTrue(waitForLabel("0", on: countA, timeout: 10), "App A starts at 0")
        incrementA.tap()
        XCTAssertTrue(waitForLabel("1", on: countA, timeout: 10), "App A counter should increment")
        attachScreenshot(named: "watch-launcher-app-a-incremented")

        // Back to the launcher, then into app B: a different app with its own state.
        returnToLauncher(in: app)
        XCTAssertTrue(scrollUntilVisible(rowB, in: app), "App B row should be reachable in the launcher")
        rowB.tap()
        let incrementB = app.buttons["increment"]
        XCTAssertTrue(incrementB.waitForExistence(timeout: 20), "App B should render its own tree (testId increment); launcher status: \(launcherStatus(app))")
        let countB = app.staticTexts["count-value"].firstMatch
        XCTAssertTrue(waitForLabel("0", on: countB, timeout: 10), "App B keeps its own counter, independent of app A")
        attachScreenshot(named: "watch-launcher-app-b")

        // Back to the launcher and reopen A: its instance survived, so the counter is still 1.
        returnToLauncher(in: app)
        XCTAssertTrue(scrollUntilVisible(rowA, in: app), "App A row should still be reachable in the launcher")
        rowA.tap()
        XCTAssertTrue(waitForLabel("1", on: app.staticTexts["count-value"].firstMatch, timeout: 15),
                      "App A state should survive navigating away and back")
        attachScreenshot(named: "watch-launcher-app-a-restored")
    }

    /// Fixture `crash` throws while starting, so booting it must fall back to the launcher with a recovery note
    /// instead of a blank screen, and the other installed app must still open (mirrors Android's
    /// `LauncherCrashRecoveryTest`).
    @MainActor
    func testCrashedAppRecoversToLauncher() throws {
        let app = XCUIApplication()
        app.launchArguments = ["-SmushFixtureApps", "crash,app-b"]
        app.launch()

        XCTAssertTrue(app.descendants(matching: .any)["native-app-list"].waitForExistence(timeout: 20),
                      "Launcher surface should be on screen")
        let crashRow = app.buttons["Crashing App"].firstMatch
        let rowB = app.buttons["Test App B"].firstMatch
        XCTAssertTrue(crashRow.waitForExistence(timeout: 20), "Launcher must still list the app that crashes at boot")
        XCTAssertTrue(scrollUntilVisible(rowB, in: app), "Launcher must still list the healthy app; launcher status: \(launcherStatus(app))")
        XCTAssertTrue(scrollUntilVisible(crashRow, in: app), "Crashing app row should be reachable")
        crashRow.tap()

        // The recovery note is either the crashed app's own fallback line (`launcher-fallback-<appId>`) or the
        // launcher's failure status (`launcher-status`, "Failed to launch …" / "No healthy release …").
        let fallbackNote = app.descendants(matching: .any).matching(
            NSPredicate(format: "identifier BEGINSWITH %@ OR label BEGINSWITH %@", "launcher-fallback-", "Fallback note:")
        ).firstMatch
        let failureStatus = app.staticTexts.matching(
            NSPredicate(format: "identifier == %@ AND (label BEGINSWITH %@ OR label BEGINSWITH %@)",
                        "launcher-status", "Failed to launch", "No healthy release")
        ).firstMatch
        let deadline = Date().addingTimeInterval(20)
        while Date() < deadline && !fallbackNote.exists && !failureStatus.exists {
            RunLoop.current.run(until: Date().addingTimeInterval(0.25))
        }
        XCTAssertTrue(fallbackNote.exists || failureStatus.exists,
                      "Launcher should show an error/recovery note for the crashed app, not a blank screen; launcher status: \(launcherStatus(app))")
        XCTAssertTrue(app.descendants(matching: .any)["native-app-list"].exists, "Launcher should remain on screen")
        XCTAssertFalse(app.buttons["increment"].exists, "The crashed app must not render a UI")
        attachScreenshot(named: "watch-launcher-crash-recovered")

        // The unrelated app still opens after another app's boot failed.
        XCTAssertTrue(scrollUntilVisible(rowB, in: app), "App B row should be reachable after the crash")
        rowB.tap()
        XCTAssertTrue(app.buttons["increment"].waitForExistence(timeout: 20),
                      "Another installed app must still boot after one app crashed")
        attachScreenshot(named: "watch-launcher-after-crash-other-app")
    }

    @MainActor
    private func returnToLauncher(in app: XCUIApplication) {
        let menuButton = app.buttons.matching(identifier: "smush-trusted-menu-button").firstMatch
        XCTAssertTrue(menuButton.waitForExistence(timeout: 10),
                      "Trusted native menu button should persist while an app is open")
        menuButton.tap()

        let launcherHome = app.buttons["menu-launcher-home"]
        XCTAssertTrue(launcherHome.waitForExistence(timeout: 5),
                      "Trusted menu should offer Launcher Home while an app is open")
        launcherHome.tap()
    }

    /// The launcher's own failure line (`launcher-status`), so a failed tap reports why the app did not open.
    @MainActor
    private func launcherStatus(_ app: XCUIApplication) -> String {
        let status = app.staticTexts["launcher-status"]
        return status.exists ? status.label : "no launcher status"
    }

    @MainActor
    private func waitForLabel(_ expected: String, on element: XCUIElement, timeout: TimeInterval) -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            if element.label == expected {
                return true
            }
            RunLoop.current.run(until: Date().addingTimeInterval(0.05))
        }
        return element.label == expected
    }

    @MainActor
    private func scrollUntilVisible(_ element: XCUIElement, in app: XCUIApplication, maxSwipes: Int = 8) -> Bool {
        if element.waitForExistence(timeout: 2) && element.isHittable {
            return true
        }
        // Small Digital Crown steps first: a swipe is a flick with inertia and can carry a row past the screen
        // between two checks (CI 47279236267: after the crash the tall Status card pushed App B below the fold and
        // swipes never stopped on it). Step toward one end, then sweep back to the other, checking after each
        // step, so the direction convention of `rotateDigitalCrown` does not matter.
        for delta in [-0.25, 0.25] {
            for _ in 0..<24 {
                XCUIDevice.shared.rotateDigitalCrown(delta: CGFloat(delta))
                Thread.sleep(forTimeInterval: 0.3)
                if element.exists && element.isHittable {
                    return true
                }
            }
        }
        // Fallback: whole-screen swipes toward the top, then toward the bottom.
        for _ in 0..<(maxSwipes * 2) {
            app.swipeDown()
            if element.exists && element.isHittable {
                return true
            }
        }
        for _ in 0..<(maxSwipes * 2) {
            app.swipeUp()
            if element.exists && element.isHittable {
                return true
            }
        }
        let tree = XCTAttachment(string: app.debugDescription)
        tree.name = "unreachable-element-tree"
        tree.lifetime = .keepAlways
        add(tree)
        return element.waitForExistence(timeout: 2)
    }

    @MainActor
    private func attachScreenshot(named name: String) {
        let attachment = XCTAttachment(screenshot: XCUIScreen.main.screenshot())
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
    }
}
