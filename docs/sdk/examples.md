# Complete small examples

Two full apps, the way the starters in `examples/hello` and `examples/counter`
are laid out. Both use only implemented APIs (`device.info`, `log.info`,
`storage.get/set`, `ui.createRoot`, `node`, `Button`, `Text`, `VStack`). The
directory shape is B-01: a normal project with a lockfile, plus `smush.toml`.

A project directory:

```text
my-app/
  smush.toml          # manifest, schema = 1 (protocol/schemas/smush-toml.v1.json)
  package.json        # @smush/* deps, exact versions
  pnpm-lock.yaml      # required by the build (PKG-04)
  tsconfig.json
  vitest.config.ts
  src/main.ts
  tests/main.test.ts
  fixtures/           # optional capability fixtures for preview/tests
```

Create one with `smush init <directory>`; build and ship it with
`smush deploy [path] --device ID` (or `--all`). `smush build --project DIR --json`
builds without deploying (flags: `--minify`, `--target`); `smush deploy` is the
shipping build path and always minifies. Deploying an older generation
(`smush deploy APP_ID --generation N --device ID`) is refused with exit 6 when it
would lower the app's storage schema version — after a backup, re-run it with
`--approve-migration` (G-02).

## Hello

Smallest useful app. It reads `device.info()` and writes one log line — neither
needs a grant — so `capabilities = []` is honest.

`smush.toml`:

```toml
schema = 1
id = "dev.smush.example.hello"
name = "hello"
entry = "src/main.ts"
entry_kind = "script"
targets = ["watchos", "ios", "android", "preview"]
capabilities = []
```

`src/main.ts`:

```ts
import { device, log } from '@smush/sdk';
import { node, ui } from '@smush/ui';

export default async function main(): Promise<void> {
  const info = await device.info();          // { platform, screenClass, ... }
  const root = ui.createRoot();
  root.render(
    node('Screen', { title: 'Hello' }, [
      node('VStack', { spacing: 16, alignment: 'center' }, [
        node('Text', {
          text: 'Hello from Smush', testId: 'greeting',
          style: { fontSize: 'headline', textAlign: 'center' },
        }),
        node('Text', {
          text: `Platform: ${info.platform}`, testId: 'platform',
          style: { fontSize: 'caption', color: 'textSecondary' },
        }),
      ]),
    ]),
  );
  await log.info(`hello ready on ${info.platform} (${info.screenClass})`);
}
```

`package.json` dependencies for this shape:

```json
{
  "dependencies": { "@smush/sdk": "workspace:*", "@smush/ui": "workspace:*" },
  "devDependencies": { "@smush/runtime": "workspace:*", "@smush/testing": "workspace:*" }
}
```

(In a project outside the repo, install the SDK kit instead:
`smush sdk pack --output ./sdk-kit` then `smush sdk install --project ./my-app`,
which points the `@smush/*` deps at `vendor/smush-sdk`.)

Entry contract: the bundle is built as an IIFE that assigns
`globalThis.__smushApp = { kind, default }` (ARCHITECTURE §6.1). With
`entry_kind = "script"`, `default` is a function the host calls once; with
`entry_kind = "react"`, it is a component for the React renderer.

## Counter

Adds local persistence, so the count survives app restarts. Needs one grant:
`storage.local`.

`smush.toml`:

```toml
schema = 1
id = "dev.smush.example.counter"
name = "counter"
entry = "src/main.ts"
entry_kind = "script"
targets = ["watchos", "ios", "android", "preview"]
capabilities = ["storage.local"]
```

`src/main.ts`:

```ts
import { ui, node } from '@smush/ui';
import { storage } from '@smush/sdk';

export default async function main() {
  let count = (await storage.get<number>('count')) ?? 0;
  const root = ui.createRoot();

  async function increment() {
    const next = count + 1;
    await storage.set('count', next);   // await before mutating state you render
    count = next;
    render();
  }

  function render() {
    root.render(node('VStack', { spacing: 8 }, [
      node('Text', { text: String(count), key: 'count', testId: 'count', style: { fontSize: 'title' } }),
      node('Button', { label: 'Increment', onPress: increment, key: 'increment', testId: 'increment' }),
    ]));
  }

  render();
}
```

