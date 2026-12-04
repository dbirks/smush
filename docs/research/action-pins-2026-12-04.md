# GitHub Actions pin + permission re-audit — 2026-12-04

Re-audit (round 2) of every `uses:` pin, every `permissions:` block, secrets usage and trigger
surface in `.github/workflows/`. Research only: **no file under `.github/` was modified** (verified
afterwards with `git status --porcelain`). Run at `2026-12-04T19:24Z` from `main` in the shared
worktree, with `gh` 2.106.0 authenticated as `dbirks`.

Scope: 63 `uses:` lines across 6 workflow files, covering 9 distinct actions.

| File | `uses:` lines |
|---|---|
| android.yml | 14 |
| apple-simulator.yml | 5 |
| linux-core.yml | 28 |
| oci-integration.yml | 2 |
| qjs-wasm-build.yml | 2 (untracked, added by another worker today — see Notes) |
| security.yml | 12 |

## Headline

* **Every pin matches its version comment and every pin is the latest release.** 63/63 no mismatch, 9/9 actions current.
* **No action-specific advisory applies to any pinned version.** Two advisories exist against our nine actions; both are already satisfied (details below).
* **Permissions are minimal and uniform**: one workflow-level `permissions: { contents: read }` per file, no job- or step-level overrides, no `id-token`/`packages`/`security-events`/`deployments`.
* **No `secrets.*` reference anywhere** in any workflow (job `env:` blocks contain only literal scalars — `CGO_ENABLED`, `GITLEAKS_VERSION`, `GITLEAKS_SHA256`, Xcode/SDK paths). The only credential in play is the implicit `GITHUB_TOKEN`, whose only consumer is `actions/checkout`, and every checkout step sets `persist-credentials: false` (14/14).
* **No `pull_request_target`, no repository-dispatch, no `issue_comment`/`pull_request_review` triggers.** The only untrusted-input-bearing trigger in the whole fleet is bare `pull_request:` in `linux-core.yml`, which runs fork code under the default read-only token — the correct shape.

## Method (read-only)

1. Enumerate pins: regex over `uses: <action>@<40-hex> # <version>` — no unpinned or tag-pinned `uses:` line exists.
2. `gh api repos/<o>/<r>/releases/latest --jq .tag_name` → latest release.
3. `gh api repos/<o>/<r>/git/ref/tags/<tag>` → ref object; for **annotated** tags dereferenced with `gh api repos/<o>/<r>/git/tags/<tag-object-sha>` to reach the commit.
4. `gh api repos/<o>/<r>/git/matching-refs/tags/` → newest tag of any kind (catches a released version with no `Release` object); confirms no newer stable tag floats ahead of the release endpoint.
5. `gh api repos/<o>/<r>/security-advisories` per repo plus `gh api "advisories?ecosystem=actions&affects=…"` for the global DB.

## Table

"Latest" is the tag from `releases/latest`; "comment matches?" is whether the pinned SHA is the commit that the commented tag resolves to. The nine distinct actions are the same for every occurrence, so the last three columns repeat per row.

