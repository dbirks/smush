import XCTest

final class SmushPhoneUITests: XCTestCase {
    override func setUpWithError() throws {
        continueAfterFailure = false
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

        let answerField = app.textFields["answer-field"]
        XCTAssertTrue(answerField.waitForExistence(timeout: 10), "A2UI answer text field should render")

        let submitButton = app.buttons["submit-button"]
        XCTAssertTrue(submitButton.waitForExistence(timeout: 10), "A2UI submit button should render")
        XCTAssertEqual(submitButton.label, "Submit")

        let unsupported = app.staticTexts["about-tabs"]
        XCTAssertTrue(scrollUntilVisible(unsupported, in: app), "Unsupported Tabs placeholder should render")
        XCTAssertEqual(unsupported.label, "Unsupported component: Tabs")
        attachScreenshot(named: "phone-a2ui-starter")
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
        attachScreenshot(named: "phone-counter-initial")

        incrementButton.tap()

        XCTAssertTrue(waitForLabel("1", on: countLabel, timeout: 10), "Count label should update to 1")
        attachScreenshot(named: "phone-counter-incremented")

        let menuButton = app.buttons.matching(identifier: "smush-trusted-menu-button").firstMatch
        XCTAssertTrue(menuButton.waitForExistence(timeout: 5), "Trusted native menu button should persist")
        menuButton.tap()

        let safeModeItem = app.buttons["menu-safe-mode"]
        XCTAssertTrue(safeModeItem.waitForExistence(timeout: 5), "Trusted menu should show Safe Mode item")
        attachScreenshot(named: "phone-trusted-menu")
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
        attachScreenshot(named: "phone-safe-mode")
    }

    @MainActor
    func testPairingPasteFallbackValidLinkPrefillsURLAndSPKIPin() throws {
        let app = XCUIApplication()
        app.launch()

        openPairingSheet(in: app)

        let scanQRButton = app.buttons["pair-scan-qr-button"]
        XCTAssertTrue(scanQRButton.waitForExistence(timeout: 5), "Scan QR button should be visible on iPhone")

        let linkInput = app.textFields["pair-link-input"]
        XCTAssertTrue(linkInput.waitForExistence(timeout: 5), "Paste pairing link field should exist")
        linkInput.tap()
        linkInput.typeText(
            "smush://pair?v=1&url=https%3A%2F%2Fqr.smush.example%3A8443&spki=IGJOwrOKvWsf8kICgLkSjZEec3-t_3BLlnchB1sX9Bk"
        )

        let applyButton = app.buttons["pair-link-apply-button"]
        XCTAssertTrue(applyButton.waitForExistence(timeout: 5), "Apply Pairing Link button should exist")
        applyButton.tap()

        XCTAssertFalse(app.staticTexts["pair-link-error"].exists, "Valid link must not show an error")

        let urlField = app.textFields["pair-server-url"]
        XCTAssertTrue(urlField.waitForExistence(timeout: 5), "Server URL field should exist")
        XCTAssertTrue(
            waitForValue("https://qr.smush.example:8443", on: urlField, timeout: 5),
            "Server URL field should be prefilled from pairing link"
        )

        let spkiField = app.textFields["pair-expected-spki"]
        XCTAssertTrue(spkiField.waitForExistence(timeout: 5), "SPKI pin field should exist")
        XCTAssertTrue(
            waitForValue("sha256:IGJOwrOKvWsf8kICgLkSjZEec3+t/3BLlnchB1sX9Bk=", on: spkiField, timeout: 5),
            "SPKI pin field should be prefilled from pairing link"
        )
        attachScreenshot(named: "phone-pairing-qr-prefilled")
    }

    @MainActor
    func testPairingPasteFallbackInvalidLinkShowsErrorText() throws {
        let app = XCUIApplication()
        app.launch()

        openPairingSheet(in: app)

        let linkInput = app.textFields["pair-link-input"]
        XCTAssertTrue(linkInput.waitForExistence(timeout: 5), "Paste pairing link field should exist")
        linkInput.tap()
        linkInput.typeText(
            "smush://pair?v=1&url=http%3A%2F%2Finsecure.local%3A8080&spki=IGJOwrOKvWsf8kICgLkSjZEec3-t_3BLlnchB1sX9Bk"
        )

        let applyButton = app.buttons["pair-link-apply-button"]
        XCTAssertTrue(applyButton.waitForExistence(timeout: 5), "Apply Pairing Link button should exist")
        applyButton.tap()

        let errorText = app.staticTexts["pair-link-error"]
        XCTAssertTrue(errorText.waitForExistence(timeout: 5), "Invalid link should show error text")
        XCTAssertTrue(
            errorText.label.localizedCaseInsensitiveContains("https"),
            "Error text should explain why the link was rejected"
        )
        attachScreenshot(named: "phone-pairing-qr-invalid")
    }

    // MARK: - Outbox process-kill persistence (NATIVE-011)

