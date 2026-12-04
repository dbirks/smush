# Hosted macOS runner images and Xcode vs `apple-simulator.yml` — research 2026-12

Read-only research. **The workflow was not edited.** Facts gathered 2026-12-04 (UTC) from
`actions/runner-images` `main` (via `gh api`), the runner-image toolset JSON, the GitHub Changelog,
Apple's release RSS, and the GitHub Actions runner reference docs. Local file inspected:
`.github/workflows/apple-simulator.yml`.

## 1. What our workflow selects today

`.github/workflows/apple-simulator.yml` (job `apple-simulators`):

| Knob | Current value | Notes |
|---|---|---|
| `runs-on` | `macos-26` | Per the runner-images README this label is the **arm64 (Apple Silicon)** macOS 26 image (`macos-latest` also points here). x64 needs `macos-26-intel` / `macos-26-large`. |
| Hardware | 3-core M1, 7 GB RAM, 14 GB SSD | standard GitHub-hosted macOS arm64 tier |
| Xcode | `sudo xcode-select -s /Applications/Xcode_26.6.app` (hard-coded path, no existence guard) | build `17F113` |
| DEVELOPER_DIR | never set | selection is global-per-step via `xcode-select` |
| Simulator runtimes | discovered at run time: newest `watchOS` and newest `iOS` runtime, device picked from `["Series 11","Series 10","SE 3","Ultra","Apple Watch"]` / `["iPhone 17","iPhone 16","iPhone"]` (substring match, insertion order) | no run-time pin |
| Deployment floors | iOS 17.0 / watchOS 10.0 (`clients/apple/project.yml`) | unrelated to runner currency |

Live evidence of what the discovery step actually resolves (run `47279236267`, `main`, 2026-12-04 06:10 UTC):

```
Select pinned Xcode: Xcode 26.6
Selected watchOS simulator: Apple Watch Series 11 (46mm) [com.apple.CoreSimulator.SimRuntime.watchOS-26-5]
Selected iOS simulator:  iPhone 17 Pro            [com.apple.CoreSimulator.SimRuntime.iOS-26-5]
```

(The substring preferences are order/listing dependent: `"iPhone 17"` matched *iPhone 17 Pro*,
`"Series 11"` matched the 46 mm variant. Watch UI tests tap elements, not coordinates
(`clients/apple/Tests/WatchUITests/SmushWatchUITests.swift`), so a device-model change is a
runtime/geometry datapoint, not an immediate breakage.)

## 2. Current hosted-image facts (fetched 2026-12-04)

`images/macos/` in `actions/runner-images@main` contains readme pairs for **macos-15**, **macos-26**
and a single **`xcode-27-arm64`** image, plus toolsets `14`, `15`, `26`, `xcode-27`.

| Image | Label(s) | Base OS | Xcode installed | Default Xcode | Simulator runtimes (iOS / watchOS) |
|---|---|---|---|---|---|
| macOS 26 arm64 | `macos-26`, `macos-latest`, `macos-26-xlarge` | macOS 26.7.2 (image `20261123.0526.1`, deploying `20261130.0538.1`) | 26.0.1, 26.1.1, 26.2, 26.3, 26.4.1, 26.5, **26.6** | **26.6 (17F113)** | iOS 26.2, 26.4, 26.5 / watchOS 26.2, 26.4, 26.5 |
| macOS 26 x64 | `macos-26-intel`, `macos-26-large`, `macos-latest-large` | macOS 26.6.1 (readme image `20260824.0517.1`) | same 26.x set | 26.6 | same |
| macOS 15 arm64 | `macos-15` | macOS 15.8.2 | 16.0–16.4 (default **16.4**), 26.0.1, 26.1.1, 26.2, 26.3 | 16.4 | Xcode 26.0.1 runtimes were removed 2026-01-26 |
| Xcode 27 arm64 | `xcode-27`, `xcode-27-xlarge` | **macOS 27.0.1** (image `20261123.0387.2`) | 27.0, **27.1 (default)**, 27.2 | 27.1 (27A9275) | iOS 27.0/27.1/27.2, watchOS 27.0/27.2 — **no 26.x runtimes, no Intel variant, arm64 only** |

