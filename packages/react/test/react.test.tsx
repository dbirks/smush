import React, { Fragment, useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { installGuest, __testing } from "@smush/runtime";
import type { LifecyclePhase } from "@smush/runtime";
import {
  Button,
  Divider,
  EmptyState,
  HStack,
  Icon,
  Image,
  List,
  Modal,
  NavigationLink,
  Picker,
  Progress,
  REACT_VERSION_REQUIRED,
  Screen,
  ScrollView,
  Slider,
  Spacer,
  Text,
  TextInput,
  Toggle,
  VStack,
  ZStack,
  mount,
} from "../src/index.js";
import { findAllNodes, findNode, installFakeHost, tick } from "./fake-host.js";

afterEach(() => {
  __testing.resetForTests();
  vi.restoreAllMocks();
});

describe("@smush/react renderer (R-03, SDK-01, SDK-02, SDK-07)", () => {
  it("mounts counter with useState, commits '0', dispatches press, commits '1'", async () => {
    const host = installFakeHost({ instanceId: "cnt" });
    installGuest();

    function Counter() {
      const [count, setCount] = useState(0);
      return (
        <Screen title="Counter">
          <VStack spacing={8}>
            <Text testId="value">{String(count)}</Text>
            <Button onPress={() => setCount((c) => c + 1)}>Increment</Button>
          </VStack>
        </Screen>
      );
    }

    const app = mount(Counter);
    const tree0 = host.latestTree();
    expect(tree0.revision).toBe(1);
    expect(tree0.root.type).toBe("Screen");

    const text0 = findNode(tree0.root, (n) => n.type === "Text");
    expect(text0?.props["text"]).toBe("0");

    const btn0 = findNode(tree0.root, (n) => n.type === "Button");
    expect(btn0?.props["label"]).toBe("Increment");
    const handlerId = btn0?.props["onPress"];
    expect(typeof handlerId).toBe("string");
    expect(handlerId).toMatch(/^h\d+$/);

    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree0.instanceId,
        revision: tree0.revision,
        nodeId: btn0!.id,
        eventType: "press",
        handlerId: handlerId as string,
      },
    });
    await tick();

    const tree1 = host.latestTree();
    expect(tree1.revision).toBe(2);
    const text1 = findNode(tree1.root, (n) => n.type === "Text");
    expect(text1?.props["text"]).toBe("1");

    app.unmount();
  });

  it("keeps node ids when keyed list reorders (direct and wrapper components)", async () => {
    const host = installFakeHost({ instanceId: "list" });
    installGuest();

    let reorder: (() => void) | undefined;

    function Row({ label }: { label: string }) {
      return <Text>{label}</Text>;
    }

    function KeyedList() {
      const [items, setItems] = useState([
        { id: "alpha", label: "Alpha" },
        { id: "beta", label: "Beta" },
        { id: "gamma", label: "Gamma" },
      ]);
      reorder = () => setItems((prev) => [prev[2]!, prev[0]!, prev[1]!]);
      return (
        <VStack>
          {items.map((item) => (
            <Row key={item.id} label={item.label} />
          ))}
        </VStack>
      );
    }

    const app = mount(KeyedList);
    const tree0 = host.latestTree();
    const nodes0 = findAllNodes(tree0.root, (n) => n.type === "Text");
    expect(nodes0.map((n) => n.props["text"])).toEqual(["Alpha", "Beta", "Gamma"]);
    const idByLabel0 = new Map(nodes0.map((n) => [n.props["text"] as string, n.id]));

    reorder?.();
    await tick();

    const tree1 = host.latestTree();
    const nodes1 = findAllNodes(tree1.root, (n) => n.type === "Text");
    expect(nodes1.map((n) => n.props["text"])).toEqual(["Gamma", "Alpha", "Beta"]);
    for (const n of nodes1) {
      expect(n.id).toBe(idByLabel0.get(n.props["text"] as string));
    }

    app.unmount();
  });

  it("unmount clears handlers and ignores subsequent events", async () => {
    const host = installFakeHost({ instanceId: "unm" });
    installGuest();
    const onPress = vi.fn();

    function App() {
      return <Button onPress={onPress}>Tap</Button>;
    }

    const app = mount(App);
    const tree = host.latestTree();
    const btn = findNode(tree.root, (n) => n.type === "Button")!;
    const handlerId = btn.props["onPress"] as string;

    app.unmount();

    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree.instanceId,
        revision: tree.revision,
        nodeId: btn.id,
        eventType: "press",
        handlerId,
      },
    });
    await tick();

    expect(onPress).not.toHaveBeenCalled();
  });

  it("handles conditional rendering updates", async () => {
    const host = installFakeHost({ instanceId: "cond" });
    installGuest();

    function ToggleView() {
      const [show, setShow] = useState(false);
      return (
        <VStack>
          {show ? <Text testId="secret">Visible</Text> : null}
          <Button onPress={() => setShow((v) => !v)}>Toggle</Button>
        </VStack>
      );
    }

    const app = mount(ToggleView);
    const tree0 = host.latestTree();
    expect(findNode(tree0.root, (n) => n.props["testId"] === "secret")).toBeUndefined();

    const btn0 = findNode(tree0.root, (n) => n.type === "Button")!;
    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree0.instanceId,
        revision: tree0.revision,
        nodeId: btn0.id,
        eventType: "press",
        handlerId: btn0.props["onPress"] as string,
      },
    });
    await tick();

    const tree1 = host.latestTree();
    const secret = findNode(tree1.root, (n) => n.props["testId"] === "secret");
    expect(secret?.props["text"]).toBe("Visible");

    const btn1 = findNode(tree1.root, (n) => n.type === "Button")!;
    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree1.instanceId,
        revision: tree1.revision,
        nodeId: btn1.id,
        eventType: "press",
        handlerId: btn1.props["onPress"] as string,
      },
    });
    await tick();

    const tree2 = host.latestTree();
    expect(findNode(tree2.root, (n) => n.props["testId"] === "secret")).toBeUndefined();

    app.unmount();
  });

  it("catches render errors in top-level ErrorBoundary, logs error, and renders EmptyState", () => {
    const host = installFakeHost({ instanceId: "err" });
    installGuest();

    function Broken(): React.ReactNode {
      throw new Error("boom in render");
    }

    const app = mount(Broken);
    const tree = host.latestTree();
    expect(tree.root.type).toBe("EmptyState");
    expect(tree.root.props["title"]).toBe("Something went wrong");
    expect(tree.root.props["message"]).toBe("boom in render");

    const errorLogs = host.logs("error");
    expect(errorLogs.some((l) => l.message.includes("boom in render"))).toBe(true);
    expect(host.ofType("fatal")).toEqual([]);

    app.unmount();
  });

  it("joins interpolated text children into a single Text node", () => {
    const host = installFakeHost({ instanceId: "txt" });
    installGuest();
    const name = "Ada";

    function Greeting() {
      return <Text>Hi {name}</Text>;
    }

    const app = mount(Greeting);
    const tree = host.latestTree();
    expect(tree.root.type).toBe("Text");
    expect(tree.root.props["text"]).toBe("Hi Ada");
    expect(tree.root.children).toEqual([]);

    app.unmount();
  });

  it("maps Button string children to the label prop", () => {
    const host = installFakeHost({ instanceId: "btn" });
    installGuest();
    const onPress = vi.fn();

    function BtnApp() {
      return (
        <Button role="primary" onPress={onPress}>
          Save Note
        </Button>
      );
    }

    const app = mount(BtnApp);
    const tree = host.latestTree();
    expect(tree.root.type).toBe("Button");
    expect(tree.root.props["label"]).toBe("Save Note");
    expect(tree.root.props["role"]).toBe("primary");
    expect(tree.root.children).toEqual([]);
    expect(typeof tree.root.props["onPress"]).toBe("string");

    app.unmount();
  });

  it("works with MessageChannel and setImmediate deleted (setTimeout-only scheduler)", async () => {
    const g = globalThis as unknown as {
      MessageChannel?: unknown;
      setImmediate?: unknown;
    };
    const origMC = g.MessageChannel;
    const origSI = g.setImmediate;
    delete g.MessageChannel;
    delete g.setImmediate;

    try {
      vi.resetModules();
      const runtimeMod = await import("@smush/runtime");
      const reactMod = await import("../src/index.js");

      const host = installFakeHost({ instanceId: "nomc" });
      runtimeMod.installGuest();

      function CounterNoMC() {
        const [n, setN] = useState(0);
        return (
          <reactMod.VStack>
            <reactMod.Text>{String(n)}</reactMod.Text>
            <reactMod.Button onPress={() => setN((v) => v + 1)}>Add</reactMod.Button>
          </reactMod.VStack>
        );
      }

      const app = reactMod.mount(CounterNoMC);
      const tree0 = host.latestTree();
      const btn0 = findNode(tree0.root, (n) => n.type === "Button")!;
      host.deliver({
        type: "ui.event",
        event: {
          instanceId: tree0.instanceId,
          revision: tree0.revision,
          nodeId: btn0.id,
          eventType: "press",
          handlerId: btn0.props["onPress"] as string,
        },
      });
      await tick(5);

      const tree1 = host.latestTree();
      const txt1 = findNode(tree1.root, (n) => n.type === "Text")!;
      expect(txt1.props["text"]).toBe("1");

      app.unmount();
      runtimeMod.__testing.resetForTests();
    } finally {
      if (origMC !== undefined) g.MessageChannel = origMC;
      if (origSI !== undefined) g.setImmediate = origSI;
      vi.resetModules();
    }
  });

  it("logs error and renders EmptyState on React version mismatch", () => {
    const host = installFakeHost({ instanceId: "ver" });
    const reactObj = React as { version: string };
    const originalVersion = reactObj.version;
    expect(REACT_VERSION_REQUIRED).toBe("19.3.1");

    try {
      reactObj.version = "18.2.0";
      function App() {
        return <Text>Should not render</Text>;
      }
      const app = mount(App);
      const tree = host.latestTree();
      expect(tree.root.type).toBe("EmptyState");
      expect(tree.root.props["title"]).toBe("React version mismatch");
      expect(host.logs("error").some((l) => l.message.includes("18.2.0"))).toBe(true);
      app.unmount();
    } finally {
      reactObj.version = originalVersion;
    }
  });

  it("ignores stale handler tokens from an older revision after rerender", async () => {
    const host = installFakeHost({ instanceId: "stale" });
    installGuest();
    const staleSpy = vi.fn();
    const currentSpy = vi.fn();

    let triggerRerender: (() => void) | undefined;

    function App() {
      const [rev, setRev] = useState(0);
      triggerRerender = () => setRev(1);
      return (
        <Button onPress={rev === 0 ? staleSpy : currentSpy}>
          {`Click ${rev}`}
        </Button>
      );
    }

    const app = mount(App);
    const tree0 = host.latestTree();
    expect(tree0.revision).toBe(1);
    const oldHandler = tree0.root.props["onPress"] as string;

    triggerRerender?.();
    await tick();

    const tree1 = host.latestTree();
    expect(tree1.revision).toBe(2);
    const newHandler = tree1.root.props["onPress"] as string;
    expect(newHandler).not.toBe(oldHandler);

    // Send stale revision + old handlerId
    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree0.instanceId,
        revision: tree0.revision,
        nodeId: tree0.root.id,
        eventType: "press",
        handlerId: oldHandler,
      },
    });
    // Also send current revision with old handlerId
    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree1.instanceId,
        revision: tree1.revision,
        nodeId: tree1.root.id,
        eventType: "press",
        handlerId: oldHandler,
      },
    });
    await tick();

    expect(staleSpy).not.toHaveBeenCalled();
    expect(host.logs("warn").some((l) => l.message.includes("stale handler"))).toBe(true);

    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree1.instanceId,
        revision: tree1.revision,
        nodeId: tree1.root.id,
        eventType: "press",
        handlerId: newHandler,
      },
    });
    await tick();
    expect(currentSpy).toHaveBeenCalledTimes(1);

    app.unmount();
  });

  it("ignores events from two or more revisions behind even when the handler token is unchanged", async () => {
    const host = installFakeHost({ instanceId: "revlag" });
    installGuest();
    const onPress = vi.fn();

    let setLabel: ((s: string) => void) | undefined;

    function App() {
      const [label, updateLabel] = useState("v1");
      setLabel = updateLabel;
      return <Button onPress={onPress}>{label}</Button>;
    }

    const app = mount(App);
    const tree1 = host.latestTree();
    expect(tree1.revision).toBe(1);
    const token = tree1.root.props["onPress"] as string;

    setLabel?.("v2");
    await tick();
    expect(host.latestTree().revision).toBe(2);

    setLabel?.("v3");
    await tick();
    const tree3 = host.latestTree();
    expect(tree3.revision).toBe(3);
    expect(tree3.root.props["onPress"]).toBe(token);

    // Revision 1 is two commits behind revision 3, so @smush/ui rejects it as stale.
    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree1.instanceId,
        revision: tree1.revision,
        nodeId: tree1.root.id,
        eventType: "press",
        handlerId: token,
      },
    });
    await tick();
    expect(onPress).not.toHaveBeenCalled();
    expect(host.logs("warn").some((l) => l.message.includes("stale handler"))).toBe(true);

    app.unmount();
  });

  it("delivers @smush/ui event payloads to TextInput and Toggle handlers", async () => {
    const host = installFakeHost({ instanceId: "payload" });
    installGuest();
    const changes: Array<string | undefined> = [];
    const toggles: Array<boolean | undefined> = [];

    function Form() {
      return (
        <VStack>
          <TextInput value="" onChange={(p) => changes.push(p?.value)} />
          <Toggle value={false} onToggle={(p) => toggles.push(p?.value)} />
        </VStack>
      );
    }

    const app = mount(Form);
    const tree = host.latestTree();
    const input = findNode(tree.root, (n) => n.type === "TextInput")!;
    const toggle = findNode(tree.root, (n) => n.type === "Toggle")!;

    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree.instanceId,
        revision: tree.revision,
        nodeId: input.id,
        eventType: "change",
        handlerId: input.props["onChange"] as string,
        payload: { value: "hello" },
      },
    });
    host.deliver({
      type: "ui.event",
      event: {
        instanceId: tree.instanceId,
        revision: tree.revision,
        nodeId: toggle.id,
        eventType: "toggle",
        handlerId: toggle.props["onToggle"] as string,
        payload: { value: true },
      },
    });
    await tick();

    expect(changes).toEqual(["hello"]);
    expect(toggles).toEqual([true]);

    app.unmount();
  });

  it("wraps multiple top-level children in an implicit VStack and renders all 20 primitives", () => {
    const host = installFakeHost({ instanceId: "all" });

    function AllPrimitives() {
      return (
        <Fragment>
          <Screen title="All">
            <ScrollView axis="vertical">
              <HStack spacing={4}>
                <Icon name="star" size={16} />
                <Image asset="logo.png" width={32} height={32} fit="contain" />
                <Spacer />
              </HStack>
              <ZStack>
                <Divider />
                <Text lineLimit={2} style={{ color: "primary", fontSize: "headline" }}>
                  Hello
                </Text>
              </ZStack>
              <List onEndReached={() => undefined}>
                <NavigationLink label="Details" onPress={() => undefined} />
              </List>
              <TextInput value="abc" placeholder="type" maxLength={50} onChange={() => undefined} />
              <Toggle label="Flag" value={true} onToggle={() => undefined} />
              <Picker
                label="Choice"
                value="a"
                options={[{ value: "a", label: "A" }]}
                onChange={() => undefined}
              />
              <Slider value={0.5} min={0} max={1} step={0.1} onChange={() => undefined} />
              <Progress value={0.7} label="Loading" />
              <Modal open={false} title="Dialog" onDismiss={() => undefined}>
                <EmptyState title="Nothing" message="Empty" icon="info" />
              </Modal>
            </ScrollView>
          </Screen>
          <Text>Second root child</Text>
        </Fragment>
      );
    }

    const app = mount(AllPrimitives);
    const tree = host.latestTree();
    expect(tree.root.type).toBe("VStack");
    expect(tree.root.children).toHaveLength(2);
    expect(tree.root.children[0]?.type).toBe("Screen");
    expect(tree.root.children[1]?.type).toBe("Text");
    expect(tree.root.children[1]?.props["text"]).toBe("Second root child");

    app.unmount();
  });

  it("registers mount at module load for installGuest().start() and unsubscribes useLifecycle on unmount", async () => {
    vi.resetModules();
    const runtimeMod = await import("@smush/runtime");
    const reactMod = await import("../src/index.js");

    const host = installFakeHost({ instanceId: "boot" });
    const phases: LifecyclePhase[] = [];

    function App() {
      reactMod.useLifecycle((phase) => {
        phases.push(phase);
      });
      return <reactMod.VStack>{"Inline text"}</reactMod.VStack>;
    }

    (globalThis as { __smushApp?: unknown }).__smushApp = { kind: "react", default: App };
    await runtimeMod.installGuest().start();

    const root = host.latestTree().root;
    expect(root.type).toBe("VStack");
    expect(root.children[0]?.type).toBe("Text");
    expect(root.children[0]?.props["text"]).toBe("Inline text");
    expect(host.ofType("ready")).toEqual([{ type: "ready", entryKind: "react" }]);

    host.deliver({ type: "lifecycle", phase: "start" });
    host.deliver({ type: "lifecycle", phase: "resume" });
    expect(phases).toEqual(["start", "resume"]);

    runtimeMod.__testing.resetForTests();

    const phases2: LifecyclePhase[] = [];
    const host2 = installFakeHost({ instanceId: "boot2" });
    runtimeMod.installGuest();
    function App2() {
      reactMod.useLifecycle((phase) => {
        phases2.push(phase);
      });
      return <reactMod.Text>Alive</reactMod.Text>;
    }
    const mounted = reactMod.mount(App2);
    host2.deliver({ type: "lifecycle", phase: "resume" });
    mounted.unmount();
    host2.deliver({ type: "lifecycle", phase: "stop" });
    expect(phases2).toEqual(["resume"]);

    runtimeMod.__testing.resetForTests();
    vi.resetModules();
  });
});
