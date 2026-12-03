# M8–M9 independent review

Review of committed HEAD, 2026-12-03. Findings are code-path analyses unless a reproduction is stated. High findings require resolution and re-review before release (SEC-04, T-03).

## Findings

### M8-001 — High — CLI sends administrator credentials over remote HTTP

`internal/cli/client.go:35`, `internal/cli/client.go:42`, `internal/cli/cmd_deploy.go:206`: `--server` is not checked for HTTPS or a loopback HTTP destination before the bearer token is sent; login verification and generation upload also use these paths. A mistyped `http://` LAN URL exposes the reusable admin token to a network observer. Validate server URLs centrally before credentials or request bodies are sent, permit HTTP only for literal loopback or securely resolved loopback destinations, reject userinfo and unsafe schemes, and apply the same policy to redirects and multipart uploads. Test remote HTTP, loopback, HTTPS, and HTTPS-to-HTTP redirects.

### M8-002 — High — Preview driver token is exposed in process arguments

`internal/cli/cmd_preview.go:139`, `scripts/preview-driver.mjs:5`: the one-time driver token is passed as a command-line argument. A local user able to inspect process arguments can race redemption and obtain the session-bound browser credential before the driver redeems it. Pass the token through a private inherited pipe or standard input, close it after reading, and test that it is absent from arguments and diagnostics.

### M8-003 — Medium — Documented agent creation workflow is absent

`README.md:1`, `AGENTS.md:1`, `internal/cli/root.go:45`: README and AGENTS contain no create/build/deploy/preview walkthrough, and the committed CLI has no `init`, `build`, or `skills` command or embedded scaffold/skills packages. In a fresh temporary directory with the built binary and a running loopback server, each of `smush init`, `smush build`, and `smush skills install` returned unknown command, exit 2. An agent cannot create the requested app or proceed to deploy and verify it from the supplied instructions. Implement the versioned starter and skill installation and a discoverable build workflow, then document authentication, project creation, build, registration, deployment, preview and semantic verification end to end; exercise it outside the repository with the shipped binary and SDK kit.

### M8-004 — Medium — SDK installation follows project symlinks outside the project

`internal/sdkkit/install.go:109`, `internal/sdkkit/install.go:140`, `internal/sdkkit/install.go:162`: `vendor/smush-sdk` and its files are opened with ordinary path operations that follow symlinks. Installing into a project containing a symlinked vendor directory or tarball can overwrite files outside that project; `package.json` is likewise followed. Use rooted, no-follow operations for all destination components and atomic replacement of regular files; reject symlinks and test both directory and final-file escapes.

### M9-001 — Medium — Fixture-directory allowlist suppresses unrelated secrets

`.gitleaks.toml:26`: the global path allowlist excludes every finding in every file beneath `protocol/fixtures/dpop/`, not just the known fake keys. A real credential accidentally added to any present or future file there is silently ignored by both history and tree scans. Replace the directory wildcard with narrowly scoped exact fixture paths and preferably exact fake matches or fingerprints, and test that a synthetic secret in a different file in that directory fails scanning.

### M9-002 — Medium — Failed smoke tests can print the bootstrap credential in CI

`internal/cli/cmd_serve.go:124`, `scripts/verify.sh:58`, `scripts/verify.sh:65`: a loopback server prints its bootstrap token even when stderr is redirected; the smoke test captures both streams and prints the first 40 log lines on startup failure or timeout. A failed CI run can therefore publish the live one-time token in logs. Capture bootstrap material separately in a private file or suppress/redact it before printing diagnostics, and add a failure-path test using an obviously fake sentinel token. Do not upload credential-bearing diagnostic directories.

### M9-003 — Medium — Release instructions use an unsupported server flag

`docs/RELEASE-CHECKLIST.md:62`, `internal/cli/cmd_serve.go:141`: the hardware verification command specifies `--public-url`, but `smush serve --help` and its flag registration do not provide that flag. An owner following the checklist stops at an unknown-flag error before hardware testing. Implement and validate the flag or document the actual supported public URL configuration, then execute the documented setup on an appropriate test host and record the result.

## Verified OK

- Login writes the token through a temporary file chmod 0600 and renames it; token reading rejects group/other permission bits on non-Windows. This inspection does not establish safety against every filesystem race.
- Inspected workflow action references use full 40-character SHAs and workflow-level `contents: read`; the PR-triggered Linux workflow uses `pull_request`, not `pull_request_target`. No repository secrets are referenced in the inspected workflows. This is not proof against every malicious PR or dependency attack.
- The release checklist labels the release prototype and explicitly leaves physical hardware and signing gates open; no hardware or simulator run was performed here. LICENSE, NOTICE and a generated third-party inventory exist, but full redistribution notice completeness was not independently established.

## Checks and limits

- Inspection and commands used a `git archive HEAD` snapshot; this report alone was written to the shared tree. `docs/STATUS.md` was not changed because the task authorizes only this report.
- `make build`: passed; built the web console and `bin/smush` in the snapshot.
- `go test ./internal/cli/... ./internal/doctor/... ./internal/sdkkit/...`: all three packages passed. `go test -race ./internal/cli/... ./internal/doctor/... ./internal/sdkkit/...`: all three passed. `go vet ./internal/cli/... ./internal/doctor/... ./internal/sdkkit/...`: passed with no output. `gofmt -l internal/cli internal/doctor internal/sdkkit`: no output.
- Started the built server with temporary data on random loopback ports and stopped its recorded PID. In a separate temporary directory, `smush init`, `smush build`, and `smush skills install` each returned unknown command and exit 2. The flow stopped at creation; deployment, browser preview and semantic verification were not exercised.
- Full `make verify`, CI execution, artifact inspection, secret scanning and performance measurements were not run. The snapshot has no Git metadata, which these repository scripts require. No claims are made about actual hardware, simulator, signing, or release artifacts. This focused review is not exhaustive.
