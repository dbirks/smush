# GitHub Actions pin currency audit — 2026-12-04

Research only. No file under `.github/` was modified (verified afterwards: `git status --porcelain` clean
except this new doc). Run at `2026-12-04T13:21Z` from `main` in the shared worktree.

Scope: every `uses:` line in `.github/workflows/*.yml` — 61 lines across 5 workflows
(`android.yml` 14, `apple-simulator.yml` 5, `linux-core.yml` 28, `oci-integration.yml` 2,
`security.yml` 12), covering 9 distinct actions. All occurrences of a given action in the repo are
byte-identical pins (one SHA per action, no mixed pins of the same action).

## Method (read-only `gh api`, gh 2.106.0)

1. `gh api repos/<owner>/<repo>/releases/latest` → latest release tag + `published_at`.
2. `gh api repos/<owner>/<repo>/git/ref/tags/<tag>` → ref object; for **annotated** tags the tag object
   was dereferenced with `gh api repos/<owner>/<repo>/git/tags/<tag-object-sha>` to reach the commit.
3. `gh api repos/<owner>/<repo>/git/matching-refs/tags/` → newest tag of any kind, to catch a released
   major that has no GitHub `Release` object.
4. `gh api repos/<owner>/<repo>/releases/tags/<pinned-tag>` → release notes for breaking-change triage.

`gradle/actions` needed a special case: `releases/latest` returned HTTP 404 on the first attempt (the
release exists and is neither draft nor prerelease — the endpoint was transiently unhelpful), so the
latest tag was confirmed from `releases?per_page` + `releases/tags/v6.4.1`.

## Table

"Latest SHA" is the commit the latest tag resolves to. Every row: pinned SHA == comment tag's commit,
pinned version == latest release.

| Workflow(s) (×uses) | Action | Pinned SHA | Comment ver | Latest tag | Latest SHA | Behind? | Breaking-change notes |
|---|---|---|---|---|---|---|---|
| android ×2, apple-sim ×1, linux-core ×6, oci ×1, security ×4 | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | v7.0.1 | `3d3c42e5aac5ba805825da76410c181273ba90b1` | no | patch-only (unsafe `--unset` escaping, branch-name trim, dep bumps); released 2026-07-20 |
| apple-sim ×1, linux-core ×5, oci ×1, security ×2 | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | v7.1.0 | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | no | minor, additive (new action outputs, native Go version syntax, rc/beta in go.mod); 2026-11-17 |
| android ×2 | actions/setup-java | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` | v6.3.0 | v6.3.0 | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` | no | **behavioural change in the pinned version**: since v6.3.0 `setup-java` no longer registers the Java problem matcher by default (#1326) — compiler warnings/errors are no longer PR annotations unless opted in. We pass no `cache:` input, so impact is annotations only; 2026-11-14 |
| android ×2, apple-sim ×1, linux-core ×5, security ×2 | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | v7.2.0 | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | no | minor, additive (`allow-alpha`, mirror-token fix, manifest rate-limit fix); newest pin in the repo, 2026-12-02 |
| android ×4, apple-sim ×2, linux-core ×6, security ×2 | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | v7.0.2 | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | no | patch-only (HTTP 429 retry / `Retry-After` handling, `@actions/artifact` 6.3.1); 2026-10-07 |
| linux-core ×1 | actions/download-artifact | `9000827ccba6bdab643e8b6fd33ac0654aef8333` | v8.0.2 | v8.0.2 | `9000827ccba6bdab643e8b6fd33ac0654aef8333` | no | patch-only (same 429 retry work, `@actions/artifact` 6.3.1); 2026-10-07 |
| android ×2 | gradle/actions (`setup-gradle`) | `8da46b539cd8fe6ab27ca75128919a18d757604c` | v6.4.1 | v6.4.1 | `8da46b539cd8fe6ab27ca75128919a18d757604c` | no | **security release**: fixes GHSA-chpw-2mqm-95cc in `dependency-submission` (advisory says all users should upgrade). We only run `setup-gradle`, and it is already on the fixed tag; 2026-10-28 |
| linux-core ×5, security ×2 | pnpm/action-setup | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | v6.1.1 | `73e46992e05b19abd31f2f3c20e0e7370d762115` | no | patch-only (native bootstrap refresh / pnpm 11.28.10 bootstrap, skip missing cache dirs); 2026-11-03 |
| android ×1 | reactivecircus/android-emulator-runner | `a421e43855164a8197daf9d8d40fe71c6996bb0d` | v2.38.0 | v2.38.0 | `a421e43855164a8197daf9d8d40fe71c6996bb0d` | no | patch-only (build-tools 37.0.0 support); 2026-07-05 |

## Tag → SHA verification detail

Annotated tags (ref → tag object → commit); the actions/ repos use lightweight tags (ref → commit directly).

| Action | Tag | Ref/obj type | Resolved commit | Matches pin |
|---|---|---|---|---|
| actions/checkout v7.0.1 | lightweight | commit | `3d3c42e5aac5…90b1` | ✅ |
| actions/setup-go v7.1.0 | lightweight | commit | `d8cbb8045d7f…44d5` | ✅ |
| actions/setup-java v6.3.0 | lightweight | commit | `d1374f8ac744…1880` | ✅ |
| actions/setup-node v7.2.0 | lightweight | commit | `8fccf151e3ba…c5ce` | ✅ |
| actions/upload-artifact v7.0.2 | lightweight | commit | `cf430e030ddb…46cd9` | ✅ |
| actions/download-artifact v8.0.2 | lightweight | commit | `9000827ccba6…8333` | ✅ |
| gradle/actions v6.4.1 | annotated | tag obj `7296c772c13d12d9871528814b51fb2143c138ef` → commit | `8da46b539cd8…7604c` | ✅ |
| pnpm/action-setup v6.1.1 | annotated | tag obj `9bbca1e9dc2902adb87e8780fe5c98796985a62d` → commit | `73e46992e05b…2115` | ✅ |
| ReactiveCircus/android-emulator-runner v2.38.0 | annotated | tag obj `c9c93e6ba9c4194322e114c40970d5983d9a07cc` → commit | `a421e4385516…bb0d` | ✅ |

## Flags

- **No SHA/comment mismatch anywhere.** All 61 pins resolve to exactly the commit named in their trailing
  `# vX` comment; no retagged or moved pin was found.
- **Nothing is behind.** For every action the pinned version is both the latest GitHub Release *and* the
  newest stable tag in the repository (`matching-refs/tags` scan), so there is no pending patch, minor,
  or major bump. No RC/next-major tags sit ahead of the pinned versions either (`gradle/actions` newest
  ref is `v6.4.1`; the only prerelease ref, `v6.4.0-rc.1`, is older).
- Two release notes worth knowing about (both already applied, listed for triage of future bumps):
  the `setup-java` v6.3.0 problem-matcher default change and the `gradle/actions` v6.4.1 security fix.

## Follow-ups

- Automate this audit with Dependabot `versioning-api: git-tags` grouped updates plus a
  `.github/dependabot.yml` allow-list; the `# vX` comments keep bot PRs reviewable.
- Not checked here (out of scope): the `runs.using` Node runtime version of each pinned action, and
  `permissions:` blocks — see `docs/research/actions-audit-2026-12.md` for the permissions audit.
- `actionlint` is not installed on this machine, so no lint run was performed.
