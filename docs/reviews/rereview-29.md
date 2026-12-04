reviewer = GPT-6 (Codex)
date = 2026-12-04
HEAD reviewed = 8cfbc7a51c12248861741c3c54b759f6f606495f

# Independent re-review 29

Scope: Apple acknowledgement conflict reconciliation, Apple log sanitization against Android, and the e2e preview changes in 8cfbc7a. Source review and local ICU reproduction; no Apple simulator or hardware execution.

## Findings

- **RR29-001 — High — a guest console line can freeze the Apple UI in the new JWT sanitizer.** `LogSanitizer.swift:94` uses `eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9._+/=-]{4,}` with an unanchored ICU regex search over the entire input before truncation (`:48-50`). A string consisting of repetitions of `eyJ` with no dot makes each starting position scan and backtrack over the remaining suffix, giving quadratic work. Guest `console.*` enters this sanitizer on the main actor (`AppInstance.swift:97-99, 241-245`), and the bridge permits messages up to 1 MiB (architecture §6.1), far above the 4096-byte ring cap applied afterwards. A single valid guest message can therefore block the host UI for a long time, outside the guest execution deadline. A local ICU 78.3 reproduction of the exact JWT pattern and no-dot input took 0.023 s at 3000 bytes, 0.093 s at 6000, 0.359 s at 12000, and 1.443 s at 24000; this establishes the scaling on the local ICU implementation, not an Apple-device timing. Use a linear-time scanner or otherwise bound work before regex processing while still redacting credentials crossing the truncation boundary, and add an adversarial test.

## Verdicts

- **Apple CONFLICT reconciliation:** On a live `failed` or `rolled_back` conflict the returned closed acknowledgement stops that sync from installing the stale snapshot. Pending `failed` and `rolled_back` reports remain ordered: a same-state `failed` is accepted, and `failed → rolled_back` is allowed by `checkTransition`; a conflict against `rolled_back` is safely obsolete. Live `activating` versus `downloading` is treated as already advanced and activation can proceed. The added test covers these three representative cases. No new Critical/High acknowledgement issue identified.
- **Log sanitization:** The three patterns, replacement markers and order match Android. Apple sanitizes before truncation, avoiding a secret fragment at the 4096-byte boundary; scalar-aware UTF-8 truncation agrees for valid Unicode. The new performance issue above affects console messages before the cap.
- **e2e L-04 / N-08:** The browser asserts the authenticated username and disposes the `/auth/me` response; the server itself reserves port-zero listeners and reports their bound addresses, including after restart. The iframe check now branches on explicit check status. These address the reported issues by source inspection.

## Notes

- Apple still discards all other CONFLICTs, including a missing or unrecognized `currentStatus`, and continues rather than failing closed as ADR-0032 requires. An out-of-order rollback acknowledgement against an earlier live state could be lost and a stale candidate installed on an ambiguous conflict. This behavior predates 8cfbc7a; the new change only handles terminal status specially. Older servers are explicitly unsupported by ADR-0032.
- The sanitizer mirrors Android's patterns, but Android truncates before sanitizing and can expose a credential fragment at the boundary; Apple avoids that ordering. Android also records optional data that Apple currently omits. Fatal guest diagnostics remain unsanitized on both platforms, as the commit notes; these are pre-existing issues.
- The test mock's transition table omits `blocked` transitions and the new test does not cover ambiguous conflicts, a transient queue head, or sanitizer adversarial inputs.
- `gh run list` returned no runs for this commit at review time; Apple CI completion is not established. Swift is unavailable in this environment.

## Checks

- Reviewed `git show 8cfbc7a`, `checkTransition`, ADR-0031/0032, Apple and Android acknowledgement/log paths and tests, and the e2e changes.
- `node --check scripts/e2e-preview.mjs` and `bash -n scripts/e2e-preview.sh` → exit 0, no output.
- Local C/ICU 78.3 exact-pattern benchmark → 3000: 0.023 s; 6000: 0.093 s; 12000: 0.359 s; 24000: 1.443 s; all `U_ZERO_ERROR`.
- `gh run list --commit 8cfbc7a51c12248861741c3c54b759f6f606495f --json name,status,conclusion,url --limit 30` → `[]`.
