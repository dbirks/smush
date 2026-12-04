reviewer = rereview-30 (independent, source + local Java/ICU reproduction)
date = 2026-12-04
HEAD reviewed = 0d06f636b9f51954babbef421981abe90217b2c5
commits under review = aac1e94 (RR29-001 fix), 37bb89c (fatal-sanitize)

# Independent re-review 30

Scope: the RR29-001 fix (`aac1e94`) and the fatal-sanitize commit (`37bb89c`). Source review of the
sanitizer on both platforms plus direct local reproduction of the regex behaviour in **both**
engines: `java.util.regex` (JDK 21) and **ICU 78.3** (the engine family behind
`NSRegularExpression`), driven through the C `uregex_openC_78`/`setText`/`replaceAll` API against the
installed `libicui18n.so.78`. Swift itself cannot run here; the Apple *pattern strings* are byte
identical to the Kotlin ones, so the ICU run stands in for `NSRegularExpression` compile+match
behaviour. No Apple simulator or hardware execution.

The three new patterns, verbatim (identical in
`clients/apple/.../LogSanitizer.swift:95-99` and `clients/android/.../HostBridge.kt:259-264`):

```
token  (?i)(?<![A-Za-z0-9_-])(smush_[a-z]++_)[A-Za-z0-9_-]{16,}+
scheme (?i)(?<![A-Za-z0-9_-])(Bearer|DPoP)\s++\S++
jwt        (?<![A-Za-z0-9_-])(?:eyJ[A-Za-z0-9_-]{4,}+\.[A-Za-z0-9._+/=-]{4,}+|eyJ[A-Za-z0-9_-]{13,}+)
```

and both `sanitize()` bodies now pre-bound the input to `maxMessageBytes + 1024` (5120 bytes)
before the regex (`LogSanitizer.swift:50`, `HostBridge.kt:275`).

## Question 1 — is every pattern now worst-case linear in ICU and in `java.util.regex`?

**Yes. RR29-001 is closed.** Verified by measurement in both engines and by structural argument.

### Measured — ICU 78.3 (NSRegularExpression family)

The old pattern reproduces rereview-29's exact quadratic curve on `"eyJ"` repeated:

| input (bytes) | old `eyJ[...]{4,}\.[...]{4,}` |
|---|---|
| 3 000 | 23.05 ms |
| 6 000 | 91.59 ms |
| 12 000 | 365.25 ms |
| 24 000 | 1483.65 ms |

Each **2× input → 4× time** = quadratic (rereview-29 measured 0.023/0.093/0.359/1.443 s — the same
points). The new JWT pattern on the same 24 000-byte input: **1.24 ms**; on 1 MiB of `"eyJ"`
repeated (the RR29-001 worst case, ~43× the 24 K input): **9.13 ms** — 7× time for 43× input, i.e.
linear. All three new patterns over 1 MiB adversarial inputs: 2–28 ms per pass (see Checks).

### Measured — `java.util.regex` (JDK 21)

New patterns over 1 MiB adversarial inputs (single pass): 0–77 ms; the slowest (a `Bearer`+1 M
spaces no-token case) scales 13→42 ms over 8× input (sublinear–linear, never 64×). The old JWT
pattern on the same 24 K input for contrast is ~1.8 s in Java (7.6 s at 48 K); the new one is 0 ms
at 48 K.

### Structural argument (why no super-linear input remains)

Each pattern is: a **fixed-width-1 negative lookbehind** (`(?<![A-Za-z0-9_-])`, O(1) per position)
followed by a literal alternation or a **possessive** character-class run. Possessive quantifiers
(`{4,}+`, `[a-z]++`, `\S++`, `\s++`) remove backtracking entirely — a run either commits or fails
with no give-back. There are no nested quantifiers and no backreferences.

The lookbehind is the decisive change versus the old pattern. On `"eyJ"*k` the old pattern matched
the literal `eyJ` at every third position and backtracked O(n) at each → O(n²). In the new pattern
`J` is itself a member of `[A-Za-z0-9_-]`, so after the first position the lookbehind rejects every
interior position in O(1); the only position where the expensive alternation is even attempted is a
run start. Branch B (`eyJ[A-Za-z0-9_-]{13,}+`) also now matches the dotless run and consumes it, so
there are no further retry positions. A dotless `eyJ` run of 16+ total chars is redacted by branch
B (the fail-closed branch); a run of 15 or fewer is left, which is the public header shape only and
matches the pre-fix behaviour. No input found that is super-linear in either engine.

