# Device support matrix (watch / iOS / Android / preview)

The declared matrix comes from the capability registry, not from this file:
each method in `protocol/capabilities/*.json` lists its supported `targets`
(`watchos`, `ios`, `android`, `preview`). There is no separate `platforms` field;
`targets` is the platform declaration. The generated
[capabilities.md](capabilities.md) and `smush sdk describe` render it, and CI
fails if the generated output drifts from the registry (SDK-03, SDK-07).

**All 53 registry methods declare all four targets.** That is the contract an app
may write against — it is *not* a claim that every host serves every method today.
Two other columns decide what actually happens on a device:

1. **Host implementation** — does that host's broker dispatch the method, or answer
   `UNAVAILABLE`?
2. **Verification status** — what has been tested, and on what. See
   [docs/STATUS.md](../STATUS.md). Mock results and simulator results are **not**
   hardware evidence (SDK-07), and a passing desktop run does not raise a watch
   budget.

Always check the first two at runtime rather than hard-coding a device name:

```sh
smush sdk describe voice.dictate --target watchos          # declared contract
```

```ts
import { capabilities } from "@smush/sdk";
const s = await capabilities.status("voice.dictate");
// { supported, configured, granted, online, available, reason? }
```

## Namespace matrix (declared targets, all `watchos`/`ios`/`android`/`preview`)

| Namespace | Methods | Location | Offline mode | Grant |
| --- | --- | --- | --- | --- |
| `ai` | 2 (`chat`, `models`) | server | unavailable | `ai.chat` |
| `apps` | 1 (`listInstalled`) | device | works | `launcher` |
| `backend` | 1 (`request`) | server | unavailable | `backend` |
| `capabilities` | 2 (`describe`, `status`) | device | works | — |
| `config` | 1 (`get`) | device | works | — |
| `connections` | 2 (`list`, `request`) | device / server | works / unavailable | `connections` |
| `db` | 7 | device | works | `storage.db` |
| `device` | 2 (`info`, `capabilities`) | device | works | — |
| `files` | 4 | device | works | `storage.files` |
| `haptics` | 1 (`play`) | device | works | — |
| `jobs` | 4 | server | queued (`submit`) / unavailable | `jobs.submit` |
| `log` | 4 | device | works | — |
| `navigation` | 4 (`push`, `pop`, `replace`, `openApp`) | device | works | `launcher` for `openApp` |
| `notifications` | 2 | device | works | `notifications` |
| `outbox` | 4 | device | works | `outbox` |
| `permissions` | 2 | device | works | — |
| `storage` | 5 | device | works | `storage.local` |
| `ui` | 2 (`alert`, `toast`) | device | works | — |
| `voice` | 3 | device / server | platform-dependent (`dictate`, `record`), unavailable (`transcribe`) | `voice` |

`device.capabilities()` and `capabilities.status()` are the supported,
non-identifying way to ask "is this here?" — `device.info()` returns platform and
device class, deliberately not a fingerprint (K-01).

## Browser preview (development target)

`@smush/preview` runs the same compiled bundle in QuickJS-NG (WASM) inside a
sandboxed worker on a separate origin (ARCHITECTURE §9). Its provider registry
(`packages/preview/src/providers/`) implements all 53 methods:
`ai.*`, `apps.listInstalled`, `backend.request`, `capabilities.*`, `config.get`,
`connections.*`, `db.*`, `device.*`, `files.*`, `haptics.play`, `jobs.*`, `log.*`,
`navigation.*`, `notifications.*`, `outbox.*`, `permissions.*`, `storage.*`,
`ui.alert`, `ui.toast`, `voice.*`.
`files.*` is an in-memory app sandbox honouring the registry limits (1 MiB per file,
20 MiB per app, utf8/base64, `created`/`deleted` flags, deterministic `list`) and is
gated on the `storage.files` grant like every other granted method.

Anything the provider registry does not know answers `UNAVAILABLE: Capability method '…' is
not available in preview` — as of HEAD **no registry method is missing a preview provider**:
the target-matrix gate records zero preview gaps, and the only accepted gap left anywhere is
`ai.models` on the native brokers (see below). Preview is meanwhile the only host that
serves `ai.models`, which the native brokers leave `UNAVAILABLE`. Server-located methods
need fixtures in the preview session and fail `OFFLINE` while `SimSettings.offline` is on.
Preview
profiles are approximate: watch 184×224, iPhone 390×844, Android 412×915 CSS px
(W-02) — a preview screenshot is not a simulator result, let alone a device one.

