# M2 independent review

Review of committed HEAD, 2026-12-03. Findings are code-path analyses unless a reproduction is stated. High findings require resolution and re-review before release (SEC-04, T-03).

## Findings

### M2-001 — High — Imports can read files outside the project

`internal/build/policy.go:53`, `internal/build/bundle.go:155`: the resolver intercepts absolute paths but not relative imports, and the metafile post-check never checks resolved file containment. An app entry within the project can import `../../outside.ts`, or an in-project symlink pointing outside, and esbuild includes those host file contents in the generated bundle. `LoadProject` checks only the entry's real path. Resolve every file input to its real path and reject paths outside the authorized project and explicitly authorized SDK kit before reading; prevent symlink races using an appropriate rooted filesystem or equivalent. Add relative traversal and symlink tests, including transitive imports.

### M2-002 — High — Dependency lockfile check does not establish package identity

`internal/build/bundle.go:256`, `internal/build/bundle.go:291`: the check extracts names from any two-space-indented lockfile key and compares only names. A `node_modules` package with a different version or modified contents is accepted whenever that name appears in the lockfile; even an importer directory name can authorize it. Consequently a substituted dependency can be bundled despite the frozen-lockfile policy. Resolve packages against a parsed lockfile and the actual installed version/integrity, and require a verified frozen install in an isolated directory; test substituted versions, contents, and misleading keys.

### M2-003 — Medium — Testing hooks can be deployed

`internal/build/bundle.go:155`, `packages/testing/src/index.ts:7`: no build check rejects `@smush/testing` or `__smushTestingMarker`. An app can include the mock host and its fake bridge in a production bundle, contrary to SDK-01; the marker can also be tree-shaken when only another export is used. Reject the testing package at resolution and reject the marker in final output as defense in depth, including minified builds; test direct and transitive imports and tree shaking.

### M2-004 — Medium — Tree validation recurses before applying limits

`packages/protocol/src/validate.ts:229`, `packages/protocol/src/schema.ts:181`: schema validation recursively walks the entire tree before the depth, count, serialized-size, or cycle checks. A 2,000-level tree well below 1 MiB throws `RangeError: Maximum call stack size exceeded` instead of returning an invalid result; a cyclic object does the same. This can abort a caller processing untrusted data. Bound depth, node count and size before recursive schema evaluation, detect cycles, and make validation return a failure for both cases. Add deeply nested and cyclic regression vectors.

### M2-005 — Medium — Queued events invoke disposed handlers

`packages/ui/src/root.ts:71`, `packages/ui/src/root.ts:88`, `packages/ui/src/root.ts:99`: events capture a handler entry before enqueueing, and `invoke` does not recheck it. If a slow async handler holds the queue, a second accepted event can execute after the node is removed, its handler replaced, or the root unmounted. The old callback can still perform side effects. Revalidate the current instance, revision, mount state and token-to-entry mapping immediately before invocation, cancel queued work on disposal, and test removal and unmount while an earlier handler is blocked.

### M2-006 — Medium — Preview rejects valid-sized build artifacts

`internal/build/bundle.go:51`, `packages/preview/src/embed.ts:120`, `packages/preview/src/protocol/messages.ts:186`: preview builds allow up to 10 MiB (watch builds 2 MiB), but the parent-to-frame load envelope is limited to 1 MiB including JSON escaping, fixtures and manifest. A valid bundle over that transport limit cannot be loaded or previewed. Define a separate bounded bundle transfer protocol or align build and transport limits, retaining the 1 MiB guest bridge limit; test real bundles above 1 MiB and escaping overhead.

### M2-007 — Medium — Preview accepts old commits as the current tree

`packages/preview/src/host.ts:145`: any individually valid commit replaces `currentTree` without checking instance identity or monotonically increasing revision. A delayed or replayed older commit replaces the newer display and semantic snapshot; a tree with a different guest-supplied instance ID is also accepted. Bind a host-assigned instance to each VM and reject commits with an unexpected instance or non-increasing revision; reset that state only when replacing the VM. Test reordered commits and instance replacement.

### M2-008 — Low — Shared conformance vectors omit message types

`protocol/fixtures/README.md:12`: only request, response, event and tree fixtures exist; log, ready, fatal and lifecycle are described but have no fixture files. Implementations can disagree on these message shapes without a shared test failing, contrary to architecture §6.1 and SDK-07. Add canonical positive and negative envelope fixtures for every message type and run them across each runtime, recording actual platform coverage.

## Verified OK

- The console iframe has `sandbox="allow-scripts"`; frame messages check the parent window and origin, while the embed checks the child window and expected opaque origin. These are code inspections, not a proof against browser-specific attacks.
- The C shim sets QuickJS memory and stack limits, uses a monotonic interrupt deadline, bounds messages and pending timers, and frees timer handles on cancellation and shutdown. The preview VM also enforces memory, stack, interrupt and timer limits. These observations do not prove the engine free of memory-safety defects.
- Debug session commands are allowlisted without production eval; device polling and results are bound to device ID, active session and expiry, and command insertion checks expiry again. Snapshot refs are invalidated when preview trees change.
- Existing tests cover deterministic repeat builds, basic Node builtin rejection, event token/node matching and selected malformed protocol fixtures. The review did not establish a prototype-pollution exploit.

## Checks and limits

- All checks and code inspection used a `git archive HEAD` snapshot because the shared working tree has concurrent changes. No working-tree changes were reviewed as HEAD.
- `go test -race ./internal/build/... ./internal/preview/... ./internal/debugsess/...`: all three packages passed.
- `pnpm --filter @smush/runtime test`: 2 files, 28 tests passed. After building workspace prerequisites, `pnpm --filter @smush/protocol --filter @smush/ui --filter @smush/react --filter @smush/preview --filter @smush/tooling test`: 15 files, 131 tests passed. The first combined run failed to resolve unbuilt runtime exports; the rerun passed.
- `scripts/fetch-quickjs.sh && make -C engines/quickjs/shim test`: pinned source fetched and verified; `SUMMARY: 15 cases, 0 failed checks` under ASan/UBSan.
- A Node reproduction of `validateTree` on a 2,000-level tree and separately on a cyclic tree returned `RangeError: Maximum call stack size exceeded`.
- `pnpm --filter @smush/preview test:e2e` initially failed because `dist` was absent. The preview build then passed; browser end-to-end isolation was not run afterward because its checked-in configuration hard-codes ports also potentially used by other workers.
- `docs/STATUS.md` was not changed because this task authorizes only this report. No native hardware or simulator results are claimed. This focused review is not exhaustive; independent native-client authorization and full browser isolation remain unverified.