Simulator device families that matter to us:

- macos-26 (any Xcode 26.x): iOS — iPhone 16e, **iPhone 17 / 17 Pro / 17 Pro Max / 17e, iPhone Air**;
  watchOS — **Series 11 (42/46 mm)**, SE 3 (40/44 mm), Ultra 3 (49 mm).
- `xcode-27`: iOS — iPhone 17 / 17e / 17 Pro…, **iPhone 18 Pro / 18 Pro Max**, iPhone Air, iPhone Duo (27.1+);
  watchOS — **Series 12 (42/46 mm)**, SE 3, **Ultra 4 (49 mm)** — *Series 11 and Ultra 3 are gone*.

Support policy that drives all of this (`runner-images` README): one **major** Xcode per macOS image, all
minors of that major available, patch versions **replaced** by the next patch, and only the three latest
`major.minor` platform/simulator runtime sets kept per image. GA support is capped at 2 OS versions + 1 beta;
deprecation of the oldest starts once a newer GA label ships.

## 3. Verdicts

1. **Newest non-beta stable *macOS* image: YES.** `macos-26` (arm64) is the newest GA macOS label and is
   what `macos-latest` resolves to today (announcement #14167 moved `macos-latest` to `macos-26` in
   June 2026). There is **no `macos-27` label**: Apple-OS-27-based CI ships as the Xcode-branded image
   `xcode-27`, GA since #15397 (2026-11-23), preview since #14404 (2026-07-16), announced by GitHub on
   2026-10-15. GA ⇒ under SLA, so `xcode-27` is no longer "beta-only".
2. **Newest stable Xcode available *on our image*: YES.** 26.6 (build 17F113) is both the image default and
   the highest Xcode in `toolset-26.json`. Apple's last 26.x Xcode was **Xcode 26.6 (17F113), 2026-06-25**;
   nothing newer in the 26 line has shipped (Apple release feed shows no `Xcode 26.7`).
3. **Newest stable Xcode overall: NO.** Apple shipped Xcode 27 (2026-09-14), 27.1 (2026-10-15) and
   **27.2 (27B52, 2026-10-29)** — all stable. The `docs/research/toolchain-currency-2026-12.md` watch item
   ("27 is public preview only … until GM") **is now satisfied**: Xcode 27 is GM/GA, just on a different
   image family.