## Native hosts: what the brokers dispatch today

The gate is the source of truth for this section, not this prose: `node
scripts/check-target-matrix.mjs` (verify step `target-matrix`, SDK-07) parses the Apple
dispatch switch in `CapabilityBroker.swift`, the Android `SUPPORTED` set in
`CapabilityBroker.kt` and the preview provider registrations, compares all three with the
registry `targets`, and fails unless every remaining hole is recorded in
`protocol/target-gaps.json` with a reason and owner task. At `0d43f67` it prints:

```text
Target     Claimed  Implemented  Accepted gaps
watchos         53           52              1
ios             53           52              1
android         53           52              1
preview         53           53              0
target-matrix: OK
```

**Both native brokers dispatch 52 of the 53 registry methods — the same 52, method for
method.** `ai.models` is the only native gap left (`Admin-only route; no device API`, owner
task `native-ai-models`): both hosts know its registry row, so it still shows up in
`capabilities.describe`, but a call answers `UNAVAILABLE`. Preview dispatches all 53
(so a call to `ai.models` still answers there), but since `eb8b8ae` its `capabilities.status`
reports `supported:false` / `not_supported` for `ai.models`, matching both devices, so code that checks
status first behaves the same in preview and on hardware.

| Namespace | watchOS / iOS host (`CapabilityBroker.swift`) | Android host (`CapabilityBroker.kt`) |
| --- | --- | --- |
| `device.*`, `capabilities.*`, `config.get`, `log.*`, `haptics.play` | yes — grant-free, host-local (`log.*` 4 levels; `haptics.play` registry patterns `success`, `failure`, `warning`, `click`, `start`, `stop`) | yes — same set (`log.*` under tag `SmushGuest`, truncated to the registry bound; haptics via `View.performHapticFeedback` with `Vibrator` fallback, bounded to `maxPerSecond` 5 → `QUOTA`) |
| `storage.*` (5), `files.*` (4), `db.*` (7), `outbox.*` (4) | yes — SQLite KV + collections + per-app file sandbox behind `storage.local` / `storage.files` / `storage.db`, durable outbox (see [offline.md](offline.md)) | yes — same, sharing one SQLite database and one per-app quota; `db.*` needs a wired `AppCollectionStorage` port, an unwired host answers `UNAVAILABLE` |
| `ui.alert`, `ui.toast`, `navigation.push`/`pop`/`replace`/`openApp`, `apps.listInstalled` | yes — injected `CapabilityHostUI` (toast overlay, alert with once-resumed continuation, per-app route stack, launcher-backed `openApp`) | yes — `CapabilityHostUI` port (`AndroidHostUI`): Compose snackbar + `AlertDialog`, app route stack, installed apps read from verified releases |
| `notifications.request`/`permission`, `permissions.request`/`status` | yes — UN/UserNotifications authorization on demand, app-attributed channels/requests; `permissions.status` is grant-derived | yes — `RequestPermission` launcher (`POST_NOTIFICATIONS`, `RECORD_AUDIO`), app-attributed channels; status derived the same way as Apple |
| `voice.dictate`, `voice.record`, `voice.transcribe` | yes — host-UI dictation sheet, `AVAudioRecorder` to `apps/<appId>/voice/<handle>.m4a`, multipart transcription transport | yes — `SpeechRecognizer` with `RecognizerIntent` fallback, `MediaRecorder` AAC `.m4a` under the app's voice dir, multipart transcription upload; handle pattern is strict and scoped to the app's own voice dir |
| `ai.chat`, `backend.request`, `connections.list`/`request`, `jobs.submit`/`get`/`list`/`cancel` | yes — direct calls through an injected `ServerCapabilityClient` over the paired DPoP API client; wired only when paired, so an unpaired host answers `UNAVAILABLE` | yes — same eight methods through `ServerCapabilityClient` (configured only when paired with an app UUID) |
| `ai.models` | **no** — accepted gap (`protocol/target-gaps.json`): admin-only route, no device API | **no** — same accepted gap |

What that 52/53 count does **not** say: it is a source-level dispatch fact, not a device
result. Android dispatch is JVM-tested against fakes plus instrumented emulator CI for the
older suites; Apple dispatch is exercised by XCTest on hosted simulators and, for the
`voice.*` / consent commits, landed marked `not compiled locally` with simulator CI tracked
in [docs/STATUS.md](../STATUS.md). None of it is hardware evidence — see the evidence
levels at the end of this file.

