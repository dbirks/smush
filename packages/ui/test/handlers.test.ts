import { afterEach, describe, expect, it } from "vitest";
import { __testing as guest } from "@smush/runtime";
import { node, ui, __testing } from "../src/index.js";
import type { Root, VNode } from "../src/index.js";
import { boot, flush, type FakeHost } from "./fake-host.js";

let host: FakeHost;
let root: Root | undefined;

afterEach(() => {
  root?.unmount();
  __testing.unmountDefault();
  guest.resetForTests();
});

function screen(press: () => void): VNode {
  return node("Screen", { title: "Ideas" }, [
    node("Text", { text: "Idea Inbox", key: "title" }),
    node("Button", { label: "Capture", key: "capture", onPress: press }),
  ]);
}

describe("handler table (SDK-02)", () => {
  it("replaces function props with opaque h<n> tokens", () => {
    host = boot({ instanceId: "tok" });
    root = ui.createRoot();
    const press = (): void => undefined;
    root.render(screen(press));
    const token = host.lastCommit().root.children[1]?.props.onPress;
    expect(typeof token).toBe("string");
    expect(String(token)).toMatch(/^h[0-9]{1,15}$/);
    // only the opaque token crosses the wire, never the function itself
    expect(token).toBe("h1");
    expect(host.lastCommit().root.children[1]?.props).toEqual({
      label: "Capture",
      key: "capture",
      onPress: "h1",
    });
    root.render(screen(press));
    expect(host.lastCommit().root.children[1]?.props.onPress).toBe(token);
    expect(__testing.handlerCount(root)).toBe(1);
  });

  it("gives a replaced callback a fresh token and disposes the old one", async () => {
    host = boot({ instanceId: "swap" });
    root = ui.createRoot();
    const first = (): void => undefined;
    const second = (): void => undefined;
    root.render(screen(first));
    const tokenA = String(host.lastCommit().root.children[1]?.props.onPress);
    root.render(screen(second));
    const tokenB = String(host.lastCommit().root.children[1]?.props.onPress);
    expect(tokenB).not.toBe(tokenA);
    expect(__testing.handlerCount(root)).toBe(1);
    // the disposed token is now a stale handler
    host.tap({ handlerId: tokenA, nodeId: "n0.k:capture" });
    await flush(1);
    expect(host.logs().map((l) => l.message).join("\n")).toContain("stale handler");
    // and the render that dropped the handler frees the table
    root.render(node("Text", { text: "no handlers" }));
    expect(__testing.handlerCount(root)).toBe(0);
  });

  it("keys handlers per (node id, prop) so two props on one node differ", () => {
    host = boot({ instanceId: "props" });
    root = ui.createRoot();
    const change = (): void => undefined;
    const submit = (): void => undefined;
    root.render(node("TextInput", { value: "", onChange: change, onSubmit: submit }));
    const props = host.lastCommit().root.props;
    expect(typeof props.onChange).toBe("string");
    expect(typeof props.onSubmit).toBe("string");
    expect(props.onChange).not.toBe(props.onSubmit);
    expect(__testing.handlerCount(root)).toBe(2);
  });
});

