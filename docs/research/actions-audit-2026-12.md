# GitHub Actions pin and permission audit (2026-12)

Audited 2026-12-31 (UTC) against `.github/workflows/*.yml` on `main`: `android.yml`, `apple-simulator.yml`,
`linux-core.yml`, `oci-integration.yml`, `security.yml` (5 workflows, 61 `uses:` lines, 9 distinct actions).

Method (all read-only `gh api` calls):

1. `gh api repos/<owner>/<repo>/git/ref/tags/<tag>` for every commented tag; for **annotated** tags the tag
   object was dereferenced with `gh api repos/<owner>/<repo>/git/tags/<tag-object-sha>` to reach the commit.
2. `gh api repos/<owner>/<repo>/releases/latest` for the latest release tag + publish date.
3. `permissions:` (top level and per job), `secrets.` / `github.token` references, `pull_request_target`,
   `persist-credentials` on every `actions/checkout`, and whether the job pushes.

`actionlint` is **not installed** on this machine (`command -v actionlint` → not found) so the lint step was
skipped; YAML structure was re-verified by inspection of the diff (pure insertions, see below).

## 1. Pin verification

All three annotated-tag cases (`gradle/actions`, `pnpm/action-setup`, `reactivecircus/android-emulator-runner`)
resolve tag object → commit; the commit equals the pinned SHA. `actions/*` tags are lightweight.

| Workflow(s) | Action | Pinned SHA | Comment tag | Verified? | Latest release |
|---|---|---|---|---|---|
| android.yml ×2, apple-simulator.yml ×1, linux-core.yml ×6, oci-integration.yml ×1, security.yml ×4 | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ lightweight tag = pin | v7.0.1 (2026-07-20) — same |
| android.yml ×1, apple-simulator.yml ×1, linux-core.yml ×5, oci-integration.yml ×1, security.yml ×2 | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 (2026-11-17) — same |
| android.yml ×2 | actions/setup-java | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` | v6.3.0 | ✅ | v6.3.0 (2026-11-14) — same |
| android.yml ×2 | gradle/actions (`setup-gradle`) | `8da46b539cd8fe6ab27ca75128919a18d757604c` | v6.4.1 | ✅ annotated `v6.4.1` → tag obj `7296c772c13d12d9871528814b51fb2143c138ef` → commit = pin | v6.4.1 (2026-10-28) — same |
| android.yml ×2, apple-simulator.yml ×1, linux-core.yml ×5, security.yml ×2 | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 (2026-12-02) — same |
| android.yml ×4, apple-simulator.yml ×2, linux-core.yml ×6, security.yml ×2 | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 (2026-10-07) — same |
| linux-core.yml ×1 | actions/download-artifact | `9000827ccba6bdab643e8b6fd33ac0654aef8333` | v8.0.2 | ✅ | v8.0.2 (2026-10-07) — same |
| linux-core.yml ×5, security.yml ×2 | pnpm/action-setup | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | ✅ annotated `v6.1.1` → tag obj `9bbca1e9dc2902adb87e8780fe5c98796985a62d` → commit = pin | v6.1.1 (2026-11-03) — same |
| android.yml ×1 | reactivecircus/android-emulator-runner | `a421e43855164a8197daf9d8d40fe71c6996bb0d` | v2.38.0 | ✅ annotated `v2.38.0` → tag obj `c9c93e6ba9c4194322e114c40970d5983d9a07cc` → commit = pin | v2.38.0 (2026-07-05) — same |

**Result: 9/9 pins match their version comments, and every pin is already the latest release.** No SHA/comment
mismatch found, therefore no pin or comment was changed and no upgrade was applied. Note that
`docs/research/actions-pins.md` (2026-12-04) covered 8 actions — `gradle/actions/setup-gradle` (added to
`android.yml` after that audit) is newly verified here and also matches.

Non-`uses:` pins checked for completeness (not action pins, no change):

- `security.yml` gitleaks: `GITLEAKS_VERSION: v8.30.1` downloaded over HTTPS **and** verified against
  `GITLEAKS_SHA256` before execution — acceptable.
- `apple-simulator.yml` XcodeGen 2.49.0: downloaded with `curl -fsSL` from the release URL, **no checksum**
  (see recommendations).
- QuickJS via `scripts/fetch-quickjs.sh` (out of scope for this audit).

## 2. Permissions, triggers, credentials

| Workflow | Top-level `permissions` | Per-job overrides | Triggers | `secrets.` / `github.token` | `pull_request_target` | Jobs that push |
|---|---|---|---|---|---|---|
| android.yml | `contents: read` | none | push(main, paths), workflow_dispatch | none | no | none |
| apple-simulator.yml | `contents: read` | none | push(main, paths), workflow_dispatch | none | no | none |
| linux-core.yml | `contents: read` | none | push(main), pull_request, workflow_dispatch | none | no | none |
| oci-integration.yml | `contents: read` | none | push(main, paths), workflow_dispatch | none | no | none |
| security.yml | `contents: read` | none | push(main), schedule (Mon 03:17), workflow_dispatch | none | no | none |

- All 5 workflows set a restrictive top-level `permissions:` block; none grant `write`, `packages: write`,
  `security-events: write`, `id-token: write` or `actions: write`, and there are **no per-job escalations**
  (nothing to narrow).
- No `secrets.<NAME>` reference, no `${{ github.token }}` interpolation, no `GH_TOKEN`/`GITHUB_TOKEN` export,
  no `gh`/`git push`, no `actions/github-script`, no OIDC (none of the release/signing workflows live here —
  `security.yml` header explicitly keeps keys out of this workflow).
- `pull_request` is only present in `linux-core.yml`, and that workflow runs with `contents: read` only — the
  untrusted-code path cannot write anything back.
- Only gap found: no `actions/checkout` step set `persist-credentials`, so all 14 checkouts left the default
  `true` and wrote a `contents: read` GITHUB_TOKEN into `.git/config` on runners that never push.

## 3. Fixes applied

One class of fix, applied to every `actions/checkout` in all 5 workflows (14 occurrences, 27 inserted lines,
0 deletions): `persist-credentials: false`. Where the step already had a `with:` map (`security.yml` gitleaks,
`fetch-depth: 0`) the key was added inside that map; elsewhere a new `with:` map was created.

```
.github/workflows/android.yml          +4   (2 checkouts)
.github/workflows/apple-simulator.yml  +2   (1 checkout)
.github/workflows/linux-core.yml       +12  (6 checkouts)
.github/workflows/oci-integration.yml  +2   (1 checkout)
.github/workflows/security.yml         +7   (4 checkouts)
```

Nothing else was changed: no pin moved, no comment reworded, no permission widened or narrowed
(`contents: read` is the minimum checkout needs, so `permissions: {}` would break the workflows), no trigger or
`runs-on` edited.

## 4. Recommendations (not applied)

1. **No upgrades are pending** — every action is already on its latest release; re-check when a pin comment and
   its SHA drift (Dependabot with `versioning-api: git-tags` would open PRs that keep the `# vX` comments honest).