The four enqueueable outbox operations (`jobs.submit`, `connections.request`, `ai.chat`,
`backend.request`) are unchanged: the direct dispatch above is the online fast path, offline
apps still queue them through `outbox.enqueue` and replay them from `SyncService` (Apple) /
`ApiClient.replay` (Android).

Being in the dispatch table is not the same as being able to serve the call. AC-27 ordering
still applies on both hosts (no registry record → `UNAVAILABLE`; registered but missing grant
→ `DENIED`; not dispatchable here → `UNAVAILABLE`), host-UI methods answer `UNAVAILABLE`
without a host UI, server-located methods answer `UNAVAILABLE` before pairing, and
`voice.*` / `notifications.*` / `haptics.play` depend on OS permission and device class. Ask
`capabilities.status()` at runtime instead of assuming.
On Android, scheduled notifications arrive no earlier than the requested time. When the device is awake and the app is not battery-restricted, they arrive within 10 minutes afterward. In Doze or a restricted App Standby bucket they can be deferred to the next maintenance window, which may be hours later.

Both hosts implement AC-23 remote debug sessions (`DebugSessionClient.swift` /
`DebugSessionClient.kt`), including app-window screenshots — captured via
`PixelCopy` on Android, per the research in
[android-debug-parity.md](../research/android-debug-parity.md).

Anything a host does not dispatch (today that is `ai.models` alone, on both native brokers)
still has its registry contract: the method name, args, errors and timeout are stable, so
apps can feature-detect today and light up when the host adds it. Grant gating follows the
registry on both hosts:
methods whose registry `grant` is `null` (`device.*`, `log.*`, `haptics.play` and
the other `—` rows above) are served with no grant at all, while `storage.*`
requires `storage.local` and `outbox.*` requires `outbox` — anything else is
denied by default.
UI rendering on native hosts goes through
`Renderer.swift` / Compose from `ui.commit` messages, which is a bridge message,
not a capability call.

Per-platform notes:

- **watchOS 10** (`SmushWatch`, SwiftUI, QuickJS C bridge): the priority target
  (N-01). Wrist constraints and Digital Crown scrolling bind the layout; live tree
  budget is ≤ 500 nodes / 256 KiB per commit.
- **iOS 17** (`SmushPhone`): same shared `SmushCore` package, phone layout, budget
  ≤ 2000 nodes.
- **Android** (minSdk 26, Compose, NDK QuickJS): same protocol (§6.1), same
  fixtures. The broker matches Apple's dispatch surface exactly — the same 52
  methods and the same single `ai.models` gap. The newer Android surface (`db.*`,
  server-located methods, consent, host UI, `voice.*`) is covered by JVM unit tests
  in `:core` / `:app:testDebugUnitTest`; the emulator job runs the instrumented
  suites in `clients/android/app/src/androidTest` (outbox durability, isolation,
  launcher, renderer, debug session), which do not name the newest capability
  methods. No Android hardware evidence exists.
- All four hosts are required to pass the same shared fixtures in
  `protocol/fixtures/` and the conformance runner in `@smush/testing`; the runner
  reports every scenario as `mock` evidence because it does not touch hardware.

## Component-level platform behavior

`ui-tree.v1.json` gives every node optional `platform` and `screenClass` props for
responsive layouts, plus `capabilities.status` for the feature itself. Unsupported
primitives must render an explicit diagnostic in dev and a safe fallback in
production — never silent feature parity (R-03). Watch targets additionally clamp
font size and spacing through the portable design tokens, not CSS.

## Reading the matrix responsibly

| Level in STATUS.md | What it means |
| --- | --- |
| `not started` / `implemented` | Code exists or is planned; no test claim. |
| `unit-tested` / `integration-tested` | Ran in Go/TS tests or against `@smush/testing` fakes. Proves the contract, not the device. |
| `simulator-tested` | Ran on a simulator/emulator in CI. UI and protocol behavior; no hardware constraints. |
| `physical-device-tested` | An owner ran it on real hardware and recorded the artifact. Only these rows support device claims. |
| `blocked` | Known gap; see the row's “open”/“owner” text and `docs/RELEASE-CHECKLIST.md`. |

If you need a claim for your own device, run it and record it. If you need to know
whether a user's device will do something, call `capabilities.status()` and handle
`available: false` — that is what the API is for.
