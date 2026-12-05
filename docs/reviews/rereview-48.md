# Rereview 48 — independent closure review: RR47-001 (High), RR47-002 (Medium), M7-002 residual grade

- HEAD: `d568d12a351e3078a755e29299f165132095c2ff` (clean tree; RR47-002 = `ab1694b`, RR47-001 = `d568d12`)
- Reviewer: rereview-48 (flash worker, independent)
- Previous: docs/reviews/rereview-47.md
- Scope: closure of RR47-001 (compressed-body scrub bypass, High) and RR47-002 (job error text
  bypassing the INTERNAL mask, Medium); re-grade of the M7-002 / ADR-0010 residual.

## Verdict table

| ID | Verdict | Severity now | Evidence |
|---|---|---|---|
| RR47-001 | CLOSED | High → resolved (residuals → Info, RR48-001/002) | §1: `d568d12` pins `Accept-Encoding: identity` (caller header stripped), `refusesEncoding` fail-closes before reading a byte, fixed-message UNAVAILABLE; all other broker body paths audited and covered; 6 new tests; `go test -count=1 -p 1 -race ./internal/connections/` → ok 15.498s; `./internal/api/` → ok 76.193s |
| RR47-002 | CLOSED | Medium → resolved | §2: `ab1694b` masks on write (`toProblem`) *and* on read (`maskInternalError` in `viewJob`, so legacy rows are covered); all four job routes serve only `viewJob`/`viewJobs`; no other job-error surface found; 4 new tests; `go test -count=1 -p 1 -race ./internal/jobs/` → ok 13.249s |
| M7-002 (overall) | actionable half CLOSED; ADR-0010 residual accepted | residual **Medium** (agreed with rereview-47 §B2; register re-grade pending owner authority) | §3 |

## 1. RR47-001 — compressed-body scrub bypass

Fix `d568d12` touched `internal/connections/broker.go` (+51), `dialer.go` (comment; `DisableCompression:
true` unchanged), `broker_test.go` (+243).

### 1.1 The fix, as committed

- **Request side**: `"Accept-Encoding": true` added to `strippedCallerHeaders` (`broker.go:85`), and after
  the caller-header loop `hreq.Header.Del("Accept-Encoding"); hreq.Header.Set("Accept-Encoding", "identity")`
  (`broker.go:201-202`). Go canonicalizes header keys in both `Header.Del/Set` and — verified in the caller
  loop — via `http.CanonicalHeaderKey(name)` before the strip/allowlist switch (`broker.go:180-193`), so an
  odd-cased `accept-ENCODING: gzip` from the guest is dropped and the pinned identity survives;
  `TestBrokerForcesIdentityAcceptEncoding` asserts the upstream sees exactly `[identity]` for nil, plain
  and odd-cased caller headers. `TE` and `Transfer-Encoding` were already stripped (`broker.go:95-96`) and
  are not in `safeCallerHeaders`, so a caller cannot negotiate any encoded response. `TestBrokerRefusesUppercaseAndListedContentEncoding` proves case-insensitive refusal.
- **Response side**: `refusesEncoding` (`broker.go:441-455`) rejects any `Content-Encoding` token other
  than `identity` (comma lists split/trimmed; `identity, gzip` and `gzip, identity` both refused) and any
  `Transfer-Encoding` other than Go's reported `chunked` framing or identity. The check runs **before**
  `readLimited` (`broker.go:253-260`), closes the body, logs metadata only, and returns the fixed message
  `contentEncodedMessage` (`:421`) as UNAVAILABLE — no upstream bytes, header values, or secret in the
  error. Because `SafeTransport` keeps `DisableCompression: true`, Go performs no transparent decompression,
  so "refuse if encoded" is complete for *declared* encodings. Fail-closed on empty-but-present header
  values and unknown tokens (`gzip;q=1.0`, `unknown-encoding`) confirmed in the unit test
  `TestRefusesEncodingUnit`.

### 1.2 Remaining paths an upstream body could reach the guest unscrubbed — audited, none found

Every return in `Broker.Do` (`broker.go:128-289`):