| workflow:line | job | action | pinned SHA | comment | comment matches? | latest | SHA == latest? | advisory? |
|---|---|---|---|---|---|---|---|---|
| android.yml:22 | build | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| android.yml:25 | build | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| android.yml:28 | build | actions/setup-java | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` | v6.3.0 | ✅ | v6.3.0 | ✅ | no |
| android.yml:37 | build | gradle/actions/setup-gradle | `8da46b539cd8fe6ab27ca75128919a18d757604c` | v6.4.1 | ✅ | v6.4.1 | ✅ | **yes (already fixed by our pin)** |
| android.yml:64 | build | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| android.yml:74 | build | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| android.yml:82 | build | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| android.yml:93 | emulator | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| android.yml:96 | emulator | actions/setup-java | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` | v6.3.0 | ✅ | v6.3.0 | ✅ | no |
| android.yml:110 | emulator | gradle/actions/setup-gradle | `8da46b539cd8fe6ab27ca75128919a18d757604c` | v6.4.1 | ✅ | v6.4.1 | ✅ | **yes (already fixed by our pin)** |
| android.yml:114 | emulator | reactivecircus/android-emulator-runner | `a421e43855164a8197daf9d8d40fe71c6996bb0d` | v2.38.0 | ✅ | v2.38.0 | ✅ | no |
| android.yml:119 | emulator | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| android.yml:129 | emulator | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| android.yml:137 | emulator | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| apple-simulator.yml:35 | apple-simulators | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| apple-simulator.yml:131 | apple-simulators | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| apple-simulator.yml:603 | apple-simulators | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| apple-simulator.yml:629 | apple-simulators | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| apple-simulator.yml:641 | apple-simulators | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| linux-core.yml:33 | verify | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| linux-core.yml:37 | verify | pnpm/action-setup | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | ✅ | v6.1.1 | ✅ | no |
| linux-core.yml:40 | verify | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| linux-core.yml:45 | verify | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| linux-core.yml:129 | verify | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| linux-core.yml:142 | verify | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| linux-core.yml:159 | standalone-scaffold | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| linux-core.yml:163 | standalone-scaffold | pnpm/action-setup | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | ✅ | v6.1.1 | ✅ | no |
| linux-core.yml:165 | standalone-scaffold | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| linux-core.yml:170 | standalone-scaffold | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| linux-core.yml:205 | e2e-preview | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| linux-core.yml:209 | e2e-preview | pnpm/action-setup | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | ✅ | v6.1.1 | ✅ | no |
| linux-core.yml:211 | e2e-preview | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| linux-core.yml:216 | e2e-preview | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| linux-core.yml:253 | e2e-preview | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| linux-core.yml:266 | web-assets | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| linux-core.yml:269 | web-assets | pnpm/action-setup | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | ✅ | v6.1.1 | ✅ | no |
| linux-core.yml:270 | web-assets | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| linux-core.yml:277 | web-assets | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| linux-core.yml:303 | build-binaries | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| linux-core.yml:306 | build-binaries | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| linux-core.yml:310 | build-binaries | actions/download-artifact | `9000827ccba6bdab643e8b6fd33ac0654aef8333` | v8.0.2 | ✅ | v8.0.2 | ✅ | yes (not applicable) |
| linux-core.yml:342 | build-binaries | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| linux-core.yml:359 | agent-workflow | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| linux-core.yml:363 | agent-workflow | pnpm/action-setup | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | ✅ | v6.1.1 | ✅ | no |
| linux-core.yml:365 | agent-workflow | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| linux-core.yml:370 | agent-workflow | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| linux-core.yml:386 | agent-workflow | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| oci-integration.yml:24 | oci | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| oci-integration.yml:27 | oci | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| qjs-wasm-build.yml:13 | build | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| qjs-wasm-build.yml:20 | build | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| security.yml:34 | gitleaks | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| security.yml:61 | govulncheck | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| security.yml:64 | govulncheck | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| security.yml:76 | js-advisories | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| security.yml:79 | js-advisories | pnpm/action-setup | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | ✅ | v6.1.1 | ✅ | no |
| security.yml:80 | js-advisories | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| security.yml:105 | js-advisories | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |
| security.yml:118 | license-and-sbom | actions/checkout | `3d3c42e5aac5ba805825da76410c181273ba90b1` | v7.0.1 | ✅ | v7.0.1 | ✅ | no |
| security.yml:121 | license-and-sbom | pnpm/action-setup | `73e46992e05b19abd31f2f3c20e0e7370d762115` | v6.1.1 | ✅ | v6.1.1 | ✅ | no |
| security.yml:122 | license-and-sbom | actions/setup-go | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | v7.1.0 | ✅ | v7.1.0 | ✅ | no |
| security.yml:126 | license-and-sbom | actions/setup-node | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | v7.2.0 | ✅ | v7.2.0 | ✅ | no |
| security.yml:149 | license-and-sbom | actions/upload-artifact | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | v7.0.2 | ✅ | v7.0.2 | ✅ | no |

## Per-action detail

