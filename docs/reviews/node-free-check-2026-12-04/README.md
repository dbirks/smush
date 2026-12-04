# Node-free `smush serve` check — 2026-12-04, commit 8ff31f0

Run by the orchestrator, not by CI. Nothing here is simulator or hardware evidence: the preview
is an approximate browser profile.

**Binary.** Built in a clean worktree at `8ff31f0` with `make web && make build`
(`CGO_ENABLED=0 go build -trimpath ... -X .../version.Commit=8ff31f0`).

**Server.** Started with `scripts/e2e-preview.sh` up to the deploy step:
- the PATH is staged without node/nodejs/npm/npx/pnpm/corepack;
- `/proc/<pid>/environ` showed `PATH=<T>/nonode`;
- `pgrep -P <pid>` found no children;
- after `login --bootstrap` and `admin set-password`, the restarted server served three apps:
  hello, counter and idea-inbox, each at generation 1, deployed from out-of-repo copies with the packed SDK kit.

**Browser.** Driven with `pnpx @playwright/cli open --browser=chromium`.
- **Console.** Signed in as admin. Visited Overview, Apps, Devices, Backends & jobs, Connections & providers, Secrets,
  Permissions, Logs & audit, SDK and Settings. Each one rendered its h1. The only console error was the expected 401
  from `/api/v1/auth/me` before sign-in.
- **Previews.** Nine sessions: three apps × watch/iphone/android.
  - Hello renders "Hello from Smush" / "Platform: preview" in all three profiles.
  - Counter, watch and iphone: 0→1 after a tap.
  - Counter, android: 0→3 after three taps (`preview-counter-android-3.png`).
  - Idea Inbox, android: with the simulated transcript "water the tomatoes", Capture idea shows "Saved; submitted"
    and the transcript, and logs `[haptics] success`.
- The orchestrator read every screenshot in this folder.

**Findings, not yet fixed.**
- The SDK page shows ✓ for every claimed target. Accepted gaps in `protocol/target-gaps.json` are not shown,
  e.g. `ai.models` on Android.
- On preview routes, the sidebar keeps the previously active item highlighted ("Settings").
- The Device select and the Reset button on the preview page are unstyled.
