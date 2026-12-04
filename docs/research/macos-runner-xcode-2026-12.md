# macos-26 Xcode/simulator pin vs `apple-simulator.yml` — research 2026-12

Read-only research; **no workflow file was edited**. Gathered 2026-12-04 (UTC, `gh`/`curl` against
live sources) for `.github/workflows/apple-simulator.yml` and failed run `47337665229`.
Companion note (broader image-label survey): `docs/research/macos-runners-2026-12.md` (same day).

**Verdict: MATCHES. No workflow line change required today.** Details and one optional hardening below.

## 1. What the image provides today (macos-26, arm64)

Sources: image readme <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md>
and toolset <https://github.com/actions/runner-images/blob/main/images/macos/toolsets/toolset-26.json>,
both read from `main` on 2026-12-04. Image version `20261130.0538.1`, base macOS 26.7.2 (25G332).

- **Default Xcode: 26.6 (build 17F113)** at `/Applications/Xcode_26.6.app` (symlinked as
  `/Applications/Xcode.app`).
- **Installed Xcodes:** 26.0.1 (17A400), 26.1.1 (17B100), 26.2 (17C52), 26.3 (17C529),
  26.4.1 (17E202), 26.5 (17F42), **26.6 (17F113, default)** — one major (26), all current minors.
- **Simulator runtimes installed (iOS/watchOS):** 26.2, 26.4, **26.5 (newest)**; matching SDKs
  `iphonesimulator26.5` / `watchsimulator26.5` ship with Xcode 26.5–26.6.
- **Device names on the newest runtimes:**
  - iOS 26.5: iPhone 17, iPhone 17 Pro, iPhone 17 Pro Max, iPhone 17e, iPhone Air (+ iPads).
  - watchOS 26.5: Apple Watch Series 11 (42mm), Apple Watch Series 11 (46mm),
    Apple Watch SE 3 (40/44mm), Apple Watch Ultra 3 (49mm).

## 2. What run 47337665229 actually used

`gh run view 47337665229 --log` (Apple Simulator CI, `main`, created 2026-12-04T12:48:22Z, conclusion
`failure` — the failure is a test, see §4, not the toolchain):

```
Select pinned Xcode   → sudo xcode-select -s /Applications/Xcode_26.6.app
                        Xcode 26.6 / Build version 17F113
                        Apple Swift version 6.3.3 (swiftlang-6.3.3.1.3)
Discover simulators   → Selected watchOS simulator: Apple Watch Series 11 (46mm)
                        [com.apple.CoreSimulator.SimRuntime.watchOS-26-5]
                        Selected iOS simulator: iPhone 17 Pro
                        [com.apple.CoreSimulator.SimRuntime.iOS-26-5]
```

Build logs confirm the active toolchain was `/Applications/Xcode_26.6.app/...` with SDK
`iPhoneSimulator26.5.sdk`.

## 3. Do the workflow values match?

| Workflow value (`.github/workflows/apple-simulator.yml`) | Image reality | Match |
|---|---|---|
| `runs-on: macos-26` | Newest GA macOS label (arm64; `macos-latest` also points here) | yes |
| `sudo xcode-select -s /Applications/Xcode_26.6.app` | 26.6 is installed **and is the image default**; path exists verbatim | yes |
| `-destination "platform=iOS Simulator,id=${IOS_SIM_UDID}"` (UDID from discovery) | Discovery picks newest iOS runtime (26.5) and preference `"iPhone 17"` → matched iPhone 17 Pro, a real device on the image | yes |
| `-destination "platform=watchOS Simulator,id=${WATCH_SIM_UDID}"` | Newest watchOS runtime (26.5), preference `"Series 11"` → Apple Watch Series 11 (46mm) | yes |
| `-destination 'generic/platform=iOS Simulator'` / `'generic/platform=watchOS Simulator'` (Release build step) | Generic destinations valid for any installed simulator platform | yes |

