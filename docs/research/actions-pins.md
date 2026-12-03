# GitHub Actions pinning and permissions audit

Goal item 4 (supply chain / T-02 policy). Audited date: the pins and `permissions:` blocks of every
file in `.github/workflows/` (5 workflows, 36 `uses:` statements, 8 distinct actions after the
de-duplication described below).

## Method

For every distinct `owner/repo@sha # comment`:

1. `gh api repos/<owner>/<repo>/releases/latest --jq .tag_name` → latest published release tag.
2. `gh api repos/<owner>/<repo>/git/ref/tags/<tag>` → tag object; annotated tags followed one hop with
   `gh api repos/<owner>/<repo>/git/tags/<sha>` to get the commit the tag points at.
3. Built a commit→tag map for the whole tag namespace
   (`gh api repos/<owner>/<repo>/git/refs/tags --paginate`, annotated tags resolved) to identify which
   release each pinned SHA actually is, and to check SHA ↔ comment agreement.
4. Checked triggers (`pull_request_target`), `secrets.*` usage, top-level and per-job `permissions:`.
5. Linted with `actionlint` v1.7.7 (`go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7`) — the
   binary is not on `PATH` in this environment; it was not added to `go.mod`/`go.sum` (verified clean).

Update policy applied: a pin was changed only when the SHA did not match its version comment, or when it
was **more than one major** behind the latest release. Same-major drift is recorded as a recommendation.

## Pin table

| Action | Workflows (uses) | Pin before | Comment | SHA is really | Latest | Latest commit | Verdict |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `actions/checkout` | android, apple-simulator, oci-integration (3) | `11d5960a326750d5838078e36cf38b85af677262` | `# v4` | `v4.4.0` | `v7.0.1` | `3d3c42e5aac5ba805825da76410c181273ba90b1` | 3 majors behind → **UPDATED** |
| `actions/checkout` | linux-core, security (8) | `3d3c42e5aac5ba805825da76410c181273ba90b1` | `# v7.0.1` | `v7.0.1` | `v7.0.1` | same | current |
| `actions/setup-go` | oci-integration (1) | `40f1582b2485089dde7abd97c1529aa768e1baff` | `# v5` | `v5.6.0` | `v7.1.0` | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | 2 majors behind → **UPDATED** |
| `actions/setup-go` | linux-core, security (4) | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | `# v7.1.0` | `v7.1.0` | `v7.1.0` | same | current |
| `actions/setup-java` | android (2) | `cf277c60eb25467037889841efdb72551f06f6c3` | `# v4` | `v4.9.1` | `v6.3.0` | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` | 2 majors behind → **UPDATED** |
| `actions/setup-node` | linux-core, security (4) | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | `# v7.2.0` | `v7.2.0` | `v7.2.0` | same | current |
| `actions/upload-artifact` | android, apple-simulator (3) | `ea165f8d65b6e75b540449e92b4886f43607fa02` | `# v4` | `v4.6.2` | `v7.0.2` | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | 3 majors behind → **UPDATED** |
| `actions/upload-artifact` | linux-core, security (5) | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | `# v7.0.2` | `v7.0.2` | `v7.0.2` | same | current |
| `actions/download-artifact` | linux-core (1) | `9000827ccba6bdab643e8b6fd33ac0654aef8333` | `# v8.0.2` | `v8.0.2` | `v8.0.2` | same | current |
| `pnpm/action-setup` | linux-core, security (4) | `73e46992e05b19abd31f2f3c20e0e7370d762115` | `# v6.1.1` | `v6.1.1` | `v6.1.1` | same | current |
| `reactivecircus/android-emulator-runner` | android (1) | `a421e43855164a8197daf9d8d40fe71c6996bb0d` | `# v2` (imprecise) | `v2.38.0` | `v2.38.0` | same | current → comment made exact `# v2.38.0` |

After the update, all 36 `uses:` statements resolve to a full 40-character commit SHA, every SHA is the
commit of a release tag, and every SHA matches the version in its trailing comment. No pin is more than
zero majors behind; no same-major drift remains either, because each updated pin went to the latest
release.

### Changes applied (pins only; no step, script, trigger or job changes)

- `.github/workflows/android.yml` — checkout `v4.4.0`→`v7.0.1`, setup-java `v4.9.1`→`v6.3.0`,
  upload-artifact `v4.6.2`→`v7.0.2` (both jobs), emulator-runner comment `# v2`→`# v2.38.0` (SHA unchanged).
- `.github/workflows/apple-simulator.yml` — checkout `v4.4.0`→`v7.0.1`, upload-artifact `v4.6.2`→`v7.0.2`.
- `.github/workflows/oci-integration.yml` — checkout `v4.4.0`→`v7.0.1`, setup-go `v5.6.0`→`v7.1.0`.
- `linux-core.yml` and `security.yml` needed no pin change.

