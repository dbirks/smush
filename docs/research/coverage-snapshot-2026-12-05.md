# Coverage snapshot — 2026-12-05 (research-coverage-summary)

Whole-repo Go and TS coverage snapshot taken in the shared worktree at HEAD
`24e81cc` (`24e81cc8c6c1c217bffeef3c65fd9b7e0770eb47`, read at run start; the tree
commits live, so re-read HEAD before citing). Local runs, not CI evidence.
Concurrent uncommitted worker edits were present in the tree (examples/a2ui,
examples/idea-inbox, packages/testing, protocol/fixtures) — see the one affected
Go failure below.

## 1. Go

Command:

```
flock ~/.cache/pi-orch/smush/go.lock go test -p 2 -count=1 \
  -coverprofile=$HOME/.cache/pi-orch/smush/cov-all.out ./...
go tool cover -func=$HOME/.cache/pi-orch/smush/cov-all.out | tail -1
```

- **Total: 88.8% of statements** (`total: (statements) 88.8%`).
- 42 packages in `go list ./...`: 38 `ok`, 1 `FAIL`, 3 with no test files
  (0.0%), 1 with no coverable statements.
- 1,528 `Test*` functions across 271 `*_test.go` files (excl. node_modules).
- The single failure is **environmental, not a product bug**:
  `internal/scaffold` `TestScriptsCheckPasses` / `TestTemplatesInSync` —
  `scripts/sync-templates.sh --check` reports drift for
  `templates/a2ui/src/a2ui.ts`, `templates/a2ui/tests/coverage2.test.ts`,
  `templates/idea-inbox/src/main.tsx`, `templates/idea-inbox/tests/coverage2.test.ts`
  because another worker's **uncommitted** edits to `examples/a2ui` and
  `examples/idea-inbox` are not yet mirrored into the scaffold templates.
  At a clean HEAD this package was green (`internal/scaffold` coverage line: 91.6%).

Per-package coverage, ascending (from the `go test -cover` output lines):

| Coverage | Package | Status |
|---:|---|---|
| 0.0% | cmd/smush | no test files |
| 0.0% | examples/oci-demo | no test files |
| 0.0% | third_party/qjs-wasm | no test files |
| — | internal/perf | ok, `[no statements]` |
| 17.1% | scripts/testserver | ok |
| 40.6% | scripts/livetls | ok |
| 69.6% | internal/testutil | ok |
| 82.2% | internal/backend/wasm | ok |
| 83.9% | internal/jobs | ok |
| 84.9% | internal/build | ok |
| 87.0% | internal/idempotency | ok |
| 87.5% | internal/cli | ok |
| 87.5% | internal/pairing | ok |
| 87.7% | internal/backend | ok |
| 87.9% | internal/vault | ok |
| 88.1% | internal/debugsess | ok |
| 89.1% | internal/sdkkit | ok |
| 89.1% | internal/snapshots | ok |
| 89.6% | internal/api | ok |
| 91.6% | internal/scaffold | **FAIL** (template drift vs other workers' uncommitted example edits) |
| 92.2% | internal/objects | ok |
| 92.8% | internal/web | ok |
| 93.0% | internal/auth | ok |
| 93.3% | internal/store | ok |
| 93.5% | internal/audit | ok |
| 93.7% | internal/backend/oci | ok |
| 95.0% | internal/httpx | ok |
| 95.6% | internal/releases | ok |
| 95.8% | internal/permissions | ok |
| 95.8% | internal/skills | ok |
| 95.9% | internal/appdata | ok |
| 95.9% | internal/preview | ok |
| 96.2% | internal/registry | ok |
| 96.4% | internal/config | ok |
| 96.7% | internal/devices | ok |
| 96.8% | internal/doctor | ok |
| 97.8% | internal/ratelimit | ok |
| 98.1% | internal/appconfig | ok |
| 98.4% | internal/obs | ok |
| 98.8% | internal/connections | ok |
| 99.0% | internal/providers | ok |
| 100.0% | internal/version | ok |

Lowest real-code packages worth widening: `internal/testutil` (69.6%, test
helper), `internal/backend/wasm` (82.2%, QuickJS bridge), `internal/jobs`
(83.9%), `internal/build` (84.9%). `scripts/testserver` / `scripts/livetls`
are support binaries, not shipped surface. `cmd/smush` is a thin main.

## 2. Known-bug test skips

`grep -rn 't.Skip("BUG' / 'it.skip("BUG'` (and a wider case-insensitive
`skip.*bug|xfail` sweep) over all `*.go` / `*.ts` / `*.tsx` outside
node_modules: **no matches — zero `BUG`-marked skips remain in the repo**.

For context, the only conditional Go skips found are environment gates, not
product bugs: `internal/cli/cmd_debug_rr10_test.go:52` (`"unix permission
bits"`) and `:98` (`"symlinks unavailable"`).

## 3. TypeScript / Vitest

`pnpm test` (repo root; runs `pnpm -r --filter './packages/*' --filter ./web
--filter ./tooling --filter './examples/*' run test`): **every workspace green**
— 82 test files, **870 tests passed**, 0 failed. No coverage tool is installed
and none was added. `examples/oci-demo` is a Go example with no package.json
test script, so it does not participate.

| Workspace | Test files | Tests |
|---|---:|---:|
| packages/runtime | 3 | 59 |
| packages/protocol | 4 | 97 |
| packages/ui | 4 | 57 |
| web | 7 | 49 |
| packages/client | 2 | 37 |
| packages/server | 3 | 46 |
| packages/sdk | 7 | 57 |
| packages/react | 2 | 39 |
| packages/testing | 8 | 97 |
| tooling | 2 | 16 |
| examples/a2ui | 2 | 30 |
| examples/backend-demo | 3 | 21 |
| packages/preview | 18 | 171 |
| examples/counter | 3 | 12 |
| examples/counter-react | 3 | 11 |
| examples/hello | 2 | 10 |
| examples/homelab | 2 | 21 |
| examples/idea-inbox | 3 | 20 |
| examples/launcher | 2 | 9 |
| examples/research | 2 | 11 |
| **Total** | **82** | **870** |

Playwright e2e specs (`packages/preview/e2e/preview.spec.ts`,
`web/e2e/console.spec.ts`, run via `pnpm test:e2e`) are excluded from these
counts.

## 4. Android unit tests (from existing test-results XML; Gradle not run)

| Module | Suites | Tests | Failures | Errors | Skipped |
|---|---:|---:|---:|---:|---:|
| app (`app/build/test-results/testDebugUnitTest`) | 26 | 151 | 0 | 0 | 0 |
| core (`core/build/test-results/test`) | 31 | 180 | 0 | 0 | 6 |

The 6 core skips are JUnit assumptions, not bug skips: 5 ×
`SMUSH_TESTSERVER_DESCRIPTOR is unset` (`OutboxServerRestartTest`,
4 × `RealServerReplayTest`, `CapabilityDenialTest.methodNotTargetingAndroid…`
"no registry method excludes android"). These XMLs are the last local run
recorded in the tree; their freshness at this HEAD was not verified.

## Summary

- Go total coverage **88.8%**, every internal package ≥ 69.6% except support
  scripts; all green at clean HEAD except the template-sync environmental FAIL.
- **0 BUG-marked test skips** remain in Go or TS.
- TS: **870 tests / 82 files**, all passing, no coverage measurement.
- Android: 331 unit tests recorded locally (6 assumption skips), 0 failures.
