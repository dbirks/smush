# a2ui — an agent-generated interface, rendered without privileges

`a2ui` is the stretch starter from EX-01 and the AC-24 evidence for it: an
**assistant** hands the app a declarative A2UI message, and the app renders it.
The interesting part is not the layout, it is what the layout *cannot* do. The
app declares `capabilities = []`, requests nothing from the host at runtime
(zero bridge calls — the tests assert it), never fetches a URL, and never
compiles or eval's anything from the payload. An agent can choose the widgets;
it cannot choose what the app is allowed to do.

**Spec used:** A2UI **v1.0** (current public version at the time of writing),
<https://a2ui.org/specification/v1.0-a2ui/> — component names from the v1.0
**Basic Catalog**,
<https://a2ui.org/specification/v1_0/catalogs/basic/catalog.json>
(see also <https://a2ui.org/concepts/messages/>). The version and the component
list were taken from those pages by a web search on the day this example was
written; if you are reading this offline and cannot reach a2ui.org, treat the
subset below as "A2UI-lite" and do not assume it still matches v1.0. This
starter renders a documented *subset* of that catalog, not all of A2UI;
everything outside the subset is refused or shown as unsupported, never silently
dropped.

## Supported subset

| A2UI v1.0 component | Smush node | Notes |
| --- | --- | --- |
| `Text` | `Text` | `text` literal or `{"@path": …}`; `variant` → `style.fontSize` |
| `Column` | `VStack` | `align` → `alignment` (`start/center/end/stretch`) |
| `Row` | `HStack` | as above |
| `Card` | `VStack` (padded, `background: surface`, rounded) | one `child`, as the catalog requires |
| `List` | `List` | static `children` id list only |
| `Divider` | `Divider` | |
| `TextField` | `TextInput` | `label`/`placeholder`; `value` binding gets a change handler |
| `Button` | `Button` | label from its `child` `Text`; `variant: primary` → `role: primary` |

Everything else in the catalog — `Image`, `Icon`, `Video`, `AudioPlayer`,
`Tabs`, `Modal`, `CheckBox`, `ChoicePicker`, `Slider`, `DateTimeInput` — plus
any unknown name renders a visible `Unsupported component: <name>` line. Props
the catalog defines but Smush cannot express (`weight`, `justify`, `List
direction`, `Divider axis`, `TextField variant`) are accepted with no effect;
anything else is recorded as `prop:<Component>.<key>:<id>` rather than quietly
changing the layout. Children of an unsupported component are not rendered and
are reported as `unsupported-child:<id>-><child>`, so nothing disappears
silently.

Payload envelope: a v1.0 `createSurface` or `updateComponents` message with a
**flat** `components` list (one `id: "root"`, children by id) and an optional
`dataModel` — exactly the shape in the v1.0 schemas.

## What a payload cannot do

`src/a2ui.ts` validates before it renders, and fails closed with an
`A2uiError` whose `code` is one of `version`, `shape`, `budget`, `unsafe`,
`reference`:

- **version** — `version` must be present and `"1.0"`; foreign or missing
  versions are rejected, not guessed at.
- **unsafe** — any key matching `on[a-z]*` (`onClick`, `onSubmit`, …),
  `script*`, `html*`/`innerHTML`/`outerHTML`/`srcdoc`, `style`, `css`,
  `url*`/`uri`/`href`/`src*`/`source`/`link`/`template`/`frame`/`iframe`,
  `import`, `require`, `eval*`, `exec*`, `code`, `expr*`, `fn`, `fun`, `func*`,
  `call*`, `handler*`, `callback*`, `fetch*`, `websocket`, `constructor`,
  `prototype`, `__proto__` — at any depth, in the data model too. Also any
  string value naming a script or local-resource scheme (`javascript:`,
  `vbscript:`, `data:`, `blob:`, `file:`, `view-source:`) or containing
  `<script` / `eval(` / `new Function(`, and any `{"@call": …}` binding,
  `action.functionCall`, or a `Surface` component. Nothing is compiled or eval'd
  along the way: the translator only reads known keys and calls functions the
  *app* handed it.
- **budget** — depth ≤ 16 (the Smush wire allows 32), ≤ 500 payload JSON nodes
  and ≤ 500 emitted UI nodes, every string ≤ 4 KiB in UTF-8 bytes (local writes
  are clamped to the same cap with `clampBytes`, never mid-surrogate).
- **shape / reference** — components must be objects with simple ids, no
  duplicates, a `root` component, resolvable references, no cycles, no orphan
  definitions (dropped and reported).

Actions: a `Button` may only carry `action.event.name`, and only names the app
registered. `fixtures/agent-ui.json` asks for `submit`; `src/main.ts` maps that
to one closure that stores the text in memory and re-renders. Any other action
name renders the button **disabled** and is recorded as
`action:<name>:<id>` — visible, and it reaches nothing. Bindings read and write
an in-memory `Map` seeded from the payload's own `dataModel`; there is no
`storage`, no `net`, no `ai.*`, no `connections.*` on this path.

If the whole payload is refused, the app shows why: a `Screen` with the error
code and message (`refused-reason` testId), rather than a blank view.

## Layout

```
smush.toml                 manifest (schema 1, capabilities = [])
package.json               workspace package, same deps as examples/hello
tsconfig.json / vitest.config.ts     standard example configs (resolveJsonModule is on)
src/main.ts                entry point: local state + the one `submit` action
src/a2ui.ts                translator: validate, map, report
fixtures/agent-ui.json     a sample agent payload (card, text, field, button, list, + Tabs it cannot get)
tests/harness.ts           mock-host boot, bridge helpers, direct translator door
tests/a2ui.test.ts         17 checks: mapping, placeholders, refusals, zero bridge calls
AGENTS.md                  rules for anyone editing this example
```

## Build, test, preview

```bash
pnpm --filter ./examples/a2ui typecheck
pnpm --filter ./examples/a2ui test
scripts/check-examples.sh a2ui        # typecheck + tests + the bundle gate
smush init a2ui --template a2ui       # after scripts/sync-templates.sh has run
smush deploy dev.smush.example.a2ui --generation 1 --device DEVICE_ID --json
smush preview start dev.smush.example.a2ui --profile watch --json
```

What was actually observed while writing this: `pnpm --filter ./examples/a2ui
typecheck` and `test` pass (17 tests, all mock-host evidence), and
`scripts/check-examples.sh a2ui` bundles the app — 37,511 UI bytes, no Node
builtin imports. The bundle gate runs esbuild 0.28.2 with the §8 options, and
this CLI build does register `smush build` and `smush apps validate` (plus
`smush apps inspect`), so the commands above are runnable rather than a
description of a future CLI — but the `deploy` / `preview` lines are the
documented shape, not a result. Deploying, previewing and running this on a
device or simulator has **not** been verified.

A new example must also be synced into the embedded template tree
(`scripts/sync-templates.sh`, which writes `internal/scaffold/templates/a2ui/`).
That directory is outside this example's ownership, so it was **not** touched
here; until it is synced, `go test ./internal/scaffold` reports
`drift: templates/a2ui (source entry not copied)`.

## Deliberately not here

- No A2UI **renderer-side functions**: `@call`, `openUrl`, `formatString`,
  `regex` and friends execute code, so this renderer refuses them instead of
  implementing them. A follow-up could allow a fixed, app-approved function
  list (never a payload-chosen one).
- No media components: an agent-chosen `Image.url` is a network request the app
  did not ask for, and `net.fetch` would need a grant.
- No dynamic list templates (`ChildList` object form), no two-way binding beyond
  text fields, no multiple surfaces, no `sendDataModel`, no A2A/MCP transport —
  the payload is a file in the project, not a live agent session.
- Nothing here is hardware evidence: the app was rendered through
  `@smush/testing`'s mock host only.
