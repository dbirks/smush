# Watch capture hardware measurement (`AC-10`, `AC-21`, `V-01`, `V-02`, `M5`)

**Not yet measured on real hardware.** This is the sheet `docs/RELEASE-CHECKLIST.md` §4 step 6 tells the owner
to fill in, in the same commit as the `docs/STATUS.md` update. Every field is filled from an observation you made
on a physical device, or left as `not measured` — never `pass`. Simulator, emulator and `make e2e-preview` results
must never be entered here (they are browser viewports; `AC-30`/ADR-0025 treat them as a different evidence class).

## How to use it

1. Run `docs/RELEASE-CHECKLIST.md` [§1](../RELEASE-CHECKLIST.md#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011)
   and [§2](../RELEASE-CHECKLIST.md#2-physical-apple-watch--iphone-lan-verification-ac-04-ac-05-ac-10-ac-21-ac-22-adr-0012)
   first, then deploy `examples/idea-inbox` to the device you are measuring (§4 step 1).
2. Fill the Run header once per run. A run is one device on one release SHA.
3. Fill one table row per trial (§4 step 3) and one offline block per offline capture (§4 step 5). Five rows
   minimum; more if the results disagree.
4. Copy the Run block into the `AC-10` / `AC-21` / `V-01` / `V-02` / `M5` rows of `docs/STATUS.md`, and keep this
   file as the long-form artifact.

## Measurement methods (write down which one you used)

* **Taps** — every deliberate input from wrist-down (or Android lock screen) until the transcript field is ready:
  raise wrist, raise to wake, unlock, open Smart Stack, press the Action button, tap the app, tap **Capture idea**,
  tap **Done**. Counting rules are in `V-02`: report the real number; the ≤2 target is a target, never a result.
* **Wake-to-capture latency (ms)** — record the interaction with any camera at a known frame rate (≥60 fps; a
  slow-motion mode is best) plus one frame showing the server host's `date -u +%H:%M:%S` before and after the run.
  Latency = (frames from the invoking press to the frame where the text-entry/dictation surface is drawn) ÷ fps,
  converted to ms with the recorded frame rate. Write the frame rate and the file's SHA-256 in the row.
* **Capture-to-server latency (ms)** — press time `t0` read from the **server host's** clock at the instant of the
  press (a second person, or a large clock on the same host), minus the server-stamped arrival time of the resulting
  job: `Created` on the console **Backends & jobs** page (`/#/jobs`), which `GET /api/v1/apps/{id}/jobs` returns as
  `createdAt`. `createdAt` is written by the server on ingest (`internal/obs/app_logs.go:37-47`,
  `internal/jobs/queue.go:376`), so device-clock drift does not enter this number. Record the job id.
* **Never mix clocks.** The device clock is not used for anything here; a device with a wrong clock still yields a
  valid capture-to-server latency.

## Why the offline row is counted on the server

Only `examples/idea-inbox` produces a server-visible effect per user action: it inserts a local row and then
`outbox.enqueue({operation:'jobs.submit', …, idempotencyKey: ideaId})` (`examples/idea-inbox/src/main.tsx:123-128`),
which replays as exactly one job. `examples/counter` writes `storage.local`, which is device-side
(`internal/permissions/capabilities/storage.json`: every `storage.*` method is `location: device`), and neither
native host uploads app logs to `POST /device/logs` today, so `smush logs --app …` stays empty on a physical device.
Use the console **Backends & jobs** page (`/#/jobs`, columns App / Kind / Status / Attempts / Created / Updated) for
the server-side count.

## Run header (copy per run)

```text
run id:                      e.g. 2026-12-05-watch-A
release SHA (git rev-parse HEAD):
smush version (text output of `smush version`):
server host OS + LAN origin (public_url):
TLS issuer / SAN / SPKI pin:
device: watch model + watchOS version   | iPhone model + iOS version | Android model + API level
pairing route: watchos phrase | ios QR scan | ios paste link | android paste link
device id (smush devices list --json):
deployed generation (smush deploy … text line + smush deploy status):
grants in force (console /#/permissions): voice | storage.db | outbox | jobs.submit
STT provider for the transcription leg: alias + kind=stt + driver, or "none configured"
microphone / speech consent state at first prompt: os-microphone granted | denied | not asked
recording used: no | yes (voice.record → voice.transcribe)
network: online | offline (airplane mode | server stopped)
latency method: video @Nfps | server-clock − job createdAt | not measured
```

## Trial table (copy per trial)

| # | route used | taps | wake ms | e2e ms | dictate source | status text seen | server record | job id | verdict |
|---|---|---|---|---|---|---|---|---|---|
| 1 | | | | | | | | | |
| 2 | | | | | | | | | |
| 3 | | | | | | | | | |
| 4 | | | | | | | | | |
| 5 | | | | | | | | | |

Column notes:

* **route used** — the literal path, e.g. `wrist-raise → Smart Stack → Capture idea`,
  `Action button → Capture idea`, `Apps list → Idea Inbox → Capture idea`, `Android: launcher → Idea Inbox`.
* **wake ms / e2e ms** — wake-to-capture and capture-to-server latency; name the method in the row or in the run
  header (`video @Nfps` / `server-clock − job createdAt` / `stopwatch`).
* **dictate source / status text seen** — the `source` field of the `voice.dictate` result
  (`cancelled`, `source`, optional `text`; `internal/permissions/capabilities/voice.json`) and the app's own status
  line (`testId: 'status'`), read verbatim; expected values `native|remote|typed` and
  `Ready`, `Dictating…`, `Saved; queued`, `Saved; submitted`, `Cancelled`, `Nothing heard`, `Not saved: <CODE>`.
  Expected as coded today:
  Apple hosts render a text-entry sheet (`HostShellView.swift:1573-1587`, ids `voice-dictate-field`,
  `voice-dictate-done`) and always report `typed` (`CapabilityBroker.swift:1495`); Android uses
  `SpeechRecognizer` when `isRecognitionAvailable`, else `RecognizerIntent`
  (`clients/android/app/src/main/kotlin/com/smush/app/AndroidHostUI.kt:513-528`) and the broker always reports
  `source: "native"` (`clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt:655-665`).
  A remote transcription leg needs the app to call `voice.record` then `voice.transcribe` with an STT provider alias
  (`packages/sdk/src/facades.ts:138-140`); the Idea Inbox example never does, so on-device audio capture is only
  observable through another app. Record what you actually saw, not what the milestone wants.
* **server record** — `yes`, `no` or `duplicate`: did one `research` job appear for that capture on the console
  **Backends & jobs** page (`/#/jobs`).
* **verdict** — `pass` only when the trial completed and the server row exists exactly once.

## Offline trial (one block per offline capture)

```text
time of press (server host clock, RFC3339):
connectivity cut: airplane mode | server stopped | both
app status text at capture:            expect "Saved; queued"
connectivity restored at (RFC3339):
server job appeared at (console /#/jobs "Created"):        latency ms =
job count for this ideaId (idempotency key):               expect exactly 1
duplicate or missing effects:          none | duplicate | missing
device-side outbox rows before/after:  Android debug build only, §6 step 6; Apple via container download
local file paths checked (Apple):      ~/Library/Application Support/Smush/outbox.sqlite
                                       ~/Library/Application Support/Smush/apps/<appId>/storage.sqlite
verdict:
```

## Android branch (repeat the trial table on Android)

```text
device model (adb shell getprop ro.product.model):
Android release / SDK (ro.build.version.release / ro.build.version.sdk):
recognizer actually used: SpeechRecognizer | RecognizerIntent | typed fallback (record the refusal text)
mic permission prompt outcome: granted once | always allowed | denied (DENIED text as shown)
trial table rows: (paste, same columns)
```

## Complication branch (`AC-21`)

The requirement is "complication **or** supported shortcut" (measured per §4 step 2). This repo ships no WidgetKit
target today, so the only capture entry point is the App Intent / App Shortcut in
`clients/apple/Watch/CaptureIntent.swift` (`OpenCaptureIntent`, title "Capture idea", `smush://capture`): measure
the shortcut route.
Re-check before recording, and if a complication ever ships, measure it here too and say which entry point you used:

```bash
grep -rl 'WidgetKit\|WidgetExtension' clients/apple || echo "no complication target in this checkout"
```

```text
complication present on this watchOS build: yes | no (expect no on the current tree)
shortcut/App Intent offered by the OS:      Smart Stack | Action button | Shortcuts app | none
```

## Results

not yet measured.