| Path | Body handling |
|---|---|
| 3xx with `Location` (`:244-250`) | returns **no body at all** (only status + allow-listed scrubbed headers); never followed, so a compressed redirect body is never read or returned. A 3xx *without* Location falls through to the encoding check and the scrub like any other body. |
| Encoded response (`:253-260`) | refused before read (above). |
| `client.Do` error, timeout, cancel (`:233-242`) | fixed/log-safe messages only; no body exists. |
| `readLimited` error (`:263-265`) | fixed UNAVAILABLE text; nothing read is returned. |
| Truncated at `MaxBytes` (`:262-272`) | `readLimited` (`:477-486`) reads `max+1` and keeps the capped prefix. `truncated && len(secret) > 0` → **the whole `BodyText` becomes `"[redacted]"`** — a half-cut secret cannot leak as a prefix, because with a secret configured no prefix is served at all (fail-closed; the availability cost is acknowledged and matches the pre-fix behaviour). With no secret configured the raw prefix is served, but there is by definition no secret in it. The JSON branch is ordered after the truncated cases, so a truncated body is never emitted as `Body json.RawMessage`. |
| Non-truncated JSON / text / binary (`:273-281`) | single buffered `scrubBytes` pass, plus re-scrub of the `textOrBase64` rendering; no streaming anywhere in the broker. |
| HEAD requests | allowed only via `c.Methods`; Go's transport discards a HEAD body, and a HEAD response lying about `Content-Encoding` is refused (fail-closed direction). |

**Other packages proxying upstream bodies to apps** (grep `http.Client|Transport|resp.Body` over
`internal/providers`, `internal/connections`, `internal/backend`, `internal/api`): the only other
secret-carrying fetcher is `internal/providers/service.go` (see RR48-002 — no scrub there at all, so
compression is not a *bypass* there, it is an accepted scope question); `internal/backend/oci/http.go`
fetches registry layers for admin-driven deploys, injects no vault secret, and does not proxy bodies to
guest fetch; `internal/api` holds no direct upstream fetch. No second broker exists.

**Conclusion**: the bypass as opened (honest upstream, *declared* `Content-Encoding`, plus
`textOrBase64` base64 passthrough) is closed at both ends — negotiation and reception. Tests
`TestBrokerRefusesGzippedUpstreamBody` (fixture asserted genuinely compressed; refusal asserted to leak
no secret, no raw gzip, no base64-of-gzip through `httpx.WriteError`),
`TestBrokerAcceptsIdentityContentEncodingAndScrubs` and `TestBrokerAllowsChunkedTransferEncoding`
pin the non-regression. **CLOSED.** Residuals are spec-violating upstreams, not honest ones → RR48-001/002 (Info).

## 2. RR47-002 — job error text vs the INTERNAL mask

Fix `ab1694b` touched `internal/jobs/worker.go` (+42), `routes.go` (+17), `error_mask_test.go` (+222).

- **Write side** (`worker.go:376-396`): `toProblem(err, log)` now maps a bare error *and* any Problem with
  missing or INTERNAL code to `Problem{Code: INTERNAL, Message: internalErrorMessage, Retryable}` —
  the constant is `"internal error"`, matching `httpx.internalClientMessage` (`internal/httpx/httpx.go:292`),
  and the original text is logged at ERROR server-side (`logInternalDetail`), mirroring `httpx.WriteError`.
  Non-INTERNAL Problem messages pass through unchanged, which is the correct split (they are deliberate).
- **Read side** (`routes.go:57-74`): `viewJob` applies `maskInternalError`, so INTERNAL rows persisted
  **before** the fix (raw SQL/fs/exec text, including their `Details`, which the mask drops) are served
  masked. `TestLegacyInternalRowMaskedOnRead` pins exactly that. Leaving the stored row untouched for
  operators is a reasonable choice — the raw text is already invisible to the serve path.
- **Other serve surfaces — searched, none found.** `Routes()` (`routes.go:218-224`) exposes exactly
  submit/list/get/cancel, and all four return `viewJob`/`viewJobs`; the idempotent-resubmit path returns
  `viewJob(existing)` too. The other writers of `jobs.error_json` carry fixed text only:
  `claim.go:230` `leaseExpiredErrorJSON` (fixed timeout text), `queue.go:550-552` `Fail(nil)` →
  `"job failed"`, and `execute`'s timeout/no-handler problems (`worker.go:209-215, 249-255`) — the
  no-handler message embeds only the job type, which the app itself declared. There is no SSE/websocket
  event surface in the repo (grep `event-stream|websocket|Upgrade` hits only an `Upgrade` header-strip and
  an unrelated skills constant), the CLI has no jobs read command (grep `jobs` in `internal/cli` hits only
  deploy-manifest wiring), and `JobView`/`Job.Error` appear nowhere outside `internal/jobs`
  (`internal/backend/wasm/driver.go` and `internal/snapshots` matched only unrelated `Error` identifiers).
  Job-handler guest text reaching `JobView` for non-INTERNAL codes is same-app text to same-app callers.