## Question 2 — can a credential shape that was redacted before now escape?

**No realistic standalone credential escapes.** The one behavioural change (lookbehind-adjacent
forms) is intentional and tested. Item by item:

- **`token=eyJ…`, `"eyJ…`** — `=` and `"` are not in `[A-Za-z0-9_-]`, so the lookbehind passes and
  the JWT is still redacted. Verified in both engines (`token=eyJabcdef.abcdefgh` →
  `token=[redacted]`).
- **`_eyJ…`, `-eyJ…`, `xBearer…`** — `_`, `-` and a leading letter *are* in the class, so the
  lookbehind now **blocks** these. The old pattern redacted them; the new one does not. This is an
  accepted trade-off: these are substrings of a longer identifier/token, not standalone credentials,
  and `boundariesAndCrossingCredentials` (both platforms) explicitly asserts the embedded forms pass
  through unchanged. **Low** (intentional, tested, not a standalone credential shape) — see R30-001.
- **a `smush_` token crossing the ring cut** — covered. `sanitize` bounds to 5120 = 4096 + 1024
  before redacting, so a token whose body straddles the 4096 cut is still inside the window and is
  redacted before the final truncation; only the `[redacted]` marker can be clipped. Reproduced: a
  `smush_dat_`/`Bearer`/JWT placed at byte 4082 of a 4096-capped line leaves no `aaaa`/`eyJ`/
  `Bearer` in the output (both engines). The old Android truncate-then-sanitize order that left a
  boundary fragment is gone; `lineOf` is now `truncateUtf8(sanitize(half), cap)` — redact, then cut.
- **multi-byte UTF-8 near the window** — `truncateUtf8` is scalar-aware on both platforms (Kotlin
  surrogate-pair counting, Swift whole-scalar `utf8` prefix) and the bound is applied on UTF-8 bytes
  identically. A `Bearer` credential embedded among 2-byte characters mid-window is still redacted
  (reproduced in Java). No escape.
- **order of sanitizing vs truncation** — both platforms now sanitize (bounded to 5120) *before* the
  final cap, so a cut can only shorten the `[redacted]` marker, never leave a live fragment. This
  also closes the Android boundary-fragment residual rereview-29 noted. No escape.

Two non-escape behavioural deltas worth recording (see R30-002/R30-003): data past ~5120 bytes is
now clipped (it was visible, redacted, in Logcat before), and `sanitize` hard-codes the 5120 bound to
the `MAX_MESSAGE_BYTES` constant rather than the instance `maxMessageBytes`. Neither leaks.

## Question 3 — does anything still hold an unsanitized copy?

The two commits make the **fatal** path fully sanitized on both platforms: Apple
`recordFailure` (`AppInstance.swift:287-293`) sanitizes once and hands the same string to `lastError`,
`state`, the ring and `onFatalError` (then nils the callback); Android `fail()`
(`MainActivity.kt:602-608`) routes through `recordFailureLog` (`:731`) and hands the same sanitized
`detail` to the ring, `latestError` and the UI `error`. Both are correct. But two *other* guest-text
paths still hold unsanitized copies; both pre-date these commits and neither commit touches them:

- **R30-004 (Low) — Android guest `console.*` reaches the debug ring unsanitized.** The QuickJS
  `type=="log"` message (`packages/runtime/src/messaging.ts:63-66`) is handled at
  `MainActivity.kt:619` by `recordGuestLog(appId, level, message)` with **no** sanitizer call, and
  `recordGuestLog`/`LogRing.append` (`DebugTargets.kt:96-105`) only normalize the level and clamp to
  2048 bytes — they do not redact. The bridge `log.*` sink *does* sanitize
  (`HostBridge.kt:88`), so on Android the two guest logging paths are inconsistent. Apple's
  equivalent console path *is* sanitized (`AppInstance.swift:245`). This is the residual the log
  privacy audit already scoped out of F-1 ("`console.*` text reaches the ring on both platforms",
  `docs/research/log-privacy-audit.md:105`), but the `37bb89c` doc comment "no unsanitized copy is
  retained" overstates it: a `console.log` line carrying a `Bearer`/`smush_dat_`/JWT is stored
  verbatim in the per-app ring, readable via the `logs` debug command. Exposure is limited to a
  paired, authenticated debug session and is not persisted, hence Low.
