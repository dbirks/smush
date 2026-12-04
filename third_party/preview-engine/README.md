# Preview engine build

The manual `preview-engine-build` workflow produces a candidate tarball; it does not install or vendor it. Run 47417624230 (on `2acb369`) produced the tarball the preview now uses: QuickJS-NG 0.18.0, vendored at `packages/preview/vendor/quickjs-emscripten/`, byte-identical to the CI artifact (`docs/reviews/qjs-preview-switch-review.md`).

The source is [quickjs-emscripten PR #287](https://github.com/justjake/quickjs-emscripten/pull/287), fork `DilankaAsiri/quickjs-emscripten`, branch `quickjs-ng-v0.18.0`, commit `0479295d1853367a226fc597dd644b41dcfc6dfd`. The workflow refuses a changed branch head, checks the fork's engine sources against the official v0.18.0 amalgam plus the PR patches, and builds only `@jitl/quickjs-ng-wasmfile-release-sync`. The amalgam ZIP SHA-256 is `6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e`, matching `engines/quickjs/VERSION`.

The compiler runs in `emscripten/emsdk:5.0.1@sha256:c89732ef63a56de5a96395c5a8c1c7904f7420131a045406e6fedc4cbe1cc198` (the multi-platform registry manifest). Host tooling uses Node 22 and upstream's pnpm 10.29.3 with its frozen lockfile. The job builds twice and compares packed bytes; the first dispatch must establish whether this succeeds within the 60-minute limit. It checks the wasm's actual 0.18.0 version literal using the R-01 reader and compares the browser loader's 67-symbol FFI fingerprint with the installed variant. The artifact contains the pnpm tarball, `SHA256SUMS`, and `PREVIEW-BUILD.json`. A mismatch fails the job; investigate rather than bypass the checks.

QuickJS-NG and quickjs-emscripten are MIT licensed; the amalgam also includes Unicode-3.0 notices. Preserve the package LICENSE and the engine notices when vendoring. The Emscripten/LLVM toolchain is Apache-2.0 with LLVM exception and is build-time tooling. Review the upstream PR's attribution and retain it in the vendor provenance. See `docs/research/preview-engine-upgrade.md` for the detailed license analysis.

Before shipping the candidate:

1. Review the workflow run, source changes, artifact contents, checksums, licenses, and reproducibility result. Preserve the build manifest and record per-file hashes and provenance; check the packed dependency on `@jitl/quickjs-ffi-types` is exactly `0.32.0`.
2. Vendor the reviewed tarball under its artifact name (what `SHA256SUMS` lists), as done for 0.18.0: `packages/preview/vendor/quickjs-emscripten/jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz` with `SHA256SUMS` and `PREVIEW-BUILD.json` beside it; point the preview dependency at `file:./vendor/quickjs-emscripten/jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz`. Update the pnpm lockfile and verify its file resolution and integrity with a frozen install and a tamper check. Keep `quickjs-emscripten-core` at 0.32.0.
3. Update the R-01 fixture expectation to 0.18.0, and update the engine-version checker as needed to parse the `file:` lockfile entry while continuing to read the binary version. Run the engine checks and preview tests, including ABI and runtime behavior.
4. Add the embedded artifact and toolchain to the license audit inputs, regenerate `docs/THIRD-PARTY.md` and `NOTICE` using `scripts/license-audit.mjs`, and run the license audit and repository verification. Record observed results in `docs/STATUS.md`.

The tarball's loader and wasm must be kept together. See `docs/research/qjs-preview-ci-build.md` for the proposed normalization, lockfile and R-01 changes and the first-run risks.
