# Doc link / file-reference audit

Audit date: 2026-12-04 · tree: `c7adae3` + working tree (`docs/STATUS.md` was dirty — another worker had it
open — so STATUS.md line numbers may drift by a few lines; each row also quotes the text).

## Scope and method

Files covered (43 markdown files):

- `README.md`, `AGENTS.md`
- `docs/**/*.md` excluding `docs/research/` and `docs/reviews/` (28 files: 16 top-level docs, plus
  `docs/adr/` (1), `docs/sdk/` (10), `docs/hardware/` (1))
- `examples/README.md` and `examples/*/README.md` (10 files)
- `skills/**/*.md` (`skills/smush-app-development/SKILL.md` + 2 files under `references/`)

Checks run per file, on prose and inline code only (fenced code blocks were parsed separately, see below):

1. **Relative markdown links** `[text](target)`, images `![…](target)`, `<path.md>` autolinks and `href="…"`:
   reference targets URL-decoded, `#fragment` split off, `:123` / `:12-30` line refs stripped, resolved
   file-relative first and then repo-root-relative.
2. **Heading anchors**: GitHub slug rules (lowercase, drop punctuation except `-`/`_`, spaces → `-`,
   **no collapsing of consecutive hyphens**, duplicate headings get `-1`, `-2`). Em-dash / `&` / parens
   removal is what produces the many `--` sequences in `RELEASE-CHECKLIST.md` anchors — those are correct.
3. **Backticked repo paths**: any inline-code token whose first path segment is a repo top-level entry
   (`docs/`, `internal/`, `packages/`, `scripts/`, `clients/`, `api/`, `examples/`, …) or that starts with
   `./`/`../`, checked for existence from the repo root and then from the file's own directory.
4. **Path fragments inside commands** in inline code (e.g. `flock … ./internal/backend/wasm/`,
   `node scripts/license-audit.mjs --sbom …`): same existence check on every whitespace-delimited word that
   looks like a repo path.
5. **Reference-style links** `[a][b]` with `[b]: target` definitions; missing definitions reported.
6. **Bare prose paths** (not backticked, not a link) matching `docs/…|internal/…|packages/…|…` — existence only.
7. Same check applied inside fenced code blocks, reported separately as *advisory* (those are usually
   commands, generated artifacts or project-relative paths, not doc links).

Tooling: throwaway Python script in `/tmp/doc_audit/audit2.py` (not added to the repo). The checker was
negative-tested against a synthetic tree with one broken link, one bad anchor and two bad backticked paths;
it reported all four, so the zero-broken-link result below is not a parsing gap.

Totals: 207 relative markdown links (123 of them with a `#fragment`) — **all resolve, all anchors match**;
825 backticked repo-path mentions resolve; 40 bare-prose repo paths resolve; 0 images,
0 HTML hrefs, 0 missing link definitions. Seven broken file references and four ambiguous path forms below.

## Broken file references (fix these)

| # | Location | Reference as written | Problem | Suggested fix |
|---|----------|----------------------|---------|---------------|
| 1 | `docs/ARCHITECTURE.md:84` ("Errors: return `*httpx.Problem` (see `internal/httpx/problem.go`)") | `internal/httpx/problem.go` | No such file; the package has exactly one file and `type Problem` is declared at `internal/httpx/httpx.go:38` | Change to `internal/httpx/httpx.go` |
| 2 | `docs/ARCHITECTURE.md:115` ("Route ownership (package → routes) is listed in `api/openapi.yaml`") | `api/openapi.yaml` | The committed spec is `api/openapi.json` | Change to `api/openapi.json` |
| 3 | `docs/ARCHITECTURE.md:61` (repo tree in a fenced block: `api/openapi.yaml    control/device HTTP API`) | `api/openapi.yaml` | Same wrong filename, inside the tree listing | Change to `api/openapi.json` |
| 4 | `docs/sdk/environments.md:103` ("Node-side control-plane client for the admin/device API (`api/openapi.yaml`)") | `api/openapi.yaml` | Same wrong filename | Change to `api/openapi.json` |
| 5 | `docs/THREAT-MODEL.md:15` (Pairing QR row: "`clients/apple/SmushCore/Sources/SmushCore/PairingQR.swift`, `afbadfb`") | `clients/apple/SmushCore/Sources/SmushCore/PairingQR.swift` | Missing the `Packages/` segment; the file is at `clients/apple/Packages/SmushCore/Sources/SmushCore/PairingQR.swift` | Insert `Packages/` after `clients/apple/` |
| 6 | `docs/STATUS.md:179` (AC-26 row: "`packages/testing/src/contracts/counter`, both counter examples") | `packages/testing/src/contracts/counter` | Directory does not exist; the contract is a single module | Write `packages/testing/src/contracts/counter.ts` |
| 7 | `docs/TEST-MATRIX.md:219` (ScheduledNotificationProcessDeathTest row, evidence column: "`Android emulator` → `ci-emulator-test.sh` → `scripts/ci-scheduled-notification-test.sh`") | `scripts/ci-scheduled-notification-test.sh` | There is no `scripts/` entry at repo root for this file; it lives at `clients/android/scripts/ci-scheduled-notification-test.sh` (the same cell correctly names it once, earlier) | Use the full repo path, or keep the clients/android-relative form but say so |

