# Reliable XCUITest navigation in watchOS SwiftUI Lists (Xcode 26 / watchOS 26 sim)

Worker `research-watch-uitest-taps`. Web research only; no test or source file was changed. No Xcode/simulator here
(Linux), so nothing was reproduced locally: each claim is a quotation from a cited source, a reading of our own code,
or a labelled recommendation. §5 is a proposal for the owner of `clients/apple/Tests/WatchUITests/SmushWatchUITests.swift`.
The XCUITest reference now lives under the `xcuiautomation` framework docs, where watchOS is a listed platform.

## 1. Known watchOS hit-point / scrolling problems

- `isHittable` is false "if the element doesn't exist, is offscreen, or is covered by another element", and explicitly
  false "for an offscreen element in a scrollable view, **even if** the element can be scrolled into a hittable
  position". So `exists && isHittable` is the only sound scroll-loop predicate.
  <https://developer.apple.com/documentation/xcuiautomation/xcuielement/ishittable>
- `tap()` "sends a tap event to a hittable point the system computes"; "if the element exists within a scrollable view
  but is offscreen, the framework attempts to scroll the element onscreen before performing the tap". That auto-scroll
  is the weak link in SwiftUI rows: our exact signature (element found, tap does not throw, nothing navigates) is
  reported widely, and an Apple engineer's answer was that events are dropped while the app is still settling after
  launch, prescribing a settle delay before interacting. <https://stackoverflow.com/q/62714744>,
  <https://stackoverflow.com/q/37276597>
- `scroll(byDeltaX:deltaY:)` is iOS/iPadOS/Mac Catalyst 15.0+ and macOS only — **no watchOS**, so unusable here
  <https://developer.apple.com/documentation/xcuiautomation/xcuielement/scroll(bydeltax:deltay:)>, and there is **no
  public `scrollToElement` or `scroll(edge:offset:)`** (both doc slugs 404); "scroll to element" guides hand-roll a
  swipe loop bounded by `isHittable`/frame checks.
  <https://ashraf-ali-aa.github.io/XCUITest-Guide/docs/xcuitest/scrolling/>,
  <https://www.browserstack.com/guide/scroll-to-element-in-xcuitest>, <https://stackoverflow.com/q/54316004>