- **R30-005 (Low) — Apple validation/protocol error text is held unsanitized in `lastError` and the
  ring when a tree already exists.** In the `handleGuestMessage` catch
  (`AppInstance.swift:259-265`), `msg = "Protocol/validation error: \(error.localizedDescription)"`
  is passed to `appendLog` (ring, which only truncates) and, when `tree != nil`, to
  `lastError = msg` — without `LogSanitizer.sanitize`. `TreeValidationError.errorDescription`
  interpolates guest-controlled fields (`unknownNodeType(node.type)`, `invalidNodeId(node.id)`,
  `unknownProp(nodeId, key)`, `invalidHandlerToken(nodeId, key, value)` —
  `TreeValidator.swift:185,192,222,495`), so a malformed `ui.commit` whose `type`/`id`/prop embeds a
  `Bearer …` or `eyJ…` run lands in `lastError` (surfaced by the shell UI) and the instance ring
  unredacted. Narrow trigger (requires a validation failure after a first commit) and mostly
  host-generated text, hence Low. (The `tree == nil` branch correctly goes through
  `recordFailure`, which sanitizes — the asymmetry is the bug.)

`onFatalError`, `state`, the fatal `lastError`, and the Android `fail()` UI/ring copies are all
sanitized. The `.ready` `entryKind` (`AppInstance.swift:247-249`) is a constrained
`"script"`/`"react"` value, not free text.

## Question 4 — do the tests actually exercise the claims?

**Yes.**

- **Timing bound.** `AndroidLogSinkTest.adversarialInputsAreBounded` and
  `LogSanitizerTests.testAdversarialInputsAreBounded` each build 1 MiB `eyJ`-run, `smush_dat_`-run
  and window-crossing inputs and assert the output *and* elapsed < 200 ms. The three 1 MiB test
  shapes run at 0–2 ms per case in Java and 8.7–10 ms in my ICU run; a wider 10-shape adversarial
  sweep adds 26–77 ms (Java) and up to 28 ms (ICU) per pass — all far under the bound. A regression
  to the old quadratic pattern (extrapolated to minutes–hours at 1 MiB) would fail the bound
  decisively. The bound is a wall-clock assertion and is load-sensitive in principle, but the
  margin is comfortable.
- **Window-crossing header.** `boundariesAndCrossingCredentials` (Kotlin) and
  `testBoundariesAndCrossingCredentials` (Swift) place a `smush_dat_`/`Bearer`/JWT credential at
  byte 4082 of a 4096-capped line and assert no `aaaa`/`eyJ`/`Bearer` survives; the fail-closed
  dotless cut-header (`"eyJ" + "a"*limit + ".sig"`) is asserted to collapse to `[redacted]`. I
  reproduced both results exactly in Java and ICU.
- **Lookbehind escape is tested, not accidental:** the same tests assert the embedded forms
  (`x$access`, `xBearer fake`, `xeyJ…`) pass through unchanged, pinning R30-001's behaviour.

Gaps (minor, not blocking): no test drives the **data** half across its own 8192 cap, and no test
pins the 16-char dotless fail-closed boundary on the short side (a 15-char `eyJ` run left as-is).

## Findings

| id | Sev | file:line | summary |
|---|---|---|---|
| R30-001 | Low | `HostBridge.kt:259-264`, `LogSanitizer.swift:95-99` | Lookbehind now leaves `_eyJ…`, `-eyJ…`, `xBearer…`, `x$token` unredacted (old pattern redacted them). Intentional, tested, not a standalone credential shape. |
| R30-002 | Info | `HostBridge.kt:275,286-287` | `data` past ~5120 bytes is now clipped (was visible, redacted, in Logcat up to 8192). Fidelity loss, not a leak. |
| R30-003 | Info | `HostBridge.kt:275` | `sanitize` hard-codes the bound to `MAX_MESSAGE_BYTES + 1024`, not the instance `maxMessageBytes`. Conservative in the production config (4096 < 5120); a custom larger cap would silently clip. |
| R30-004 | Low | `MainActivity.kt:619`, `DebugTargets.kt:96-105` | Android guest `console.*` reaches the ring unsanitized (bridge `log.*` path is sanitized). Pre-existing audit residual; asymmetric with Apple. |
| R30-005 | Low | `AppInstance.swift:259-265` | Apple validation/protocol `msg` (interpolates guest fields) is held unsanitized in `lastError` + ring when `tree != nil`. Pre-existing. |

No Critical or High findings. No new super-linear input found in either engine.

## Verdicts