Argument compatibility was checked by reading each action's current README inputs: `checkout` (defaults),
`setup-java` (`distribution`, `java-version`), `setup-go` (`go-version-file`, `cache`),
`upload-artifact` (`name`, `path`, `if-no-files-found`, `retention-days`) — all inputs used here still
exist in the target majors, so no step `with:` blocks had to be touched.

## Permissions

| Workflow | Triggers | Top-level `permissions:` | Job-level overrides | Notes |
| --- | --- | --- | --- | --- |
| `android.yml` | push(main, paths), workflow_dispatch | `contents: read` | none | Minimal; build/emulator jobs need no writes |
| `apple-simulator.yml` | push(main, paths), workflow_dispatch | `contents: read` | none | Minimal |
| `linux-core.yml` | push(main), pull_request, workflow_dispatch | `contents: read` | none | Minimal; artifact upload/download need no scopes |
| `oci-integration.yml` | push(main, paths), workflow_dispatch | `contents: read` | none | Minimal |
| `security.yml` | push(main), schedule (Mon 03:17 UTC), workflow_dispatch | `contents: read` | none | Minimal; no code-scanning/SARIF upload, so `security-events: write` is correctly absent |

- Every workflow declares top-level `permissions:`; none relies on the repository default, and no job
  needs more than `contents: read`, so the absence of per-job `permissions:` blocks is correct rather
  than a gap.
- `pull_request_target` is not used anywhere in `.github/`.
- `secrets.` does not appear anywhere in `.github/workflows/` — no signing keys, no tokens. The only
  credential-shaped material is the public gitleaks binary download with a pinned version plus a
  `sha256sum -c` verification.
- `workflow_dispatch` and the weekly cron are privileged paths in spirit, but both run with read-only
  permissions and unsigned binaries, so neither can exfiltrate a write token.

## Recommendations (no code change made)

1. **Add `.github/dependabot.yml`** with `package-ecosystem: github-actions`, `directory: /.github/workflows`,
   weekly, `open-pull-requests-limit: 5`. Dependabot opens PRs that keep the SHA and the `# vX.Y.Z`
   comment in sync, which is the only sustainable way to hold this policy — this audit found 4 stale
   majors accumulated in one file set.
2. **Normalize runner labels.** `android.yml` uses `runs-on: ubuntu-latest` while `linux-core.yml`,
   `security.yml` and `oci-integration.yml` pin `ubuntu-24.04`. `ubuntu-latest` is a mutable target and
   silently changes toolchain images underneath the pinned actions; pin it to an explicit Ubuntu label.
3. **Verify the XcodeGen download like gitleaks.** `apple-simulator.yml` curls
   `…/releases/download/2.49.0/xcodegen.zip` and unzips it without a checksum, unlike the gitleaks step
   which pins `GITLEAKS_SHA256` and runs `sha256sum -c`. Add an expected digest for the release asset.
4. **Consider `hardened-version` / `action-pinning` tooling or a CI check** that fails when a `uses:`
   line is not a 40-hex SHA with a version comment, so this audit is enforceable rather than periodic.
5. `security.yml`'s `pnpm audit` inline Node script triggers `shellcheck` SC2016 (info) because of the
   single-quoted JS — harmless (`$$` interpolation is not wanted there), but wrapping the script in a
   file under `scripts/` would silence it.

## Lint results

- `actionlint` v1.7.7: 2 findings, both pre-existing and outside this task's pin/permission scope:
  - `apple-simulator.yml:19` — `label "macos-26" is unknown` (actionlint's bundled label list predates
    the image; the runner exists in `actions/runner-images`, so this is a tool-dataset gap; a
    `.github/actionlint.yaml` with the custom label would silence it).
  - `security.yml:85` — `shellcheck SC2016` (info) on the inline audit script (see recommendation 5).
  - No findings about `permissions:`, job names, action inputs, or expressions; every action exists
    locally with the inputs used, which independently confirms the upgraded pins are drop-in.
- Workflow syntax: `actionlint` parsed all 5 files with no syntax error (PyYAML is not installed in this
  environment, so no separate loader check was run).
- Shape check for the pin policy, re-run after the update —
  `grep -rn 'uses:' .github/workflows/*.yml | grep -vP 'uses: \S+/[^@]+@[0-9a-f]{40} # v[0-9]+\.[0-9]+\.[0-9]+$'`
  returns nothing (36/36 statements are `owner/repo@40-hex # vX.Y.Z` with no extra trailing text).
