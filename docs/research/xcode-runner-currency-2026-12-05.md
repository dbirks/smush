# Is the Apple CI lane's Xcode/runner pin current? (research, read-only)

`release-watch-2026-12-05b` left **Xcode currency unchecked**. This note closes that box.
Read-only research: **no workflow, action or project file was edited** (`git status` shows only this
file in my scope). Everything below was gathered **2026-12-05 (UTC)** from the live repo files,
`gh api` against `actions/runner-images` (releases, contents, issues/PRs), live `gh run view --log`
evidence from our own CI, and Apple's own pages (URLs inline). **I have no Mac and no runner access:
nothing here is a claimed local build/simulator result.**

Companions (older, same question): `docs/research/xcode27-migration.md` (2026-12-04, the full
migration plan), `docs/research/macos-runner-xcode-2026-12.md` (2026-12-04, "does the pin match the
image?"), `docs/research/macos-runners-2026-12.md` (label survey). This note's job is the *delta*
since those and the currency verdict.

---

## 1. Verdict

**KEEP the pin as-is today — it is exact, deployed and green — but the lane is no longer *current*,
and the bump to `xcode-27` / Xcode 27.2 is now a dated TODO, not an option.**

| Question | Answer |
|---|---|
| Does `runs-on: macos-26` + `/Applications/Xcode_26.6.app` still exist and work? | **Yes.** Image `macos-26-arm64/20261130.0538.1` still ships 26.6 (build 17F113) as the **image default** at that exact path. Our own lane was green with it this morning (§3). |
| Is anything announced against it? | **No.** No open `Announcement` touches `macos-26` or the Xcode 26 series; the only macOS deprecation notice is macOS 15 (#15456). |
| Is it the current stable toolchain? | **No.** Apple's newest stable Xcode is **27.2** (27B52, 2026-10-29); newest beta 27.3 beta 2 (2026-11-16). The lane is **one major behind** and its simulator devices are one generation old (Series 11 / iPhone 17 Pro on iOS·watchOS 26.5). |
| Hard deadline? | **Yes, effectively 2027-04.** From April 2027 App Store Connect requires uploads built with the **27 SDKs**, which do not exist on any `macos-26` image → the current pin cannot produce a submittable build. The lane itself is simulator-only/signing-off, so this is a release-process deadline, not a red-CI deadline. |
| Immediately actionable? | **No — blocked upstream.** The `xcode-27` image has **not been redeployed since 2026-11-23** (`xcode-27-arm64/20261123.0387`), so the merged simulator-runtime fix (#15416, merged **2026-12-02**) is not in the deployed image. Move after the next `xcode-27-arm64` release (§6). |

---

## 2. The repo's Apple pins as read today

| Pin | File:line | Value |
|---|---|---|
| Runner label | `.github/workflows/apple-simulator.yml:58` (ios), `:548` (watch), `:1039` (release); `.github/workflows/apple-core-macos.yml:56` (macOS fast lane) | `macos-26` |
| Xcode | `.github/actions/apple-setup/action.yml:23` | `sudo xcode-select -s /Applications/Xcode_26.6.app` (no existence guard) |
| `DEVELOPER_DIR` | — | not used anywhere; selection is `xcode-select` only |
| Conformance job | `.github/workflows/apple-simulator.yml:1104` | `ubuntu-24.04` (not Apple) |
| Simulator runtimes | `.github/workflows/apple-simulator.yml:102`/`:592` (watch prefs), `:107`/`:597` (iOS prefs) | dynamic: newest runtime wins; prefs `["Series 11","Series 10","SE 3","Ultra","Apple Watch"]` / `["iPhone 17","iPhone 16","iPhone"]`; no runtime name pinned |
| Project generator | `.github/actions/apple-setup/action.yml` (XcodeGen `2.49.0`, sha256-pinned) | unchanged, label-agnostic |
| Deployment floors | `clients/apple/project.yml:5-7` (`options.deploymentTarget` watchOS `10.0` / iOS `17.0`); per-target `deploymentTarget` at `:22` (SmushWatch `10.0`), `:95` (SmushPhone `17.0`), `:158` (SmushCoreTests `17.0`), `:178` (SmushWatchUITests `10.0`), `:193` (SmushPhoneUITests `17.0`) | unaffected by any announced change |
| Swift | `clients/apple/project.yml` `SWIFT_VERSION: "6.0"`; `clients/apple/Packages/SmushCore/Package.swift:1` `swift-tools-version: 6.0`, platforms `.watchOS(.v10) .iOS(.v17) .macOS(.v14)` (`:6-9`) | compiler actually used is Xcode 26.6's **Swift 6.3.3** (§3) |

No `xcode-select`/label pin exists in `clients/apple/project.yml` (it carries no toolchain field), and
`scripts/fetch-quickjs.sh` / `engines/quickjs/VERSION` are engine pins, not Apple ones.

---

## 3. Live evidence that the pin still matches (our CI, today)

`gh run view 47510902490 --log` — `Apple Simulator CI`, run created **2026-12-05T10:44:26Z**,
conclusion **success** (all lanes):

```
iOS simulator / Shared Apple setup   → Select pinned Xcode: Xcode 26.6 / Build version 17F113
                                     → Apple Swift version 6.3.3 (swiftlang-6.3.3.1.3 clang-2100.1.1.101)
iOS simulator / Discover … simulators → Selected watchOS simulator: Apple Watch Series 11 (46mm)
                                        [com.apple.CoreSimulator.SimRuntime.watchOS-26-5]
                                     → Selected iOS simulator: iPhone 17 Pro
                                        [com.apple.CoreSimulator.SimRuntime.iOS-26-5]
```

Same lane also green at `47509864593`, `47502862731`, `47495503149`, `47490211018` (2026-12-05); the
failures in that window were code changes, not toolchain (`gh run list --workflow "Apple Simulator
CI" -L 30`). `Apple core (macOS swift test)` green at `47510902738`.

**Side-effect result worth recording:** the image's default `openssl` is now **OpenSSL 4.1.0**
(macos-26 readme line 64; the OpenSSL-3→4 default flip #14856 went live on macOS 26 with image
`20261130.0538`). Our `Start live TLS test server` step generates EC `prime256v1` self-signed leaves
with that CLI, and `LiveTLSTests` passed on the green runs above — so the certificate-generator half
of the LiveTLS setup is now **verified against OpenSSL 4** by CI, closing the `xcode27-migration.md`
§7 R4 caveat about it. `xcode-27` ships the same OpenSSL 4.1.0, so this is not a migration delta.

---

## 4. What GitHub-hosted macOS images ship right now

Source: `gh api repos/actions/runner-images/releases`, and the readmes/toolsets read from `main`
today.

**Newest releases of the images we use / would use:**

| Image | Newest release tag | Published |
|---|---|---|
| `macos-26-arm64` | `macos-26-arm64/20261130.0538` (image `20261130.0538.1`, macOS 26.7.2 / 25G332) | 2026-11-30 |
| `macos-15-arm64` | `macos-15-arm64/20261130.0572` | 2026-11-30 |
| `xcode-27-arm64` | **`xcode-27-arm64/20261123.0387`** | 2026-11-24 (**11 days stale**) |

The newest `macos-26-arm64` body is a routine tool-refresh (Bundler, Homebrew, Pipx, RubyGems, Vcpkg,
Gradle, bazelisk, gh, Packer, zstd, AWS CLI): **no Xcode change** — 26.6 remains installed and default.

**`macos-26` (arm64) Xcode table** — <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md>:

- `26.6 (default) 17F113 → /Applications/Xcode_26.6.app` (+ `Xcode_26.6.0.app`, `Xcode.app`)
- 26.5 `17F42`, 26.4.1 `17E202`, 26.3 `17C529`, 26.2 `17C52`, 26.1.1 `17B100`, 26.0.1 `17A400`
- iOS/watchOS simulator SDKs+runtimes: **26.2, 26.4, 26.5**; devices incl. iPhone 17/17 Pro/17 Pro
  Max/17e/Air and Apple Watch Series 11 (42/46mm), SE 3, Ultra 3
- toolset: `"xcode": {"default": "26.6", …}` —
  <https://github.com/actions/runner-images/blob/main/images/macos/toolsets/toolset-26.json>
- **No 27-family Xcode on this image at all.**

**`xcode-27` (arm64) — the only image with Xcode 27** —
<https://github.com/actions/runner-images/blob/main/images/macos/xcode-27-arm64-Readme.md>:

- Base **macOS 27.0.1 (26A434)**, image version `20261123.0387.2`, Command Line Tools 27.2.0.0.1792721180
- `27.2 27B52 → /Applications/Xcode_27.2.app`; **`27.1 27A9275` is the image default**; `27.0 27A266a`
  (`/Applications/Xcode_27.app`) — toolset `"default": "27.1"` —
  <https://github.com/actions/runner-images/blob/main/images/macos/toolsets/toolset-xcode-27.json>
  → our pin would be **non-default**, so the existence guard from `xcode27-migration.md` §3 step 2 matters.
- Simulators: iOS 27.0/27.1/27.2, tvOS 27.0/27.2, **watchOS 27.0/27.2**, visionOS 27.0/27.2.
  **No 26.x runtimes preinstalled.** Device names: iPhone 17, 17e, **18 Pro, 18 Pro Max**, Air,
  **iPhone Duo** (27.1/27.2), iPad set; Apple Watch **Series 12 (42/46mm)**, SE 3 (40/44mm),
  **Ultra 4 (49mm)** — **`Series 11` and `Ultra 3` are gone**, so the discovery preference lists
  (`.github/workflows/apple-simulator.yml:102,592`) must gain `Series 12` first or watch tests would
  silently land on **SE 3**; the iOS list (`:107,597`) keeps working via `"iPhone 17"` but lands on
  the plain iPhone 17, not a Pro.
- Labels: `xcode-27` / `xcode-27-xlarge` only (arm64; there is **no** `macos-27` label), per the
  label table <https://github.com/actions/runner-images/blob/main/README.md> and GA announcement
  #15397 <https://github.com/actions/runner-images/issues/15397> ("runner labels and image
  configuration are unchanged"; preview #14404; GitHub changelog
  <https://github.blog/changelog/2026-10-15-xcode-27-runner-image-generally-available/>).
  Specs are the same 3-core/7 GB/14 GB arm64 tier as `macos-26`
  (<https://docs.github.com/en/actions/reference/runners/github-hosted-runners>), so cost class is unchanged.

**Open `Announcement` issues (label search, today):** #15456 (macOS 15 deprecation begins 2027-08-02,
unsupported 2027-11-29), #15397 (Xcode 27 GA — an addition), #15253 (Go 1.24 removal, done), #15226 /
#13518 (macOS 14, done), #14856 (OpenSSL 4 default, done). **Nothing names `macos-26` or Xcode 26.6.**

---

## 5. Apple side: current stable Xcode + submission requirement

- **Newest stable Xcode: 27.2 (build 27B52), released 2026-10-29**; includes **Swift 6.4** and the
  iOS/iPadOS/tvOS/watchOS/macOS/visionOS **27.2** SDKs; requires macOS **26.6 or later**; on-device
  debugging iOS 17+/watchOS 10+.
  <https://developer.apple.com/news/releases/> ·
  <https://developer.apple.com/documentation/xcode-release-notes/xcode-27_2-release-notes>
  Newest pre-release: **Xcode 27.3 beta 2 (27C5035i), 2026-11-16**
  (<https://xcodereleases.com/>). The only December entry is *HomeView Software 27.2.2* (a visionOS
  home-OS update), **not** an Xcode patch.
- **Current submission floor (in force since 2026-04-28):** uploads must be built with **Xcode 26 or
  later** using an **iOS 26 / iPadOS 26 / tvOS 26 / visionOS 26 / watchOS 26 SDK**.
  <https://developer.apple.com/support/upcoming-requirements/requirement-20260428a> — our pin satisfies it.
- **Next announced step:** *"Starting April 2027, apps and games uploaded to App Store Connect need to
  meet the following minimum requirements: iOS and iPadOS apps must be built with the iOS & iPadOS 27
  SDK or later, and target iOS 15 or later; tvOS … tvOS 27 SDK or later; visionOS … 27 SDK; watchOS …
  watchOS 27 SDK or later."*
  <https://developer.apple.com/app-store/submitting/> — **Xcode 26.6 cannot satisfy this** (no 27 SDKs
  exist anywhere in the macOS 26 image family, §4).
- Note for our floors: `project.yml` targets iOS 17 / watchOS 10, well above both the 2026 floor and
  the announced iOS 15 target floor, so nothing in `project.yml` needs to change for the deadline.
- Security-currency input (unchanged from `xcode27-migration.md` §7 R10): Xcode 27.2 has its own
  security content document <https://support.apple.com/en-us/149589>; the 26.x series has nothing
  newer than 26.4. Hosted CI holds no user data, so this is a modest argument, not a fire drill.

---

## 6. Currency delta since `docs/research/xcode27-migration.md` (2026-12-04) and the risk clock

1. **#15416 "Register simulator runtimes as plain disk images on purpose" merged 2026-12-02T12:16Z**
   (<https://github.com/actions/runner-images/pull/15416>) — the image-side mitigation the plan was
   waiting on — **but the deployed `xcode-27-arm64` image is still `20261123.0387`**, so the fix is
   *merged, not shipped*. **This is the single gate on the move.** Re-check with:
   `gh api repos/actions/runner-images/releases -q '[.[]|select(.tag_name|test("xcode-27"))][0].tag_name'`.
2. **#14946 (duplicate/unusable tvOS+watchOS 27 runtimes) is still OPEN**; last vendor comment
   2026-11-30: *"actively working … expecting to release a fix … shortly"*, last field report
   2026-11-28 on our exact target image `20261123.0387.2`. #15334 (runtime unmounts while booting) is
   open, last vendor note 2026-11-19 ("resolved with the latest deployment") — contradicted by the
   later #14946/#15374 reports, i.e. **not believed until a redeploy proves it**. #15374 (downloaded
   26.x runtimes fail on `xcode-27`) is open with vendor follow-up 2026-12-03 — relevant only if we
   ever tried a hybrid image; we must **not** add `-downloadPlatform` fallbacks.
3. **Apple acknowledged the root cause in 27.3 beta 2 release notes** (quoted in #15334, 2026-11-16):
   *"A simulator device might be shut down without warning if its runtime was mounted as a disk image
   and subsequently remounted as a cryptex. (191574717)"* —
   <https://developer.apple.com/documentation/xcode-release-notes/xcode-27_3-release-notes#Simulator>.
   This is exactly our `docs/research/macos-sim-launch-timeouts.md` failure shape, so the risk is a
   **vendor/image** problem, not our code — and a red first run on `xcode-27` must not be read as
   "our tests broke".
4. **macOS-26 disappearance dates.** Policy: deprecation of the oldest label starts once the newest OS
   label goes GA, announced with a date, and tools are removed ~6 months after deprecation
   (<https://github.com/actions/runner-images#image-deprecation-policy>, README lines 113-114/147-153).
   macOS 27 has been GA since 2026-10-15 but has **no plain `macos-27` label** yet, and no macOS 26
   announcement exists. The observed template is macOS 15's #15456: announced **2026-12-03**, i.e.
   ~5 months after macOS 26 GA, with a ~9-month runway (deprecation start 2027-08-02, unsupported
   2027-11-29). Extrapolating that same shape: expect the `macos-26` announcement **H1 2027** and
   removal **no earlier than late 2027**. So the label is not the binding constraint — **the April
   2027 SDK requirement is**.
5. **Patch-slot risk on the current pin.** `macos-26` has carried 26.6 as default since #14344
   (2026-07-21) with no newer 26.x shipped, but if a 26.7 ever lands it may take the 26.6 slot; our
   pin has **no existence guard**, so the failure would be a bare `xcode-select` invalid-path in
   shared setup. Cheapest mitigation available *today* without touching the label: add the same
   `test -d … || { echo "::error::…"; exit 1; }` guard the plan proposes for Xcode 27.

---

## 7. Recommendation

**Do (today): keep everything.** `macos-26` + `Xcode_26.6.app` is present, is the image default, and is
green on our own lane as of 2026-12-05. No announced deprecation touches it. Editing the pins now
would move us onto an image (`xcode-27/20261123.0387`) whose runtime-mount bug is unpatched in the
deployed artifact and whose watch device set our discovery has no preference for.

**Do next (unattended, cheap, behaviour-neutral on `macos-26`):** PR A of `xcode27-migration.md` §3
step 1 — add the new device names to the discovery preference lists so the label switch cannot
silently downgrade the watch device to SE 3. It goes in **four lines** (two jobs × two lists):
`.github/workflows/apple-simulator.yml:102` and `:592` →
`["Series 12", "Series 11", "SE 3", "Ultra", "Apple Watch"]`;
`.github/workflows/apple-simulator.yml:107` and `:597` →
`["iPhone 18 Pro", "iPhone 17", "iPhone 16", "iPhone"]`.
Optionally add the runtime/SDK digest print + `BLOCKED:` guard to the same step.

**Then (the actual currency fix, once unblocked):** PR B — when a release newer than
`xcode-27-arm64/20261123.0387` exists and #14946 is closed/fixed, change
`.github/workflows/apple-simulator.yml:58`, `:548`, `:1039` and
`.github/workflows/apple-core-macos.yml:56` from `macos-26` to **`xcode-27`**, and
`.github/actions/apple-setup/action.yml:23` from `/Applications/Xcode_26.6.app` to
**`/Applications/Xcode_27.2.app`**, preceded by the existence guard (27.2 is *not* that image's
default — 27.1 is). Run on a branch first; expect R3 (Swift 6.4 dependency-scanner / `CQuickJS`
module) and R5 (the SIGKILL handshake's text assertions) to be the things that actually need fixes.
Keep `macos-15` out of scope; we never used it.

**Not needed:** `clients/apple/project.yml` floors (iOS 17 / watchOS 10) and `SWIFT_VERSION: "6.0"`,
`Package.swift` `swift-tools-version: 6.0` / platforms — none is invalidated by Xcode 27 or by the
April 2027 requirement; no `-downloadPlatform`, no XcodeGen bump, no `DEVELOPER_DIR` restructure.

**Monitoring trigger (one command, weekly-ish):**
`gh api repos/actions/runner-images/releases -q '[.[]|select(.tag_name|test("xcode-27|macos-26"))][0:3][]|.tag_name'`
plus `gh api "repos/actions/runner-images/issues?labels=Announcement&state=open" -q '.[].title'` —
act on (a) a new `xcode-27-arm64/*` release, (b) any announcement naming macOS 26 or Xcode 26.6, or
(c) date proximity to 2027-04-01 if (a) has not happened.

---

## 8. Sources

Runner images (all `gh api`, 2026-12-05):
`releases` list → `macos-26-arm64/20261130.0538`, `macos-15-arm64/20261130.0572`,
`xcode-27-arm64/20261123.0387`; release body `id=463671599` (macos-26 `20261130.0538.1`, no Xcode
change); `contents/images/macos/macos-26-arm64-Readme.md`;
`contents/images/macos/xcode-27-arm64-Readme.md`;
`contents/images/macos/toolsets/toolset-26.json` · `toolset-xcode-27.json`;
`contents/README.md` (labels + deprecation policy);
issues/PRs **#15397** (Xcode 27 GA), **#15456** (macOS 15 deprecation), **#14856/#15285** (OpenSSL 4
default), **#15253** (Go), **#15334**, **#15374**, **#14946**, **#15416** (merged 2026-12-02),
**#14344/#14416/#14172/#14182/#14001** (default-Xcode history on macOS 26), **#14404** (27 preview).

Apple: <https://developer.apple.com/news/releases/>,
<https://developer.apple.com/documentation/xcode-release-notes/xcode-27_2-release-notes>,
<https://developer.apple.com/documentation/xcode-release-notes/xcode-27_3-release-notes#Simulator>,
<https://developer.apple.com/app-store/submitting/> (April 2027 requirement),
<https://developer.apple.com/support/upcoming-requirements/requirement-20260428a> (current floor),
<https://developer.apple.com/news/?id=k1mtkt1k> (submissions open for OS 27),
<https://support.apple.com/en-us/149589> (Xcode 27.2 security content),
<https://xcodereleases.com/> (build/dates cross-check).

GitHub docs / blog: <https://docs.github.com/en/actions/reference/runners/github-hosted-runners>,
<https://github.blog/changelog/2026-10-15-xcode-27-runner-image-generally-available/>,
<https://github.blog/changelog/2026-09-10-xcode-27-runner-image-now-runs-on-macos-27/>.

Own CI evidence: `gh run view 47510902490 --log` (2026-12-05, success),
`gh run list --workflow "Apple Simulator CI" --limit 30`,
`gh run list --workflow "Apple core (macOS swift test)" --limit 5`.

Not verified here (do not quote as results): no Xcode 27 build/test run, no `xcodegen generate` run,
no simulator booted — I have no Mac and no runner access. Device-name/runtime facts are the image
readmes' tables, not `simctl` output I produced.
