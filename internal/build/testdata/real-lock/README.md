Provenance of pnpm-lock.yaml
============================

Byte-identical copy of this repository's own root `pnpm-lock.yaml` (pnpm v9
workspace lockfile, `lockfileVersion: '9.0'`), taken from `git show
HEAD:pnpm-lock.yaml` while fixing M1-R-005.

It is a fixture only: internal/build/tests parse it with `parsePnpmLock` /
`lockfilePackages` to prove the allow-list comes out of the real file's
`packages:`/`snapshots:` sections and that two-space keys belonging to other
top-level sections (`settings:`, workspace importer paths such as
`packages/preview`, `tooling`, `web`) are never treated as packages.

Nothing installs from it, and it is not used by pnpm: refresh it with
`git show HEAD:pnpm-lock.yaml > internal/build/testdata/real-lock/pnpm-lock.yaml`
when the root lockfile changes.
