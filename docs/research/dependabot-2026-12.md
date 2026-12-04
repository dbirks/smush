# Should Smush add `.github/dependabot.yml`? — research, 2026-12-04

**Proposed, not enabled.** The config is in `docs/research/dependabot.yml.proposed`. Enabling it would make Dependabot open weekly PRs on the public repo, so it waits on the owner; to adopt it, move it to `.github/dependabot.yml`. Compared with
the recommendation in §6 — the task also enabled `gomod`, `npm` (pnpm workspace at `/`) and
`gradle` (`clients/android`), with ignores for the engine pins (`@jitl/quickjs-ng-wasmfile-release-sync`,
`quickjs-emscripten-core`) and `github.com/fastschema/qjs`. `versioning-api` remains omitted per §1.1.

Question posed by `docs/research/action-pins-2026-12-04.md` §"Recommended bumps" item 3: add
`package-ecosystem: github-actions` with `versioning-api: git-tags` so action bumps arrive as PRs instead of
as manual audits. Research only: **no file under `.github/` was created or modified** (repo remote is
`github.com/dbirks/smush`, visibility `PUBLIC`; `git status --porcelain` shows `.github/` untouched by this
task). Run at `2026-12-04T19:55Z` from the shared worktree on `main`.

Verdict up front: **yes for `github-actions`, scoped to that ecosystem only, behind a group rule and a longer
cooldown — but do not add the `versioning-api: git-tags` key**, because that option is no longer documented
and no longer needed: git-tag resolution is now the plain default for the `github-actions` ecosystem (§1.1).

## Method / evidence base

Primary sources, all fetched 2026-12-04:

* GitHub docs, current IA: options reference
  <https://docs.github.com/en/code-security/reference/supply-chain-security/dependabot-options-reference>;
  version-update how-to <https://docs.github.com/en/code-security/how-tos/secure-your-supply-chain/secure-your-dependencies/configure-version-updates>;
  actions-specific how-to <https://docs.github.com/en/code-security/how-tos/secure-your-supply-chain/secure-your-dependencies/auto-update-actions>;
  Dependabot PRs concept <https://docs.github.com/en/code-security/concepts/supply-chain-security/dependabot-pull-requests>;
  security updates concept <https://docs.github.com/en/code-security/concepts/supply-chain-security/about-dependabot-security-updates>;
  Dependabot-on-Actions-runner concept <https://docs.github.com/en/code-security/concepts/supply-chain-security/dependabot-on-actions>;
  secrets/fork troubleshooting <https://docs.github.com/en/code-security/reference/supply-chain-security/troubleshoot-dependabot/dependabot-on-actions>;
  automation tutorial <https://docs.github.com/en/code-security/tutorials/secure-your-dependencies/automate-dependabot-with-actions>;
  multi-ecosystem groups <https://docs.github.com/en/code-security/how-tos/secure-your-supply-chain/secure-your-dependencies/configuring-multi-ecosystem-updates>.
* dependabot-core source at `main`: `github_actions/lib/dependabot/github_actions/file_updater/workflow_updater/version_commenter.rb`,
  `…/workflow_updater.rb`, `common/lib/dependabot/git_commit_checker.rb`,
  `common/lib/dependabot/package/release_cooldown_options.rb`, and dependabot-core's own
  `.github/dependabot.yml`.
* dependabot-core issue tracker via `gh api search/issues`.

`web_search` was degraded for this run (Exa MCP 429, no Brave/Jina keys; `duckduckgo` returned an
unparseable response), so discovery was done by direct `curl`/`fetch_content` against `docs.github.com`
(including its own search endpoint) and the GitHub REST API. No third-party blogs are relied on below.

## What we are pinning today

9 distinct actions across 57 `uses:` lines in 7 workflow files (counted in the working tree, which includes
the untracked `qjs-wasm-build.yml`): 16× `actions/checkout` v7.0.1, 16× `actions/upload-artifact` v7.0.2,
11× `actions/setup-node` v7.2.0, 11× `actions/setup-go` v7.1.0, 7× `pnpm/action-setup` v6.1.1,
2× `gradle/actions/setup-gradle` v6.4.1, 2× `actions/setup-java` v6.3.0, 1× `actions/download-artifact` v8.0.2,
1× `reactivecircus/android-emulator-runner` v2.38.0. All are full-SHA pinned with a `# vX.Y.Z` comment, every
workflow carries `permissions: contents: read`, and no workflow references any `secrets.*` (per
`docs/research/action-pins-2026-12-04.md`). There are no composite actions (`.github/**/action.yml`) and no
reusable workflows, so the `uses:` surface is exactly those 57 lines.

