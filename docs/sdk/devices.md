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
| `voice` | 3 | device / server | platform-dependent (`dictate`, `record`), queued (`transcribe`) | `voice` |

`device.capabilities()` and `capabilities.status()` are the supported,
non-identifying way to ask "is this here?" — `device.info()` returns platform and
device class, deliberately not a fingerprint (K-01).

## Browser preview (development target)

`@smush/preview` runs the same compiled bundle in QuickJS-NG (WASM) inside a
sandboxed worker on a separate origin (ARCHITECTURE §9). Its provider registry
(`packages/preview/src/providers/`) implements 47 of the 53 methods:
`ai.*`, `apps.listInstalled`, `backend.request`, `capabilities.*`, `config.get`,
`connections.*`, `db.*`, `device.*`, `files.*`, `haptics.play`, `jobs.*`, `log.*`,
`outbox.*`, `permissions.*`, `storage.*`, `ui.alert`, `ui.toast`, `voice.*`.
`files.*` is an in-memory app sandbox honouring the registry limits (1 MiB per file,
20 MiB per app, utf8/base64, `created`/`deleted` flags, deterministic `list`) and is
gated on the `storage.files` grant like every other granted method.

Anything else answers `UNAVAILABLE: Capability method '…' is not available in
preview` — that currently means **`navigation.*` and `notifications.*` have no preview
provider**. Server-located methods need fixtures in
the preview session and fail `OFFLINE` while `SimSettings.offline` is on. Preview
profiles are approximate: watch 184×224, iPhone 390×844, Android 412×915 CSS px
(W-02) — a preview screenshot is not a simulator result, let alone a device one.

## Native hosts: what the brokers dispatch today

Dispatch tables read from the host sources (`CapabilityBroker.swift` / `CapabilityBroker.kt`).
Both native brokers currently dispatch the same 30 methods (the `yes` rows
below); everything else answers `UNAVAILABLE` after the AC-27 grant check:

| Namespace | watchOS / iOS host (`CapabilityBroker.swift`) | Android host (`CapabilityBroker.kt`) |
| --- | --- | --- |
| `device.*` | yes (`info`, `capabilities`) | yes (`info`, `capabilities`) |
| `log.*` | yes (4 levels) | yes (4 levels, `android.util.Log` under tag `SmushGuest`, message truncated to the registry bound) |
| `capabilities.describe`, `capabilities.status` | yes (safe registry rows, grant-aware status) | yes (grant-aware status; registry table guarded by `CapabilityDescribeParityTest`) |
| `config.get` | yes (per-install release-cache config, grant-free) | yes (per-install cached config, CFG-01, grant-free) |
| `storage.*` | `get`, `set`, `delete`, `keys`, `transaction` | `get`, `set`, `delete`, `keys`, `transaction` (`keys` pages with `prefix`/`limit`/`cursor`; `transaction` is one SQLite transaction) |
| `files.*` | yes (4) — per-app sandbox behind the `storage.files` grant | yes (4) — per-app sandbox under `noBackupFilesDir`, in the `SUPPORTED` set |
| `db.*` | yes (7) — SQLite collections behind the `storage.db` grant | yes (7) — in `SUPPORTED`; dispatch needs a wired `AppCollectionStorage` port, an unwired host answers `UNAVAILABLE` |
| `haptics.play` | yes (registry patterns `success`, `failure`, `warning`, `click`, `start`, `stop`) | yes (same registry patterns; `View.performHapticFeedback` with `Vibrator` fallback, bounded to `maxPerSecond` 5 → `QUOTA`) |
| `outbox.*` | yes (4) — durable SQLite store, see [offline.md](offline.md) | yes (4) |
| `jobs.*`, `ai.*`, `connections.*`, `backend.*` | not dispatched as capability calls; `jobs.submit`, `connections.request`, `ai.chat`, `backend.request` are enqueueable outbox operations replayed by `SyncService` | same four outbox operations, replayed by `ApiClient.replay`; no direct dispatch, and `jobs.get`/`jobs.list`/`jobs.cancel`/`connections.list`/`ai.models` are `UNAVAILABLE` |
| everything else (`apps`, `navigation`, `notifications`, `permissions`, `ui`, `voice`) | default branch: missing grant → `DENIED`, otherwise `UNAVAILABLE` | same AC-27 order: registry lookup, grant check, then the `SUPPORTED` set → `UNAVAILABLE` |

Both hosts implement AC-23 remote debug sessions (`DebugSessionClient.swift` /
`DebugSessionClient.kt`), including app-window screenshots — captured via
`PixelCopy` on Android, per the research in
[android-debug-parity.md](../research/android-debug-parity.md).

Anything not yet in a broker still has its registry contract: the method name,
args, errors and timeout are stable, so apps can feature-detect today and light
up when the host adds it. Grant gating follows the registry on both hosts:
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
  fixtures. The broker now matches Apple's dispatch surface (the same 30
  methods); the preview remains the broadest host.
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
