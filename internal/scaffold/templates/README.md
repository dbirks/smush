# Embedded starter templates (generated — do not edit)

Everything in a subdirectory here is a byte-for-byte copy of `examples/<name>/`
in the repository root, produced by `scripts/sync-templates.sh` (called by
`make generate`). Go cannot `go:embed` files from outside the package
directory, so the copy has to live here; `TestTemplatesInSync`
(`internal/scaffold/sync_test.go`) fails the build if the two trees drift.

Rules:

- Never edit a file in this directory: edit `examples/<name>/…` and re-run
  `scripts/sync-templates.sh`.
- `node_modules/`, `dist/` and anything named `.smush*` are excluded from the
  copy, so templates ship sources, manifests, lockfiles, fixtures and tests
  only (EX-01).
- A template is any subdirectory with at least one file. `smush init --list`
  enumerates them; the description comes from the first line of the template's
  `README.md`.
- Each template must contain a top-level `smush.toml` with `id` and `name`
  keys (rewritten by `smush init`) and, if it has JS/TS dependencies, a
  `package.json` object with a top-level `name` key. `workspace:*` dependency
  specs are rewritten to `file:./vendor/smush-sdk/<pkg>.tgz` placeholders that
  `smush sdk install --project <dir>` fills in.

Nothing in a template is ever executed by `smush init`; it only copies files
and rewrites those two manifests.
