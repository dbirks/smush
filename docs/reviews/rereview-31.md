reviewer = rereview-31 (independent, source + local RE2 / java.util.regex / ICU 78.3 reproduction)
date = 2026-12-04
HEAD reviewed = 00f78b158c636dbc07f0d98ae470916868eb3a94
commits under review = 34 commits `0d06f63..00f78b1`, excluding the server/preview QuickJS-NG 0.18.0 switch and its OOM fixes (separately reviewed in `docs/reviews/qjs-*-review.md`)

# Independent re-review 31

Scope: everything after `0d06f63` (rereview-30's HEAD) up to `00f78b1`, **excluding** the
QuickJS engine switches and their OOM-path fixes (`afee43c`, `787177e`, `de02347`, `7735525`,
`25a4527`, `a4f9e6e`, `dd7d5f4`'s engine/vm.ts half, and the two engine-switch review commits).
Focus areas per the brief: audit/obs credential redaction, Android/Apple log sanitization,
Apple CI lanes + composite action, engine-build workflows, `check-workflows.mjs`, license-audit
scripts, `verify.sh`, the outbox replay contract test (`c8b7967`), and the CLI root `--version`.

Method: source review of every in-scope diff plus direct behavioural reproduction in all three
regex engines — Go RE2 (standalone probe compiled against the exact committed pattern strings),
`java.util.regex` (JDK 21, `~/.local/share/smush-tools/jdk`, exact `HostBridge.kt` pattern), and
**ICU 78.3** via the installed `libicui18n.so.78` C API (the engine family behind
`NSRegularExpression`), running the exact `LogSanitizer.swift` pattern. Swift and Apple CI cannot
run here; the Go packages' tests were run in a clean worktree synced to `main`.

## Q1 — audit/obs redaction (`4a770ef`, `711ad6d`): bypasses and over-redaction

The changed rule is one: the `Bearer`/`DPoP` separator was widened from engine-`\s` to an
explicit class — ASCII whitespace plus U+00A0, U+1680, U+2000–U+200A, U+202F, U+205F, U+3000 —
in all three Go surfaces (`internal/audit/audit.go:262` `credentialShapeRe`,
`internal/obs/log.go:21` `secretValue`) and Android (`HostBridge.kt:260` `SECRET_SCHEME`).
The value half is the negation of the same class, so a separator run alone never counts as a
credential, and RE2 keeps every rule linear by construction (the 256 KiB separator-run guard
tests in `nbsp_test.go` pass, `-race` ok).

Probe results (exact committed patterns; `redact` = value fully blanked):

| input (Go/Android explicit class) | Go audit | Go obs | Android (JDK 21) | Apple (ICU 78.3, `\s++`) |
|---|---|---|---|---|
| `Bearer` + U+00A0 + token | redact | redact | redact | redact |
| `DPoP` + U+3000 + token | redact | redact | redact | redact |
| `Bearer` + U+2028 + token | **visible** | **visible** | **visible** | **redact** |
| `Bearer` + U+2029 + token | **visible** | **visible** | **visible** | **redact** |
| `Bearer` + U+0085 + token | **visible** | **visible** | **visible** | **redact** |
| `Bearer` + U+200B + token | visible | visible | visible | visible |
| `bearer x` (lowercase, value start) | redact (`bearerRe`) | redact | redact | redact |
| `retry-after bearer x` (lowercase, mid-value) | **visible** | redact | redact | redact |
| `BEARER x` (value start) | redact (`bearerRe`) | redact | redact | redact |
| `Bearer%20token` (URL-encoded) | visible | visible | visible | visible |

Item by item:

- **U+2028/U+2029/U+0085 (RR31-001).** The committed tests document the choice —
  `internal/obs/nbsp_test.go:50-52`: "U+0085/U+2028 are the two ICU-`\s` members given up to
  keep all three platforms answering the same way". The measurement above shows the premise is
  only half true: Go and Android now agree with each other, but `LogSanitizer.swift:96` was
  **not** ported to the explicit class in this range, so Apple still redacts these three
  (ICU `\s` = Unicode White_Space, verified against the installed ICU 78.3). A guest
  `console.log("Bearer\u2028" + token)` therefore round-trips the token through the Android
  debug ring and server logs, while the same line is redacted on Apple. Fail-closed holds on
  every platform (Apple over-redacts); the residual is a portability gap plus a misleading
  test comment, not a leak on Apple.
- **Case (RR31-002).** `credentialShapeRe` is deliberately case-sensitive on `Bearer`/`DPoP`
  (documented in `audit.go:253-258`), while `secretValue`, Android and Apple are all
  case-insensitive. So a lowercase-scheme credential mid-value is redacted from server *logs*
  but is stored verbatim in *audit context* values (unless under a secret-named key).
  Documented trade-off (prose like "retry-after bearer x" must stay readable); the anchored
  `bearerRe` covers value-initial schemes in either case. Accepted.
- **URL-encoding (RR31-001 family).** `Bearer%20token`, `eyJ...%2E...` (percent-encoded dots)
  are invisible to every platform's pattern set. None of the three surfaces ever
  percent-decodes before redacting, so all platforms answer the same way; best-effort by
  design (spec §O-01). Noted, not a divergence.
- **`smush_*` tokens.** Case-insensitive prefix with a 16-char body floor works as pinned:
  15-char body visible, 16-char body redacted, `SMUSH_DEVICE_ABCDEF…` redacted (probe).
  The hard-coded `strings.Contains(s, "smush_adm_")` in `redactString` still catches
  sub-16-char admin tokens. No bypass found.
- **Line breaks.** The separator class includes `\n`, so `Bearer\n<token>` is redacted on all
  three Go/Android surfaces (audit blanks the whole value; obs/Android rewrite in place,
  joining the two lines — no secret fragment survives, the value half is one
  non-separator run). No bypass.
- **Over-redaction.** (a) `Bearer<sep><any word>` blanks the word — "Bearer token was
  rejected" blanks "token". Pre-existing fail-closed behaviour, unchanged by the widen.
  (b) `blobRe` + the letters-only escape (RR31-004): a 32+ char run of pure letters
  (no digit, none of `-_=+/`) passes unredacted — verified `abcdefghijklmnopqrstuvwxyzABCDEFGHIJ`
  (40) survives. For a random 32–43-char base64 blob the escape probability is
  (52/64)^32 ≈ 1.2e-3; structured inputs can do it deterministically. Pre-existing rule,
  unchanged in range. (c) `secretKeyRe` (RR31-005) is unanchored substring matching: keys
  like `keyboard`, `monkey`, `codepage`, `decode` trigger whole-value blanking
  (pre-existing, `audit.go:239`, unchanged since `7d5a8ee`). Both (b) and (c) hide audit
  data, never secrets — the direction the spec's best-effort rule tolerates, but they are
  the only over-redaction cases found that blank *identifiers* a reader needs.

No bypass found that leaks a *standalone* credential shape that was redacted on all
platforms before `0d06f63`.

## Q2 — client sanitization in range (`be1cc85`, `4a770ef`, `90d02fe`)

- **`be1cc85` closes R30-004/R30-005.** `DebugTargets.kt:104-105` now runs
  `recordGuestLog` text through `AndroidLogSink.sanitize` before the ring, and
  `AppInstance.swift:259-260` sanitizes the interpolated "Protocol/validation error" message
  before both `appendLog` and `recordFailure`. Both are the only two residual unsanitized
  sinks named by rereview-30; the new `GuestConsoleSanitizeTest.kt` pins the Android half
  (token + `Bearer a.b` line lands as `smush_dat_[redacted]` / no `abc.def`). Swift could not
  be run here (no toolchain); the changed line is a one-expression substitution with the
  sanitizer already exercised by `LogSanitizerTests`, so compile risk is minimal, but the
  Apple test run remains CI-authoritative.
- **`4a770ef` (Kotlin side).** The `SECRET_SCHEME` port to the explicit class is
  byte-consistent with the Go literals (modulo escape style) and keeps the lookbehind +
  possessive runs, so the RR29-001 linearity proof still applies; the JDK-21 probe confirms
  compile + match behaviour (U+00A0 redacted, U+2028 not). The new
  `sanitizeRedactsUnicodeSeparatedSchemeCredentials` test pins exactly the F-1 vectors.
- **`90d02fe` (200 ms → 1 s timing bound).** Sound: the bound is on *adversarial* inputs
  where linear cost is ~10 ms; a quadratic regression would still overshoot 1 s at the test
  sizes by orders of magnitude. No weakening of any redaction claim.
- **`MainActivity` `fatalDetail`:** unchanged in range (rereview-30 verified it); no new
  path in range reintroduces an unsanitized copy — grep over the two in-range Kotlin files
  shows the only ring appenders are the sanitized `recordGuestLog` and the
  `AndroidLogSink` bridge path.

## Q3 — Apple CI lanes + composite action (`ae345bd`), engine-build workflows

`apple-simulator.yml` (1106 lines) split into `ios` / `watch` / `release` lanes + a
`conformance` follower; shared setup moved to `.github/actions/apple-setup/action.yml`.

- **Permissions/secrets:** workflow-level `permissions: contents: read`; no job widens it
  (checker rule 10); no `secrets.*` referenced anywhere; all actions pinned by commit SHA
  with version comments; `persist-credentials: false` on every checkout (4×). No new token
  surface.
- **Injection:** the only `${{ }}` interpolations are `github.workflow`/`github.ref` in the
  concurrency group, `env.*` round-trips inside the same job (written to `GITHUB_ENV` by
  script, read back in `env:`), and `runner.temp` in step inputs — none are user-controlled
  (`workflow_dispatch` declares no inputs), and none appear in `run:` bodies (checker rule 9
  enforces this; actionlint clean). The PID-from-file kills validate numeric/`!=0/1` before
  `kill -9`; the TLS descriptor ports are read through a Python JSON parse with numeric
  validation (the old `eval` hole stayed closed).
- **Cache poisoning between lanes:** none — there is no `actions/cache` step; each lane
  re-fetches QuickJS-NG via the sha256-pinned `fetch-quickjs.sh` and re-verifies XcodeGen by
  digest on its own runner. Artifact names are lane-suffixed (`conformance-apple-ios/-watch`,
  `apple-simulator-results-ios/-watch`) so no two lanes collide on the upload-artifact
  same-name guard, and the follower downloads by those exact names from its own run.
- **Follower logic:** `needs: [ios, watch]` + `if: always()` mirrors the old single job's
  always-on report: a red lane still produces a partial `conformance-apple` report
  (`--partial --require ''` flags identical to the old job's invocation,
  compared line-for-line against `0d06f63`). Downloads and report generation carry
  `continue-on-error`/`exit 0` on purpose (report-only). Correct.
- **Step parity:** every substantive step from the old serial job exists in a lane with the
  same skips (watchOS keeps the URLProtocol-mock skip list; the old single
  "Verify outbox recovery" step is the phone/watch split the commit describes; step counts
  compared by name: old 1× → new 2× for the per-platform steps, 1× for release-only). The
  composite action's four steps (Xcode select, engine fetch+sync, XcodeGen install+verify,
  project generate) are the old inline steps verbatim, and the paths filter gained
  `.github/actions/**`, `go.mod`, `go.sum` and the two `third_party` engine dirs per the
  research doc's P7 hole — except `scripts/fetch-quickjs.sh` itself (RR31-006).
- **`qjs-wasm-build.yml` / `preview-engine-build.yml`:** unchanged / minimally changed in
  range (`6d7c7d7` pack fix). Both are `workflow_dispatch`-only with **no inputs**
  (no injection surface), `contents: read`, SHA-pinned actions, `persist-credentials:
  false`; artifact names use only hard-coded strings and `github.sha`. The in-range
  `preview-engine-build` change is a robustness fix verified against the script: `pnpm
  --config.ignore-scripts=true pack --pack-destination <empty dir>` + `nullglob` +
  exactly-one-tarball assertion, then a digest-pinned double build with `cmp` — strictly
  tighter than parsing pack stdout. The `cancel-in-progress: false` on the preview build is
  commented and correct (two dispatches must not kill each other's evidence). No findings.

## Q4 — `check-workflows.mjs` rules 12/13 (`9ed76ff`)

- Rule 12 (pinned runner labels): `PINNED_IMAGE_LABEL_RES` + rolling-label detector applied
  to the first `runs-on` item, to matrix-expanded `${{ matrix.<key> }}` values (declared list
  **and** `include:` rows; `exclude:` deliberately not subtracted), and (rolling form only)
  to extra labels. `self-hosted` lists are exempt, which is right (no GitHub image to pin).
  The regexes accept the labels this repo uses (`ubuntu-24.04`, `macos-26`) and reject
  `*-latest`, `ubuntu-slim`, and bare/unknown labels.
- Rule 13 (context availability): the `CONTEXT_AVAILABILITY` table was re-checked against
  the GitHub "Context availability" reference (fetched 2026-12-04) and is **exactly** right
  for all five positions: `run-name` and workflow `concurrency` = github/inputs/vars;
  `jobs.<id>.{concurrency,name,runs-on}` = github/needs/strategy/matrix/vars/inputs. The
  hand-rolled `contextsInExpression` tokenizer handles `.`, `[`/`'…'` member access and
  quoted strings without false-positiving property names as contexts.
- Coverage: 37/37 tests pass, including a red-check that mutates a real workflow to trip
  both new rules and a green pass over every workflow in the repo. Wired into `verify.sh`
  step `workflows` (line 136, unchanged) so the new rules gate Linux core. No findings.

## Q5 — license-audit + `verify.sh` (`3faf27a`, `412aa84`, `d14bf0e`)

- `license-audit.mjs`: `process.exit(main())` → `process.exitCode = main()` — correct fix
  for the pipe-buffer truncation (exit() drops queued stdout); the comment names the exact
  CI failure. `isMain` guard unchanged, so library import is unaffected.
- `license-audit-native.mjs`: the XcodeGen pin source moved with the composite action
  (regex `XcodeGen/releases/download/([^/]+)/` now fed by `apple-simulator.yml` +
  `actions/apple-setup/action.yml` concatenated; the URL in `action.yml` matches, and
  `license-map-native.json`'s provenance note updated to the new file).
- `test-license-audit.mjs`: the engine-tree fixture copies the three new notice files
  (fastschema binding, wasi-libc, compiler-rt) so the Unicode-notice test stays focused, and
  the "audit against this repository is clean" test keeps its Unicode-3.0 assertion.
  11/11 pass in the clean worktree.
- `verify.sh`: one added step, `license-selftest` (`node --test
  scripts/test-license-audit.mjs`) between `third-party` and `test-go` — closes the
  "no runner, went stale" gap. The redaction filter (`REDACT_SED`) is untouched. No
  findings.

## Q6 — outbox replay contract test (`c8b7967`)

The change is *right for the failure it fixes*: byte-equality was wrong because
ARCHITECTURE §Submit step 1 returns the existing job "unchanged" as a *row*, and the runner
can legitimately claim it between the two sends (`status`/`result` may advance). Comparing
identity `(id, appId, type)` with a non-empty `id` is the dedup contract itself, and the
rest of the subtest still pins the sharp edges: 409+CONFLICT on a payload change with zero
extra upstream calls, exactly one `jobs` row, and the `backend.request` idempotency probe.

Weaker than it could be (RR31-007): the replay branch only requires the *second* response
to be some 2xx — it never asserts `secondStatus == firstStatus`, and it never compares body
shape (e.g. that both responses carry the same JSON keys). A regression where a fresh
submit returns 201 but a replay returns 200, or where the replay serializes a different
field set, would pass. Both are cheap to pin: capture the first status and compare, and
compare the key sets of the two decoded objects (values excepted). This is a test-strength
gap, not a contract violation — nothing in ARCHITECTURE mandates a status code for the
replay, only "returned unchanged".

## Q7 — CLI root `--version` (`db9b322`) + helper tests

`root.Version = version.Version` + `SetVersionTemplate("{{.Version}}\n")`. Verified against
a built binary: `smush --version`, `smush -v` and `smush version` all print `0.1.0-dev` —
byte-identical lines, as CLI-01 requires; `smush version --json` unchanged. Cobra's
short-circuit means `--json --version` prints the bare line (the comment documents this);
`-v` collides with no existing flag. The in-range test additions (`helpers_test.go`,
`execute_test.go`) are test-only; `internal/cli` passes `-race`. No findings.

## Q8 — items the brief names that are not in range

- **`internal/backend/oci/driver.go`:** no commit in `0d06f63..00f78b1` touches it; its last
  change is `81651c8` (limits clamp), an ancestor of `0d06f63` and already reviewed. Nothing
  to re-review here.
- **`398ad01`/`7577a3c` (`jobs_sigkill_test.go`), `ec3eb11`/`d6d12e2` (preview-confinement /
  debugsess tests), `a0a542c` (Playwright port isolation):** test/infra-only. The SIGKILL
  test's bind-127.0.0.1:0 + read-address-from-log fix removes the free-port race window;
  the Playwright config change validates port env vars, probes a kernel-assigned pair with
  `listen(0)`, pins the result back into `process.env` for worker re-evaluation, and keeps
  the legacy 9641/9642 default for the preview package whose spec origins are not yet
  parameterised (documented inline). `internal/api` full package passes in the clean
  worktree. No findings.

## Findings

| id | Sev | file:line | summary |
|---|---|---|---|
| RR31-001 | Low | `LogSanitizer.swift:96` vs `HostBridge.kt:260`, `internal/obs/log.go:21`, `internal/audit/audit.go:262` | U+2028/U+2029/U+0085 after `Bearer`/`DPoP` are redacted on Apple (ICU `\s`, verified in ICU 78.3) but visible on Android and the Go server (explicit class). The nbsp-test comments claim the class was chosen "to keep all three platforms answering the same way" — true only for Go+Android; Apple was not ported. Fix: port `LogSanitizer.swift` to the same explicit class (makes the three truly identical) or correct the comments; either way `Bearer\u2028<token>` in a guest `console.log` still round-trips through Android/server logs. |
| RR31-002 | Low | `internal/audit/audit.go:262` (case-sensitive) vs `internal/obs/log.go:21` (`(?i)`) | A lowercase-scheme credential mid-value (`"retry-after bearer x"`) is redacted in server logs, Android and Apple, but stored verbatim in audit context values. Documented intentional trade-off (prose stays readable); the anchored `bearerRe` covers value-initial schemes. Accepted as designed; listed for completeness of the platform-comparison matrix. |
| RR31-003 | Low | `internal/audit/audit.go:265` (three-segment `eyJ` rule) | Go's JWT shape requires three segments; a two-segment JWS (`header.payload`, valid JWT Secured Signing) and a 13+ char dotless `eyJ` run pass on Go while Apple redacts both (its dotless fail-closed branch). Pre-existing rule, unchanged in range. |
| RR31-004 | Low | `internal/audit/audit.go:247,352-356` | `blobRe` redaction is conditioned on `hexRe OR ContainsAny("-_=+/") OR hasDigit`, so a 32+ char base64 blob of pure letters escapes (verified: 40 letters survive). Random-blob escape probability ≈ (52/64)^len; deterministic for structured inputs. Pre-existing. |
| RR31-005 | Low | `internal/audit/audit.go:239` | `secretKeyRe` is unanchored substring matching: keys like `keyboard`, `monkey`, `codepage` blank their whole value — over-redaction that hides legitimate audit data (identifiers, not secrets). Pre-existing since `7d5a8ee`. |
| RR31-006 | Low | `.github/workflows/apple-simulator.yml:7-26` | paths filter gained `go.mod`/`go.sum`/engine dirs/`.github/actions/**` (P7 hole fixed) but not `scripts/fetch-quickjs.sh`, which the composite action executes: a commit that weakens the sha256 verification in the fetch script alone does not retrigger Apple CI until the next unrelated trigger. |
| RR31-007 | Low | `internal/api/outbox_replay_contract_test.go:231-241` | Job-submit replay compares identity `(id, appId, type)` — correct for the dedup contract, but the test never asserts the replay status code equals the first submit's, nor that the two bodies share the same JSON shape (key set). A 201→200 or field-set regression would pass. |
| RR31-008 | Info | `internal/obs/nbsp_test.go:50-52`, `internal/audit/nbsp_test.go:59-60` | Test comments state the three platforms now "answer the same way" for U+0085/U+2028 — inaccurate while `LogSanitizer.swift` keeps `\s++` (see RR31-001). |

No Critical or High findings. No bypass found that leaks a credential shape which was
previously redacted on *every* platform; the residuals are cross-platform asymmetries
(Apple over-redacts, Go/Android under-redact, in the same three-codepoint window) and
pre-existing best-effort gaps.

## Verdicts

- **`4a770ef` + `711ad6d` (Unicode-space redaction): correct and sound** for the vectors they
  claim (U+00A0/U+1680/U+2000–200A/U+202F/U+205F/U+3000 now redact identically in Go RE2,
  `java.util.regex` and — because Apple's `\s` is a superset — Apple). Linearity holds by
  construction (RE2; possessive + fixed-width lookbehind on the Kotlin side) and by the
  256 KiB guard tests. Residuals: RR31-001/008 (three-codepoint window), RR31-002 (case,
  accepted).
- **`be1cc85` (R30-004/R30-005): closed** — both residual unsanitized sinks are now
  sanitized before every sink; Android half pinned by a new test; Apple half is a
  one-expression change (CI authoritative for the Swift run).
- **`ae345bd` (Apple CI lanes): correct** — permissions never widen, no injection surface
  (no dispatch inputs; no expressions in `run:` bodies; validated PID/port reads), no
  cross-lane cache (nothing is cached), lane-suffixed artifacts prevent name collisions,
  and the conformance follower's `needs: [ios, watch]` + `if: always()` faithfully mirrors
  the old always-on report with identical `conformance-report.mjs` flags. Residual:
  RR31-006 (fetch-script paths hole).
- **`9ed76ff` (check-workflows 12/13): correct** — the context-availability table matches
  the GitHub reference exactly (re-fetched for this review); the runner-label rule covers
  matrix values and `include:` rows and exempts `self-hosted`; 37/37 tests plus a clean
  actionlint pass over all seven workflows.
- **`3faf27a`/`412aa84`/`d14bf0e` (license audit): correct** — XcodeGen provenance follows
  the composite action, the exitCode fix removes the pipe truncation, and verify.sh now has
  a runner for the self-test (11/11 in the clean worktree).
- **`c8b7967` (outbox replay): correct fix, slightly weak test** (RR31-007) — identity
  comparison is the right contract per ARCHITECTURE §Submit step 1; add status-equality and
  shape assertions.
- **`db9b322` (CLI `--version`): correct** — `--version`/`-v`/`version` print byte-identical
  lines (verified with a built binary); `--json` remains subcommand-only as documented.
- **`internal/backend/oci/driver.go`: not in range** (last change `81651c8` predates
  `0d06f63`); nothing to re-review.

## Notes

- Scope was pinned at `00f78b1` (HEAD when this review started). Two further commits landed
  mid-review — `2b9e0ae` (a QJS OOM re-review doc, out of scope by exclusion) and `044f942`
  (fix-smush-dev-panic, a CLI fix outside the brief's focus list) — and were not reviewed.
- The shared working tree carried uncommitted changes to `internal/audit/audit.go` (and
  other files) from another worker while this review ran; all source statements above are
  about the committed state at `00f78b1`/`main`, and Go tests were run in a clean worktree
  synced to `main` (`~/.cache/pi-orch/smush/e2e/awt`), not the dirty tree.
- Swift/`xcodebuild` and the Apple simulator could not run here; Apple-side conclusions rest
  on the exact pattern strings executed against ICU 78.3 (same engine family as
  `NSRegularExpression`) — the same methodology rereview-30 used and which matched the
  committed Swift test vectors.
- The Gradle/Android suite was not re-run; the Kotlin pattern was instead executed directly
  in `java.util.regex` (JDK 21), which is stronger than the committed unit test for the
  match/no-match claims.
- ICU reproduction used the real ICU 78.3 C API (`uregex_openC_78` etc. against the installed
  `libicui18n.so.78`), matching rereview-30's toolchain; an earlier version of this review's
  probe misread `uregex_replaceAll_78`'s return value (it returns the replaced length, not a
  match count) and was corrected to compare output bytes before any conclusion was drawn.
- `docs/reviews/INDEX.md` is stale: rows for rereview-27..30 and the two engine-switch
  reviews are missing. This review adds its own row only; the missing rows belong to
  whoever maintains the ledger.

## Checks

- `git log --oneline 0d06f63..00f78b1` (34 commits) + per-commit `--name-only` review; all
  in-scope diffs read in full.
- Go RE2 probe (standalone `go run`, exact committed pattern strings) → bypass table in Q1:
  U+2028/U+2029/U+0085/U+200B visible on Go; U+00A0/U+3000 redacted; lowercase
  mid-value visible in audit / redacted in obs; two-segment JWT and 40-letter blob visible;
  UUID value preserved (canonical-UUID exemption works); 15/16-char `smush_` boundary holds.
- `java Kt.java` (JDK 21, exact `HostBridge.kt` `SECRET_SCHEME`) → U+00A0 redacted;
  U+2028/U+2029/U+0085/U+200B visible; lowercase `bearer` redacted.
- ICU 78.3 C-API probe (exact `LogSanitizer.swift` patterns + the explicit class) →
  `\s++` redacts U+2028/U+2029/U+0085/U+00A0, not U+200B; explicit class redacts U+00A0 only
  of the five; case-insensitive on both; per-character class isolation confirms
  `[<explicit class>]` does not match U+2028 (sanity `[a]` vs U+2028 = no match).
- Clean worktree (`main`, `~/.cache/pi-orch/smush/e2e/awt`), all under `flock
  ~/.cache/pi-orch/smush/go.lock go test -p 1 -count=1`: `./internal/audit/` ok (0.24 s),
  `./internal/obs/` ok (0.15 s), `./internal/cli/` ok (1.6 s), `./internal/debugsess/` ok
  (1.4 s), `./internal/api/` ok (76.2 s, full package incl. `TestOutboxReplayContract` and
  `TestJobsSurviveSIGKILL`); `-race` ok for audit (5.2 s), obs (4.2 s), cli (9.1 s).
  `gofmt -l` clean on all five packages; `go vet` clean on audit/obs/debugsess.
- `node --test scripts/check-workflows.test.mjs` → `tests 37 / pass 37 / fail 0`.
- `node --test scripts/test-license-audit.mjs` (clean worktree) → `tests 11 / pass 11 / fail 0`.
- `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -shellcheck=
  .github/workflows/*.yml` → no output (clean, all 7 workflows).
- `go build ./cmd/smush` + run → `smush --version`, `smush -v`, `smush version` all print
  `0.1.0-dev`; `smush version --json` unchanged.
- Fetched https://docs.github.com/en/actions/reference/workflows-and-actions/contexts →
  context-availability table matches `CONTEXT_AVAILABILITY` for all five keys exactly.
- Old-vs-new `apple-simulator.yml` step-name counts → per-lane parity (per-platform steps
  1×→2×, release-only 1×, conformance invocation flags identical to `0d06f63`).

## Fixes (fix-rr31)

Applied 2026-12-04 by worker `fix-rr31` in the shared tree; Swift and Apple CI were not touched or run
(no toolchain here), so every Apple statement below is about the pattern the review measured in
ICU 78.3, not about a new Swift execution.

| id | what changed | evidence |
|---|---|---|
| RR31-001 | Go and Android moved **up** to the Apple class instead of Apple moving down: the Bearer/DPoP separator class is now exactly the scalars ICU counts as `\s` — ASCII whitespace plus U+0085, U+00A0, U+1680, U+2000-U+200A, U+2028, U+2029, U+202F, U+205F, U+3000 — with that class negated for the value half. One spelled-out `sepClass` constant in `internal/obs/log.go` and `internal/audit/audit.go` (now shared by `secretValue`, `credentialShapeRe` and `bearerRe`, which lost its `\s`/`\S`), and the same literal in `HostBridge.kt` `SECRET_SCHEME` (possessive runs and the lookbehind untouched, so the RR29-001 linearity argument is unchanged). `Bearer`+U+2028+`token` now redacts on all three hosts and the server. | `internal/obs/nbsp_test.go`, `internal/audit/nbsp_test.go` (three new code-point cases each, moved from the "left visible" to the "redacted" table), `AndroidLogSinkTest.sanitizeRedactsUnicodeSeparatedSchemeCredentials` (+3 cases); the 256 KiB guard tests were re-pointed at the new members and stay under the bound; a JDK-21 probe of the exact Kotlin class confirmed compile + U+0085/U+2028/U+2029 redaction independently of Gradle |
| RR31-002 | `credentialShapeRe` schemes are case-insensitive (`(?i:Bearer)` / `(?i:DPoP)`), like `secretValue`, Android and Apple. Accepted consequence, recorded here because it is a deliberate weakening of audit readability: `"retry-after bearer x"` in an audit context value is now `[redacted]`. The pinned cases that documented the old trade-off were flipped (`redact_test.go` value-shape boundary, `redact_gaps_test.go` benign-prose list) and replaced by `TestGapSchemeWordInProseIsRedactedInAnyCase` + `TestSchemeCaseInsensitive` | `go test ./internal/audit/` ok |
| RR31-003 | the Go JWT rule matches the Apple/Kotlin shape: `eyJ`+4+ base64url chars + `.` + a 4+ char second run (so two-segment JWSs and three-segment JWTs alike), plus the dotless `eyJ`+13+ fail-closed branch for a truncated header. Go RE2 has no lookbehind, so a JWT glued to a word character now redacts on Go too — fail-closed, never a leak | `TestJWTShapes` (two-segment, three-segment, dotless-16 floor, prose that merely names the prefix stays visible) |
| RR31-004 | the blob rule no longer lets a pure-letter run escape: added `mixedCaseLetters(s)` to the `hexRe OR ContainsAny("-_=+/") OR hasDigit(s)` disjunction. "Dictionary-like" is implemented as **single case**, which is precisely the discriminator the review's own probe exposes — a random base64 run of 32+ letters is mixed case with probability 1 - 2^-31, while words and identifiers are not — so the review's 40-letter vector redacts and `QQQQ…` / long lowercase identifiers survive. Canonical UUIDs are still exempt (the exemption is applied before this test, and UUIDs hold digits anyway) | `TestLettersOnlyBlobIsRedacted`; the pre-existing "plausible prose" pins (`strings.Repeat("Q", 32)` visible) still pass unchanged |
| RR31-005 | `secretKeyRe` (unanchored substring) is gone: `isSecretKey` splits the key into word tokens at non-letters and camelCase boundaries and requires a token to **equal** a secret word (plural `s` tolerated, so `max_tokens`, `signing_keys`, `secrets`). `keyboard`, `monkey`, `codepage`, `tokenizer`, `keyword`, `passphrase`, `punycode` now keep their values; `apiKey`, `api_key`, `API_KEY`, `privateKey`, `token`, `password`, `secret`, `authorization`, `cookie`, `dpopNonce`, `DPoP` still redact. The glued form is checked too, because camelCase splitting would tear the acronym key `DPoP` into `D`+`Po`+`P` | `TestSecretKeyTokens` (47-key redact table + 32-key visible table), `uuid_test.go`/`redact_test.go` unchanged and green |
| RR31-006 | `apple-simulator.yml` push `paths` gained `scripts/fetch-quickjs.sh` (the composite action's engine-provenance step) and, from the same hole, `scripts/livetls/**` — the workflow's own `go build ./scripts/livetls` step was named by the block's comment but never listed | `node scripts/check-workflows.mjs` ok, `node --test scripts/check-workflows.test.mjs` 37/37, `actionlint -shellcheck=` clean over all workflows |
| RR31-007 | the job-submit replay branch pins the status **pair** instead of "some 2xx": `firstStatus == 201 && status == 200`. The brief asked for "the replay status equals the first one's"; measured against the server that assertion is impossible — `internal/jobs/routes.go:123` deliberately answers a replay of an existing job with 200 and a fresh submit with 201, as its own `routes_test.go` pins ("Same key, same payload: 200 with the existing job"). Pinning the exact pair is the strict superset of what was asked: any change to either code, including 201→200 on a fresh submit, now fails. The other three fixtures additionally require `status == firstStatus` | `go test -run TestOutboxReplayContract ./internal/api/` ok, plus the full package under `-race` (105.9 s) |
| RR31-008 | the misleading comments are corrected in both nbsp tests: the class is stated as ICU's `\s`, and the note that U+0085/U+2028 were "given up to keep all three platforms answering the same way" is replaced by the truth — Apple never gave them up, so the old class aligned Go with Android only | text-only |

Not touched, deliberately: `clients/apple/**/LogSanitizer.swift` (the `\s++` class is now semantically
identical to the ported literal, so the three platforms agree without editing Swift),
`internal/obs`'s `secretKey` key rule (RR31-005 named `audit.go` only; obs keeps substring key matching
and is the more conservative of the two), `docs/research/sanitizer-regex-portability.md` and
`docs/STATUS.md` (outside this worker's file list — the research doc still describes the old,
three-code-point-narrower class and should be reworded by whoever owns it).