4. **Is any runtime we select scheduled for removal? NO.** We select the *newest* runtimes (iOS 26.5 /
   watchOS 26.5), which are the tip of the image's 3-runtime window (26.2/26.4/26.5). The announced
   removals (#13392 Xcode ≤16.3 runtimes, #13570 Xcode 26.0.1 runtimes, both 2026-01-12/26) hit
   **macOS 15** only; there is no deprecation announcement for `macos-26` — #15456 (2026-12-03) targets
   **macOS 15** (deprecate 2027-08-02, retire 2027-11-29). Because discovery always picks the newest
   available runtime, future removals of older 26.x runtimes shift us upward instead of breaking.
5. **Real currency risk is the hard pin + the image-family shift**, not the runtimes:
   - `sudo xcode-select -s /Applications/Xcode_26.6.app` has **no existence check**. GitHub's stated
     patch-replacement policy means a hypothetical 26.7 (or an image change that drops a 26.x minor)
     turns into a confusing `xcode-select: error: invalid path` failure at step 2 of every Apple CI run.
   - When `macos-26` eventually starts deprecating, `macos-latest`/`macos-26` will not silently move to
     macOS 27 — the move is a label change to the `xcode-27` family. We must adopt that label deliberately;
     nothing will migrate us automatically.
   - Migrating to `xcode-27` changes the *watch* device selection silently: with our preference list,
     "Series 11"/"Series 10" are absent, so `SE 3` wins over Series 12 (first SE 3 entry listed, i.e. 40 mm
     for `SmushWatchUITests`; different screen size, and the runtime becomes watchOS 27.x), so the preference
     list must be extended in the same commit.

## 4. Recommended YAML change (not applied — orchestrator decision)

**(a) Now, one step, zero behavioural change** — fail loudly instead of cryptically if the pinned Xcode
leaves the image, and keep the pin value in one place:

Add `env:` to the `apple-simulators` job (next to `timeout-minutes: 75`) and replace the body of the
existing "Select pinned Xcode" step:

```yaml
    env:
      SMUSH_XCODE: "26.6"   # must exist as /Applications/Xcode_${SMUSH_XCODE}.app on macos-26
```

```yaml
      - name: Select pinned Xcode
        run: |
          xcode_app="/Applications/Xcode_${SMUSH_XCODE}.app"
          if [ ! -d "$xcode_app" ]; then
            echo "::error::Pinned Xcode ${SMUSH_XCODE} is not installed on this macos-26 image; installed:"
            ls -d /Applications/Xcode_*.app 2>/dev/null || true
            exit 1
          fi
          sudo xcode-select -s "$xcode_app"
          xcodebuild -version
          swift --version
```

Nothing else in the workflow needs to change: `macos-26` is the newest stable image, 26.6 is the newest
Xcode on it and also its default, and the runtime discovery already tracks the image's newest runtimes.
(Alternative that drops the `sudo`: replace the step with job-level
`env: DEVELOPER_DIR: /Applications/Xcode_26.6.app/Contents/Developer`, which `xcodebuild`, `xcrun` and
`simctl` all honour. Verify in a branch run before switching, since our current approach is proven green.)

**(b) Forward-looking, as its own experimental PR** — adopt the Xcode 27 image family. Three coordinated edits (pseudo-diff, not a drop-in block), not one:

```yaml
    runs-on: xcode-27                                    # was: macos-26 (arm64-only image, macOS 27 base)
      # Select pinned Xcode
      sudo xcode-select -s /Applications/Xcode_27.1.app  # image default; 27.2 also present
      # discovery step
      watch = pick_device("watchOS", ["Series 12", "Series 11", "SE 3", "Ultra", "Apple Watch"])
      ios   = pick_device("iOS", ["iPhone 18 Pro", "iPhone 17", "iPhone 16", "iPhone"])
```

Gate it on a branch run because it also moves: base OS 26→27, simulator runtimes to 27.x only, CLT 27.2,
OpenSSL default 3→4 (#14856, already live on macOS 26 too), and the watch device model. XcodeGen 2.49.0 and
`SWIFT_VERSION 6.0` with Xcode 27 were **not verified** here — no local Mac, nothing claimed.

**(c) Optional, unrelated to currency but relevant to the launch-timeout research**
(`docs/research/macos-sim-launch-timeouts.md`): the standard macOS arm64 tier is 3-core/7 GB. `xcode-27-xlarge`
/ `macos-26-xlarge` are 5-core M2/14 GB larger runners — paid, needs a Team/Enterprise plan and credit card,
so only worth it if watch/iOS launch timeouts keep dominating wall time.

## 5. Monitoring

Watch the Announcement label for the three events that would make this note stale: a `macos-26`
deprecation announcement, Xcode 27.3 GM (would land on `xcode-27`, not on macOS 26), and an
`xcode-28`/`macos-28` preview announcement.

```bash
gh api "repos/actions/runner-images/issues?labels=Announcement&state=open&per_page=30" \
  --jq '.[] | select(.title | test("macOS|Xcode"; "i")) | "\(.number) \(.created_at) \(.title)"'
gh api repos/actions/runner-images/contents/images/macos/toolsets/toolset-26.json --jq '.content' \
  | base64 -d | jq '.xcode.default, [.xcode.arm64.versions[].link]'
```

## 6. Sources (all accessed 2026-12-04 UTC)

- `images/macos` listing (macos-15/26 readme pairs, `xcode-27-arm64-Readme.md`) —
  <https://github.com/actions/runner-images/tree/main/images/macos>
- `toolset-26.json` (Xcode list, default 26.6, per-version `install_runtimes`) —
  <https://github.com/actions/runner-images/blob/main/images/macos/toolsets/toolset-26.json>
- `toolset-xcode-27.json` (default 27.1; 27.0/27.1/27.2) —
  <https://github.com/actions/runner-images/blob/main/images/macos/toolsets/toolset-xcode-27.json>
- macOS 26 arm64 image readme (Xcode table, SDKs, installed simulators, image version) —
  <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-arm64-Readme.md>
- macOS 26 x64 readme — <https://github.com/actions/runner-images/blob/main/images/macos/macos-26-Readme.md>
- macOS 15 arm64 readme (Xcode 16.4 default, max 26.3) —
  <https://github.com/actions/runner-images/blob/main/images/macos/macos-15-arm64-Readme.md>
- Xcode 27 arm64 readme (macOS 27.0.1, Xcode 27.0/27.1/27.2, iPhone 18 / Series 12 / Ultra 4) —
  <https://github.com/actions/runner-images/blob/main/images/macos/xcode-27-arm64-Readme.md>
- Root README (label table incl. `macos-26` = arm64 = `macos-latest`; Xcode/platform support policy;
  deprecation policy) — <https://github.com/actions/runner-images/blob/main/README.md>
- Announcement #15397 "Xcode 27 is now generally available" (2026-11-23) —
  <https://github.com/actions/runner-images/issues/15397>
- GitHub Changelog "Xcode 27 runner image generally available" (2026-10-15) —
  <https://github.blog/changelog/2026-10-15-xcode-27-runner-image-generally-available/>
- Announcement #14404 (Xcode 27 public preview, 2026-07-16) · #14344 (default Xcode → 26.6 on 2026-07-21) ·
  #14167 (`macos-latest` → `macos-26`, June 2026) · #15285 (OpenSSL 4 default on macOS 26 / Xcode 27)
- Announcement #15456 "macOS 15 … begin deprecation on August 2 [2027] … fully unsupported by November 29,
  2027" (2026-12-03) — <https://github.com/actions/runner-images/issues/15456>
- #13570 (Xcode 26.0.1 sim runtimes removed from macOS 15 on 2026-01-26), #13392 (Xcode ≤16.3 runtimes
  removed from macOS 15 on 2026-01-12), #13345 (Xcode 16.4 removed from macOS 26 on 2025-12-08) — precedent
  for how these removals get announced.
- Image update issues #15395 / #15439 (macos-26-arm64 `20261123.0526.1` → `20261130.0538.1`, Xcode set
  unchanged) — <https://github.com/actions/runner-images/issues/15439>