- **RR29-001: CLOSED.** Question 1 holds — all three patterns are worst-case linear in both
  `java.util.regex` and ICU 78.3 (the `NSRegularExpression` engine), by measurement (new JWT
  1.24 ms @ 24 K, 9.13 ms @ 1 MiB vs old 1483 ms @ 24 K) and by the fixed-width-lookbehind +
  possessive-run structure. The fail-closed dotless branch and the 5120-byte pre-bound are both
  present and tested on both platforms.
- **37bb89c (fatal-sanitize): correct for the fatal path on both platforms.** `recordFailure` /
  `fail()`+`recordFailureLog` sanitize once and route the same string to every sink
  (`lastError`, `state`, ring, `onFatalError` / `latestError`, UI). The residual unsanitized paths
  (R30-004 Android console, R30-005 Apple validation error) are pre-existing and out of scope of
  this commit, but they mean the "no unsanitized copy is retained" doc comment is not literally
  true until R30-004/R30-005 are addressed.
- **aac1e94 (RR29-001 fix): correct.** Also closes the Android truncate-before-sanitize boundary
  residual from rereview-29 by reordering to sanitize-then-truncate with the +1024 margin.

## Notes

- Swift/`swift test` could not be run in this environment; the Apple-side conclusions rest on the
  byte-identical pattern strings plus the local ICU 78.3 reproduction (same engine as
  `NSRegularExpression`). Apple CI is the authority for the Swift test run.
- The Gradle/Android test suite was **not** re-run here; the sanitizer behaviour was instead
  reproduced directly in `java.util.regex` and ICU, which is stronger than the committed unit tests
  for the linearity and boundary claims. The committed `AndroidLogSinkTest 0 failures` /
  `lintDebug 0 errors` from `aac1e94` were not independently re-verified.
- The `37bb89c` commit also carries unrelated work (`internal/httpx/actor_test.go`, two research
  docs); only the sanitizer-related files were in scope and reviewed.
- ICU reproduction used the real ICU 78.3 C API signatures
  (`icu4c/source/i18n/unicode/uregex.h @ release-78.3`), confirming ICU supports both the
  fixed-width negative lookbehind and possessive quantifiers used by the new patterns.

## Checks

- `git show aac1e94`, `git show 37bb89c` → full diffs of the four/five sanitizer files reviewed.
- `java RrBench.java` (JDK 21, `~/.local/share/smush-tools/jdk`) → new chain 1 MiB: eyJ-rep 1 ms,
  eyJ+a-run 2 ms, smush_dat_ 0 ms, eyJaaaa.aaaa! 2 ms, eyJ+12a+! 1 ms, Bearer+a 0 ms, smush_+a 1 ms;
  old JWT (control) 3K/6K/12K/24K/48K = 28/114/443/1828/7583 ms; boundary + window-crossing cases
  all OK.
- `java Edge.java` / `java Scale.java` → 10 more 1 MiB adversarial inputs 26–77 ms; 8× input → 3–4×
  time (linear, never quadratic).
- One-pass bench over `libicui18n.so.78` (ICU 78.3, real `release-78.3` C API signatures) → all
  three new patterns compile (`COMPILE ok`, lookbehind + possessive accepted); old JWT 3K/6K/12K/
  24K = 23.05/91.59/365.25/1483.65 ms (quadratic, matches rereview-29); new JWT 24 K = 1.24 ms,
  1 MiB = 9.13 ms; new patterns 1 MiB = 2–28 ms per pass; window-crossing cases (credential at
  byte 4082 of a 4096-capped line, `smush_dat_`/`Bearer`/JWT) → 0 remaining `aaaa`/`eyJ`/`Bearer`.
- ICU 3-pass chain (token→scheme→jwt) on the boundary cases → `token=eyJ…`→`token=[redacted]`,
  `"eyJ…"`→`[redacted]`, `_eyJ…`/`-eyJ…`/`xBearer` unchanged, `Bearer fake`→`[redacted]`,
  `dPoP abc123`→`[redacted]`, 15-char dotless run unchanged, 16-char dotless run→`[redacted]`,
  `smush_dat_<43>`→`smush_dat_[redacted]`, 5120-byte dotless cut header→`[redacted]` — identical to
  the Java results.
- `grep`/`sed` over `HostBridge.kt`, `MainActivity.kt`, `DebugTargets.kt`, `AppInstance.swift`,
  `LogSanitizer.swift`, `TreeValidator.swift`, `messaging.ts`, `guest.ts` → line numbers and the
  pre-existing status of R30-004/R30-005 confirmed (neither commit touches those paths).