| Action | Pin type | Tag → commit | Latest tag (published) | Newest tag in repo | Advisories against the repo | Applies to us? |
|---|---|---|---|---|---|---|
| actions/checkout | lightweight | `3d3c42e5aac5…90b1` | v7.0.1 (2026-07-20) | v7.0.1 | 0 | — |
| actions/setup-go | lightweight | `d8cbb8045d7f…44d5` | v7.1.0 (2026-11-17) | v7.1.0 | 0 | — |
| actions/setup-java | lightweight | `d1374f8ac744…1880` | v6.3.0 (2026-11-14) | v6.3.0 | 0 | — |
| actions/setup-node | lightweight | `8fccf151e3ba…c5ce` | v7.2.0 (2026-12-02) | v7.2.0 | 0 | — |
| actions/upload-artifact | lightweight | `cf430e030ddb…46cd9` | v7.0.2 (2026-10-07) | v7.0.2 | 0 | — |
| actions/download-artifact | lightweight | `9000827ccba6…8333` | v8.0.2 (2026-10-07) | v8.0.2 | 1: GHSA-cxww-7g56-2vh6 (high) | **no** — arbitrary file write during artifact extraction, vulnerable range `>=4.0.0,<4.1.3`; our v8.0.2 is 4 major versions past the fix |
| gradle/actions (setup-gradle) | **annotated** (tag obj `7296c772c13d12d9871528814b51fb2143c138ef`) | `8da46b539cd8…7604c` | v6.4.1 (2026-10-28) | v6.4.1 | 1: GHSA-chpw-2mqm-95cc (high, published 2026-10-28) | **no** — fork PRs could obtain `GITHUB_TOKEN` via `dependency-submission`'s download-and-submit mode, `<= 6.4.0`; v6.4.1 *is* the security release and is what we pin. We only use the sibling `setup-gradle`, which the advisory does not list |
| pnpm/action-setup | **annotated** (tag obj `9bbca1e9dc2902adb87e8780fe5c98796985a62d`) | `73e46992e05b…2115` | v6.1.1 (2026-11-03) | v6.1.1 | 0 | — |
| reactivecircus/android-emulator-runner | **annotated** (tag obj `c9c93e6ba9c4194322e114c40970d5983d9a07cc`) | `a421e4385516…bb0d` | v2.38.0 (2026-07-05) | v2.38.0 | 0 | — |

The three non-`actions/` repos use annotated tags, so `git/ref/tags/<tag>` returns a tag object and
the pin must be compared against the peeled commit — that peel is what makes the three ✅ above
non-trivial. `actions/*` uses lightweight tags (ref → commit directly).

## Permissions, secrets, triggers

| Workflow | Triggers | workflow `permissions:` | job/step overrides | `secrets.*` | `pull_request_target` | notes |
|---|---|---|---|---|---|---|
| android.yml | push(main, path-filtered), workflow_dispatch | `contents: read` | none | none | no | checkout ×2 both `persist-credentials: false` |
| apple-simulator.yml | push(main, path-filtered), workflow_dispatch | `contents: read` | none | none | no | checkout `persist-credentials: false` |
| linux-core.yml | push(main), **pull_request**, workflow_dispatch | `contents: read` | none | none | no | 6 checkouts, all `persist-credentials: false`; runs fork code with a read-only contents token only |
| oci-integration.yml | push(main, path-filtered), workflow_dispatch | `contents: read` | none | none | no | checkout `persist-credentials: false` |
| qjs-wasm-build.yml (untracked) | workflow_dispatch | `contents: read` | none | none | no | checkout `persist-credentials: false`; `runs-on: ubuntu-latest` (rolling label, see Notes) |
| security.yml | push(main), schedule (Mon 03:17), workflow_dispatch | `contents: read` | none | none | no | 4 checkouts, all `persist-credentials: false`; gitleaks binary downloaded by version **and** sha256-verified before execution |

* No job in any workflow raises permissions, uses `environment:`, or adds an `id-token:` /
  `packages:` / `security-events: write` scope, so nothing mints an OIDC token or an uploadable
  attestation today. `actions/upload-artifact` writes artifacts with the contents-read token it is
  handed, which is the expected scope for that action.
