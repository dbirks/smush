# Smush SDK documentation (SDK-06)

Everything an app author needs to write, test, and ship a Smush app without
asking an LLM to guess signatures. The capability reference and the `.d.ts`
files are generated from `protocol/capabilities/*.json` and
`protocol/schemas/*.json`; the guides below are hand-written and only describe
what exists in the code and schemas.

## Index

| Document | What it covers |
| --- | --- |
| [capabilities.md](capabilities.md) | **Generated** capability reference: every bridge method, its grant, targets, offline mode, timeout, limits and error codes. Regenerate with `pnpm sdk:generate`; do not edit by hand. |
| [components.md](components.md) | One section per R-03 UI node type from `ui-tree.v1.json`: props, events, and examples in both raw `@smush/ui` and `@smush/react` form. |
| [errors-and-cancellation.md](errors-and-cancellation.md) | Every `error.v1.json` code, DENIED vs UNAVAILABLE, timeouts, cancellation on teardown, QUOTA limits, stale event revisions. |
| [offline.md](offline.md) | Offline behavior and outbox semantics (J-02): what works offline, which grants work offline, local-only storage. |
| [environments.md](environments.md) | The three environments — device JS, sandbox backend (`@smush/server`), trusted admin (`@smush/client`) — and what each can import and reach. |
| [devices.md](devices.md) | Support matrix (watchOS / iOS / Android) per capability namespace, derived from the registry `targets` fields. |
| [dependencies.md](dependencies.md) | Which npm packages may go into app bundles (pure JS, no Node built-ins, no DOM), how the build rejects them, lockfile requirement. |
| [examples.md](examples.md) | Complete small Hello and Counter apps (`smush.toml` + source) using only implemented APIs. |
| [migration.md](migration.md) | Protocol v1 baseline and the policy for future breaking changes. |

Apps are ordinary project directories with a lockfile (B-01). See
`examples/hello`, `examples/counter` and `examples/counter-react` in the repo
for the starter shapes the docs describe.

## Getting the SDK locally (offline kit)

The SDK kit is a directory of packed `@smush/*` tarballs plus generated docs
and types. Everything below works without internet access.

### `smush sdk pack`

Build and pack the kit from a source checkout:

```sh
smush sdk pack --output ./sdk-kit
```

Prints the kit version and one line per packed package.

### `smush sdk install`

Install a kit into a project's `vendor/smush-sdk` directory and rewrite the
project's `@smush/*` dependencies to point at it:

```sh
smush sdk install --project ./my-app
```

- `--project DIR` — project directory containing `package.json` (required).
- `--kit DIR` — kit directory; defaults to `$SMUSH_SDK_KIT` or the local cache.
- `--force` — allow downgrading an already-installed kit version.

### `smush sdk describe`

Print the embedded capability catalog, filtered by method and/or target:

```sh
smush sdk describe                          # all 53 methods, one line each
smush sdk describe voice.dictate            # one method in full
smush sdk describe voice.dictate --target watchos --json
```

Filters: `--target watchos|ios|android|preview`. Add `--json` to any command
for machine-readable output. Per-method detail includes `grant`, `targets`,
`location` (`device` or `server`; every v1 method is one of the two),
`interaction`, `offline`
(`works`/`queued`/`unavailable`/`platform-dependent`), `timeoutMs`, the
declared `errors` codes, and the description.

## Reading order

1. Read [components.md](components.md) and the generated
   [capabilities.md](capabilities.md) for what you may call.
2. Read [errors-and-cancellation.md](errors-and-cancellation.md) before
   shipping — every call can fail and promises always settle.
3. Read [offline.md](offline.md), [dependencies.md](dependencies.md) and
   [environments.md](environments.md) for runtime constraints.
4. Use `smush sdk describe <method>` in a terminal instead of guessing.