- `swipeUp()` / `swipeUp(velocity:)` *are* declared for watchOS but are the wrong tool here: an app-level
  `app.swipeUp()` "will only move a few pixels" and belongs on the scroll container instead
  (<https://stackoverflow.com/q/43806462>); XCUITest swipe regressions recur across Xcode versions
  (<https://developer.apple.com/forums/thread/694469>, <https://github.com/calabash/calabash-ios/issues/253>); and
  both 2026 watchOS XCUITest runners agree — Appium's watchOS guide says standard W3C tap/swipe Actions **do not
  work** on watchOS (<https://appium.github.io/appium-xcuitest-driver/latest/guides/watchos/>,
  <https://appium.io/docs/en/latest/blog/2026/09/01/announcing-watchos-simulator-support-in-the-xcuitest-driver/>),
  and CallStack's spike reports "**unbounded `XCUIElement` swipes stalled the main thread for 30 s+ on watchOS**",
  scrolls with **Digital Crown rotation** instead, and settles after it because "**the first tap after a crown scroll
  was swallowed once**" (<https://github.com/callstack/agent-device/issues/4738>; prior spike on Xcode 26.6 /
  watchOS 26.5 / Series 11 46 mm sim, crown rotation demonstrated:
  <https://github.com/kaeawc/auto-mobile/blob/main/docs/devlog/2026-10-31-xcuitest-spike-watchos-runner.md>).
- The crown is the platform-native list input, public API since Xcode 13: `XCUIDevice.rotateDigitalCrown(delta:)` /
  `(delta:velocity:)`, **watchOS** and visionOS only, `1.0` = one full rotation, positive delta = scroll upward, velocity
  an `XCUIGestureVelocity` preset. <https://developer.apple.com/documentation/xcuiautomation/xcuidevice/rotatedigitalcrown(delta:)>,
  <https://developer.apple.com/videos/play/wwdc2021/10208/> (Xcode 12.5 = first watchOS UI-testing support).
- A SwiftUI `List` surfaces as a **collection view**, not a table, and a row `NavigationLink`/`Button` sits under
  `otherElements`: `app.collectionViews` / `app.otherElements.buttons["id"]` are the shapes that work.
  <https://stackoverflow.com/q/69107966>, <https://stackoverflow.com/q/67682345>
- A row whose tap target is only its text yields a hit point outside the visible band ("tap did nothing"); fix that in
  the view — make the whole row the control (`Button` + `.contentShape(Rectangle())`, full-width label).
  <https://stackoverflow.com/q/68346592>, <https://harrygoodwin.dev/posts/Fully-Tappable-Rows-In-SwiftUI-Lists-And-My-Journey-To-Them>
- `coordinate(withNormalizedOffset:)` computes a point from the element frame and bypasses the `isHittable` guard — the
  standard `forceTap` fallback, which happily taps a covered point; use it only after verifying the frame sits inside
  the list's visible band. <https://developer.apple.com/documentation/xcuiautomation/xcuielement/coordinate(withnormalizedoffset:)>

## 2. Is `.accessibilityIdentifier` preserved on a watchOS List row?

Yes, with caveats. The `XCUIElementQuery` string subscript "returns a descendant element that matches a provided
identifier"
(<https://developer.apple.com/documentation/xcuiautomation/xcuielementquery/subscript(_:)>); in practice matching
accepts identifier **or** label, which is why `buttons["Test App A"]` resolves through `accessibilityLabel`. Setting
both does not change *which* element you get, only which string you may use; a tree dump of a SwiftUI `List` row shows
`Button … identifier: 'task.row', label: 'Buy milk'`. Prefer the identifier: labels are localized, absorb sibling text
and change with copy.
<https://testingbot.com/resources/courses/xcuitest/queries-and-accessibility-identifiers>,
<https://stackoverflow.com/q/60637460>, <https://www.skakarh.com/blog/ios-accessibility-identifiers>.
Caveat: making a container a single accessibility element hides its children from XCUITest
<https://stackoverflow.com/q/63511569>, so keep the identifier on the control — as `HostShellView.swift:1452` already
does (`launcher-app-<appId>`) — and query rows by that identifier, not by display name.

## 3. Waiting for navigation completion

`waitForExistence(timeout:)` samples only `exists`
(<https://developer.apple.com/documentation/xcuiautomation/xcuielement/waitforexistence(timeout:)>), which our launcher
satisfies *before* the JS app tree mounts — so the existing 20 s waits are not the bug. Prefer: (a)
`wait(for:toEqual:timeout:)` (`func wait<V>(for: KeyPath<XCUIElement, V>, toEqual: V, timeout: TimeInterval) -> Bool`,
watchOS-supported) on `\.isHittable` or `\.label`
<https://developer.apple.com/documentation/xcuiautomation/xcuielement/wait(for:toequal:timeout:)>; (b)
`XCTNSPredicateExpectation` with `"hittable == true && exists == true"`
<https://developer.apple.com/documentation/xctest/xctnspredicateexpectation>; (c) `waitForNonExistence(timeout:)` on
`native-app-list`, to prove the launcher left
<https://developer.apple.com/documentation/xcuiautomation/xcuielement/waitfornonexistence(timeout:)>, plus
`app.wait(for: .runningForeground, timeout:)` after launch
<https://developer.apple.com/documentation/xcuiautomation/xcuiapplication/wait(for:timeout:)>. Replace `waitForLabel`'s
`RunLoop.current.run(until:)` spin with (a).

## 4. Our failure, read from the code

`HostShellView.swift:1430-1461`: each row is a `VStack` whose first child is the `Button` (title line only, so the hit
point is the middle of a ~20 pt line) with sibling caption / `Fallback note:` `Text`s below that grow the row.
`scrollUntilVisible` (test:224) loops `app.swipeUp()`, returns the moment `exists && isHittable`, then taps. On a
46 mm watch that (a) barely scrolls, (b) can leave the title line under the nav bar or the `Status` banner, where the
*covering* view owns the hit point, and (c) taps inside the post-launch settling window. Result: tap synthesized, no
navigation, `buttons["increment"]` never appears; the crash test's "can't scroll to row B" is that same `app.swipeUp()` weakness.

## 5. Proposed rewrite (watchOS only)

```swift
/// Crown-scroll the launcher until `element` is hittable *inside the list's visible band*. The crown (not
/// `app.swipeUp()`) is the watch-native list input; settle after each rotation, since a tap issued during or
/// right after a scroll step can be swallowed (agent-device#4738).
@MainActor
private func scrollUntilVisible(_ element: XCUIElement, in app: XCUIApplication,
                                listID: String = "native-app-list", maxTurns: Int = 8) -> Bool {
    let list = app.descendants(matching: .any)[listID].firstMatch
    guard list.waitForExistence(timeout: 20) else { return false }
    for _ in 0..<maxTurns {
        if hittableInBand(element, list: list) { return true }
        XCUIDevice.shared.rotateDigitalCrown(delta: 0.4, velocity: .fast)   // Apple: positive = "scrolling upward"; verify direction
        settle(0.35)
    }
    return hittableInBand(element, list: list)
}

/// exists, hittable, and fully inside the list below the nav bar.
@MainActor
private func hittableInBand(_ element: XCUIElement, list: XCUIElement) -> Bool {
    guard element.exists, element.isHittable else { return false }
    let frame = element.frame
    return !frame.isEmpty && list.frame.insetBy(dx: 0, dy: 8).contains(frame)
}

@MainActor
private func settle(_ seconds: TimeInterval) {
    let deadline = Date().addingTimeInterval(seconds)
    while Date() < deadline { usleep(25_000) }   // sleep; never a RunLoop spin
}

/// Open a launcher row by identifier and prove the app took over the screen.
@MainActor
private func openLauncherRow(_ appID: String, in app: XCUIApplication) {
    let row = app.descendants(matching: .any)["launcher-app-\(appID)"].firstMatch
    XCTAssertTrue(scrollUntilVisible(row, in: app), "launcher row \(appID) unreachable")
    XCTAssertTrue(row.wait(for: \.isHittable, toEqual: true, timeout: 5), "row \(appID) not hittable")
    row.tap()
    let increment = app.buttons["increment"].firstMatch
    if !increment.wait(for: \.isHittable, toEqual: true, timeout: 20) {
        row.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.5)).tap()   // forceTap fallback
        XCTAssertTrue(increment.wait(for: \.isHittable, toEqual: true, timeout: 20),
                      "app \(appID) never rendered after coordinate tap; \(launcherStatus(app))")
    }
    XCTAssertTrue(app.descendants(matching: .any)["native-app-list"].firstMatch
                      .waitForNonExistence(timeout: 5), "launcher still owns the screen")
}
```

Call sites become `openLauncherRow("app-a", in: app)`; keep label checks as separate `XCTAssertEqual(row.label, …)` and
keep the `Fallback note:` `BEGINSWITH` predicate. `\.isHittable` is KVO-observable but is not in Apple's enumerated
`AttributeName` list — if your SDK rejects it, use the `XCTNSPredicateExpectation("hittable == 1")` form (§3b) instead.
If the forceTap branch fires repeatedly, fix the view, not the test (`.buttonStyle(.plain)` +
`.contentShape(Rectangle())`, or promote the row to the `Button`). Before any of that, re-run both tests on CI with
`-debugTest` plus an `XCTAttachment(string: app.debugDescription)` at the failure point: "tap accepted, no navigation"
is also what an app-boot failure looks like, and the tree dump beside `launcher-status` settles which one it is.
