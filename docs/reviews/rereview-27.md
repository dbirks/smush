reviewer = Codex (GPT-6)
date = 2026-12-04
HEAD reviewed = 03f6f636c7003d8d609d2fa160bbc8b0c589d754

# Independent re-review 27

Scope: 03f6f63 and 6cb9183 against RR26-001..004, the server transition table and sync status. Source review; no local Android, Swift, simulator or hardware execution.

## Findings

- **RR27-001 — High — a live older-server deployment can be stranded in an endless failing sync.** With no status and a live row already `activating`, `downloading` conflicts (`deploy.go:498-501`). Android throws a retryable error and preserves the same intent (`HostRepository.kt:645-656`, `AckProgress.kt:136-142`); every subsequent sync repeats it without downloading or reaching healthy. The test explicitly confirms two consecutive failures (`AckRobustnessTest.kt:375-408`). This can occur when the server accepted a prior activating ack but local progress was lost or reset. A new deployment unblocks it, but normal sync cannot. Reconcile ambiguous conflicts without installing a failed candidate, including live and terminal older-server states.
- **RR27-002 — High — a stale status snapshot can still install a failed candidate.** A sync response may say `queued` or `downloading`, then the live row can become `failed` before the ack. The server rejects forward transitions from failed (`deploy.go:504-505`), but any `CONFLICT` with a non-null snapshot is treated as success (`HostRepository.kt:645-650`), recorded accepted, and installation proceeds (`:753-788`). The same applies if it becomes `rolled_back`. The existing test demonstrates a stale snapshot with a healthy row and asserts installation (`AckRobustnessTest.kt:296-319`), but does not cover these terminal states. Reconcile a conflict against current state before proceeding; a snapshot is not proof of the current row.

## Verdicts

- **RR26-001 — open.** The journal covers a transient failure of the *second* report, but `recover()` is followed by `ack("failed")` and only then is `rolled_back` journaled (`HostRepository.kt:822-830`, `AckProgress.kt:265-274`). If the first send fails, including a lost response after server acceptance, the second intent is never recorded. On the next sync, a `failed` snapshot discards the sole pending `failed` entry and closes the sequence (`HostRepository.kt:721-750`); if the first send was not accepted, replay sends only `failed` and likewise closes. A crash after the first acceptance and before recording the second has the same result. The server remains failed although fallback occurred. Persist the complete fallback observation before attempting delivery, and test first-send failure and restart at that boundary.
- **RR26-002 — partially addressed, open.** An absent-status conflict no longer directly installs the failed row, but repeated sync fails indefinitely for a live activating row (RR27-001). A status-bearing response still permits a failed candidate installation when its snapshot becomes stale (RR27-002). Stale-sequence and 404 responses do stop the sequence; a new sequence remains eligible.
- **RR26-003 — accepted by ADR-0032, not wire-compatible with strict old validators.** The decision explicitly acknowledges the break and relies on the pre-release/no-published-consumers premise; future additive fields require v2 or negotiation (`docs/DECISIONS.md`, ADR-0032). This is a policy disposition, not a technical compatibility fix.
- **RR26-004 — addressed for the reported final-attempt settlement-write failure, with limits.** The successful send followed by a failed sent write requeues without incrementing attempts (`Outbox.swift:376-395`); the updated test starts at seven attempts. If the requeue write also fails, flush throws and the earlier stored `sending` state remains. A later delivery error can still exhaust attempts; replay after the server's 24-hour receipt window can duplicate effects. The change does not durably record acceptance independently of the failing store.

## Notes

- A pending rollback with a `rolled_back` snapshot is cleared; with `failed`, the pending failed report is discarded and a recorded rolled_back report can advance the row. Same-state repetitions are accepted; failed → rolled_back is legal, while rolled_back has no forward transition (`deploy.go:489-507`). Transient network or journal errors can fail a sync; those alone do not establish an internal infinite loop.
- Rollback replay occurs after the local sequence/current-release fast path (`HostRepository.kt:684-711`), so its ordering also deserves regression coverage for recovery states. The existing rollback tests inject the failure at `rolled_back`, not the preceding `failed` send or the gap between journal writes.
- The snapshot race requires a concurrent change to the same live row after sync; a newer sequence instead yields `STALE_REVISION` (`deploy.go:382-401`). No claim is made that it happens on every sync.

## Checks

- `git show 03f6f63`, `git show 6cb9183`, relevant Android journals/tests, Apple outbox/tests, `deploy.go`, sync source, B-04, G-02 and ADR-0032 reviewed.
- `git diff --check 03f6f63^ 03f6f63` and `git diff --check 6cb9183^ 6cb9183` → no output.
- `gh run list --limit 10 --json databaseId,headSha,status,conclusion,workflowName,url` → 6cb9183: [Android](https://github.com/dbirks/smush/actions/runs/47386732609), [Linux core](https://github.com/dbirks/smush/actions/runs/47386732725), [OCI](https://github.com/dbirks/smush/actions/runs/47386732745), and [Security](https://github.com/dbirks/smush/actions/runs/47386733086) succeeded; [Apple Simulator CI](https://github.com/dbirks/smush/actions/runs/47386732698) was cancelled. For 32182f6, [Security](https://github.com/dbirks/smush/actions/runs/47388840658) succeeded; [Android](https://github.com/dbirks/smush/actions/runs/47388840712) and [Linux core](https://github.com/dbirks/smush/actions/runs/47388840670) were in progress, and [Apple Simulator CI](https://github.com/dbirks/smush/actions/runs/47388840755) pending at query time. No later completed run was shown. These runs predate 03f6f63 and do not establish its Android results.
