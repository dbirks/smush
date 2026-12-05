# Pinned GitHub Actions: currency and permission audit (2026-12-05)

Read-only research. No workflow file was modified. Evidence: `gh api` (account `dbirks`,
scopes `repo`, `read:org`, `gist`) plus three `web_search` queries. Nothing here was
observed on hardware/simulators; nothing in CI was re-run.

Method, for reproducibility:

- Inventory: `grep -rn 'uses:' .github/workflows/*.yml` (8 workflow files; the only other
  action under `.github/` is the local composite `.github/actions/apple-setup/action.yml`).
- Currency: `gh api repos/<owner>/<repo>/releases/latest --jq .tag_name`, then
  `gh api repos/<owner>/<repo>/git/refs/tags/<tag> --jq .object` to get the tag object, and
  for **annotated** tags one more hop `gh api repos/<owner>/<repo>/git/tags/<tagObjSha>` to
  peel it to the commit. `uses: owner/repo@<sha>` must be a *commit* SHA, so the peeled
  commit is the value to compare — not the tag object SHA (see the note under the table).
- Advisories: `gh api repos/<owner>/<repo>/security-advisories` per repo, plus
  `gh api "advisories?ecosystem=actions&affects=<action>"` (ecosystem value is `actions`,
  not `github_actions`; `moderate` is invalid — use `medium`).
- Permissions/triggers: `grep -n -A6 '^permissions:'`, a `grep` for
  `pull_request_target|secrets\.|persist-credentials`, and a Python pass pairing every
  `actions/checkout` step with its `persist-credentials` input.

## 1 + 2. Inventory and currency

Every one of the 9 distinct external actions is pinned to the commit of the **current
latest stable release**. Zero pins are behind; no bump is required today.