## 1. How Dependabot updates SHA-pinned actions that carry `# vX.Y.Z` comments

### 1.1 Version discovery is git-tag based by default

The current options reference states, under "Ecosystem-specific versioning details": *"GitHub Actions:
Dependabot resolves action versions from git tags. Any tag with a SemVer prerelease identifier (anything after
`-`) is treated as prerelease. Additionally, releases marked as prerelease via the GitHub Release API are
recognized regardless of tag format."* Confirmed in source: `GitCommitChecker#tags` enumerates tags with the
git protocol (`GitMetadataFetcher`/`ls-remote`, `upload-pack`), and `most_specific_version_tag_for_sha` peels
the pinned commit to pick tags, preferring the most specific (i.e. `v7.0.1` over a moving `v7` label pointing
at the same commit).

**Do not write `versioning-api: git-tags`.** That key does not appear anywhere in today's options reference —
the documented option list is `allow`, `assignees`, `commit-message`, `cooldown`, `directory`/`directories`,
`enable-beta-ecosystems`, `exclude-paths`, `groups`, `ignore`, `labels`, `milestone`,
`multi-ecosystem-groups`/`multi-ecosystem-group`, `open-pull-requests-limit`, `package-ecosystem`,
`patterns`/`exclude-patterns`, `pull-request-branch-name`, `rebase-strategy`, `registries`, `schedule`,
`target-branch`, `vendor`, `versioning-strategy`. A docs-site search for `versioning-api git-tags` returns no
dependabot page, and dependabot-core's own `.github/dependabot.yml` configures `github-actions` without it.
The behaviour the flag used to select (tags+Git API instead of the Releases API) is now the default, so the
option is at best a no-op and at worst a "unsupported property" warning in the Dependabot job log. It is
explicitly *not* included in the proposed file (§5).

### 1.2 The comment is rewritten, and how it can drift

`WorkflowUpdater#updated_workflow_line` replaces the ref and then calls
`VersionCommenter.updated_comment(comment, old_ref, new_ref)`; that method:

1. derives `previous_version` **from the old SHA's current tags**, not from the text of the comment
   (`most_specific_version_tags_for_sha(old_ref)` → the tag whose parsed form the comment ends with, longest
   match wins);
2. looks up the most specific version tag for the **new** SHA;
3. `comment.gsub(previous_version, new_version)` and returns `nil` if either lookup fails — in which case the
   updater keeps the old comment verbatim (`updated_match << (… || comment)`).

Consequences that matter for review:

* Normal minor/patch bumps **do** keep the comment in sync, and they pick the most specific tag even when
  `v7` and `v7.0.1` both point at the old commit.
* If the comment already disagrees with reality (migrated from tag-pinning, or a moved/retagged release), the
  substitution silently no-ops and the PR ships a *still-stale* comment. This is the subject of open issue
  #7912 "Version comment in SHA-pinned github actions is not updated if it's incorrect" (2023-08, still open),
  open PR #16740 "`github_actions`: repair stale SHA pin version comments" (2026-10-28, open, targets exactly
  the Renovate-migration / moved-major-tag case), and closed-but-related #12914/#12916/#13007/#13985/#14461.
* If the new ref has **no** version tag (untagged branch HEAD), the SHA moves but the comment does not:
  open issue #14716 "SHA-pinned actions updated to untagged branch HEAD commit when current SHA lacks a direct
  tag, leaving version comment stale" (2026-04, open), #15578, #15577.
* A pin whose SHA sits on several non-default branches can abort the update: open #16914 (2026-11).
* Prerelease tags are filtered out by default, so Dependabot will not move us onto `v8.0.0-rc.1`
  (`gradle/actions` currently carries such tags).

