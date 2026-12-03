# Dependencies in app bundles (B-02, PKG-04)

An app bundle runs in a QuickJS-NG guest with no Node, no DOM, and no network
from inside the sandbox. Anything you import must survive that. The build enforces
it, so the fastest way to learn a rule is to hit it.

App projects are ordinary directories with a `package.json` and a
`pnpm-lock.yaml` (B-01). pnpm only — the build shells `pnpm`, never npm or yarn.

## What may go into a bundle

| Kind | Verdict | Notes |
| --- | --- | --- |
| Pure JavaScript/TypeScript with no platform APIs (state helpers, date math without TZ hacks, parsers, your own code) | **allowed** | ESM/CJS both fine; esbuild reads `module` then `main`, conditions `smush`, `import`, `default`. |
| `@smush/*` SDK packages | **allowed** | Resolved from the authorized SDK kit (`vendor/smush-sdk` after `smush sdk install`), not from a registry version. |
| `react`, `react-reconciler` via `@smush/react` | **allowed** | One React copy per bundle; the reconciler is pinned to the React version. |
| Anything pulling a Node builtin (`fs`, `crypto`, `node:*`, `process`, `buffer`, `stream`, …) | **rejected** | Message names the replacement: “use storage/files from @smush/sdk”. |
| Anything touching the DOM (`react-dom`, `jquery`, `document`/`window`-assuming libs) | **rejected or broken** | `react-dom` and `react-native` are hard-denied; other DOM libs typecheck-free fail at runtime — there is no DOM global in the guest. |
| Native addons (`*.node`) | **rejected** | No dynamic native code, ever. |
| Packages with lifecycle scripts (`preinstall`/`install`/`postinstall`) | **rejected** | Installs run `--ignore-scripts`; the lockfile's `requiresBuild` flags are checked. |
| `.pnpmfile.cjs` / `.pnpmfile.mjs` / `.pnpmfile.js` in the project | **rejected** | They execute inside pnpm even with `--ignore-scripts`. |
| `@smush/testing` in app code | **rejected** | Test-only: it installs a fake bridge. Import it from your test runner only (SDK-01). The build greps the finished output for its marker, so tree-shaking doesn't smuggle it in. |
| URL imports (`https://…`), git/URL/`link:`/`workspace:`/`file:`-outside-project dependency specs | **rejected** | Only registry versions (and in-project `file:` targets) are accepted. |
| Wasm / big-data packages | **allowed but budgeted** | Watch target caps the finished bundle at 2 MiB; other targets 10 MiB. |

There is no curated allow-list of third-party names: the rules above are
default-deny on *capabilities*, not on package identity. To find out whether a
package is safe, ask what it imports and whether it expects a DOM, Node, or
network at import time.

## How the build rejects things

`smush deploy [path]` (and the preview build path) run `build.Bundle`
(`internal/build`). Three passes, each producing diagnostics with `file`, `kind`,
`text`:

1. **Specifier policy** (`internal/build/policy.go`, plugin `smush-policy`). A
   regex filter rejects, before anything is read: the full Node builtin list, any
   `node:` specifier (including `node:fs/promises`), `*.node`, URL imports,
   absolute or relative paths that lexically escape the project directory, and the
   denied package map. Rejection text is actionable, e.g.
   `"react-dom" targets browsers and is not available in Smush apps. Use a @smush/sdk renderer for your target platform.`
2. **Containment for every import path** (same plugin). Each file import is
   resolved to its real path with symlinks followed, and rejected if the real path
   is outside the project directory or the authorized SDK kit directory. esbuild is
   then handed the verified path, so a symlink cannot be swapped between resolution
   and read (M2-001).
3. **Post-build checks** on the esbuild metafile:
   - `inputEscapeCheck` re-applies the real-path rule to *every* input the build
     read, which covers bare-specifier resolutions and transitive imports from
     inside a dependency.
   - `lockedPackageCheck` (`internal/build/identity.go`, PKG-04): for each bundled
     `node_modules` package, the *installed* `package.json` name + version must be
     pinned in `pnpm-lock.yaml`'s `packages:`/`snapshots:` sections. A package that
     reports a different name than its directory, an unpinned version, or an input
     that cannot be attributed to a package is an error. `@smush/*` kit facades pass
     through a separate `file:`/`link:` authorization path that checks the target is
     inside the project (or the hash-verified kit).
   - The test-only marker check, as described above.

