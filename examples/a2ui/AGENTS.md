# a2ui

AC-24 evidence, not a UI kit. Keep the privilege story intact when you edit this.

- `capabilities = []` in `smush.toml` is the point of the example: the app must
  keep making **zero** bridge requests. If you add a capability call, you are
  no longer doing AC-24 — say so in `docs/STATUS.md` instead of quietly adding
  a grant.
- Render only the A2UI v1.0 subset listed in `README.md`. A component outside it
  gets the `Unsupported component: <name>` placeholder; never drop a component or
  its children silently, and record what you dropped in `TranslateReport`.
- Do not weaken `src/a2ui.ts`: no `eval`, no `new Function`, no dynamic
  `import`, no URL fetching, no `@call`/`functionCall`, no `on*` keys. Validation
  fails closed; new props go on the allowlist explicitly.
- Keep the budgets (version tag, depth 16, 500 nodes, 4 KiB strings) and keep the
  tests that prove a payload over them is refused.
- Payload actions may only reach handler names `src/main.ts` registers itself.
  Bindings may only read/write the in-memory store.
- Use `@smush/ui` + `@smush/sdk` public APIs only; `@smush/testing` stays in
  `tests/`. Run `pnpm --filter @smush-examples/a2ui typecheck &&
  pnpm --filter @smush-examples/a2ui test`.
- Everything here is mock evidence. Never claim agent, hardware or simulator
  results you did not observe.