**Invariant to enforce at review, not in config:** the comment is decorative metadata; the 40-hex ref is the
authority. Every Dependabot action PR should be checked with
`gh api repos/<owner>/<repo>/git/ref/tags/<claimed-tag>` (peeling annotated tags) before merge — the same
check §"Method" of the pins audit performs. A `contents: read` CI job that verifies comment↔SHA agreement is
the cheap way to keep that invariant mechanical (follow-up, see §6).

### 1.3 What else changes in the diff

For `github-actions`, Dependabot edits only the `uses:` ref and its trailing comment. It does not touch
`with:` inputs (`java-version: '21'`, `node-version: "26"` stay), `runs-on:` labels (`ubuntu-24.04`,
`macos-26` stay), `persist-credentials:`, or `permissions:`. Major bumps are offered as ordinary PRs (no
rewriting of our workflow structure), and can be filtered with groups/ignore (§2).

### 1.4 Timing: a cooldown applies whether we ask for one or not

`cooldown` is now a documented option, with a **default of 3 days**: "A new version is not considered for a
version update until 3 days after its release. This default cooldown does not apply to security updates."
For `github-actions` only `default-days` is supported — the reference's cooldown table marks "SemVer-bump days
supported" as *Not supported* for GitHub Actions (it is supported for gomod, gradle, npm and maven), which is
consistent with `ReleaseCooldownOptions#cooldown_days_for` falling back to `default_days`. So for actions we
can delay *all* version updates by N days, not majors specifically. Security updates bypass cooldown entirely.

## 2. Grouping options

* Default: one PR per dependency, and one PR per configured `directory` per dependency. Nine distinct actions
  therefore means nine or fewer PRs per check, typically zero or one or two.
* `groups.<IDENTIFIER>.patterns: ["*"]` merges every action into one PR named after the identifier. That is
  literally what dependabot-core does for its own `github-actions` ecosystem
  (`groups.all-actions.patterns: ["*"]`, weekly). `IDENTIFIER` must start and end with a letter and may
  contain `_`, `-`, `|`; it drives the branch name and PR title.
* Other group knobs: `update-types: [minor, patch]` (keep majors out of the bucket), `applies-to:
  version-updates` or `security-updates` (a group never mixes the two), `exclude-patterns`,
  `dependency-type` (not supported for actions), and `group-by: dependency-name`, which only applies to
  multi-`directories` configurations of a single ecosystem.
* New in the current schema: `multi-ecosystem-groups` plus a per-entry `multi-ecosystem-group` key, which
  merges different ecosystems into one consolidated PR. Useful later if we ever run several ecosystems; it is
  not needed for an actions-only file.
* Caveat worth knowing before we rely on it: open issue **#15825 "Actions: SHA pinning does not group PR"**
  (2026-08-07, open) reports that SHA-pinned `uses:` lines are *not* collapsed into a single grouped PR in
  practice, with the group config being the only difference. Assume "one PR per action" as the realistic
  worst case; grouping is then a labelling nicety rather than a PR-count guarantee.
* `open-pull-requests-limit` caps *open* version-update PRs (default 5; set `0` to pause an ecosystem).
  Security PRs have a separate, fixed cap of 10 that this key cannot change.