describe("event dispatch (R-02, R-04)", () => {
  it("calls the handler for a matching press event", async () => {
    host = boot({ instanceId: "press" });
    root = ui.createRoot();
    let count = 0;
    root.render(
      screen(() => {
        count += 1;
      }),
    );
    host.tap({ handlerId: "h1", nodeId: "n0.k:capture" });
    await flush(1);
    expect(count).toBe(1);
    expect(host.logs()).toEqual([]);
  });

  it("passes the event payload to change handlers", async () => {
    host = boot({ instanceId: "payload" });
    root = ui.createRoot();
    const seen: unknown[] = [];
    root.render(
      node("TextInput", {
        value: "",
        onChange: (payload?: { value?: string | number | boolean }) => {
          seen.push(payload);
        },
      }),
    );
    host.tap({ handlerId: "h1", nodeId: "n0", eventType: "change", payload: { value: "typed" } });
    await flush(1);
    expect(seen).toEqual([{ value: "typed" }]);
  });

  it("ignores events for a foreign instance", async () => {
    host = boot({ instanceId: "mine" });
    root = ui.createRoot();
    let called = 0;
    root.render(
      screen(() => {
        called += 1;
      }),
    );
    host.deliver({
      type: "ui.event",
      event: { instanceId: "i-other", revision: 1, nodeId: "n0.k:capture", eventType: "press", handlerId: "h1" },
    });
    await flush(1);
    expect(called).toBe(0);
    expect(host.logs().at(-1)?.message).toMatch(/stale handler/);
  });

  it("ignores unknown handler ids, wrong event types and old revisions", async () => {
    host = boot({ instanceId: "stale" });
    root = ui.createRoot();
    let called = 0;
    const press = (): void => {
      called += 1;
    };
    root.render(screen(press));
    const nodeId = "n0.k:capture";
    host.tap({ handlerId: "h42", nodeId });
    host.tap({ handlerId: "h1", nodeId: "n0", eventType: "press" }); // wrong node
    host.tap({ handlerId: "h1", nodeId, eventType: "submit" }); // wrong event type
    await flush(1);
    expect(called).toBe(0);
    const warnings = host.logs().map((l) => l.message);
    expect(warnings.filter((m) => m.includes("stale handler")).length).toBeGreaterThanOrEqual(2);

    // two revisions behind ⇒ rejected; one behind ⇒ still accepted (host may race a commit)
    root.render(screen(press));
    root.render(screen(press));
    host.deliver({
      type: "ui.event",
      event: { instanceId: "istale", revision: 1, nodeId, eventType: "press", handlerId: "h1" },
    });
    await flush(1);
    expect(called).toBe(0);
    expect(host.logs().at(-1)?.message).toMatch(/stale handler h1 at revision 1/);
    host.tap({ handlerId: "h1", nodeId, revision: 2 });
    await flush(2);
    expect(called).toBe(1);
  });

  it("ignores events after unmount", async () => {
    host = boot({ instanceId: "gone" });
    root = ui.createRoot();
    let called = 0;
    root.render(
      screen(() => {
        called += 1;
      }),
    );
    root.unmount();
    expect(__testing.handlerCount(root)).toBe(0);
    host.tap({ handlerId: "h1", nodeId: "n0.k:capture" });
    await flush(1);
    expect(called).toBe(0);
  });

  it("runs handlers one at a time, in event order", async () => {
    host = boot({ instanceId: "serial" });
    root = ui.createRoot();
    const order: string[] = [];
    let release = (): void => undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    root.render(
      node("VStack", {}, [
        node("List", {
          key: "slow",
          onEndReached: async () => {
            order.push("first:start");
            await gate;
            order.push("first:end");
          },
        }),
        node("List", {
          key: "fast",
          onEndReached: async () => {
            order.push("second");
          },
        }),
      ]),
    );
    host.tap({ handlerId: "h1", nodeId: "n0.k:slow", eventType: "endReached" });
    host.tap({ handlerId: "h2", nodeId: "n0.k:fast", eventType: "endReached" });
    await flush(2);
    expect(order).toEqual(["first:start"]);
    release();
    await flush(4);
    expect(order).toEqual(["first:start", "first:end", "second"]);
  });

  it("catches handler errors and keeps the runtime alive", async () => {
    host = boot({ instanceId: "boom" });
    root = ui.createRoot();
    root.render(
      node("Button", {
        label: "x",
        onPress: () => {
          throw new Error("handler exploded");
        },
      }),
    );
    host.tap({ handlerId: "h1", nodeId: "n0" });
    await flush(2);
    const logs = host.logs();
    expect(logs.at(-1)?.level).toBe("error");
    expect(logs.at(-1)?.message).toContain("handler exploded");
    expect(host.messages("fatal")).toEqual([]);
  });
});