Notes on the shape of this code:

- `onPress` is a plain function; `@smush/ui` registers it and swaps in the opaque
  handler token (`h<digits>`) when the tree is committed. You never build tokens.
- `key` keeps node identity across re-commits; `testId` is what tests and
  `smush ui tap` select on.
- Writes are awaited before the state is considered durable, and the UI is
  re-rendered after. Persisting before acknowledging is the R-04 rule.
- `storage.get<number>('count')` returns `undefined` for a missing key — the
  `?? 0` is the whole bootstrap story.

`tests/main.test.ts` pattern (mock host, deterministic clock, no network):

```ts
import { createMockHost, memoryFakes } from '@smush/testing';
// Drive the same bridge the native hosts use, then assert on storage.
```

See `examples/hello/tests/main.test.ts` and `examples/counter/tests/` for the
working versions, including the shared `harness.ts`.

## Counter in React

`examples/counter-react` is the same app with `@smush/react`: `entry_kind =
"react"`, host components imported as JSX, and the same
`@smush/sdk` namespaces. `@smush/react` depends on `@smush/ui`; the SDK never
depends on React (SDK-01), so both models call exactly the same bridge.

```tsx
import { useState } from 'react';
import { Screen, VStack, Text, Button } from '@smush/react';
import { storage } from '@smush/sdk';

export default function Counter() {
  const [count, setCount] = useState(0);
  async function increment() {
    const next = count + 1;
    await storage.set('count', next);
    setCount(next);
  }
  return (
    <Screen title="Counter">
      <VStack spacing={8}>
        <Text testId="count" style={{ fontSize: 'title' }}>{String(count)}</Text>
        <Button label="Increment" testId="increment" onPress={increment} />
      </VStack>
    </Screen>
  );
}
```

Load the persisted value in a mount-time effect rather than in the component
body: the render path must not await. The real starter
(`examples/counter-react`) additionally reports load/save failures through a
`SmushError` code and guards double-submits with a `useRef` flag, because a tap
can arrive while the previous write is still in flight.

It also lists `react` (19.3.1) and `@smush/react` as dependencies — one React copy
per bundle, reconciler pinned to match.

## What these examples deliberately avoid

- No `fetch`, no `XMLHttpRequest`, no DOM: not present in the guest
  ([dependencies.md](dependencies.md)).
- No voice, jobs, AI, connections or outbox calls: each needs a grant and a
  server-side setup that starter apps must not fake. The larger starters
  (`idea-inbox`, `research`, `homelab`, `backend-demo`, `launcher`, `oci-demo`,
  EX-01) show those, each with its own `smush.toml` grants and fixtures.
- No `any` on wire types and no hand-written capability types: generated types
  from `@smush/protocol` are the source of truth (SDK-03).
- No claims of hardware behavior. `@smush/testing` mocks prove the contract; the
  device matrix lives in [devices.md](devices.md).

## Running an example locally

```sh
smush serve                                     # admin + preview listeners
smush preview start dev.smush.example.counter   # prints a session id
smush ui snapshot --session SESSION_ID          # semantic tree + refs (e1, e2, …)
smush ui tap --session SESSION_ID e2            # press a node by its snapshot ref
smush ui logs --session SESSION_ID              # app log ring
```

Refs come from a snapshot and go stale when the tree changes (`ref is stale;
take a new snapshot`). Every `smush ui`/`smush debug` command needs `--session`.

`smush sdk describe <method>` answers "what are this method's args, grant,
targets, offline mode, timeout and errors?" offline, from the binary — use it
instead of guessing a signature (see [README.md](README.md)).