* Nothing writes: no `contents: write`, so no workflow can push a commit or create a release; the
  release-signing workflow named in `docs/ARCHITECTURE.md`/T-02 is not present in this directory.

## Recommended bumps

**None required.** All 63 pins are the current latest release of their action, verified against both
`releases/latest` and the full tag list, and no advisory applies to the pinned versions. Specifically:

1. Nothing to bump for security: `gradle/actions` is already on the v6.4.1 security release, and
   `actions/download-artifact` v8.0.2 is far past the 4.1.3 fix.
2. Nothing to bump for currency; next bump candidates are all *unknown* future tags (no RC/next-major
   tags sit ahead of any pin — `gradle/actions` newest refs are `v6.4.0-rc.1` then `v6.4.1`;
   `actions/checkout` additionally carries the moving `v7` major labels, which we deliberately do not use).
3. Optional process change (still the open follow-up from round 1): add `.github/dependabot.yml` with
   `package-ecosystem: github-actions`, `directory: /`, `versioning-api: git-tags` so bumps arrive as PRs
   while the SHA pins stay; that removes the need for manual audits like this one.
4. hygiene, not a bump: keep the `# vX` comment on every pin (all 63 have one today) and keep
   `persist-credentials: false` on every checkout (all 14 today) — both are the invariants this audit
   exists to protect.

## Relationship to the earlier docs of the same date

Three prior artifacts exist and all agree that the pins are current; this doc supersedes them for the
question "what must we bump or fix today?" and is the only one that answers the permissions half in the
same table:

* `docs/research/action-pins-2026-12-04.md` (this file, written over the round-1 audit of the same name):
  round 1 covered 61 lines / 5 committed workflows, same verdict. Round 2 adds the advisory column with
  vulnerable-range evidence, the explicit annotated-tag peel table, and the permissions/secrets/trigger
  confirmation round 1 explicitly deferred.
* `docs/research/actions-audit-2026-12.md` — permissions / secrets / `pull_request_target` audit of the same
  61 lines; its header is dated `2026-12-31`, which is inconsistent with today's date, so treat its findings
  as consistent with this doc (they are) but its date as wrong.
* `docs/research/actions-pins.md` — an earlier currency audit covering only 8 of the 9 actions; it omits
  `gradle/actions/setup-gradle` entirely (2 of the 61 pins), so it cannot answer the advisory question for
  the one action that has a 2026 advisory.

Pin-count difference vs round 1 is entirely explained by `.github/workflows/qjs-wasm-build.yml`
(2 lines) appearing in the working tree during this audit.

## Notes / caveats

* `.github/workflows/qjs-wasm-build.yml` is **untracked** in this shared worktree (another worker is
  editing it right now). Its 2 lines were audited anyway for completeness: pins are the same SHAs as the
  rest of the fleet, `permissions: contents: read`, `persist-credentials: false`, no secrets, no
  `pull_request_target`. One deviation worth telling its owner about: `runs-on: ubuntu-latest`, whereas
  every other job in the repo deliberately pins `ubuntu-24.04`/`macos-26` (WF-07 comment in `android.yml`).
  Nothing in the workflow files was modified by this audit.
* `gh api repos/<o>/<r>/security-advisories` reports the **fixed** version as `null` for both advisories
  found; the ranges were re-read from the global DB (`advisories?ecosystem=actions&affects=…`), which is
  where `4.1.3` and `<= 6.4.0` above come from.
* The global advisory DB was queried per-package (`affects=`) for all nine actions; `gradle/actions/setup-gradle`
  returns no advisory row, and the only `gradle/actions` row is the `dependency-submission` one quoted above.
* `web_search` was unavailable during this run (Exa MCP 429 rate limit, no Brave key configured), so the
  advisory evidence is GitHub-API-only; no third-party advisories outside GitHub's DB were considered.
* Not checked (out of scope here, same as round 1): the `runs.using` Node runtime version of each action,
  `actionlint` (not installed on this machine), and the SHA-256-pinned non-action binaries (gitleaks
  v8.30.1, XcodeGen 2.49.0) — those are separate from the `uses:` surface.