Items 1–6 are wrong paths (a reader or agent following them hits a dead end); item 7 is a path that only
resolves from a subdirectory and reads like a repo-root path.

## Ambiguous or low-severity references (worth a wording fix, not broken today)

| Location | Reference as written | Note | Suggested fix |
|----------|----------------------|------|---------------|
| `docs/AGENT-WORKFLOW.md:699` ("The `counter` scaffold's `fixtures/preview.json` is a test fixture") | `fixtures/preview.json` | Project-relative, not a repo path; the concrete file is `examples/counter/fixtures/preview.json` | Spell out `examples/counter/fixtures/preview.json` once, or write `<project>/fixtures/preview.json` |
| `examples/README.md:69` ("`fixtures/preview.json` holds the host answers the tests use") | `fixtures/preview.json` | Project-relative convention for app scaffolds; every `examples/*/fixtures/preview.json` exists (and `examples/a2ui/fixtures/agent-ui.json`) | Write `<project>/fixtures/preview.json` so it does not read as a repo path |
| `docs/AGENT-WORKFLOW.md:674` ("panics (`nil` context into `internal/build.bundle`, from `internal/cli/cmd_parity.go`)") | `internal/build.bundle` | Not a file path — Go package.func form for the Bundle func in `internal/build/bundle.go:88` | Name the package and the symbol separately (`` `internal/build` `` + `Bundle`) so it is not mistaken for a path |
| `docs/STATUS.md:75`, `docs/THREAT-MODEL.md:37,84,181` | `internal/ratelimit.SlidingLimiter` | Go package.Type reference, valid (`internal/ratelimit/ratelimit.go:14`); flagged only because it looks path-like | No change needed; optionally name the package and the type separately |

## Advisory (references inside fenced code blocks — not doc links)

All exist / are generated or scratch outputs, listed for completeness only:

- `docs/AGENT-WORKFLOW.md:205` — `fixtures/preview.json` in a `smush init` file listing (project-relative, correct).
- `docs/RELEASE-CHECKLIST.md:551` — `clients/android/app/build/outputs/apk/release/app-release-unsigned.apk`
  (Gradle output, gitignored).
- `docs/RELEASE-CHECKLIST.md:58,59,194`, `docs/TEST-MATRIX.md:128` — `dist/sbom.json`,
  `dist/license-audit.json`, `out/SHA256SUMS.txt` (CI build outputs, gitignored).
- `docs/CONFORMANCE.md:11,46,49,94` — `.work-conformance-preview/go.json` (gitignored scratch dir the doc
  tells you to regenerate; fine, but the artifact itself is not in the repo).
- `examples/*/README.md` (a2ui:96, backend-demo:33, counter:22, counter-react:20, hello:20, homelab:37,
  idea-inbox:42, launcher:20, research:47) — `fixtures/preview.json` / `fixtures/agent-ui.json` in
  project trees; all exist.

## Clean

- `README.md`, `AGENTS.md`, `docs/cli.md`, `docs/DECISIONS.md`, `docs/OPERATIONS.md`, `docs/PERFORMANCE.md`,
  `docs/THIRD-PARTY.md`, `docs/console-editor.md`, `docs/preview-relay.md`, `docs/PROVIDERS-LIVE-TEST.md`,
  `docs/adr/0008-oci-routing.md`, all of `docs/sdk/` except item 4, all `skills/**/*.md`: no broken relative
  link, no bad anchor, no bad backticked repo path.
- `docs/STATUS.md` (105 links), `docs/RELEASE-CHECKLIST.md` (31 links / 31 anchors) and
  `docs/TEST-MATRIX.md` (9 links / 9 anchors): every anchor matches a real heading, including the awkward
  double-hyphen slugs like
  `RELEASE-CHECKLIST.md#1-apple-code-signing--archive-hosted-macos-or-owner-mac--p-09-adr-0011`.
- No reference-style links with missing definitions; no links that only resolve from the repo root while
  written file-relative (or vice versa).

## Categories deliberately not reported as broken

Ellipsis/placeholder paths (`internal/api/...`, `internal/backend/wasm/...`,
`clients/android/core/.../CounterParityTest.kt`, `docs/reviews/rereview-NN.md`), Go module and import paths
(`github.com/fastschema/qjs`, `modernc.org/sqlite`, `github.com/google/uuid`), HTTP routes in backticks
(`/api/v1`, `/healthz`, `/auth/refresh`), git revisions (`origin/main`), ID groups (`M4-001..003/006/009`),
package names (`@smush/ui`), JS member expressions (`__smushHost.post/now`, `setTimeout/clearTimeout`,
`storage.get/set`) and app-project paths (`src/main.ts`, `tests/main.test.ts`, `vendor/smush-sdk`,
`DIR/data/smush.lock`). Out of scope by the brief: `docs/research/`, `docs/reviews/`, `examples/*/AGENTS.md`,
`clients/**/README.md`, `packages/*/README.md`, `protocol/**/README.md`, `internal/scaffold/templates/**`.

## Follow-ups

1. Apply items 1–6 in one docs-only commit (mechanical; no behaviour change).
2. Consider a cheap CI guard: the audit script is ~240 lines of dependency-free Python and could run as a
   docs step in `linux-core.yml` (it would have to be checked in, which this task forbade).
