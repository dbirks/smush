# CI workflow audit: pinning, permissions, signing secrets — 2026-12-04

Audit only. **Nothing under `.github/` was modified.** Only this file was created
(`git status --porcelain` after the audit shows exactly: `M docs/STATUS.md`,
`?? docs/reviews/rereview-18.md`, `?? docs/research/workflow-perms-2026-12-04.md`; the first two
predate this worker).

Scope: every `.github/workflows/*.yml` — 5 files, 14 jobs, 61 `uses:` lines, 63 `run:` steps.
Criteria (goal statement): top-level/job-level permissions minimal; no `secrets.` use; no
`pull_request_target`/`workflow_run`; `persist-credentials` disabled on checkout; no untrusted-input
interpolation in `run:`; every `uses:` pinned to a full 40-hex SHA; `concurrency` set.

Method: read every line of all five files (including every `run:` block), plus
`node scripts/check-workflows.mjs` (the repo's own P-18 policy gate), plus live GitHub API tag
resolution (`api.github.com/repos/<owner>/<repo>/git/ref/tags/<tag>`, annotated tags dereferenced via
`/git/tags/<object-sha>`) to confirm each pinned SHA *is* the commit its trailing version comment
names. No `run:`-block finding is inferred from greps alone.

## Verdict

Actions are pinned and honest, permissions are minimal, and **no signing secret (or any secret at all)
is referenced anywhere** — so the goal criterion holds today, with no workflow currently able to sign
or publish. Two of the seven criteria are not met repo-wide: `concurrency` is missing in 3 of 5 files,
and one third-party binary (XcodeGen) is downloaded with no digest check. The existing policy gate
covers neither gap, so both can drift silently.

| File | Jobs | Triggers | Top `permissions` | Job perms | `secrets.` | Dangerous trigger | checkout `persist-credentials` | `${{ }}` in `run:` | all `uses:` 40-hex | `concurrency` |
|---|---|---|---|---|---|---|---|---|---|---|
| `android.yml` | `build`, `emulator` | `push` (main, path-filtered), `workflow_dispatch` | `contents: read` (7-8) | none | 0 | none | 2/2 `false` (15, 84) | 0 | 14/14 ✅ | ❌ **missing** |
| `apple-simulator.yml` | `apple-simulators` | `push` (main, path-filtered), `workflow_dispatch` | `contents: read` (18-19) | none | 0 | none | 1/1 `false` (30) | 0 | 5/5 ✅ | ❌ **missing** |
| `linux-core.yml` | `verify`, `standalone-scaffold`, `e2e-preview`, `web-assets`, `build-binaries`, `agent-workflow` | `push` (main), `pull_request`, `workflow_dispatch` | `contents: read` (15-16) | none | 0 | none (plain `pull_request` only) | 6/6 `false` (35, 161, 207, 268, 305, 361) | 0 | 28/28 ✅ | ✅ (18-20) |
| `oci-integration.yml` | `oci` | `push` (main, path-filtered), `workflow_dispatch` | `contents: read` (10-11) | none | 0 | none | 1/1 `false` (18) | 0 | 2/2 ✅ | ❌ **missing** |
| `security.yml` | `gitleaks`, `govulncheck`, `js-advisories`, `license-and-sbom` | `push` (main), `schedule` (Mon 03:17), `workflow_dispatch` | `contents: read` (13-14) | none | 0 | none | 4/4 `false` (37, 63, 78, 120) | 0 | 12/12 ✅ | ✅ (16-18) |

No job-level `permissions:` block exists in any file, which is the safe direction: every job inherits
the top-level `contents: read` and nothing else (no `packages`, `actions: write`, `id-token`,
`security-events: write`, `deployments: write`, `pull-requests: write`). No `environment:` block, no
docker `container:`/`services:`, no `--privileged`, no artifact upload of credentials, no
`actions/cache` restore-keys pointing at fork PRs.

### Pin verification (live API, 2026-12-04)

All nine distinct actions are pinned to full lowercase 40-hex commit SHAs, byte-identical across every
occurrence, each with a matching version comment; every pinned SHA equals the commit its comment tag
resolves to (annotated tags peeled through the tag object):

| Action | Pinned SHA | Version comment | Tag → commit |
|---|---|---|---|
| `actions/checkout` | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | lightweight tag, direct match ✅ |
| `actions/download-artifact` | `9000827ccba6bdab643e8b6fd33ac0654aef8333` | v8.0.2 | lightweight tag ✅ |
| `actions/setup-go` | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | lightweight tag ✅ |
| `actions/setup-java` | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` | v6.3.0 | lightweight tag ✅ |
| `actions/setup-node` | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | lightweight tag ✅ |
| `actions/upload-artifact` | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | lightweight tag ✅ |
| `gradle/actions/setup-gradle` | `8da46b539cd8fe6ab27ca75128919a18d757604c` | v6.4.1 | annotated `7296c77…` → peel `8da46b5…` ✅ |
| `pnpm/action-setup` | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | annotated `9bbca1e…` → peel `73e4699…` ✅ |
| `reactivecircus/android-emulator-runner` | `a421e43855164a8197daf9d8d40fe71c6996bb0d` | v2.38.0 | annotated `c9c93e6…` → peel `a421e43…` ✅ |

This independently re-confirms `docs/research/action-pins-2026-12-04.md` (same-day pin-*currency*
audit) on the pin↔tag equivalence, and adds the permissions/triggers/concurrency/interpolation axis
that doc does not cover. Version *currency* (are these the newest releases?) is out of scope here; the
same-day doc says all nine are current.

### Non-action third-party code executed by CI (same trust question, different mechanism)

| Fetched by | Pin | Digest verified |
|---|---|---|
| `scripts/fetch-quickjs.sh` (all 5 workflows' native/Go jobs) | tag + archive sha256 in `engines/quickjs/VERSION` | ✅ archive sha256 **and** committed per-file manifest `engines/quickjs/files.sha256` (RR14-002) — cache hit requires both |
| gitleaks, `security.yml:39-48` | `GITLEAKS_VERSION: v8.30.1` (job env, line 31) | ✅ `sha256sum -c -` (line 46) against committed `GITLEAKS_SHA256` (line 32) before execution |
| XcodeGen 2.49.0, `apple-simulator.yml:43-57` | version only, inside the download URL | ❌ **no digest** → WF-04 |
| govulncheck, `security.yml:69` | `@v1.10.0` | ⚠️ Go checksum DB, not a repo-pinned hash → WF-09 |
| Android SDK packages, `android.yml:24-25`, `95-96` | exact package versions (`platforms;android-37.1`, `build-tools;37.0.0`, `ndk;30.0.16248370`, `cmake;4.1.2`) | ⚠️ vendor-signed, no digests; the `cmdline-tools/latest` launcher path is itself a moving target |
| Playwright browsers, `linux-core.yml:57`, `246`, `379` | browser version comes from the locked `playwright` dependency | ✅ locked |
| QuickJS source for licence/SBOM, `security.yml:127` | via `scripts/fetch-quickjs.sh` | ✅ as above |

### Untrusted-input interpolation — clean, and the reason is stronger than "no `pull_request_target`"

Zero `secrets.` references, zero `github.event.*` references and zero `${{ inputs.* }}` in all five
files (no `workflow_dispatch.inputs:` are declared either). All 15 expression usages sit in `with:`,
`name:`, `env:` (step-level) or `concurrency.group:`, never inside a `run:` script:

- `android.yml:30`, `android.yml:101` — `cache-read-only: ${{ github.ref != 'refs/heads/main' }}` (comparison result in `with:`).
- `apple-simulator.yml:232-233`, `252`, `279` — `TEST_RUNNER_SMUSH_{TLS,TESTSERVER}_DESCRIPTOR: ${{ env.SMUSH_* }}`; those `env.` values were written by the workflow's own steps into `$GITHUB_ENV` from `$RUNNER_TEMP` paths (lines 126-128, 208-209), never from event JSON.
- `linux-core.yml:19` (concurrency group), `144`, `255`, `388` (`github.run_attempt` in artifact names), `284`, `344` (`matrix.*` from a static matrix), `317-318` (`GOOS`/`GOARCH` via step `env:`, consumed as quoted `"$GOOS"` — not interpolated).
- `security.yml:17` (concurrency group).

So `linux-core`'s `pull_request` trigger (line 12) is exposed to fork code only through the checkout
itself (`make verify`, `pnpm install`, Playwright) — the standard, accepted shape: fork code runs, but
with `contents: read`, no secret material, and `persist-credentials: false`, an RCE in a PR job yields
no write path and no credential. The runner-injected `GITHUB_TOKEN` is capped by the `permissions:`
block to `contents: read`.

## Findings

### WF-01 · medium · `concurrency` missing — `android.yml`
`android.yml` has no `concurrency:` key. Each push to `main` matching the path filter (line 5) starts
`build` **and** `emulator`, and the emulator job needs `/dev/kvm`; nothing cancels a superseded run, so
N pushes to main queue N×2 heavyweight jobs (KVM contention is a known source of instrumented-test
timeouts on shared runners).

Fix — insert between lines 8 and 9:

```yaml
concurrency:
  group: android-${{ github.workflow }}-${{ github.ref }}
  cancel-in-progress: true
```

### WF-02 · medium · `concurrency` missing — `apple-simulator.yml`
No `concurrency:` key; the single `apple-simulators` job runs on `runs-on: macos-26` (line 23), the
most expensive runner class in the repo, with a 75-minute ceiling (line 25). Concurrent main pushes
stack macOS jobs, and macOS minutes are the binding cost/queue limit.

Fix — insert between lines 19 and 20:

```yaml
concurrency:
  group: apple-simulator-${{ github.workflow }}-${{ github.ref }}
  cancel-in-progress: false
```

`false` deliberately: this job's value is the `xcresult`/screenshot evidence it uploads
(lines 606-624), and cancelling a superseded main run can destroy evidence for a run that turned red.
Set `true` only if macOS queue latency becomes the bigger problem.

### WF-03 · low · `concurrency` missing — `oci-integration.yml`
No `concurrency:` key. Cheap job, but it drives rootless Podman and `go test -tags oci` against a
shared container store; parallel runs of the same ref add no information.

Fix — insert between lines 11 and 12:

```yaml
concurrency:
  group: oci-integration-${{ github.workflow }}-${{ github.ref }}
  cancel-in-progress: true
```

### WF-04 · medium · pinned *version* without a digest: XcodeGen — `apple-simulator.yml:43-57`
Lines 46-47 fetch `…/XcodeGen/releases/download/2.49.0/xcodegen.zip` over HTTPS and lines 48-56
unpack it into `$HOME/.local/xcodegen`, prepend it to `GITHUB_PATH` and execute it (line 57). HTTPS +
"version in the URL" is not an integrity check: the asset is a mutable release artefact, and the
downloaded code then generates the Xcode project every later step builds (line 61). Compare the two
patterns already in this repo that *do* verify — `security.yml:46` (`sha256sum -c -`) and
`scripts/fetch-quickjs.sh:52-61`.

Fix — mirror the gitleaks pattern (commit the expected digest next to the version, e.g.
`clients/apple/scripts/XCODEGEN.lock`, then in `run:`):

```bash
XCODEGEN_SHA256="$(sed -n 's/^sha256 //p' clients/apple/scripts/XCODEGEN.lock)"
printf '%s  %s\n' "$XCODEGEN_SHA256" "$tmp/xcodegen.zip" | shasum -a 256 -c -
```

(Optionally switch to `gh release download 2.49.0 -R yonaskolb/XcodeGen -p xcodegen.zip --digest=sha256`,
which is the same assurance with fewer moving parts.) Do **not** install via `brew`/cask — that would
replace a version pin with a moving package.

### WF-05 · medium · the policy gate does not check two of the seven audited criteria
`node scripts/check-workflows.mjs` (wired into `make verify` at `scripts/verify.sh:136`) enforces: SHA
pinning of every `uses:`, presence of a top-level `permissions:` block with no `write` grant
(`WRITE_ALLOWLIST` is empty), no publish/push `run:` step, no publishing action, and that
`secrets.GITHUB_TOKEN` is the only secret referenced. `node scripts/check-workflows.test.mjs` passes
(20 tests, 0 failures). It does **not** enforce, and would stay silent about:

1. `concurrency` (the exact gap WF-01..03 slipped through),
2. `persist-credentials: false` on `actions/checkout`,
3. `pull_request_target` / `workflow_run` / `issue_comment` triggers,
4. any `${{ }}` interpolation inside `run:` blocks,
5. job-level `permissions:` overriding a narrow top-level grant,
6. missing `timeout-minutes`.

Fix: extend the checker with these six rules (it already has a hand-rolled block-YAML parser at
`parseWorkflow()`, so no new dependency is needed) and add a fixture per rule to
`scripts/check-workflows.test.mjs`. Add the new rules only after WF-01..04 are fixed, otherwise
`make verify` goes red for every worker. This turns "audited once a quarter" into "cannot regress".

### WF-06 · low · `eval` of tool output — `apple-simulator.yml:185-196`
`eval "$(python3 - "$tls_dir/descriptor.json" "$pin_a" "$pin_b" <<'PY' … )"` evaluates
`PORT_A=…` / `PORT_B=…` printed from JSON read off disk (lines 193-194). Today the file is written
seconds earlier by the repo's own `scripts/livetls` binary into `$RUNNER_TEMP`, and both pins are
asserted (lines 190-192), so there is no attacker-reachable path — but the shape is one trust
assumption away from code execution, and `PORT_A`/`PORT_B` are used unquoted-adjacent in `curl` URLs
(lines 198-201).

Fix: skip `eval`; validate and assign explicitly:

```bash
read -r port_a port_b < <(python3 - "$tls_dir/descriptor.json" "$pin_a" "$pin_b" <<'PY'
… print(desc["portA"], desc["portB"])
PY
)
case "$port_a$port_b" in ''|*[!0-9]*) echo "descriptor ports not numeric" >&2; exit 1;; esac
PORT_A="$port_a"; PORT_B="$port_b"
```

### WF-07 · low · movable runner labels — `android.yml:11`, `android.yml:80`
Both jobs use `runs-on: ubuntu-latest`; every other Linux job in the repo pins
`runs-on: ubuntu-24.04` (11 occurrences) precisely because a moving image can change the toolchain
under a pinned CI — `linux-core.yml:27-29` documents that reasoning for the deliberate 24.04 hold.
Android is the workflow most sensitive to image churn (KVM availability, preinstalled SDK).

Fix: change both to `ubuntu-24.04`, or add a separate line explaining why Android tracks the rolling
label.

### WF-08 · low · no `timeout-minutes` — `android.yml` (both jobs), `oci-integration.yml`
`android.yml` and `oci-integration.yml` have no `timeout-minutes` anywhere, so a hung Gradle daemon or
a wedged Podman test holds a runner for GitHub's 6-hour default. `apple-simulator.yml` (line 25),
`linux-core.yml` (6 jobs) and `security.yml` (4 jobs) all bound their jobs.

Fix: `timeout-minutes: 60` after `android.yml:11` and `android.yml:80` (emulator runs are ~2× the
observed wall time, so leave headroom) and `timeout-minutes: 20` after `oci-integration.yml:14`.

### WF-09 · low · unpinned tool resolution: `go run …@v1.10.0` — `security.yml:69`
`go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...` runs an out-of-module tool resolved by version,
verified by the public checksum DB but with no digest committed in this repo (in `go run pkg@ver` mode
the module is not covered by `go.mod`/`go.sum`). Acceptable for a read-only scanner; flagged for
completeness because it is the one executed tool whose bytes are not pinned by this repository.

Fix (optional, cheap): `go install golang.org/x/vuln/cmd/govulncheck@v1.10.0` with
`GOFLAGS=-mod=mod` unchanged is no better; the real fix is a `tools` module with a committed `go.sum`
entry, or reuse the sha256-pinned-binary pattern from `security.yml:36-46`.

### WF-10 · info · `sudo` usage — `android.yml:89-93`, `apple-simulator.yml:33-35`
`android.yml` writes a udev rule setting `MODE="0666"` on `/dev/kvm` (line 91). `apple-simulator.yml`
runs `sudo xcode-select -s /Applications/Xcode_26.6.app` (line 34). Both are the documented, essentially
unavoidable patterns for GitHub-hosted emulator/Xcode CI, on single-use ephemeral runners, and neither
is reachable by untrusted input (fixed string literals, no interpolation). Two notes:
(a) world-writable `/dev/kvm` is a guest-escape surface while the job runs, so it must never be
combined with a fork-triggered event — today `android.yml` fires only on `main` push/dispatch, which is
the right pairing, and adding a `pull_request` trigger here deserves a security re-read; (b) line 34
fails the job outright if the image drops that exact folder, instead of emitting the explicit
`BLOCKED:`/manual-workflow status T-02 demands — `apple-simulator.yml:97` and `:102` already do that for
missing simulator runtimes, so a missing runtime should get the same treatment
(`if [ ! -d /Applications/Xcode_26.6.app ]; then echo 'BLOCKED: pinned Xcode absent' …`). Related doc
drift: `docs/research/macos-runner-xcode-2026-12.md` §3 and the 2026-12-04 follow-up describe a split
`_schedule` mirror job plus `needs: [setup, _schedule]` + `if: needs._schedule.outputs.XCODE_MAJOR ==
'26.6'` guards; no `_schedule` job or `needs:`/`if:` guard exists in the committed workflow — the fix
was described, not landed.

### WF-11 · info · the referenced release/signing workflow does not exist yet
`security.yml:2-4` states "no signing keys here (T-02 release workflow is the only place keys may
exist, and never for pull-request source)", but there is no `release.yml` (or any
`create-release`/`gh release`/`cosign`/`notary` step) in `.github/workflows/` at all, and
`SMUSH_IMPLEMENTATION_SPEC.md:569` (`T-02`) lists one. The audit statement "no signing secrets are
used" is therefore true partly because no workflow *can* sign — which matches P-18 ("do not publish …
without separate authorization", `docs/STATUS.md:67`). When that workflow lands it must be
`workflow_dispatch`/tag-triggered only, wrapped in a protected `environment:`, with
`persist-credentials: false`, keys behind environment-scoped secrets, and — the invariant this audit
exists to protect — it must not build PR/fork source, so its trigger set must exclude
`pull_request_target` and `workflow_run`. Also fix the stale item list: `docs/STATUS.md:186` still
tracks "P-18 CI workflow lint rejecting unapproved external publish/push steps" as open while
`scripts/check-workflows.mjs` implements exactly that (owner of `docs/STATUS.md` should close it — not
this worker's file).

### WF-12 · info · artifact readability
Uploads are plain `actions/upload-artifact` with `contents: read`-level access: SBOM + licence audit
(90-day retention, `security.yml:149-157`), Playwright screenshots (`.work-e2e-preview/`,
`linux-core.yml:253-260`), Android/Apple test reports, conformance JSON. No credentials or personal
data are in them (tests use synthetic data; gitleaks is the gate on committed history), so retention is
informational: they disclose internal URLs, fixture names and version inventory to anyone who can read
the repo. Keep it that way — never add a run's `$GITHUB_ENV`/`GITHUB_STEP_SUMMARY` dump or a raw
`.smush` data dir to an upload path.

### WF-13 · info · gitleaks allowlist is narrow (verified, not assumed)
`.gitleaks.toml` extends the default rule set (`useDefault = true`) and adds path-anchored allowlists
for labelled test fixtures only (the golden release signing seed, `protocol/fixtures/releases/test-signing-key.txt`;
DPoP golden proofs with `targetRules: ["jwt"]`), each carrying a "Review by 2027-06-01" date. Because the
scan runs `fetch-depth: 0` (`security.yml:36`) over full history with `--redact`, the allowlist cannot be
used to hide a *new* secret type at those paths. No finding; this is the reason WF-11's "no signing
secret is present" claim is credible rather than merely uncontradicted.

## Checks run

- `node scripts/check-workflows.mjs` → `check-workflows: ok`, exit 0.
- `node scripts/check-workflows.test.mjs` → 20 tests, `fail 0`, exit 0.
- `grep -c 'secrets\.' *.yml` → `0` for every file; `grep -n 'github.event\|inputs\.' *.yml` → no matches.
- `grep -n 'permissions' *.yml` → exactly 5 hits, all at column 0 (plus one prose comment); no
  job-level or step-level `permissions:` block anywhere.
- `grep -n -A4 'actions/checkout' *.yml` → 14 checkouts, 14 `persist-credentials: false`.
- `grep -o 'uses: …@…' | sha length check` → 61/61 exactly 40 lowercase hex; no tag/branch/`./`/`docker://` form.
- Live tag resolution for all 9 actions (table above) → all match, 3 annotated tags peeled correctly.
- Read-only guarantee: `git status --porcelain` before and after; `git diff -- .github` empty.

## Not verified

Nothing here was executed as a CI run: no workflow was triggered, so all statements are static-analysis
results plus live API facts about action tags. No GitHub *organisation* setting was inspected (branch
protection, required checks, default workflow permissions, "fork PRs must require approval", OIDC
federated-credential availability) — those live outside the repo and can only weaken, never strengthen,
what is written here; repo settings should be audited separately since a permissive org default cannot
make these workflows worse but a `contents: write` org default would make the missing
`permissions:`-less blocks matter (there are none). Whether `linux-core.yml`'s `pull_request` job runs on
the merge ref or the head ref depends on that org/repo setting; either way it stays inside the trust
boundary described above.
