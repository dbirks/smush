import { afterEach, describe, expect, it } from "vitest";
import { __testing as guest } from "@smush/runtime";
import { mount, node, ui, __testing } from "../src/index.js";
import { boot, flush } from "./fake-host.js";

afterEach(() => {
  __testing.unmountDefault();
  guest.resetForTests();
});

/**
 * The SDK-02 raw counter example without storage: `ui.createRoot()` + `node()`, re-render on press.
 * Handler identity is stable across renders, so the token stays `h1` and the Text id stays `n0.k:count`.
 */
describe("SDK-02 counter example", () => {
  it("renders and increments on press events", async () => {
    const host = boot({ instanceId: "counter" });
    let count = 0;
    const root = ui.createRoot();
    const increment = (): void => {
      count += 1;
      render();
    };
    function render(): void {
      root.render(
        node("VStack", { spacing: 8 }, [
          node("Text", { text: String(count), key: "count" }),
          node("Button", { label: "Increment", onPress: increment, key: "increment" }),
        ]),
      );
    }
    render();

    const first = host.lastCommit();
    expect(first.root.id).toBe("n0");
    expect(first.root.children.map((c) => c.id)).toEqual(["n0.k:count", "n0.k:increment"]);
    expect(first.root.children[0]?.props.text).toBe("0");
    expect(first.root.children[1]?.props.onPress).toBe("h1");

    for (let tap = 1; tap <= 3; tap += 1) {
      host.tap({ handlerId: "h1", nodeId: "n0.k:increment" });
      await flush(2);
      const commit = host.lastCommit();
      expect(commit.revision).toBe(tap + 1);
      expect(commit.root.children[0]?.props.text).toBe(String(tap));
      // stable ids and tokens across re-render
      expect(commit.root.children.map((c) => c.id)).toEqual(["n0.k:count", "n0.k:increment"]);
      expect(commit.root.children[1]?.props.onPress).toBe("h1");
    }
    expect(host.commits()).toHaveLength(4);
    expect(host.logs()).toEqual([]);
    expect(host.messages("fatal")).toEqual([]);
  });

  it("mount() drives a shared default root for raw script apps", async () => {
    const host = boot({ instanceId: "default" });
    let shown = "hello";
    const rerender = (): void => {
      shown = "tapped";
      mount(node("Screen", { title: "Demo" }, [node("Text", { text: shown, key: "body" })]));
    };
    mount(
      node(
        "Screen",
        { title: "Demo" },
        [
          node("Text", { text: shown, key: "body" }),
          node("Button", { label: "ok", key: "ok", onPress: rerender }),
        ],
      ),
    );
    const revision = host.lastRevision();
    host.tap({ handlerId: "h1", nodeId: "n0.k:ok" });
    await flush(2);
    expect(host.lastRevision()).toBe(revision + 1);
    expect(host.lastCommit().root.children[0]?.props.text).toBe("tapped");
    expect(host.commits()).toHaveLength(2);
  });
});

describe("queued event disposal", () => {
  for (const action of ["remove", "replace", "unmount"] as const) {
    it(`drops a queued handler after ${action}`, async () => {
      const host = boot();
      const root = ui.createRoot();
      let release!: () => void;
      const blocked = new Promise<void>((resolve) => { release = resolve; });
      let calls = 0;
      const first = () => blocked;
      const second = () => { calls++; };
      const render = (handler: () => void) => root.render(node("VStack", {}, [
        node("Button", { label: "first", onPress: first, key: "first" }),
        node("Button", { label: "second", onPress: handler, key: "second" }),
      ]));
      render(second);
      host.tap({ handlerId: "h1", nodeId: "n0.k:first" });
      host.tap({ handlerId: "h2", nodeId: "n0.k:second" });
      await Promise.resolve();
      if (action === "remove") root.render(node("VStack", {}, []));
      else if (action === "replace") render(() => { calls += 10; });
      else root.unmount();
      release();
      await flush();
      expect(calls).toBe(0);
      root.unmount();
    });
  }
});