Discovery preference lists (`["Series 11","Series 10","SE 3","Ultra","Apple Watch"]` /
`["iPhone 17","iPhone 16","iPhone"]`) all resolve against installed device names; because the script
always sorts to the **newest runtime first**, removal of older 26.x runtimes moves it upward, not into
a hard failure.

## 4. Why run 47337665229 failed (context, not a pin problem)

Failed step: `Run SmushCoreTests on iOS Simulator`. Single failing test:
`DebugSessionClientTests.testScreenshotReturnsPNGBytesUnderLimitAndDownscalesOversizedImages` —
`Timed out waiting for posted debug result 'cmd-shot-1'` + `CancellationError()`
(DebugSessionClientTests.swift:1178-1179). This is the known async-debug-test flake family
(`docs/research/macos-sim-launch-timeouts.md`), unrelated to Xcode/runtime selection: every step got
past `Select pinned Xcode` on Xcode 26.6.

## 5. Deprecations announced for the next 90 days (through 2027-03-04)

Checked open `Announcement`-labelled issues in `actions/runner-images` and the readme banner
(2026-12-04):

- **#15456 (2026-12-03):** macOS 15 Sequoia deprecation starts **2027-08-02**, retirement
  **2027-11-29** — targets `macos-15` only, outside 90 days; `macos-26` checkbox explicitly unchecked.
- **#15397 (2026-11-23):** Xcode 27 GA — an *addition* (`xcode-27` image family), no macOS-26 removal.
- **#15253:** Go 1.24 removed from tool-cache 2026-11-18 — already done, not Apple-related.
- **#13518 / #15226:** macOS 14 Sonoma retired 2026-11-02/23 — already done, we never used it.

**No announced change touches `macos-26`, Xcode 26.6, or the iOS/watchOS 26.5 simulator runtimes
within 90 days.** Per the support policy (max 2 GA + 1 beta OS images; patch versions replaced,
3 newest minor-minor runtime sets kept), the realistic mid-term risks are (a) a hypothetical
Xcode 26.7 *replacing* the 26.6 path (our pin has no existence guard → step-2 hard fail) and
(b) eventual `macos-26` deprecation once a macOS 27-based GA label ships — neither announced.

## 6. Verdict and recommendation

**Matches — no change needed.** The pin (`Xcode_26.6.app`), the discovered simulators
(iOS 26.5 / iPhone 17 Pro, watchOS 26.5 / Series 11 46mm), and all `-destination` values are correct
for the current image and were used successfully in run 47337665229 right up to an unrelated flaky test.

Optional hardening (owner's call; full patch in the companion note
`docs/research/macos-runners-2026-12.md` §4(a)): guard the pin so a future patch-replacement fails with
a readable `::error::` listing installed `Xcode_*.app` instead of a bare `xcode-select` invalid-path.
Monitoring trigger: an `Announcement` mentioning macOS 26 or an Xcode ≥26.7 landing on the image
(`gh api "repos/actions/runner-images/issues?labels=Announcement&state=open"`).

## 7. Sources (all accessed 2026-12-04 UTC)

- macos-26 arm64 image readme (Xcode table incl. default marker, SDK table, installed-simulator
  device lists, image version):
  <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md>
- toolset-26.json (`xcode.default = 26.6`, versions 26.0.1–26.6):
  <https://github.com/actions/runner-images/blob/main/images/macos/toolsets/toolset-26.json>
- Deprecation policy + announcement list:
  <https://github.com/actions/runner-images#image-deprecation-policy>,
  <https://github.com/actions/runner-images/issues?q=label%3AAnnouncement>
  (specifically #15456, #15397, #15253, #13518)
- Own CI evidence: `gh run view 47337665229 --log` +
  `gh run view 47337665229 --json jobs` (failed step list) — 2026-12-04.
- Workflow under review: `.github/workflows/apple-simulator.yml` (local).
