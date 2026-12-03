# Components (R-03)

Every UI node type defined in `protocol/schemas/ui-tree.v1.json`, with its
props, events, and an example in both raw `@smush/ui` and `@smush/react` form.
The schema is canonical; this page mirrors it.

## How the tree works

- Apps commit the **whole tree** on every render (`ui-tree.v1.json`, R-02):
  `{protocol: 1, instanceId, revision, root}`. There is no patch format in v1.
- Each node is `{id, type, props, children}`. You build nodes with
  `node(type, props?, children?)` from `@smush/ui`; ids are derived from the
  tree position plus the `key` prop, so stable `key`s give stable ids.
- Host limits (enforced outside the schema): depth ≤ 32, node count ≤ 500
  (watch) / ≤ 2000 (phone), serialized commit ≤ 256 KiB (watch), unique node
  ids. Handler props carry opaque tokens `h<digits>` — functions never cross
  the wire.
- Raw apps mount with `ui.createRoot()` + `root.render(vnode)` (or `mount(vnode)`
  for a shared default root). React apps default-export a component;
  `@smush/react` imports `react` and `react-reconciler` (pinned to React
  19.3.1) and produces the same wire tree. The SDK itself does not depend on
  JSX or React.

### Common props (every node type)

| Prop | Type | Notes |
| --- | --- | --- |
| `key` | `string` ≤128 | Makes the node id stable across renders. |
| `accessibilityLabel` | `string` | Read by platform a11y. |
| `accessibilityHint` | `string` | Action hint. |
| `testId` | `string` ≤64 | Handle for tests and the preview driver. |
| `hidden` | `boolean` | Node stays in the tree but is not shown/hit-tested. |
| `style` | object | Portable design tokens only (below). |

### Style tokens (`style` object)

Arbitrary CSS-like styling is not portable; the schema allows only:

| Key | Values |
| --- | --- |
| `color`, `background` | Design tokens `primary`, `secondary`, `accent`, `danger`, `success`, `warning`, `muted`, `background`, `surface`, `text`, `textSecondary`, or `#RRGGBB` / `#RRGGBBAA` |
| `padding`, `paddingH`, `paddingV` | number 0–64 |
| `cornerRadius` | number 0–64 |
| `fontSize` | `caption`, `footnote`, `body`, `headline`, `title`, `largeTitle` |
| `fontWeight` | `regular`, `medium`, `semibold`, `bold` |
| `textAlign` | `leading`, `center`, `trailing` |
| `flex` | number 0–12 |
| `align` | `leading`, `center`, `trailing`, `stretch` |
| `opacity` | number 0–1 |

### Events

Events arrive as `ui-event.v1` messages `{instanceId, revision, nodeId,
eventType, handlerId, payload?}` and are dispatched to the registered handler.
Handler prop → event type, and the payload each event carries:

| Prop | Event | Payload |
| --- | --- | --- |
| `onPress` | `press` | none |
| `onChange` | `change` | `{value: string \| number}` |
| `onSubmit` | `submit` | `{value: string}` |
| `onToggle` | `toggle` | `{value: boolean}` |
| `onDismiss` | `dismiss` | none |
| `onEndReached` | `endReached` | none |

