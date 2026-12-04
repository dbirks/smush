# Smush top-level build/test targets (T-02, PKG-01).
# Linux is the primary CI platform: `make verify` runs everything that is Linux-compatible.
# Apple, Android and OCI gates are separate targets and separate workflows.
SHELL := /bin/bash

GIT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS    := -s -w -X github.com/dbirks/smush/internal/version.Commit=$(GIT_COMMIT)
GO_BUILD   := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"
OS         := $(shell uname -s)

.PHONY: help deps generate web build test test-go test-ts test-e2e test-engine verify \
        e2e-preview test-android test-apple test-oci vuln secret-scan license-audit clean

help:
	@printf '%s\n' \
	  'deps            pnpm install --frozen-lockfile' \
	  'generate        regenerate SDK types/docs from protocol schemas' \
	  'web             build the admin console and stage it for go:embed' \
	  'build           build bin/smush (pure Go, trimmed, commit stamped)' \
	  'verify          full Linux gate: fmt, go, ts, engine, build, e2e, smoke (SKIP_SMOKE=1 to skip smoke)' \
	  'test            test-go + test-ts' \
	  'test-go         go vet + go test + go test -race' \
	  'test-ts         typecheck + lint + vitest + sdk drift check' \
	  'test-e2e        Playwright browser tests' \
	  'test-engine     native QuickJS-NG shim tests (fetches pinned sources)' \
	  'test-android    Android unit tests + debug APK (needs Android SDK)' \
	  'test-apple      macOS only: XcodeGen + xcodebuild simulator tests' \
	  'test-oci        OCI backend integration tests (build tag oci)' \
	  'vuln            govulncheck at the CI pin (network; not part of verify)' \
	  'secret-scan     gitleaks over unpushed commits + working tree' \
	  'license-audit   classify all dependency licenses, fail on disallowed' \
	  'clean           remove build outputs'

deps:
	pnpm install --frozen-lockfile

generate:
	pnpm sdk:generate

# Build the console and stage the output where internal/web (go:embed) expects it.
# internal/web is owned by another workstream: only copy when that directory already exists.
web:
	pnpm --filter @smush/web build
	@if [ -d internal/web ]; then \
	  rm -rf internal/web/dist; \
	  mkdir -p internal/web/dist; \
	  cp -a web/dist/. internal/web/dist/; \
	  touch internal/web/dist/.keep; \
	  echo "staged web/dist -> internal/web/dist"; \
	  pnpm --filter @smush/preview build; \
	  rm -rf internal/web/preview; \
	  mkdir -p internal/web/preview; \
	  cp -a packages/preview/dist/index.html packages/preview/dist/assets internal/web/preview/; \
	  touch internal/web/preview/.keep; \
	  echo "staged packages/preview/dist -> internal/web/preview"; \
	else \
	  echo "internal/web not present yet; skipped staging"; \
	fi

build: web
	$(GO_BUILD) -o bin/smush ./cmd/smush

test: test-go test-ts

test-go:
	go vet ./...
	go test ./...
	# The race detector needs cgo; release binaries stay CGO_ENABLED=0 (pure Go).
	@if command -v cc >/dev/null 2>&1; then CGO_ENABLED=1 go test -race ./...; else echo "test-go: no C compiler, skipping -race"; fi

test-ts:
	# Workspace packages resolve each other through dist/ type declarations, so build (topologically) first.
	pnpm build
	pnpm typecheck
	pnpm lint
	pnpm test
	pnpm sdk:check

test-e2e:
	pnpm test:e2e

# Out-of-repo deploy + browser preview check (AC-01 / AC-03 / W-02 evidence): packs the SDK
# kit, installs and deploys the examples into a temp dir, serves them with Node removed from
# PATH, and drives the console preview in Chromium. Screenshots: .work-e2e-preview/.
e2e-preview:
	scripts/e2e-preview.sh

test-engine:
	scripts/fetch-quickjs.sh
	$(MAKE) -C engines/quickjs/shim test

verify:
	scripts/verify.sh

test-android:
	cd clients/android && ./gradlew :core:test :app:assembleDebug

# Runs only on macOS hosts; Linux CI cannot build Swift targets (T-02: hosted macOS workflow).
test-apple:
	@if [ "$(OS)" != "Darwin" ]; then \
	  echo "test-apple: macOS-only; runs on the hosted macOS CI runner (.github/workflows/apple-simulator.yml) — skipped on $(OS)"; \
	else \
	  set -e; \
	  scripts/fetch-quickjs.sh; \
	  clients/apple/scripts/sync-engine.sh; \
	  cd clients/apple; \
	  xcodegen generate; \
	  sim="$$(xcrun simctl list devices available -j | python3 -c 'import json,sys;d=json.load(sys.stdin)["devices"];u=[x["udid"] for r in sorted(d,reverse=True) if "iOS" in r for x in d[r] if x.get("isAvailable")];print(u[0] if u else "")')"; \
	  test -n "$$sim" || { echo "test-apple: no available iOS simulator runtime — BLOCKED, not downgraded to build-only" >&2; exit 1; }; \
	  mkdir -p build; \
	  xcodebuild test -project Smush.xcodeproj -scheme SmushCoreTests \
	    -destination "platform=iOS Simulator,id=$$sim" \
	    -resultBundlePath build/SmushCoreTests.xcresult CODE_SIGNING_ALLOWED=NO; \
	fi

test-oci:
	go test -tags oci ./internal/backend/oci/...

# Go vulnerability scan: runs exactly the govulncheck job of .github/workflows/security.yml
# (same pinned version). Needs network to fetch the scanner and the vulnerability DB, so it is
# deliberately NOT a prerequisite of `verify`, which stays offline-capable.
vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...

secret-scan:
	scripts/secret-scan.sh

license-audit:
	node scripts/license-audit.mjs

clean:
	rm -rf bin web/dist packages/*/dist tooling/dist coverage pnpm-audit.json
	find . -maxdepth 3 -type f -name '*.test' -not -path './node_modules/*' -delete
	@echo "clean: left internal/web/dist and engines/quickjs/src alone (staged/embedded assets)"
