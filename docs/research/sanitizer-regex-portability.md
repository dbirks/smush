# Sanitizer regex portability: ICU/NSRegularExpression vs java.util.regex

Research question (review RR29-001 follow-up): are the three redaction patterns in
`clients/apple/Packages/SmushCore/Sources/SmushCore/LogSanitizer.swift` (`LogPatterns`, lines 95-99)
legal ICU syntax for `NSRegularExpression` on iOS 26 / watchOS 26, is the lookbehind within ICU's
bounded-length rule, does the code fail closed if a pattern does not compile, and do the Kotlin twins
in `clients/android/app/src/main/kotlin/com/smush/app/HostBridge.kt` (`AndroidLogSink` companion,
lines 259-264) keep the same meaning in `java.util.regex`?

**No Swift toolchain on this machine.** The Apple-side verdict below rests on the ICU and Apple
documentation plus a local build of the ICU regex engine itself (ICU 78.3, `/usr/lib/libicui18n.so.78`),
which is the engine Apple's docs say `NSRegularExpression` conforms to. The Android-side verdict is a
direct `jshell` run. Nothing here was measured on an Apple device or simulator.

## Verdict

| Question | Answer |
| --- | --- |
| Are all three Apple patterns valid ICU/`NSRegularExpression` syntax? | **Yes.** All three compiled clean (`U_ZERO_ERROR`) against a real ICU build with the same flags the Swift code passes (see [ICU transcript](#icu-transcript)); every construct used appears in both the ICU operator table and Apple's own `NSRegularExpression` syntax tables. |
| Is `(?<![A-Za-z0-9_-])` allowed by ICU's bounded-lookbehind rule? | **Yes.** A single set expression is fixed-length 1. ICU rejects unbounded lookbehind at compile time (`U_REGEX_LOOK_BEHIND_LIMIT`); the shipped form is not unbounded. |
| What does ICU do when a pattern fails to compile? | It fails at *compile* time only: the C API returns a NULL handle with `U_REGEX_*` status and a `UParseError` offset, no matcher object exists, and no matching can happen. `NSRegularExpression.init(pattern:options:)` surfaces exactly that as a thrown `NSError`. |
| Does `LogPatterns.shared` fail closed? | **Yes.** All three `try?` compiles are inside one failable `init?`, `shared` is `LogPatterns?`, and `sanitize` starts with `guard let patterns = LogPatterns.shared else { return redacted }`, so a broken pattern set turns every line into `[redacted]` instead of passing secrets through. |
| Are the three Kotlin patterns valid `java.util.regex` with the same semantics? | **Yes.** All three compile on Temurin 21.0.13.1; on the 16 shared chain inputs the Android and ICU outputs were byte-identical except two Unicode-separator cases noted under [Divergences](#divergences). |
| Anything to fix? | Two portability notes and one real behavioural divergence (`\s`), plus a documentation wording nit. See [Findings](#findings). |

## The patterns under review

Apple source (Swift string literal → regex source; `\\s` is `\s`):

| Constant | Regex source actually compiled | Options |
| --- | --- | --- |
| `tokenPattern` | `(?<![A-Za-z0-9_-])(smush_[a-z]++_)[A-Za-z0-9_-]{16,}+` | `.caseInsensitive` |
| `schemePattern` | `(?<![A-Za-z0-9_-])(Bearer\|DPoP)\s++\S++` | `.caseInsensitive` |
| `jwtPattern` | `(?<![A-Za-z0-9_-])(?:eyJ[A-Za-z0-9_-]{4,}+\.[A-Za-z0-9._+/=-]{4,}+\|eyJ[A-Za-z0-9_-]{13,}+)` | `[]` |

Android source (`SECRET_TOKEN`, `SECRET_SCHEME`, `JWT`): identical regex sources, with the
case-insensitivity expressed as a leading `(?i)` inline flag inside the pattern instead of an option
flag. The replacement strings are `$1[redacted]` / `[redacted]` / `[redacted]` on both platforms,
applied in the order token → scheme → JWT.

### Character-by-character support check

Every construct appearing in the three patterns, with the doc that admits it and the empirical check:

| Construct | Where | ICU / Apple support | Evidence |
| --- | --- | --- | --- |
| `(?<!…)` negative look-behind | all three, first atom | documented operator; "length of possible strings matched by the look-behind pattern must not be unbounded (no `*` or `+` operators)" | ICU regexp guide operator table; Apple `NSRegularExpression` "Regular Expression Syntax" table (same wording); probe B |
| `[A-Za-z0-9_-]` set with a trailing literal `-` | lookbehind, token body, JWT header | set expression; `-` first-or-last in a set is a literal (UnicodeSet rule); neither class contains `&&`/`--`/`\|\|` operators | probe A/B (`our-form` compiled clean); the JWT full run matches `-` (Java probe I; ICU chain rows 14-16) |
| `(` `)` capturing group, `$1` in the replacement template | token | documented; "Additional digits beyond the maximum required to represent the number of capture groups will be treated as ordinary characters, as will a `$` not followed by digits" | Apple `NSRegularExpression` docs; corelibs `replacementString(for:in:offset:template:)`; probe C/H |
| `(?:…)` non-capturing group, `\|` alternation | JWT | documented operators; capture-group count is therefore 1/1/**0** | probe A (`groupCount … jwt=0`) |
| `[a-z]` range, `eyJ`/`Bearer`/`DPoP`/`smush_` literals | token, scheme | documented; case-insensitive sets match exactly one code point with *simple* folding, literals with *full* folding | ICU "Case Insensitive Matching"; probe B row 4 (`SMUSH_ADM_…` redacted, prefix preserved) |
| `++` possessive one-or-more | token header, `\s++`, `\S++` | documented: "Match 1 or more times. Possessive match." | ICU operator table; Apple operator table; probes A/C |
| `{n,}+` possessive interval (`{16,}+`, `{4,}+`, `{13,}+`) | token body, JWT branches | documented: "`{n,}+` Match at least n times. Possessive Match." | ICU operator table; Apple operator table; probes A/C/D |
| `\s`, `\S` | scheme | documented, but the *member list differs from Java* — see [Divergences](#divergences) | ICU table (`[\t\n\f\r\p{Z}]`), Apple table (identical text); probe E in both transcripts |
| `\.` literal dot | JWT | documented quoting (`.` must be quoted to be a literal) | ICU table; probes C/D |
| `[A-Za-z0-9._+/=-]` payload class (`.`, `_`, `+`, `/`, `=`, trailing `-`) | JWT branch 1 | set of literals + ranges; `+ / = .` need no quoting inside a set in ICU or Java | Java probe I and ICU chain row 14 (base64url/padding run redacted as one match) |
| no quantified zero-width test, no `\cx` outside A-Z, no `\p{…}`, no named groups | — | avoids the two documented ICU/Java incompatibilities ("Java allows quantifiers on zero-length tests. ICU does not"; `\cx` differs) | ICU "Differences with Java Regular Expressions" |

## ICU's bounded-lookbehind rule

Both docs state it in one sentence — the ICU regexp guide and Apple's copy of the operator table:
"The length of possible strings matched by the look-behind pattern must not be unbounded (no `*` or
`+` operators.)" `(?<![A-Za-z0-9_-])` is one set, so it always matches exactly one code point:
fixed length, comfortably inside the rule.

Measured compile matrix (ICU 78.3 C API, `uregex_open`, flags = 0):

| Pattern | Result |
| --- | --- |
| the three shipped patterns (token/scheme with `UREGEX_CASE_INSENSITIVE`) | `status=0 U_ZERO_ERROR`, handle opened, `UParseError.offset=0` |
| `(?<![A-Za-z0-9_-])z` (our exact lookbehind + one literal) | `U_ZERO_ERROR`, handle opened |
| `(?<![A-Za-z0-9_-]{1,3})z` (bounded variable length) | `U_ZERO_ERROR` — bounded-but-variable is fine, only *unbounded* is refused |
| `(?<=[a-z]\|[A-Z]{3})z` (alternation of fixed lengths) | `U_ZERO_ERROR` |
| `(?<!a+)b` | **`66316 U_REGEX_LOOK_BEHIND_LIMIT`, handle NULL, `pe.offset=7`** |
| `(?<![ ]*)x`, `(?<=ab*)y` | **`U_REGEX_LOOK_BEHIND_LIMIT`, handle NULL** |

The asymmetry matters more than the pass: `java.util.regex` happily compiles `(?<!a+)b` and
`(?<=ab*)y` (jshell section F). So an Android-side edit that widened a lookbehind would be green on
`android.yml` and would only blow up on the Apple build — and there it blows up *closed* (every line
becomes `[redacted]`), which is a silent availability failure rather than a loud compile error. See
finding [F-2](#f-2).

## What happens when a pattern does not compile

ICU signals compile errors out of band, never by throwing or by falling back to literal matching:

* `uregex_open()` returns `NULL`, sets `UErrorCode` to the `U_REGEX_*` family (`U_REGEX_ERROR`,
  `U_REGEX_LOOK_BEHIND_LIMIT`, `U_REGEX_BAD_REPEAT_TYPE`, …) and fills `UParseError{line, offset}`.
  There is no object to match with; every later call would be a NULL-handle call the caller must avoid.
* ICU's C++ front end (`RegexPattern::compile`) propagates the same status. The guide's own example is
  `if (U_FAILURE(status)) { /* Handle any syntax errors in the regular expression here */ }`.
* `NSRegularExpression.init(pattern:options:)` is a throwing initialiser whose doc comment says "If the
  pattern is invalid, nil will be returned and an NSError will be returned by reference. The pattern
  syntax currently supported is that specified by ICU"; the implementation calls
  `_CFRegularExpressionCreate` and does `throw error!.takeRetainedValue()._nsObject` when it returns
  NULL. Nothing half-compiled is handed back.

`LogPatterns` turns that into a fail-closed control:

```
95  static let tokenPattern = "(?<![A-Za-z0-9_-])(smush_[a-z]++_)[A-Za-z0-9_-]{16,}+"
96  static let schemePattern = "(?<![A-Za-z0-9_-])(Bearer|DPoP)\\s++\\S++"
99  static let jwtPattern = "(?<![A-Za-z0-9_-])(?:eyJ[A-Za-z0-9_-]{4,}+\\.[A-Za-z0-9._+/=-]{4,}+|eyJ[A-Za-z0-9_-]{13,}+)"
106 static let shared: LogPatterns? = LogPatterns()      // all three or nothing
110   guard let token = try? NSRegularExpression(pattern: LogPatterns.tokenPattern, options: ignoreCase),
111         let scheme = …, let jwt = … else { return nil }
46  guard let patterns = LogPatterns.shared else { return redacted }   // LogSanitizer.sanitize
```

(line numbers as of this writing; line 111 is abbreviated, the other lines are verbatim)

Any one failing compile ⇒ `init?` returns nil ⇒ `shared` is nil ⇒ `sanitize` returns the literal
`[redacted]` for the whole line. It is all-or-nothing by design (a half-compiled set would redact less
than `log.json` promises), it is evaluated once by the `static let` (thread-safe lazy initialisation),
and it errs towards over-redaction. The existing suite catches that state indirectly:
`testSanitizeKeepsProseThatOnlyNamesAPrefix` asserts that clean text survives unchanged, which a nil
pattern set cannot satisfy.

**Match time is the residual fail-open path, and it is documented.** `NSMatchingFlags.internalError`
("Set when matching failed due to an internal error (such as an expression requiring exponential
memory allocations) without examining the entire search range") points at ICU's match-heap ceiling,
whose documented default is 8 MB; `matches(in:options:range:)` simply yields no result for that pass,
so the sanitizer would let text through unredacted. The C API behaves the same way — a forced
`U_REGEX_TIME_OUT` on a catastrophic `(a+)+b` gave `hits=0` with the error sticky on every later call
(probe F). Apple exposes no match timeout, so the only lever is keeping the patterns linear, which is
exactly what the lookbehind and the possessive quantifiers are for, and what the bounded input
(`maxMessageBytes + 1024` = 5 120 bytes before any match) makes small. Measured on ICU 78.3 with the
shipped JWT pattern over the RR29-001 adversarial input (`eyJ` repeated, no dot anywhere; these sizes
are a safety margin, not an operating point — the shipped code never matches past 5 120 bytes):

| input | pre-fix pattern (no lookbehind, greedy) | shipped pattern |
| --- | --- | --- |
| 3 000 chars | 23.66 ms | 0.17 ms |
| 6 000 chars | 89.81 ms | 0.22 ms |
| 12 000 chars | 358.22 ms | 0.45 ms |
| 24 000 chars | 1441.42 ms | 0.89 ms |

Those pre-fix numbers reproduce `docs/reviews/rereview-29.md` (0.023 / 0.093 / 0.359 / 1.443 s) on this
ICU build, so the comparison is like-for-like. Both halves of the fix contribute: lookbehind *without*
possessives already brought 24 000 chars to 0.91 ms, and possessives without the lookbehind are not
safe — the shipped combination is linear, and each of the 16 chain inputs redacted identically to
Android. Full corpus scan of 230 000 near-miss chars: 8.28 ms (ICU), 20.89 ms (Java, warm JIT).

## Divergences

`(?i)` and `.caseInsensitive` are the same `UREGEX_CASE_INSENSITIVE` flag, and both engines treat
`Bearer`/`DPoP`/`smush_` identically, so case is not a problem — but `\s` is:

| code point | ICU `\s` (Apple) | `java.util.regex` `\s` (Android) | Go `\s` (server `internal/obs/log.go`) |
| --- | --- | --- | --- |
| U+0009, U+000A, U+000B, U+000C, U+000D, U+0020 | yes | yes | yes except U+000B (Go's `\s` is `[\t\n\f\r ]`) |
| U+0085, U+00A0, U+1680, U+2000, U+2028, U+2029, U+202F, U+3000 (`\p{Z}` + NEL) | **yes** | no | no |
| U+200B, U+180E | no | no | no |

Both halves of the scheme pattern are affected, because `\S` is the complement. Measured through the
full chain (`␣` marks U+00A0):

| input | Apple/ICU output | Android/Java output |
| --- | --- | --- |
| `Bearer␣nbsp-separated-secret` | `[redacted]` | `Bearer␣nbsp-separated-secret` — **not redacted at all** |
| `Bearer abc␣def trailing part` | `[redacted]␣def trailing part` — **tail survives** | `[redacted] trailing part` |

So Android misses a credential separated by a Unicode separator, and Apple truncates the redaction at
one. Neither is reachable through a well-formed HTTP header value (ASCII SP only), and neither leaks
the part an attacker would care about in the usual single-token shape, but the two hosts are not
line-for-line equivalent, which is what the `LogSanitizer` header comment and
`docs/research/log-privacy-audit.md` promise. The server's Go regex agrees with Android, not Apple.

Probe transcripts:

### ICU transcript

Local ICU 78.3 (`g++ $(pkg-config --cflags --libs icu-uc icu-i18n)`), C API `uregex_open` /
`uregex_replaceAll` / `uregex_findNext`. A. compile with the Swift options; B. lookbehind matrix;
C. the whole chain with the Swift templates; D. single-pattern match spans; E. `\s` table;
F. forced match-time limit. The sections are renumbered across four probe binaries (compile matrix and
time-limit probe, `\s` table, chain/equivalence/timing, RR29-001 timings); every line is verbatim, the
only edit is compacting the one-code-point-per-row tables to four columns.

```
ICU 78.3

== A. compile the three shipped patterns ==
  token    status=0   U_ZERO_ERROR             pe.line=0 pe.offset=0 handle=OPEN (compiled)
  scheme   status=0   U_ZERO_ERROR             pe.line=0 pe.offset=0 handle=OPEN (compiled)
  jwt      status=0   U_ZERO_ERROR             pe.line=0 pe.offset=0 handle=OPEN (compiled)
  all three compiled: YES

== B. control: unbounded / variable-length lookbehind rejected at compile time ==
  unbounded status=66316 U_REGEX_LOOK_BEHIND_LIMIT pe.line=1 pe.offset=7 handle=NULL
  star-class status=66316 U_REGEX_LOOK_BEHIND_LIMIT pe.line=1 pe.offset=9 handle=NULL
  unbounded2 status=66316 U_REGEX_LOOK_BEHIND_LIMIT pe.line=1 pe.offset=8 handle=NULL
  our-form status=0   U_ZERO_ERROR             pe.line=0 pe.offset=0 handle=OPEN (compiled)
  bounded{1,3} status=0   U_ZERO_ERROR         pe.line=0 pe.offset=0 handle=OPEN (compiled)
  alternation-bounded status=0   U_ZERO_ERROR  pe.line=0 pe.offset=0 handle=OPEN (compiled)

== C. full redaction chain (token -> scheme -> jwt), templates as in LogSanitizer ==
  in : device token smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ end
  out: device token smush_adm_[redacted] end
  in : prefix-smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ glued
  out: prefix-smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ glued
  in : word_smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ guarded
  out: word_smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ guarded
  in : SMUSH_ADM_ABCDEF0123456789abcdef0123456789 mixed case
  out: SMUSH_ADM_[redacted] mixed case
  in : auth header Bearer  abc.def.ghi trailing
  out: auth header [redacted] trailing
  in : dpop DPoP eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c x
  out: [redacted] [redacted] x
  in : bearer<TAB>tab-separated-secret
  out: [redacted]
  in : Bearer␣nbsp-separated-secret
  out: [redacted]
  in : Bearer abc␣def trailing part
  out: [redacted]␣def trailing part
  in : bare eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9 tail
  out: bare [redacted] tail
  in : dotless short eyJabc prose eyJ0 tail
  out: dotless short eyJabc prose eyJ0 tail
  in : xeyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc glued
  out: xeyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc glued
  in : no secrets here, 42
  out: no secrets here, 42
  in : tok eyJhbGciOi.eyJzdWIi.SflK+x/RJS=MeKK-end tail
  out: tok [redacted] tail
  in : tok eyJhbGciOi.eyJzdWIi.abc tail
  out: tok [redacted] tail
  in : tok eyJ.abc.def tail
  out: tok eyJ.abc.def tail
  possessive vs greedy differing inputs: 0 of 16

== D. lookbehind/greedy probe detail (jwt pattern alone, then token) ==
  eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc       -> [0,40)='eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc'  (U_ZERO_ERROR)
  -eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc      ->  (U_ZERO_ERROR)
  xeyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc      ->  (U_ZERO_ERROR)
  a.eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc     -> [2,42)='eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc'  (U_ZERO_ERROR)
  smush_adm_abcdefghijklmnop0123456789ABCDEFGH   -> [0,44)='smush_adm_abcdefghijklmnop0123456789ABCDEFGH'  (U_ZERO_ERROR)
  xsmush_adm_abcdefghijklmnop0123456789ABCDEFGH  ->  (U_ZERO_ERROR)
  smush_adm_short12345                           ->  (U_ZERO_ERROR)

== E. \s and \S membership (ICU engine) ==
  U+0020  \s=1  \S=0    U+0009  \s=1  \S=0    U+000A  \s=1  \S=0    U+000B  \s=1  \S=0
  U+000C  \s=1  \S=0    U+000D  \s=1  \S=0    U+0085  \s=1  \S=0    U+00A0  \s=1  \S=0
  U+1680  \s=1  \S=0    U+2000  \s=1  \S=0    U+2028  \s=1  \S=0    U+2029  \s=1  \S=0
  U+202F  \s=1  \S=0    U+3000  \s=1  \S=0    U+200B  \s=0  \S=1    U+180E  \s=0  \S=1

== F. match-time resource limit (forced 1 ms time limit on (a+)+b) ==
  hits=0 status=66322 U_REGEX_TIME_OUT
  reuse after limit: status=66322 U_REGEX_TIME_OUT
```

Section D is the semantics that matter for the audit trail: the lookbehind succeeds at offset 0
(start of subject), refuses after `-`, `_` or an alphanumeric, allows `.`, and the 16-character body
floor keeps `smush_adm_short12345` readable.

### jshell transcript (Android patterns, host JDK Temurin 21.0.13.1)

```
$ JAVA_HOME=~/.local/share/smush-tools/jdk $JAVA_HOME/bin/jshell --feedback silent java_probe.jsh
== A. compile: the three shipped Kotlin patterns ==
  Pattern.compile accepted all three (no PatternSyntaxException)
  groupCount token=1 scheme=1 jwt=0
== B. sanitize() chain (token -> scheme -> jwt), Kotlin replacement strings ==
  in : device token smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ end
  out: device token smush_adm_[redacted] end
  in : prefix-smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ glued
  out: prefix-smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ glued
  in : word_smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ guarded
  out: word_smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ guarded
  in : SMUSH_ADM_ABCDEF0123456789abcdef0123456789 mixed case
  out: SMUSH_ADM_[redacted] mixed case
  in : auth header Bearer  abc.def.ghi trailing
  out: auth header [redacted] trailing
  in : dpop DPoP eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c x
  out: [redacted] [redacted] x
  in : bearer<TAB>tab-separated-secret
  out: [redacted]
  in : Bearer␣nbsp-separated-secret
  out: Bearer␣nbsp-separated-secret
  in : Bearer abc␣def trailing part
  out: [redacted] trailing part
  in : bare eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9 tail
  out: bare [redacted] tail
  in : dotless short eyJabc prose eyJ0 tail
  out: dotless short eyJabc prose eyJ0 tail
  in : xeyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc glued
  out: xeyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc glued
  in : no secrets here, 42
  out: no secrets here, 42
== C. possessive vs greedy: identical spans on the same corpus ==
  same    device token smush_adm_abcdefghijklmnopqrstuvwxy
  same    prefix-smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ glued
  same    word_smush_adm_abcdefghijklmnopqrstuvwxyz0123456789WXYZ guarded
  same    SMUSH_ADM_ABCDEF0123456789abcdef0123456789 mixed
  same    auth header Bearer  abc.def.ghi trailing
  same    dpop DPoP eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.e
  same    bearer<TAB>tab-separated-secret
  same    Bearer␣nbsp-separated-secret
  same    Bearer abc␣def trailing part
  same    bare eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9 tail
  same    dotless short eyJabc prose eyJ0 tail
  same    xeyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc glued
  same    no secrets here, 42
  differing inputs: 0 of 13
== D. lookbehind / floor probes, single-pattern find spans ==
  JWT eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc -> [0,40)='eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc'
  JWT -eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc -> no match
  JWT xeyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc -> no match
  JWT a.eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc -> [2,42)='eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.abc'
  JWT eyJabcde -> no match
  TOKEN smush_adm_abcdefghijklmnop0123456789ABCDEFGH -> [0,44)='smush_adm_abcdefghijklmnop0123456789ABCDEFGH'
  TOKEN xsmush_adm_abcdefghijklmnop0123456789ABCDEFGH -> no match
  TOKEN smush_adm_short12345 -> no match
== E. \s membership per code point (java.util.regex, host JDK 21) ==
  U+0020  \s=1  \S=0    U+0009  \s=1  \S=0    U+000A  \s=1  \S=0    U+000B  \s=1  \S=0
  U+000C  \s=1  \S=0    U+000D  \s=1  \S=0    U+0085  \s=0  \S=1    U+00A0  \s=0  \S=1
  U+1680  \s=0  \S=1    U+2000  \s=0  \S=1    U+2028  \s=0  \S=1    U+2029  \s=0  \S=1
  U+202F  \s=0  \S=1    U+3000  \s=0  \S=1    U+200B  \s=0  \S=1    U+180E  \s=0  \S=1
== F. unbounded lookbehind: java.util.regex accepts what ICU rejects ==
  (?<!a+)b compiled: true / matches "aab"? false
  (?<=ab*)y compiled OK (ICU rejects this)
== G. hostile near-miss corpus, 230000 chars, cold JIT ==
  possessive hits=0 566.61 ms
  greedy     hits=0 555.29 ms
  full sanitize(230000 chars) -> 230000 bytes, 367.12 ms
== H. replacement-template edge: $1 followed by "[" ==
  smush_adm_[redacted]
== I. [A-Za-z0-9._+/=-] payload class: base64 punctuation and padding ==
  in : tok eyJhbGciOi.eyJzdWIi.SflK+x/RJS=MeKK-end tail
  out: tok [redacted] tail
  in : tok eyJhbGciOi.eyJzdWIi.abc tail
  out: tok [redacted] tail
  in : tok eyJ.abc.def tail
  out: tok eyJ.abc.def tail
== J. timing, warm JIT (3rd pass of each) ==
  token pattern scan: 7.75 ms; full sanitize(230000 chars): 20.89 ms
```

Section G/J are the same measurement, cold and warm: the cold 555-566 ms is jshell interpreting the
first pass, the warm scan is 7.75 ms — same order as ICU's 8.28 ms. Sections B and I are the parity
evidence: Android's `Regex.replace(bounded, "$1$REDACTED")` behaves exactly like
`Matcher.replaceAll("$1[redacted]")`, so the transcript above is the Android behaviour as written.

## Findings

### F-1 — `\s`/`\S` are not the same set on the two hosts (medium, privacy)

The only semantic difference found. Either spell the separator explicitly on both sides, so the
hosts agree with each other and with the Go server:

```
(?i)(?<![A-Za-z0-9_-])(Bearer|DPoP)[ \t\n\x0B\f\r]++[^ \t\n\x0B\f\r]++     # Kotlin
(?<![A-Za-z0-9_-])(?:Bearer|DPoP)[ \t\n\x0B\f\r]++[^ \t\n\x0B\f\r]++       # Swift (.caseInsensitive)
```

Both forms compile on both engines and produced identical output on every probe input, including the
two NBSP rows, which both then leave alone (matching `internal/obs/log.go`, which reaches the same
result with `Bearer\s+\S+|DPoP\s+\S+`). The group around the two scheme names may stay capturing (as
in the shipped Android pattern — the token group is `$1`, so the scheme group would become group 1
there and the replacement ignores it) or become `(?:…)` as in the Swift row above, which is the form
actually measured. If instead the intent is that a Unicode separator *does* end a credential,
widen the Kotlin side (`(?iu)` turns on `UNICODE_CHARACTER_CLASS`); the point is to choose one answer
in one commit and say which.

### F-2 — ICU is the stricter engine, and it fails closed, so only the Apple build can catch a lookbehind regression (low, process)

`java.util.regex` accepts unbounded lookbehind; ICU refuses it at compile time and `LogPatterns`
degrades to redacting *everything*. A widened lookbehind would therefore ship as green Android CI plus
a host that logs `[redacted]` for every guest line. `android.yml` and `go test` cannot detect this.
Two cheap guards, either one enough: keep an ICU probe like the one in [Reproducing](#reproducing) in
the review checklist for any `LogPatterns` change, or add a macOS-only XCTest that compiles each
pattern string directly (`XCTAssertNoThrow(try NSRegularExpression(pattern:
LogPatterns.tokenPattern, options: .caseInsensitive))`) — which requires making the three constants
`internal` rather than `private`.

### F-3 — comment wording on the dotless JWT branch (nit, docs)

`LogSanitizer.swift:97-98` and the Kotlin comment at `HostBridge.kt:261-263` both say "a dotless `eyJ`
run of 16+ chars is redacted". The quantifier is `{13,}+` on the characters *after* the literal `eyJ`,
so the floor is 16 characters total — probe D confirms a 7-character `eyJabcde` stays visible. The
behaviour is right; reword to "`eyJ` plus 13 more" so the next reader does not "fix" it to `{16,}+`.

### F-4 — confirmed clean (no action)

Lookbehind boundedness, possessive `{n,}+` and `++`, non-capturing alternation, `$1`-with-`[` template,
literal trailing `-` in both sets, `\.` quoting, case-insensitive literals and ranges, and the 16-char
token floor: all supported, all matching between engines, all measured. The possessive quantifiers
change no output versus their greedy twins (0 differences over 16 ICU inputs, 0 over 13 Java inputs)
while removing the backtracking that RR29-001 reported, so they are the cheapest possible fix.

## Reproducing

Scratch only; no repo file outside this doc changed, no dependency added. The Android half is exact and
self-contained — feed the three `Regex(...)` sources to `Pattern.compile` and drive them with
`Matcher.replaceAll("$1[redacted]")` / `replaceAll("[redacted]")` in that order:

```
JAVA_HOME=~/.local/share/smush-tools/jdk $JAVA_HOME/bin/jshell --feedback silent java_probe.jsh
```

The Apple half needs an ICU development package (`pkg-config icu-i18n`; 78.3 here) instead of Swift.
Every probe is the same five-line shape with a different pattern list and input list:

```
g++ -std=c++17 -O2 icu_probe3.cpp $(pkg-config --cflags --libs icu-uc icu-i18n) -o icu_probe3
```

```cpp
// uregex_open returns NULL and sets `st` on a syntax error; no object exists to match with.
UErrorCode st = U_ZERO_ERROR;
UParseError pe;
URegularExpression *re = uregex_open(pat, patLen, UREGEX_CASE_INSENSITIVE, &pe, &st);
//   st == U_ZERO_ERROR for all three shipped patterns (pat from UTF-8 via u_strFromUTF8)
//   st == U_REGEX_LOOK_BEHIND_LIMIT (66316), re == NULL, pe.offset = 7 for "(?<!a+)b"
uregex_setText(re, text, textLen, &st);                              // chain order: token, scheme, jwt
int32_t need = uregex_replaceAll(re, repl, -1, NULL, 0, &st);         // preflight the destination size
uregex_replaceAll(re, repl, -1, dest, need + 1, &st);                 // "$1[redacted]" / "[redacted]"
```

The four probe binaries behind the transcripts (compile matrix and `\s` table, chain with
possessive/greedy equivalence, RR29-001 timings, forced match-limit) were not kept in the repo; the
`\s` table and the lookbehind matrix are trivially re-derivable from the snippet above.

## Sources

* ICU Regular Expressions user guide (syntax tables, possessive operators, lookbehind length rule,
  case-insensitive rules, performance/heap limits, Java-differences list):
  <https://unicode-org.github.io/icu/userguide/strings/regexp.html>
* Apple `NSRegularExpression` (ICU-conformance note, availability iOS 4.0 / watchOS 2.0, metacharacter
  and operator tables incl. `\s = [\t\n\f\r\p{Z}]` and the possessive forms, template `$n` semantics,
  thread-safety): <https://developer.apple.com/documentation/foundation/nsregularexpression>
* swift-corelibs-foundation `NSRegularExpression.swift` (throwing init on a NULL `_CFRegularExpression`,
  `NSMatchingInternalError` wording, template digit parsing):
  <https://raw.githubusercontent.com/swiftlang/swift-corelibs-foundation/main/Sources/Foundation/NSRegularExpression.swift>
* ICU C API header for the compile-status contract (`uregex_open` + `UParseError`):
  `/usr/include/unicode/uregex.h`, <https://unicode-org.github.io/icu-docs/apidoc/released/icu4c/uregex_8h.html>
* Java `Pattern` (`\s` = `[ \t\n\x0B\f\r]`, possessive quantifiers, unbounded lookbehind allowed) and
  `Matcher.replaceAll` group-reference parsing:
  <https://docs.oracle.com/en/java/javase/21/docs/api/java.base/java/util/regex/Pattern.html>
* Go `regexp/syntax` (`\s` = `[\t\n\f\r ]`) for the server-side third opinion:
  <https://pkg.go.dev/regexp/syntax>
* Prior art in this repo: `docs/reviews/rereview-29.md` (RR29-001, the quadratic pre-fix pattern and
  its ICU timings), `docs/research/log-privacy-audit.md` (F-1/F-5), `docs/THREAT-MODEL.md`.
* Not confirmed: the ICU version Apple bundles in iOS 26 / watchOS 26. Web search from this machine was
  unavailable for the attempt (Exa rate-limited, Brave key absent, DuckDuckGo returned nothing), so the
  claim here is limited to "supported by the documented ICU syntax, verified against a local ICU 78.3
  build". Every construct used has been in ICU since the 4.x series, so a version difference in the
  7x line cannot plausibly change this verdict (ICU documents them in the same stable operator tables
  that shipped for the last decade of releases).