Handlers run serialized per root (a slow handler cannot let a later tap overtake
it). Stale revisions are dropped — see
[errors-and-cancellation.md](errors-and-cancellation.md#stale-event-revisions).

Unsupported primitives render explicit diagnostics in dev and a safe fallback
in production; hosts never silently claim feature parity (R-03).

---

## Screen

Root of one page. Exactly one `Screen` (or a stack container) per commit.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `title` | `string` | no | Shown in the platform chrome / navigation bar. |

```ts
// raw @smush/ui
import { node, ui } from "@smush/ui";
const root = ui.createRoot();
root.render(
  node("Screen", { title: "Today" }, [
    node("Text", { text: "All clear", style: { fontSize: "headline" } }),
  ]),
);
```

```tsx
// @smush/react (app entry default-exports the component)
import { Screen, Text } from "@smush/react";
export default function App() {
  return (
    <Screen title="Today">
      <Text style={{ fontSize: "headline" }}>All clear</Text>
    </Screen>
  );
}
```

## VStack / HStack / ZStack

Layout containers. Same props for all three; `VStack` stacks vertically,
`HStack` horizontally, `ZStack` overlays children in order.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `spacing` | `number` 0–64 | no | Gap between children. |
| `alignment` | `leading`\|`center`\|`trailing`\|`top`\|`bottom`\|`stretch` | no | Cross-axis alignment. |

```ts
import { node, ui } from "@smush/ui";
ui.createRoot().render(
  node("Screen", {}, [
    node("VStack", { spacing: 8, alignment: "center" }, [
      node("Text", { text: "Up" }),
      node("Text", { text: "Down" }),
    ]),
  ]),
);
```

```tsx
import { Screen, Text, VStack } from "@smush/react";
export default function App() {
  return (
    <Screen>
      <VStack spacing={8} alignment="center">
        <Text>Up</Text>
        <Text>Down</Text>
      </VStack>
    </Screen>
  );
}
```

## ScrollView

Scrollable container. On watch, scrolling maps to the Digital Crown.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `axis` | `vertical`\|`horizontal` | no | Default `vertical`. |

```ts
import { node, ui } from "@smush/ui";
ui.createRoot().render(
  node("Screen", {}, [
    node("ScrollView", { axis: "vertical" }, [
      node("Text", { text: "Long content…" }),
    ]),
  ]),
);
```

```tsx
import { Screen, ScrollView, Text } from "@smush/react";
export default function App() {
  return (
    <Screen>
      <ScrollView axis="vertical">
        <Text>Long content…</Text>
      </ScrollView>
    </Screen>
  );
}
```

## Text

A single text run. Children are not allowed in the wire format; in React you
may pass a string child and the reconciler moves it into `text`.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `text` | `string` ≤4096 | **yes** | The string to show. |
| `lineLimit` | `int` 1–100 | no | Truncates with the platform indicator. |

```ts
import { node, ui } from "@smush/ui";
ui.createRoot().render(
  node("Screen", { title: "Note" }, [
    node("Text", {
      text: "Buy milk",
      lineLimit: 2,
      style: { fontSize: "body", textAlign: "leading" },
    }),
  ]),
);
```

```tsx
import { Screen, Text } from "@smush/react";
export default function App() {
  return (
    <Screen title="Note">
      <Text lineLimit={2} style={{ fontSize: "body" }}>Buy milk</Text>
    </Screen>
  );
}
```

## Button

Pressable control. Event: `press` (no payload).

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `label` | `string` | no | Visible text. In React, a string child becomes the label. |
| `icon` | `string` ≤64 | no | Icon name shown with the label. |
| `role` | `default`\|`primary`\|`destructive`\|`cancel` | no | Platform styling cue. |
| `disabled` | `boolean` | no | Greyed out; host refuses synthetic taps with DENIED. |
| `onPress` | `handler` | no | Called with no payload. |

```ts
import { node, ui } from "@smush/ui";
async function save() { /* … */ }
ui.createRoot().render(
  node("Screen", {}, [
    node("Button", {
      label: "Save", role: "primary", testId: "save", onPress: save,
    }),
  ]),
);
```

```tsx
import { Button, Screen } from "@smush/react";
export default function App() {
  async function save() { /* … */ }
  return (
    <Screen>
      <Button role="primary" testId="save" onPress={save}>Save</Button>
    </Screen>
  );
}
```

## Icon

A glyph from the stable icon set. Children not allowed.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `name` | enum | **yes** | `mic`, `check`, `close`, `plus`, `minus`, `trash`, `gear`, `back`, `forward`, `home`, `list`, `star`, `heart`, `info`, `warning`, `error`, `refresh`, `send`, `search`, `play`, `pause`, `stop`, `cloud`, `cloud-off`, `lock`, `unlock`, `user`, `bolt`, `clock` |
| `size` | `number` 8–96 | no | Point size. |

```ts
import { node, ui } from "@smush/ui";
ui.createRoot().render(
  node("Screen", {}, [
    node("HStack", { spacing: 4 }, [
      node("Icon", { name: "cloud-off", size: 20, accessibilityLabel: "Offline" }),
      node("Text", { text: "Offline" }),
    ]),
  ]),
);
```

```tsx
import { HStack, Icon, Screen, Text } from "@smush/react";
export default function App() {
  return (
    <Screen>
      <HStack spacing={4}>
        <Icon name="cloud-off" size={20} accessibilityLabel="Offline" />
        <Text>Offline</Text>
      </HStack>
    </Screen>
  );
}
```

## Image

Displays an asset bundled with the app (B-03 asset set), never remote URLs.
Children not allowed.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `asset` | `string` | **yes** | Path within the manifest's declared assets. |
| `width` | `number` 1–2048 | no | |
| `height` | `number` 1–2048 | no | |
| `fit` | `contain`\|`cover` | no | Scaling mode. |

```ts
import { node, ui } from "@smush/ui";
ui.createRoot().render(
  node("Screen", {}, [
    node("Image", { asset: "img/logo.png", width: 96, height: 96, fit: "contain" }),
  ]),
);
```

```tsx
import { Image, Screen } from "@smush/react";
export default function App() {
  return (
    <Screen>
      <Image asset="img/logo.png" width={96} height={96} fit="contain" />
    </Screen>
  );
}
```

## List

Bounded, virtualized row container. Event: `endReached` (no payload) fires when
the user scrolls near the bottom — fetch the next page there.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `onEndReached` | `handler` | no | Load-more signal. |

```ts
import { node, ui } from "@smush/ui";
function more() { /* load next page */ }
ui.createRoot().render(
  node("Screen", {}, [
    node("List", { onEndReached: more }, page.map((t, i) =>
      node("Text", { key: `row-${t.id}`, text: t.title }))),
  ]),
);
```

```tsx
import { List, Screen, Text } from "@smush/react";
export default function App({ page }: { page: { id: string; title: string }[] }) {
  function more() { /* load next page */ }
  return (
    <Screen>
      <List onEndReached={more}>
        {page.map(t => <Text key={`row-${t.id}`}>{t.title}</Text>)}
      </List>
    </Screen>
  );
}
```

## Divider / Spacer

Decoration and flex space. Only common props; no children.
`Spacer` expands to fill free space in the enclosing stack (use `style.flex`
for weighted distribution).

```ts
import { node, ui } from "@smush/ui";
ui.createRoot().render(
  node("Screen", {}, [
    node("Text", { text: "Top" }),
    node("Divider", {}),
    node("Spacer", {}),
    node("Text", { text: "Bottom" }),
  ]),
);
```

```tsx
import { Divider, Screen, Spacer, Text } from "@smush/react";
export default function App() {
  return (
    <Screen>
      <Text>Top</Text>
      <Divider />
      <Spacer />
      <Text>Bottom</Text>
    </Screen>
  );
}
```

## TextInput

Editable text. Events: `change` (`{value: string}`) on each edit, `submit`
(`{value: string}`) on Enter/go. Children not allowed.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `value` | `string` ≤4096 | no | Controlled value. |
| `placeholder` | `string` | no | |
| `multiline` | `boolean` | no | Enables newline entry. |
| `maxLength` | `int` 1–4096 | no | Host-enforced. |
| `dictation` | `boolean` | no | Prefer native dictation entry (watch). |
| `onChange` | `handler` | no | Payload `{value: string}`. |
| `onSubmit` | `handler` | no | Payload `{value: string}`. |

```ts
import { node, ui } from "@smush/ui";
let draft = "";
function onSubmit(p?: { value?: string | number | boolean }) {
  draft = String(p?.value ?? ""); /* save it */
}
ui.createRoot().render(
  node("Screen", { title: "Capture" }, [
    node("TextInput", { placeholder: "Type…", maxLength: 500, dictation: true, onSubmit }),
  ]),
);
```

```tsx
import { Screen, TextInput } from "@smush/react";
export default function App() {
  function onSubmit(p?: { value?: string }) { /* save p?.value */ }
  return (
    <Screen title="Capture">
      <TextInput placeholder="Type…" maxLength={500} dictation onSubmit={onSubmit} />
    </Screen>
  );
}
```

## Toggle

Switch. Event: `toggle` (`{value: boolean}`) — the new state, already applied
by the platform widget; persist it yourself.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `value` | `boolean` | **yes** | Controlled state. |
| `label` | `string` | no | |
| `disabled` | `boolean` | no | |
| `onToggle` | `handler` | no | Payload `{value: boolean}`. |

```ts
import { node, ui } from "@smush/ui";
let on = false;
function render() {
  ui.createRoot().render(node("Screen", {}, [
    node("Toggle", { label: "Notifications", value: on,
      onToggle: (p) => { on = Boolean(p?.value); render(); } }),
  ]));
}
render();
```

```tsx
import { Screen, Toggle } from "@smush/react";
import { useState } from "react";
export default function App() {
  const [on, setOn] = useState(false);
  return (
    <Screen>
      <Toggle label="Notifications" value={on} onToggle={(p) => setOn(Boolean(p?.value))} />
    </Screen>
  );
}
```

## Picker

Single-choice list. Event: `change` (`{value: string}` = chosen option value).
Children not allowed.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `options` | `{value: string, label: string}[]` ≤100 | **yes** | |
| `value` | `string` ≤256 | no | Selected option value. |
| `label` | `string` | no | Field label. |
| `onChange` | `handler` | no | Payload `{value: string}`. |

```ts
import { node, ui } from "@smush/ui";
const size = { options: [{ value: "s", label: "Small" }, { value: "l", label: "Large" }] };
ui.createRoot().render(
  node("Screen", {}, [
    node("Picker", { ...size, value: "s", label: "Size",
      onChange: (p) => console.log("picked", p?.value) }),
  ]),
);
```

```tsx
import { Picker, Screen } from "@smush/react";
export default function App() {
  const options = [{ value: "s", label: "Small" }, { value: "l", label: "Large" }];
  return (
    <Screen>
      <Picker label="Size" value="s" options={options} onChange={(p) => console.log("picked", p?.value)} />
    </Screen>
  );
}
```

## Slider

Numeric drag control. On watch the Digital Crown drives it. Event: `change`
(`{value: number}`). Children not allowed.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `value` | `number` | **yes** | Current value. |
| `min` | `number` | no | |
| `max` | `number` | no | |
| `step` | `number` >0 | no | Snap increment. |
| `label` | `string` | no | |
| `onChange` | `handler` | no | Payload `{value: number}`. |

```ts
import { node, ui } from "@smush/ui";
ui.createRoot().render(
  node("Screen", {}, [
    node("Slider", { label: "Volume", value: 5, min: 0, max: 10, step: 1,
      onChange: (p) => console.log("vol", p?.value) }),
  ]),
);
```

```tsx
import { Screen, Slider } from "@smush/react";
export default function App() {
  return (
    <Screen>
      <Slider label="Volume" value={5} min={0} max={10} step={1}
        onChange={(p) => console.log("vol", p?.value)} />
    </Screen>
  );
}
```

## Progress

Determinate bar (0–1) or indeterminate (omit `value`). No events. Children not
allowed.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `value` | `number` 0–1 | no | Omit for an indeterminate spinner. |
| `label` | `string` | no | |

```ts
import { node, ui } from "@smush/ui";
ui.createRoot().render(
  node("Screen", {}, [
    node("Progress", { value: 0.25, label: "Syncing" }),
  ]),
);
```

```tsx
import { Progress, Screen } from "@smush/react";
export default function App() {
  return (
    <Screen>
      <Progress value={0.25} label="Syncing" />
    </Screen>
  );
}
```

## NavigationLink

A pressable row that navigates somewhere the app decides (host navigation is
app-driven: handle `onPress` and commit the next screen). Event: `press`.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `label` | `string` | **yes** | |
| `onPress` | `handler` | no | Payload none. |

```ts
import { mount, node } from "@smush/ui";
mount(
  node("Screen", { title: "Menu" }, [
    node("NavigationLink", { label: "Settings",
      onPress: () => console.log("open settings screen") }),
  ]),
);
```

```tsx
import { NavigationLink, Screen } from "@smush/react";
export default function App() {
  return (
    <Screen title="Menu">
      <NavigationLink label="Settings" onPress={() => console.log("open settings screen")} />
    </Screen>
  );
}
```

## Modal

Presented sheet/dialog. The app owns visibility: set `open` in the next commit.
Event: `dismiss` (no payload) when the user closes it.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `open` | `boolean` | **yes** | Controls presentation. |
| `title` | `string` | no | |
| `onDismiss` | `handler` | no | Payload none. |

```ts
import { node, ui } from "@smush/ui";
const root = ui.createRoot();
function close() { root.render(page(false)); }
function page(open: boolean) {
  return node("Screen", {}, [node("Modal", { open, title: "Confirm", onDismiss: close },
    [node("Text", { text: "Really?" })])]);
}
root.render(page(true));
```

```tsx
import { Modal, Screen, useState } from "@smush/react";
export default function App() {
  const [open, setOpen] = useState(true);
  return (
    <Screen>
      <Modal open={open} title="Confirm" onDismiss={() => setOpen(false)}>
        <Text text="Really?" />
      </Modal>
    </Screen>
  );
}
```

## EmptyState

Placeholder for a list or screen with nothing in it. Children not allowed.

| Prop | Type | Required | Notes |
| --- | --- | --- | --- |
| `title` | `string` | **yes** | |
| `message` | `string` | no | Supporting line. |
| `icon` | `string` ≤64 | no | Icon name. |

```ts
import { node, ui } from "@smush/ui";
ui.createRoot().render(
  node("Screen", { title: "Inbox" }, [
    node("EmptyState", { icon: "list", title: "No ideas yet", message: "Tap + to add one." }),
  ]),
);
```

```tsx
import { EmptyState, Screen } from "@smush/react";
export default function App() {
  return (
    <Screen title="Inbox">
      <EmptyState icon="list" title="No ideas yet" message="Tap + to add one." />
    </Screen>
  );
}
```
