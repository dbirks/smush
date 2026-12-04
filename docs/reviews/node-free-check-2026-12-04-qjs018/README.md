# Node-free `smush serve` re-check after the QuickJS-NG 0.18.0 switches — 2026-12-04, commit 183fc70

This check was run by the orchestrator, not by CI. It is not simulator or hardware evidence: the preview is an
approximate browser profile. It re-checks AC-01/AC-03 after the server engine (`afee43c`…`e57a503`, patches 01–03)
and the preview engine (`dd7d5f4`) moved to self-built QuickJS-NG 0.18.0.

**How it was run.** In a clean worktree at `183fc70` (`git clean -xfdq`, then `pnpm install --frozen-lockfile`), run
`E2E_OUT=… bash scripts/e2e-preview.sh`. The script:

- builds the console and binary (`make web`, `go build`);
- stages a PATH without node, npm, npx, pnpm or corepack;
- starts `smush serve` on ephemeral ports;
- signs in through the console;
- deploys hello, counter and idea-inbox from out-of-repo copies;
- drives the nine preview sessions (three apps × watch, iphone and android) with Playwright Chromium.

**Result.** The run exited 0 and the driver printed `e2e-preview.mjs: 34/34 checks passed` (`35` PASS lines in all):

- "PASS console login (username admin)";
- "PASS server (pid …) has no Node child process (children: none)";
- Hello renders in all three profiles;
- Counter goes from 0 to 1 after a tap in all three profiles;
- Idea Inbox: "Capture idea" with a simulated dictation shows "Saved; submitted" and the idea text ("buy oat milk"),
  and logs `[haptics] success`, in all three profiles.

**Screenshots.** The orchestrator read all nine. The Preview page sidebar now highlights "Apps"; the earlier check had
found the previous item still highlighted, so that is fixed.

**Not covered here.** A click-through of every console page. That earlier manual tour is being added to the driver
(e2e-console-tour) and will be re-run.
