import { afterEach, describe, expect, it } from "vitest";
import { __testing as guest } from "@smush/runtime";
import { mount, node, ui, __testing } from "../src/index.js";
import type { VNode } from "../src/index.js";
import { boot, ids } from "./fake-host.js";

afterEach(() => {
  __testing.unmountDefault();
  guest.resetForTests();
});

function list(items: string[]): VNode {
  return node(
    "VStack",
    { spacing: 8 },
    items.map((text) => node("Text", { text, key: text })),
  );
}

describe("node() (SDK-02)", () => {
  it("turns string children into Text nodes and skips null/false/undefined", () => {
    const v = node("VStack", { spacing: 4 }, ["hi", null, false, undefined, node("Text", { text: "x" })]);
    expect(v.children.map((c) => c.type)).toEqual(["Text", "Text"]);
    expect(v.children[0]).toEqual({ type: "Text", props: { text: "hi" }, children: [] });
    expect(v.props).toEqual({ spacing: 4 });
  });

  it("flattens nested child arrays", () => {
    const v = node("VStack", {}, [["a", "b"], "c"]);
    expect(v.children.map((c) => c.props.text)).toEqual(["a", "b", "c"]);
  });

  it("copies props so later mutation of the caller object cannot change the tree", () => {
    const props = { text: "a" };
    const v = node("Text", props);
    props.text = "b";
    expect(v.props.text).toBe("a");
  });

  it("rejects unknown node types and junk renders", () => {
    expect(() => node("Box" as never)).toThrow(/unknown node type/);
    expect(() => ui.createRoot().render({} as VNode)).toThrow(/node\(\) result/);
  });

  it("merges nested strings into Text.text (Text never has children on the wire)", () => {
    const host = boot();
    const root = ui.createRoot();
    root.render(node("Text", {}, ["count: ", "7"]));
    const text = host.lastCommit().root;
    expect(text.type).toBe("Text");
    expect(text.props.text).toBe("count: 7");
    expect(text.children).toEqual([]);
  });
});

describe("node ids (R-02 stable ids)", () => {
  it("derives ids from keys and keeps them stable across reordering", () => {
    const host = boot({ instanceId: "ids" });
    const root = ui.createRoot();
    root.render(list(["a", "b"]));
    root.render(list(["b", "a"]));
    root.render(list(["b", "c"]));
    expect(host.commits().map(ids)).toEqual([
      ["n0", "n0.k:a", "n0.k:b"],
      ["n0", "n0.k:b", "n0.k:a"],
      ["n0", "n0.k:b", "n0.k:c"],
    ]);
  });

  it("uses the index for unkeyed children and disambiguates duplicate keys", () => {
    const host = boot();
    const root = ui.createRoot();
    root.render(
      node("VStack", {}, [
        node("Text", { text: "x" }),
        node("Text", { text: "y", key: "dup" }),
        node("Text", { text: "z", key: "dup" }),
      ]),
    );
    expect(ids(host.lastCommit())).toEqual(["n0", "n0.0", "n0.k:dup", "n0.k:dup.d2"]);
  });

  it("keeps every id inside the wire pattern no matter how deep the path", () => {
    const host = boot();
    const root = ui.createRoot();
    const segment = "long-key-".repeat(6);
    let tree: VNode = node("Text", { text: "leaf" });
    for (let depth = 0; depth < 12; depth += 1) {
      tree = node("VStack", { key: segment + depth }, [tree]);
    }
    root.render(tree);
    const collected = ids(host.lastCommit());
    expect(collected).toHaveLength(13);
    for (const id of collected) {
      expect(id.length).toBeLessThanOrEqual(64);
      expect(id).toMatch(/^[A-Za-z0-9_.:-]{1,64}$/);
    }
    expect(new Set(collected).size).toBe(collected.length);
    // Same structure a second time ⇒ the same (shrunk) ids.
    root.render(tree);
    expect(ids(host.lastCommit())).toEqual(collected);
  });

  it("refuses trees deeper or larger than the wire budgets", () => {
    const host = boot();
    const root = ui.createRoot();
    let deep: VNode = node("Text", { text: "leaf" });
    for (let depth = 0; depth < 33; depth += 1) deep = node("VStack", {}, [deep]);
    expect(() => root.render(deep)).toThrow(/depth exceeds 32/);

    const many = node(
      "VStack",
      {},
      Array.from({ length: 501 }, (_unused, i) => node("Text", { text: String(i) })),
    );
    expect(() => root.render(many)).toThrow(/exceeds 500 nodes/);
    expect(host.commits()).toEqual([]);
  });
});

describe("commit envelope (R-02)", () => {
  it("posts ui.commit with protocol, instanceId and an incrementing revision", () => {
    const host = boot({ instanceId: "env" });
    const root = ui.createRoot();
    expect(root.revision).toBe(0);
    root.render(node("Text", { text: "one" }));
    root.render(node("Text", { text: "two" }));
    const commits = host.commits();
    expect(commits).toHaveLength(2);
    expect(commits.map((c) => c.revision)).toEqual([1, 2]);
    expect(root.revision).toBe(2);
    for (const c of commits) {
      expect(c.protocol).toBe(1);
      expect(c.instanceId).toBe("ienv");
      expect(Object.keys(c).sort()).toEqual(["instanceId", "protocol", "revision", "root"]);
    }
    // the runtime treats the first commit as proof of life: exactly one `ready`, no later duplicates
    expect(host.messages("ready")).toEqual([{ type: "ready", entryKind: "script" }]);
  });

  it("renders through mount() using a shared default root", () => {
    const host = boot({ instanceId: "def" });
    mount(node("Text", { text: "a" }));
    mount(node("Text", { text: "b" }));
    expect(host.commits().map((c) => c.revision)).toEqual([1, 2]);
    expect(__testing.defaultRevision()).toBe(2);
  });
});