Failure is a `INVALID_ARGUMENT` problem listing the diagnostics — the build does
not warn and continue.

## Lockfile requirement

- `pnpm-lock.yaml` must exist and must name the exact installed version of every
  bundled package. Missing lockfile:
  `pnpm-lock.yaml not found; run smush deps install before building`. That message
  names a command that does not exist in the CLI yet: run
  `pnpm install --frozen-lockfile` yourself, or let the server-side build job do it.
- Installs the build performs (`InstallDeps`) always run
  `pnpm install --frozen-lockfile --ignore-scripts --config.side-effects-cache=false`
  in a minimal environment (`PATH` + a temp `HOME`, so no npm tokens leak in), with
  a 5-minute timeout. Add `--offline` unless network access was explicitly granted:
  offline installs can only use what's already in the pnpm store.
- `.npmrc` is attacker-controlled project input, so only a small set of keys is
  permitted: `registry` (and it must be `https://registry.npmjs.org/`),
  `engine-strict`, `audit`, `fund`, `update-notifier`, `loglevel`, `color`,
  `progress`. Scoped registries, proxies, credentials, hooks or script switches are
  rejected.
- Lockfile *identity* is not *content* integrity. `VerifyFrozenInstall`
  (`internal/build/frozen.go`) re-installs the lockfile in a temp copy and compares
  package trees, which catches a substituted `node_modules`. It is opt-in:
  `SMUSH_BUILD_FROZEN_INSTALL=1` (needs pnpm and a store/registry). Untrusted,
  server-side builds use the isolated job that always reinstalls.

## Size and shape budgets

- Bundle size: 2 MiB (`watchos`), 10 MiB (everything else) — enforced by
  `sizeLimit` in `internal/build/bundle.go`.
- Live UI tree, not bundle size, is what the device renders: depth ≤ 32,
  ≤ 500 nodes / 256 KiB per commit on watch, ≤ 2000 nodes on phone.
- Every bridge message ≤ 1 MiB.
- Target is chosen from `smush.toml` `targets` (watchOS wins if present, else
  `preview`), so a watch-capable app is measured against the watch budget.

## Making a dependency safe

1. `pnpm add <pkg>@<exact-version>` — exact versions only, no `^`/`~` ranges in
   app manifests.
2. Check the transitive closure for Node builtins and DOM assumptions:
   `pnpm why <pkg>` plus a grep for `require("fs")`, `node:`, `document`,
   `window`, `XMLHttpRequest`, `fetch` in the package.
3. Prefer packages that ship ESM and touch only data. The host-provided surface is
   exactly `__smushHost.post/now`, `setTimeout/clearTimeout` and `console.*` plus
   the language runtime (ARCHITECTURE §6.1). Web-platform globals such as
   `TextEncoder`, `URL`, `fetch` or `AbortController` are not part of that contract
   and are not guaranteed to exist on every host, so a library that leans on them
   is fragile even when it happens to load.
4. Run the build; read the diagnostics; fix `package.json`, don't work around the
   plugin.

## What the backend bundle may import

The same rules apply to backend code (`@smush/server`, `backend.kind =
"wasm-js"`): the driver deletes the engine's `qjs:std`/`qjs:os` globals and denies
the WASI filesystem root, so Node builtins are unavailable even though the sandbox
runs on a server. Backend code gets `globalThis.smush` (`db`, `log`) and nothing
else — no `fetch`. Outbound HTTP from a backend goes through a brokered connection,
so the credential never enters your code (see
[environments.md](environments.md)).

## Test dependencies

`@smush/testing`, vitest and friends live in `devDependencies` and are imported
only from `tests/`. Deployed bundles must not reference them; the build fails if
they do. `pnpm test` in the project (vitest) runs them against a mock host, which
is exactly where fake bridges belong.