- `go test -count=1 -p 1 -race ./internal/jobs/` → `ok 13.249s`. **CLOSED.** The
  THREAT-MODEL "API error surfaces" row claim is now true for the serve path.

## 3. M7-002 overall and the ADR-0010 residual grade

With `ea7237a` + `d568d12`, the **actionable** half of M7-002 is **CLOSED**: the scrub now sees every byte
the guest can receive (identity bodies, buffered, capped, headers allow-listed), and no caller-reachable
negotiation or declared-encoding path can put unscrubbed bytes in front of guest JS, with negative-control
tests on both the old hole and the fix's own edges. The remaining exposure is exactly ADR-0010's accepted
class: an admin-approved upstream that *deliberately* transforms the secret (hash, split, custom re-encode)
— or, per RR48-001, one that violates HTTP framing so brazenly that no declared header betrays it.

**Medium is the honest grade for that residual**, for the reasons rereview-47 §B2 gave and which I
re-verify: (a) it is not attacker-triggerable without first winning an admin registration decision — the
guest picks neither the origin, nor the secret, nor the injected header; (b) an upstream that will
transform a secret deliberately can already emit arbitrary content through the very channel the grant
exists to provide, so the incremental disclosure is conditional on a decision ADR-0010 explicitly delegates
to the admin; (c) the blast radius (a vault credential reaching guest JS) still forbids Low. What keeps it
out of this review's way is procedural, not technical: AC-20 says "no unresolved critical/high issues",
the register (`docs/THREAT-MODEL.md:109, :283`) still carries the residual as an accepted **High** pending
re-grade, and a rereview cannot rewrite an accepted ADR — the owner must re-grade or amend ADR-0010 (whose
text currently names only "an upstream service" for connections; RR48-002 suggests it also name providers).
So: **M7-002 actionable part CLOSED (High blocker lifted); residual severity Medium as a review finding,
High in the register until the owner re-grades.**

## New findings

**RR48-001 — Info — An upstream that sends compressed bytes *without declaring them* still defeats the scrub.**
`refusesEncoding` keys on the declared `Content-Encoding` / `Transfer-Encoding` headers (correctly — the
broker's own request pinned `identity`, so a conforming server has no reason to encode). An upstream that
emits gzip body bytes while omitting the header is non-conformant per RFC 9110 §8.4.1 (absent encoding
means identity), the scrub matches nothing in the compressed bytes, and `textOrBase64` (`broker.go:489-495`)
hands the guest the base64 of the untouched body. This is a strictly smaller hole than RR47-001: honest
servers and honest compression middleware *always* declare (that is what RR47-001's class was), so this
requires either a deliberately malicious upstream — already the ADR-0010 accepted class — or a server
broken enough that it cannot serve any HTTP client. Cheap hardening if the owner wants it fully shut:
refuse bodies whose first bytes carry a compression magic number (`1f 8b` gzip, `78 01/9c/da` zlib,
`28 b5 2f fd` zstd) before scrubbing. Not a blocker; file as accepted with the ADR-0010 row.

**RR48-002 — Info — Providers carry vault secrets with no response scrub at all; ADR-0010's text does not name them.**
`internal/providers/service.go:97-105` injects `Authorization: Bearer <vault secret>` into LLM/STT requests
and `request()` (`:80-133`, body read at `:125`) returns up to 1 MiB of raw upstream body with no `scrubBytes` anywhere in the
package (grep: zero non-test matches). The RR47-001 class is vacuous there — there is no scrub to bypass —
and the threat model already records provider output as a trust boundary ("A configured provider receives
audio and remains a trust boundary", `docs/THREAT-MODEL.md:39`), so this is a documented accepted shape,
not a regression or a new exposure: chat/transcript *content* is arbitrary upstream text by design, and an
echoed credential is the same accepted reflection class. But ADR-0010 ("Secret reflection by an upstream
service") is written entirely around the connections broker; when the owner re-grades M7-002 (see §3),
amend its wording to state that providers share the same accepted residual, so the next audit does not
re-open it as a finding.
