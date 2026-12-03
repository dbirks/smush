# Test matrix

| Layer | Command | Where | Status |
|---|---|---|---|
| Go unit + race | `go test ./...` · `go test -race ./...` | linux-core CI, local | pending |
| TS typecheck/lint/unit | `pnpm typecheck` · `pnpm lint` · `pnpm test` | linux-core CI, local | pending |
| Protocol drift | `pnpm sdk:check` | linux-core CI | pending |
| Browser E2E | `pnpm test:e2e` | linux-core CI | pending |
| Android unit + emulator | `make test-android` | android CI | pending |
| Apple simulator | `make test-apple` | apple-simulator CI (hosted macOS) | pending |
| OCI | `make test-oci` | oci-integration CI | pending |
| Security | gitleaks, govulncheck, pnpm audit, license audit | security CI | pending |
| Physical devices | owner-run checklist | owner hardware | blocked (owner) |