* `ignore` / `allow` remain available; for actions `dependency-name` is matched as `owner/repo`, and
  versions are plain tags (no range syntax like npm's `^`).

## 3. Security of Dependabot PRs on this public repo

The relevant properties, each documented:

1. **Dependabot-triggered runs are sandboxed by default.** "GitHub Actions workflow runs that are triggered by
   Dependabot from `push`, `pull_request`, `pull_request_review`, or `pull_request_review_comment` events are
   treated as if they were opened from a repository fork… they receive a read-only `GITHUB_TOKEN` and do not
   have access to any secrets that are normally available" (troubleshooting page). And: "When a Dependabot
   event triggers a workflow, the only secrets available to the workflow are Dependabot secrets. GitHub
   Actions secrets are not available."
2. **That costs us nothing today.** We have no `secrets.*` reference in any workflow, every workflow declares
   `permissions: contents: read` (already read-only, so the downgrade is a no-op), no `pull_request_target`,
   no `workflow_run`, and every `actions/checkout` sets `persist-credentials: false`. The usual breakage the
   docs warn about — "any workflows that attempt to write to the repository will fail" — cannot happen,
   because nothing writes. `linux-core.yml`'s `pull_request:` trigger already runs the full verify gate on
   read-only tokens.
3. **Net effect on our threat model is positive.** The documented risk of unpinned or tag-pinned actions is
   that a maintainer-tagged commit changes underneath us. We keep SHA pins, so Dependabot only proposes a
   diff; it never executes in our tree. Combined with (1), the blast radius of a compromised *action publisher*
   stays bounded by the same properties that bound a normal fork PR.
4. **Two behaviours to be aware of, not to fear.** (a) "If Dependabot is enabled for a repository, it will
   always run on GitHub Actions, bypassing both Actions policy checks and disablement at the repository or
   organization level" — an enabled Dependabot cannot be silenced by an Actions policy, only by deleting or
   zeroing the config. (b) The update jobs run as *dynamic* workflows (`dynamic/dependabot/dependabot-updates`)
   which may increase concurrent job counts. (c) Self-hosted runners are refused for public repos, so our
   updates always run on GitHub-hosted infrastructure.
5. **Do not auto-merge.** All the documented auto-approve/automerge recipes key off
   `github.event.pull_request.user.login == 'dependabot[bot]'`; we should not add one for actions, because the
   SHA is the security property and it must be looked at. Recommend keeping branch protection's
   require-CI-green as the gate and reviewing every action PR manually.
6. Public repos get Dependabot alerts, security updates and version updates at no charge; nothing in this
   plan needs GHAS.

## 4. Would it also open gomod / npm(pnpm) / gradle PRs?

Only if an `updates:` entry asks for it — the file is allow-list, per ecosystem, per directory. What each
would mean for this repo if we ever added it:

| Ecosystem | YAML value | Status for Smush | Notes |
|---|---|---|---|
| Go modules | `gomod` (v1) | Works, low risk | Single root `go.mod` (`go 1.27.4`, module `github.com/dbirks/smush`), no nested modules found. `directory: "/"`. gomod supports semver-specific cooldown. Approved-dep policy in `docs/ARCHITECTURE.md` §1 means every major PR needs human reading anyway. |
| pnpm | `npm` (pnpm supported at v7–v12) | **Supported but do not enable yet** | Docs list pnpm under `package-ecosystem: npm` with supported versions v7, v8, v9, v10, v11, v12; we are on `packageManager: pnpm@12.26.0`, lockfileVersion 9.0, so in range. Must be declared once at the workspace root (`directory: "/"`) — pnpm resolution is workspace-wide; naming each of the 14 members (`packages/*`, `web`, `tooling`, `examples/*`) would multiply PRs. Live open issues in this exact area: #16680 (member security updates omit the ancestor workspace lockfile), #16529 (grouped update does not update `pnpm-workspace.yaml` overrides), #16712 (npm project inside a pnpm workspace inherits the root catalog), #16744 (`frozenLockfile: true` in `pnpm-workspace.yaml` breaks every lockfile update), #16327, #16841, #17106. Our `pnpm-workspace.yaml` has `allowBuilds`/`minimumReleaseAgeExclude` keys, i.e. we are on a very recent pnpm — the version in the Dependabot environment is not ours to choose today. |
| Gradle | `gradle` | **Supported, defer** | Version catalogs are supported (`clients/android/gradle/libs.versions.toml` is at the standard location, which is the case that was fixed by core PR #14067 after #12557/#12853/#14788). Live problems: #16968 (settings-declared catalogs rejected with HTTP 400 "invalid or unauthorized changes" since #14067 — open, 2026-11), #15309 (nested project catalog lockfile not updated), #8079 (non-standard catalog locations), #13961 (plugin ignore rules not matching catalog deps). Gradle updates also need Dependabot to evaluate the build (JDK + network to `google()`/`mavenCentral()`), and this repo's Gradle usage is deliberately `--offline --no-daemon` behind a lock; a new PR stream that touches `libs.versions.toml` also collides with the `compose-bom` cadence in `docs/research/compose-bom-2026-12.md`. |
| GitHub Actions | `github-actions` | **Yes — add this** | §1–§3 above. |

## 5. Cost

Free. "Running Dependabot on standard GitHub-hosted or self-hosted runners does not count towards your included
GitHub Actions minutes"; only *larger* runners bill at the regular rate, and labelled/larger runners are
unavailable to public repos anyway. On a public repo Dependabot alerts, the dependency graph and security
updates are all no-cost. The real cost is reviewer attention plus the extra CI minutes spent on Dependabot PRs
that pass through `linux-core.yml` — bounded by `open-pull-requests-limit` and the group rule.

## 6. Recommendation

1. **Add** a `github-actions`-only `.github/dependabot.yml` (proposed below) as an optional follow-up to the
   pins audit. It replaces the periodic manual audit with a continuous PR stream that our existing
   read-only CI already validates.
2. **Omit** `versioning-api` (§1.1) and omit `versioning-strategy` (not applicable to actions).
3. **Set `cooldown.default-days: 7`** for actions: the default 3 days is thinner than the 7-day review cadence
   we effectively get from a weekly audit, and for actions only the flat `default-days` lever exists.
4. **Group** with `patterns: ["*"]` plus an `update-types: [minor, patch]` group so a v7→v8 major lands in a
   clearly-labelled separate PR; keep `open-pull-requests-limit` modest so a backlog cannot accumulate silently.
5. **Keep the `# vX.Y.Z` comment invariant manually verified** for each merged PR (§1.2), and treat a comment
   that Dependabot failed to rewrite as a yellow flag, not a blocker — the merged SHA is what matters. Track
   dependabot-core #7912 / PR #16740; when that PR merges the stale-comment class disappears.
6. **Defer** `npm` (pnpm workspaces) and `gradle`; re-check both in a quarter. `gomod` is the reasonable second
   ecosystem to turn on after actions have run quietly for a month.
7. Optional follow-up, out of scope here: a small CI check that re-derives every `# v*` comment from its pin
   (same API calls as the pins audit), so the invariant the audits protect is enforced on every PR including
   Dependabot's.
8. **Never** add auto-approve/auto-merge for the actions ecosystem (§3.5).

## Proposed configuration

```yaml
# .github/dependabot.yml — GitHub Actions pins only.
# Scoped deliberately: pnpm (package-ecosystem: npm) and gradle entries are held back;
# see docs/research/dependabot-2026-12.md §4. `directory: "/"` is what makes Dependabot
# scan .github/workflows (and reusable workflows); "/" is required, not "/.github/workflows".
version: 2
updates:
  - package-ecosystem: "github-actions"
    directory: "/"
    schedule:
      interval: "weekly"
      day: "monday"
      time: "07:15"
      timezone: "Etc/UTC"
    # Actions only support the flat default-days cooldown (no semver-*-days for this
    # ecosystem). Security updates ignore cooldown and still arrive immediately.
    cooldown:
      default-days: 7
    open-pull-requests-limit: 5
    rebase-strategy: "auto"
    commit-message:
      prefix: "ci"
    groups:
      # One PR for all minor/patch action bumps. Note dependabot-core #15825: SHA-pinned
      # lines may still be split into separate PRs, so do not rely on the count.
      actions-minor-patch:
        patterns: ["*"]
        update-types: ["minor", "patch"]
      # Majors stay individual so each one is a named, deliberate decision.
      actions-major:
        patterns: ["*"]
        update-types: ["major"]
```

No `.github/dependabot.yml` was created by this task. To enable, the file above is committed to `.github/`
(and, on a fork, Dependabot version updates must additionally be switched on in that repo's settings — config
presence alone does not enable forks).

## Related documents

* `docs/research/action-pins-2026-12-04.md` — this question's origin, plus the pin/advisory/permissions baseline.
* `docs/research/workflow-perms-2026-12-04.md`, `docs/research/actions-audit-2026-12.md` — trigger/secrets surface.
* `docs/research/compose-bom-2026-12.md`, `docs/research/runner-images-2026-12.md` — other pinned supply chains
  that a Dependabot file does **not** cover (Compose BOM via catalog, gitleaks/XcodeGen SHA-256 binaries,
  `ubuntu-24.04`/`macos-26` runner labels, JDK/Xcode versions).