| Action (uses) | Pinned version comment | Pinned SHA | Latest stable tag | Commit behind that tag | Behind? | Advisory |
|---|---|---|---|---|---|---|
| `actions/checkout` (20×) | v7.0.1 | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | `3d3c42e5aac5ba805825da76410c181273ba90b1` (lightweight tag) | no | none |
| `actions/setup-go` (13×) | v7.1.0 | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` (lightweight) | no | none |
| `actions/setup-java` (2×) | v6.3.0 | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` | v6.3.0 | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` (lightweight) | no | none |
| `actions/setup-node` (11×) | v7.2.0 | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` (lightweight) | no | none |
| `actions/upload-artifact` (20×) | v7.0.2 | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` (lightweight) | no | none |
| `actions/download-artifact` (3×) | v8.0.2 | `9000827ccba6bdab643e8b6fd33ac0654aef8333` | v8.0.2 | `9000827ccba6bdab643e8b6fd33ac0654aef8333` (lightweight) | no | none (see note on the 2024 advisory below) |
| `gradle/actions/setup-gradle` (2×) | v6.4.1 | `8da46b539cd8fe6ab27ca75128919a18d757604c` | v6.4.1 | tag obj `7296c772c13d12d9871528814b51fb2143c138ef` → commit `8da46b539cd8fe6ab27ca75128919a18d757604c` (**annotated**) | no | **GHSA-chpw-2mqm-95cc** (high, 2026-10-28) — affects `<= 6.4.0`, patched in **6.4.1** = our pin; see below |
| `pnpm/action-setup` (7×) | v6.1.1 | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | tag obj `9bbca1e9dc2902adb87e8780fe5c98796985a62d` → commit `73e46992e05b19abd31f2f3c20e0e7370d762115` (**annotated**) | no | none |
| `reactivecircus/android-emulator-runner` (1×) | v2.38.0 | `a421e43855164a8197daf9d8d40fe71c6996bb0d` | v2.38.0 | tag obj `c9c93e6ba9c4194322e114c40970d5983d9a07cc` → commit `a421e43855164a8197daf9d8d40fe71c6996bb0d` (**annotated**) | no | none (OpenSSF Scorecard is weak — 3.3/10, no immutable releases — but no published vulnerability) |
| `./.github/actions/apple-setup` (4×) | n/a (in-repo composite) | path, moves with the checkout | n/a | n/a | n/a | n/a |

Per-file occurrence counts: checkout 20 (android 2, apple-core-macos 1, apple-simulator 4,
linux-core 6, oci-integration 1, preview-engine-build 1, qjs-wasm-build 1, security 4);
setup-go 13; setup-node 11; upload-artifact 20 (android 4, apple-core-macos 1,
apple-simulator 5, linux-core 6, preview-engine-build 1, qjs-wasm-build 1, security 2);
download-artifact 3 (apple-simulator 2, linux-core 1); pnpm/action-setup 7 (linux-core 5,
security 2); setup-java 2 + setup-gradle 2 + emulator-runner 1 (android only).
Total external `uses:` = 79.

Annotated-tag note: for `gradle/actions`, `pnpm/action-setup` and
`reactivecircus/android-emulator-runner` the tag object SHA differs from the commit the tag
points at. Copying the tag object SHA (e.g. from `git ls-remote` without `--tags -p`, or
from `gh api .../git/ref/tags/<tag>`) produces a pin GitHub rejects, so a future bump script
must dereference annotated tags. Our three annotated-tag pins are already the peeled
commits.

Advisory detail worth recording (gradle/actions):

- GHSA-chpw-2mqm-95cc, high, published 2026-10-28, no CVE assigned. In
  `dependency-submission` **download-and-submit** mode the dependency-graph artifact was
  used to build the authenticated Dependency Submission API request without validation, so a
  fork PR could supply a crafted artifact and steal the `workflow_run` job's `GITHUB_TOKEN`
  (documented setup grants it `contents: write`). Affected: `gradle/actions/dependency-submission`
  and `gradle/actions/setup-gradle` 3.0.0–6.4.0, and `gradle/gradle-build-action` ≥ 2.6.0.
  Patched in 6.4.1.
- Not applicable to us on three independent grounds: we pin the patched 6.4.1; we never use
  the `dependency-submission` action or `download-and-submit` (only
  `gradle/actions/setup-gradle` with `cache-read-only`, `android.yml:37` and `:110`); and
  `setup-gradle`'s `dependency-graph` input defaults to `disabled` (verified in
  `setup-gradle/action.yml` at our pinned commit), so no snapshot is submitted at all.
  Because top-level `permissions: contents: read` applies, a submission attempt would fail
  anyway.
- The 2024 `download-artifact` findings are not ours: GHSA-cxww-7g56-2vh6 covers the
  `@actions/download-artifact` **npm library**, GHSA-5xr6-xhww-33m4 covers the community
  `action-download-artifact`. Our pin is `actions/download-artifact` v8.0.2, and no advisory
  is published against it or any other `actions/*` repo we use (`gh api
  "advisories?ecosystem=actions&affects=actions/<name>"` returned empty for all six).

No pin in this repo has a version-less or branch-ref form (`@v4`, `@main`): every external
`uses:` carries a 40-hex SHA plus a `# vX.Y.Z` comment, which is the pattern WF-04 in
`docs/ARCHITECTURE.md` requires.

## 3. Permissions / trigger audit

All 8 workflows are already minimal. Nothing to flag.

| Workflow | Top-level `permissions` | Job-level `permissions` | Triggers | `pull_request_target` | `secrets.` in any step | checkout with `persist-credentials: false` |
|---|---|---|---|---|---|---|
| `android.yml` | `contents: read` | none (inherit) | `push:main` (paths), `workflow_dispatch` | no | no | 2 / 2 |
| `apple-core-macos.yml` | `contents: read` | none | `pull_request` (paths), `workflow_dispatch` | no | no | 1 / 1 |
| `apple-simulator.yml` | `contents: read` | none | `push:main` (paths), `workflow_dispatch` | no | no | 4 / 4 |
| `linux-core.yml` | `contents: read` | none | `push:main`, `pull_request`, `workflow_dispatch` | no | no | 6 / 6 |
| `oci-integration.yml` | `contents: read` | none | `push:main` (paths), `workflow_dispatch` | no | no | 1 / 1 |
| `preview-engine-build.yml` | `contents: read` | none | `workflow_dispatch` only | no | no | 1 / 1 |
| `qjs-wasm-build.yml` | `contents: read` | none | `workflow_dispatch` only | no | no | 1 / 1 |
| `security.yml` | `contents: read` | none | `push:main`, `schedule`, `workflow_dispatch` | no | no | 4 / 4 |

Findings:

- **20 of 20** `actions/checkout` steps set `persist-credentials: false`, so no runner ends
  up with a writable git credential even in a `pull_request` run.
- **No job-level `permissions:` block exists anywhere**, i.e. there is no escalation and
  equally no per-job justification comment needed; the single top-level `contents: read`
  (or nothing more) is the whole grant set. No `pull-requests: write`,
  `packages: write`, `id-token: write`, `security-events: write`, `contents: write` or
  `actions: write` appears in any workflow. Artifact upload/download uses the
  `actions: read`-sufficient runner context, so nothing needs a wider scope today.
- **No `pull_request_target`, no `workflow_run`, no `issue_comment`/`pull_request_review*`
  triggers**, so the classic "fork code runs with base token + secrets" class is structurally
  absent, not merely mitigated. `secrets.` is never referenced from a step (`security.yml`
  header comment states the T-02 rule that only the release workflow may hold keys).
- **Zero `${{ … }}` interpolation inside `run:`/`script:` heredocs** (grep for `run: .*${{`
  and for `github.event.*`/`inputs.*`/`matrix.*` inside run/env found nothing), so Actions
  script injection has no surface here. `gradle/actions`' `cache-read-only` and
  `concurrency.group` interpolations are literal-safe expressions in `with:`/`group:` fields.
- The one third-party action that runs untrusted-adjacent content,
  `reactivecircus/android-emulator-runner@a421e438…`, is handed `script:
  ./clients/android/scripts/ci-emulator-test.sh` — a single fixed path, no multi-line
  script body (that repo's known 2026 pain point is a newline handling bug in a multi-line
  `script:`, not a security issue).
- Local composite `.github/actions/apple-setup/action.yml` performs no git writes, has no
  `permissions:` need, and its two network downloads are digest-verified: XcodeGen 2.49.0 zip
  against a pinned sha256, and QuickJS-NG via `scripts/fetch-quickjs.sh` (archive sha256 +
  per-file manifest in `engines/quickjs/VERSION`). `security.yml` installs gitleaks by
  version + sha256 rather than as an action.

## 4. Recommendations (not applied)

1. **No pin bumps.** Every action already equals the latest stable release commit, so there
   is no old→new SHA pair to hand anyone. The exact diff to apply this quarter is empty, e.g.
   the intended end state for the highest-traffic pins stays
   `uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1` and
   `uses: gradle/actions/setup-gradle@8da46b539cd8fe6ab27ca75128919a18d757604c # v6.4.1`.
2. **Automate the "is the pin still the release commit?" question** — this research is a
   manual one-shot and the repo has no `.github/dependabot.yml` and no renovate config
   (`find` for either: nothing). Two options for the owner:
   - add `.github/dependabot.yml` with `package-ecosystem: github-actions, directory: /`;
     Dependabot updates the SHA **and** the version comment together, which matches our
     convention; or
   - add a small script (e.g. `scripts/check-action-pins.mjs`, invoked from the existing
     `security.yml` jobs) that greps `uses:` SHAs, resolves each repo's latest release tag
     with the annotated-tag peel above, and fails on drift. Prefer this if the concern is
     tag-object confusion, since Dependabot does not tell you a tag moved.
3. **Pin-drift should be a hard gate, not a report**, once option 2 exists: an unmoved pin is
   how a patched CVE (like GHSA-chpw-2mqm-95cc, whose fix release landed the same day the
   advisory was published) silently stays at a vulnerable commit.
4. **Keep `gradle/actions` on ≥ 6.4.1 in any future bump** and prefer `dependency-graph:
   disabled` explicitly if a lane ever wants dependency review, rather than adopting the
   two-workflow `download-and-submit` pattern the advisory describes.
5. Adjacent (non-`uses:`) pins checked for freshness while here, all current, listed for the
   owner's awareness only: `gitleaks v8.30.1` (latest), XcodeGen `2.49.0` (latest),
   QuickJS-NG `v0.18.0` (`QJS_TAG` in `preview-engine-build.yml` and
   `engines/quickjs/VERSION`, latest). One item lags: `PNPM_VERSION: "10.29.3"` in
   `preview-engine-build.yml:36` while the pnpm CLI's latest release tag is `v12.26.0`; that
   is the package-manager binary version, not an action pin, so it is a deliberate
   reproducibility choice unless the preview build is meant to track pnpm majors.
6. Cosmetic, optional: three workflows already document their permission posture in prose
   (`security.yml` header). A one-line `# permissions: contents: read only, no job-level
   escalation` comment in `android.yml`, `apple-simulator.yml` and `linux-core.yml` would make
   the invariant reviewable without re-running this audit.

Sources consulted: `https://github.com/gradle/actions/security/advisories/GHSA-chpw-2mqm-95cc`,
`https://github.com/gradle/actions/releases` (v6.4.1 security note),
`https://github.com/marketplace/actions/checkout` (v7 fork-PR refusal),
`https://app.stepsecurity.io/action-advisor/reactivecircus/android-emulator-runner` and
`https://actionrank.dev/actions/reactivecircus-android-emulator-runner` (scorecard signals,
no known vulnerabilities), `https://timetobuildbob.com/blog/android-emulator-runner-newline-trap/`
(reliability, not security). Advisory/tag data came from `gh api` as quoted above.
