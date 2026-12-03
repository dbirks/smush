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
        for _ in 0..<maxSwipes {
            app.swipeUp()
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