2. **Add `actionlint` to the Linux gate** (binary from the repo's own pinned-tooling pattern, with a sha256 like
   gitleaks) so indentation/`with:` mistakes and accidental permission widening fail CI rather than review.
3. **Verify the XcodeGen archive checksum** in `apple-simulator.yml` (mirror the gitleaks pattern: pinned version
   + `sha256sum -c` before `unzip`), or replace the curl install with a pinned, SHA-verified action.
4. **Pin runner images in `android.yml`**: both jobs use `runs-on: ubuntu-latest` while every other Linux job is
   pinned to `ubuntu-24.04`; `ubuntu-latest` will silently jump images mid-quarter.
5. Consider explicit `contents: read` → keep, but add `pull-requests: none`-style intent by using
   `permissions: {}` plus a per-job `contents: read` on the jobs that check out; this is strictly cosmetic today
   because no job escalates.
6. Add `concurrency:` to `android.yml` / `apple-simulator.yml` / `oci-integration.yml` (`linux-core.yml` and
   `security.yml` already have it); duplicate macOS simulator runs are the most expensive waste here.
7. Third-party actions in use (`gradle/actions/setup-gradle`, `pnpm/action-setup`,
   `reactivecircus/android-emulator-runner`) run with the same `contents: read` token as first-party ones; the
   emulator runner is the only one with `run:` access to the full checkout plus SDK — keep it pinned and review
   its releases manually.