- Apple release feed (Xcode 26.6 = 17F113 on 2026-06-25; Xcode 27 2026-09-14, 27.1 2026-10-15,
  27.2 27B52 2026-10-29; no Xcode 26.7) — <https://developer.apple.com/news/releases/rss/releases.rss>
- Runner specs / labels — <https://docs.github.com/en/actions/reference/runners/github-hosted-runners> and
  <https://docs.github.com/en/actions/reference/runners/larger-runners>
- Own CI evidence: `gh run view 47279236267 --log` (2026-12-04, main): Xcode 26.6 selected, iOS-26-5
  iPhone 17 Pro, watchOS-26-5 Apple Watch Series 11 (46 mm).

## 7. Related notes

- `docs/research/toolchain-currency-2026-12.md` §Watch items is now partly stale (it said Xcode 27 was
  preview-only). Its recommendation (stay on the 26.6 pin until GM) still holds for `macos-26`; the
  GM condition is met, so §4(b) above is the follow-up.
- Concurrent failures on `main` while this research ran (`47279236267`, `47278155000`, `47277130598` failed in
  `Run SmushWatchUITests on watchOS Simulator`; `47278802956` in `Run SmushCoreTests on iOS Simulator`) are
  test/code failures, not image or Xcode selection failures — all four got past "Select pinned Xcode".
