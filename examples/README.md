# Example apps

Eight starters, all built by CI and all runnable in the preview. They are the
templates `smush init <name> --template <name>` copies (EX-01), so each one is a
complete, self-contained project: manifest, source, tests, fixtures, README and
its own `AGENTS.md`.

| Example | Entry | Shows | Capabilities declared |
| --- | --- | --- | --- |
| `hello` | script | one screen, `device.info`, a log line | – (grant-free calls only) |
| `counter` | script | the raw-TypeScript model from SDK-02, persisted count | `storage.local` |
| `counter-react` | react | the same counter in React, same `testId`s (AC-26) | `storage.local` |
| `idea-inbox` | react | dictate → insert → haptic → outbox, offline-safe, no double submit | `storage.db`, `voice.dictate`, `outbox`, `jobs.submit` |
| `research` | react | durable job + 2 s foreground polling, fake provider | `jobs.submit` |
| `homelab` | script | brokered external request, config schema, secret alias | `connections` |
| `launcher` | react | list/open installed apps (`launcher = true`) | `launcher` |
| `backend-demo` | script + `wasm-js` backend | HTTP handler + app store, UI↔backend test | `backend` |

`oci-demo` is not a template: it is a Go rootless-service demo without a
`smush.toml`, so the scaffold skips it.

## Checking them

```bash
scripts/check-examples.sh              # typecheck + tests + bundle gate for all
scripts/check-examples.sh hello        # or just one
```

The gate runs `pnpm --filter @smush-examples/<name> typecheck` and `test`, then
bundles every app with the options documented in `docs/ARCHITECTURE.md` §8 and
scans the output for Node builtins. It uses `smush build --project … --json`
when that command exists; until it does, it runs esbuild 0.28.2 with the same
options. Sizes today (unminified, `NODE_ENV=production`): script apps ≈215 KB,
react apps ≈737 KB, the WASM backend 2.1 KB — all inside the 2 MiB watch limit,
and most of the script-app floor is the generated capability registry in
`@smush/protocol`.

### How `@smush/*` resolves when you build

In this workspace the examples' `node_modules/@smush/*` are pnpm links into
`packages/`, which is fine for `tsc`, `vitest` and the esbuild fallback above —
but it is **not** what a deployed build uses. `internal/build` rejects any bundle
input whose realpath leaves the project directory (`import escapes project: …;
the resolved file is outside the project directory (B-02)`), so a Go build of a
bare checkout fails by design. Deploy-time builds resolve the SDK from a kit
installed inside the project (`vendor/smush-sdk`), which is the second
authorized root:

```bash
smush sdk pack --output ./sdk-kit
smush sdk install --project examples/hello
smush build --project examples/hello --json
```

Do not "fix" the containment policy to accept workspace links: it is the rule
that keeps an uploaded project from reading files outside its own directory.

## Rules the examples follow

- Reverse-DNS ids (`dev.smush.example.<name>`), explicit `entry_kind`, explicit
  `targets`, and a capability list containing exactly what the app calls — in the
  grantable form (`storage.db`, `voice.dictate`, …). Always-allowed methods
  (`device.info`, `config.get`, `haptics.play`, `log.*`, `navigation.push`) are
  not declared, because granting them would be rejected as unknown capabilities.
- Layouts stay watch-friendly: a few nodes, big buttons, short text, ≤ 5 list rows.
- Tests drive the app over the mock guest bridge (`@smush/testing`'s `createMockHost`
  + `memoryFakes`): real interactions, assertions on the committed UI tree and on
  the bridge calls. Mock answers are mock evidence — no hardware or simulator claims.
- `<project>/fixtures/preview.json` holds the host answers the tests use (config values,
  dictation text, job outcomes), so preview and tests read from one place.
- No Node builtins, no DOM, no `fetch`, no `Date.now()`-derived ids, no npm
  dependencies beyond the pinned workspace packages and React 19.3.1.

## Creating a project from one of these

```bash
smush init idea-inbox --template idea-inbox    # copies the template, no overwrites
cd idea-inbox && pnpm install
smush apps validate --project . --json
smush preview start dev.smush.example.idea-inbox --profile watch --json
```