    /// The outbox must survive a real app process kill, not just an in-process SQLite close/reopen.
    /// `-SmushOutboxProbe enqueue` persists one entry under a fixed idempotency key in the app's real
    /// persistent outbox; `app.terminate()` kills the process; a fresh launch with `-SmushOutboxProbe
    /// count` must read the same pending item back, and enqueuing again must not duplicate it
    /// (idempotent by key).
    @MainActor
    func testOutboxSurvivesProcessKill() throws {
        // 1. Enqueue one entry and confirm the app reports it as pending.
        let app = XCUIApplication()
        app.launchArguments = ["-SmushOutboxProbe", "enqueue"]
        app.launch()

        let probe = app.staticTexts["outbox-probe"]
        XCTAssertTrue(probe.waitForExistence(timeout: 20), "Outbox probe label should render")
        XCTAssertTrue(
            waitForLabel("outbox-pending: 1", on: probe, timeout: 20),
            "Enqueue probe should report exactly one pending outbox item"
        )
        attachScreenshot(named: "phone-outbox-enqueue")

        // 2. Kill the real app process.
        app.terminate()
        XCTAssertTrue(app.wait(for: .notRunning, timeout: 15), "App process should be terminated")

        // 3. A fresh process must read the pending item back from disk.
        let relaunch = XCUIApplication()
        relaunch.launchArguments = ["-SmushOutboxProbe", "count"]
        relaunch.launch()

        let probeAfterKill = relaunch.staticTexts["outbox-probe"]
        XCTAssertTrue(probeAfterKill.waitForExistence(timeout: 20), "Outbox probe label should render after relaunch")
        XCTAssertTrue(
            waitForLabel("outbox-pending: 1", on: probeAfterKill, timeout: 20),
            "Outbox item written before the process kill should still be pending after relaunch"
        )
        attachScreenshot(named: "phone-outbox-count-after-kill")
        relaunch.terminate()

        // 4. Enqueue again: idempotency by key means the pending count must stay at 1.
        let secondEnqueue = XCUIApplication()
        secondEnqueue.launchArguments = ["-SmushOutboxProbe", "enqueue"]
        secondEnqueue.launch()

        let probeSecond = secondEnqueue.staticTexts["outbox-probe"]
        XCTAssertTrue(probeSecond.waitForExistence(timeout: 20), "Outbox probe label should render on second enqueue")
        XCTAssertTrue(
            waitForLabel("outbox-pending: 1", on: probeSecond, timeout: 20),
            "Second enqueue with the same idempotency key must not add another item"
        )
        attachScreenshot(named: "phone-outbox-idempotent-enqueue")
        secondEnqueue.terminate()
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
        attachScreenshot(named: "phone-launcher-two-apps")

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
        attachScreenshot(named: "phone-launcher-app-a-incremented")

        // Back to the launcher, then into app B: a different app with its own state.
        returnToLauncher(in: app)
        XCTAssertTrue(scrollUntilVisible(rowB, in: app), "App B row should be reachable in the launcher")
        rowB.tap()
        let incrementB = app.buttons["increment"]
        XCTAssertTrue(incrementB.waitForExistence(timeout: 20), "App B should render its own tree (testId increment); launcher status: \(launcherStatus(app))")
        let countB = app.staticTexts["count-value"].firstMatch
        XCTAssertTrue(waitForLabel("0", on: countB, timeout: 10), "App B keeps its own counter, independent of app A")
        attachScreenshot(named: "phone-launcher-app-b")

        // Back to the launcher and reopen A: its instance survived, so the counter is still 1.
        returnToLauncher(in: app)
        XCTAssertTrue(scrollUntilVisible(rowA, in: app), "App A row should still be reachable in the launcher")
        rowA.tap()
        XCTAssertTrue(waitForLabel("1", on: app.staticTexts["count-value"].firstMatch, timeout: 15),
                      "App A state should survive navigating away and back")
        attachScreenshot(named: "phone-launcher-app-a-restored")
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

        // Either the crashed app's fallback line or the launcher failure status counts as the recovery note.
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
        attachScreenshot(named: "phone-launcher-crash-recovered")

        // The unrelated app still opens after another app's boot failed.
        XCTAssertTrue(scrollUntilVisible(rowB, in: app), "App B row should be reachable after the crash")
        rowB.tap()
        XCTAssertTrue(app.buttons["increment"].waitForExistence(timeout: 20),
                      "Another installed app must still boot after one app crashed")
        attachScreenshot(named: "phone-launcher-after-crash-other-app")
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

    @MainActor
    private func openPairingSheet(in app: XCUIApplication) {
        let menuButton = app.buttons.matching(identifier: "smush-trusted-menu-button").firstMatch
        XCTAssertTrue(menuButton.waitForExistence(timeout: 15), "Trusted native menu button should exist")
        menuButton.tap()

        let pairServerItem = app.buttons["menu-pair-server"]
        XCTAssertTrue(pairServerItem.waitForExistence(timeout: 5), "Pair Server menu item should exist")
        pairServerItem.tap()
    }

    @MainActor
    private func waitForValue(_ expected: String, on element: XCUIElement, timeout: TimeInterval) -> Bool {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            if (element.value as? String) == expected {
                return true
            }
            RunLoop.current.run(until: Date().addingTimeInterval(0.05))
        }
        return (element.value as? String) == expected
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
    private func scrollUntilVisible(_ element: XCUIElement, in app: XCUIApplication, maxSwipes: Int = 6) -> Bool {
        if element.waitForExistence(timeout: 2) && element.isHittable {
            return true
        }
        for _ in 0..<maxSwipes {
            app.swipeUp()
            if element.exists && element.isHittable {
                return true
            }
        }
        for _ in 0..<(maxSwipes * 2) {
            app.swipeDown()
            if element.exists && element.isHittable {
                return true
            }
        }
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
