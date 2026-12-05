/**
 * Coverage round 2 for @smush/ui: the exports the first test files reach only *through* a render
 * (handler table, id helpers, wire tables, `node()` argument handling) plus the budget edges of
 * `root.render` (R-02, R-03, SDK-01, SDK-02).
 */

import { afterEach, describe, expect, it } from "vitest";
import { __testing as guest } from "@smush/runtime";
import {
  EVENT_FOR_PROP,
  HANDLER_PROPS,
  HandlerTable,
  MAX_HANDLERS,
  MAX_ID_CHARS,
  MAX_NODES,
  NODE_TYPES,
  ROOT_ID,
  childId,
  isHandlerProp,
  isNodeType,
  isVNode,
  mount,
  node,
  ui,
  __testing,
} from "../src/index.js";
import type { Child, NodeType, Root, VNode } from "../src/index.js";
import { shrink, uniqueId } from "../src/ids.js";
import { boot, flush, ids, type FakeHost } from "./fake-host.js";

let host: FakeHost;
let root: Root | undefined;

afterEach(() => {
  root?.unmount();
  root = undefined;
  __testing.unmountDefault();
  guest.resetForTests();
});

describe("wire tables (R-03 primitives, SDK-02 handler props)", () => {
  it("lists exactly the 20 core primitives and nothing else passes isNodeType", () => {
    expect(NODE_TYPES).toHaveLength(20);
    for (const type of NODE_TYPES) {
      expect(isNodeType(type)).toBe(true);
      expect(() => node(type, {}, [])).not.toThrow();
    }
    for (const junk of ["", "text", "TEXT", "Box", "Screen ", "screen", "Button\n", "__proto__", "constructor"]) {
      expect(isNodeType(junk)).toBe(false);
    }
    // The registry of primitives is stable and free of duplicates.
    expect(new Set(NODE_TYPES).size).toBe(NODE_TYPES.length);
    expect(NODE_TYPES.indexOf("Text")).toBeGreaterThan(0);
  });

  it("maps every handler prop to exactly one wire event type", () => {
    expect([...HANDLER_PROPS].sort()).toEqual(
      ["onChange", "onDismiss", "onEndReached", "onPress", "onSubmit", "onToggle"].sort(),
    );
    const events = HANDLER_PROPS.map((prop) => EVENT_FOR_PROP[prop]);
    expect(new Set(events).size).toBe(events.length); // no two props share an event type
    expect(events.slice().sort()).toEqual(["change", "dismiss", "endReached", "press", "submit", "toggle"]);
    for (const prop of HANDLER_PROPS) expect(isHandlerProp(prop)).toBe(true);
    for (const junk of ["on", "ONPRESS", "onPress ", "onClick", "onBlur", "key"]) expect(isHandlerProp(junk)).toBe(false);
  });

  it("keeps the exported budgets equal to the wire contract they mirror", () => {
    // Same numbers docs/ARCHITECTURE.md §6 states (LIMITS.maxDepth, watch.maxNodes, node id pattern).
    expect(MAX_ID_CHARS).toBe(64);
    expect(ROOT_ID).toBe("n0");
    expect(MAX_HANDLERS).toBeGreaterThanOrEqual(500); // one slot per node in the 500-node watch budget
  });
});

describe("HandlerTable (SDK-02 opaque tokens)", () => {
  it("builds keys as `<nodeId>|<prop>` and hands out h<n> tokens in registration order", () => {
    const table = new HandlerTable();
    expect(HandlerTable.key("n0", "onPress")).toBe("n0|onPress");
    expect(HandlerTable.key("n0.k:a.b", "onChange")).toBe("n0.k:a.b|onChange");
    const first = table.register("n0", "onPress", () => undefined, 1);
    const second = table.register("n0", "onChange", () => undefined, 1);
    expect([first, second]).toEqual(["h1", "h2"]);
    expect(table.size).toBe(2);
    expect(table.lookUp(first)?.nodeId).toBe("n0");
    expect(table.lookUp(first)?.prop).toBe("onPress");
    expect(table.lookUp("h3")).toBeUndefined();
    expect(table.lookUp("")).toBeUndefined();
    expect(table.lookUp("constructor")).toBeUndefined();
  });

  it("keeps the token while the callback identity is unchanged and only refreshes the revision", () => {
    const table = new HandlerTable();
    const fn = (): void => undefined;
    const token = table.register("n0", "onPress", fn, 1);
    expect(table.register("n0", "onPress", fn, 7)).toBe(token);
    expect(table.size).toBe(1);
    expect(table.lookUp(token)?.revision).toBe(7);
    // Re-registering the *same* function under another prop or node is a different handler.
    const other = table.register("n1", "onPress", fn, 7);
    expect(other).not.toBe(token);
    expect(table.register("n0", "onChange", fn, 7)).toBe("h3");
    expect(table.size).toBe(3);
  });

  it("invalidates the old token when a callback is replaced so a queued tap cannot fire it", () => {
    const table = new HandlerTable();
    const before = table.register("n0", "onPress", () => undefined, 1);
    const after = table.register("n0", "onPress", () => undefined, 2);
    expect(after).not.toBe(before);
    expect(table.lookUp(before)).toBeUndefined();
    expect(table.lookUp(after)).toBeDefined();
    expect(table.size).toBe(1);
    expect(after).toBe("h2"); // the sequence never reuses a burned token
    table.register("n0", "onPress", () => undefined, 3);
    expect(table.lookUp(after)).toBeUndefined();
    expect(table.size).toBe(1);
  });

  it("answers expectedEvent and matches() from the prop/event pair, rejecting mismatches", () => {
    const table = new HandlerTable();
    const token = table.register("n0.k:b", "onToggle", () => undefined, 4);
    const entry = table.lookUp(token)!;
    expect(table.expectedEvent(entry)).toBe("toggle");
    expect(table.matches(entry, { instanceId: "i", revision: 4, nodeId: "n0.k:b", eventType: "toggle", handlerId: token })).toBe(true);
    expect(table.matches(entry, { instanceId: "i", revision: 4, nodeId: "n0.k:b", eventType: "press", handlerId: token })).toBe(false);
    expect(table.matches(entry, { instanceId: "i", revision: 4, nodeId: "n0", eventType: "toggle", handlerId: token })).toBe(false);
    expect(table.matches(entry, { instanceId: "other", revision: 9, nodeId: "n0.k:b", eventType: "toggle", handlerId: "h9" })).toBe(true);
  });

  it("disposes everything not in the alive key set and counts what it dropped", () => {
    const table = new HandlerTable();
    for (const prop of HANDLER_PROPS) table.register(`n0`, prop, () => undefined, 1);
    expect(table.size).toBe(HANDLER_PROPS.length);
    const alive = new Set([HandlerTable.key("n0", "onPress"), HandlerTable.key("n0", "onChange")]);
    expect(table.disposeExcept(alive)).toBe(HANDLER_PROPS.length - 2);
    expect(table.size).toBe(2);
    expect(table.disposeExcept(alive)).toBe(0); // idempotent
    expect(table.disposeExcept(new Set())).toBe(2);
    expect(table.size).toBe(0);
    table.register("n0", "onPress", () => undefined, 2);
    table.clear();
    expect(table.size).toBe(0);
    expect(table.lookUp("h1")).toBeUndefined();
  });

  it("refuses to grow past MAX_HANDLERS and never half-registers the overflow entry", () => {
    const table = new HandlerTable();
    for (let i = 0; i < MAX_HANDLERS; i += 1) {
      expect(table.register(`n${String(i)}`, "onPress", () => undefined, 1)).toBe(`h${String(i + 1)}`);
    }
    expect(table.size).toBe(MAX_HANDLERS);
    expect(() => table.register("nOverflow", "onPress", () => undefined, 1)).toThrow(/handler table full \(max 500\)/);
    expect(table.size).toBe(MAX_HANDLERS);
    // Replacing an existing slot frees its token first, so a full table can still re-render.
    const replacement = table.register("n0", "onPress", () => undefined, 2);
    expect(replacement).toBe("h501");
    expect(table.size).toBe(MAX_HANDLERS);
    expect(table.lookUp("h1")).toBeUndefined();
  });
});

describe("id helpers (R-02 stable ids)", () => {
  it("uses the key when it is a usable string and the index otherwise", () => {
    expect(childId(ROOT_ID, "title", 0)).toBe("n0.k:title");
    expect(childId(ROOT_ID, undefined, 3)).toBe("n0.3");
    expect(childId(ROOT_ID, "", 3)).toBe("n0.3"); // an empty key is no key at all
    expect(childId(ROOT_ID, 7, 3)).toBe("n0.3"); // non-strings never become key segments
    expect(childId(ROOT_ID, true, 3)).toBe("n0.3");
    expect(childId(ROOT_ID, { toString: () => "obj" }, 3)).toBe("n0.3");
    expect(childId("n0.k:a", "b", 0)).toBe("n0.k:a.k:b");
  });

  it("sanitizes characters the wire id pattern forbids instead of dropping them", () => {
    // Each forbidden character keeps its width as an underscore, so ids stay pattern-safe.
    expect(childId(ROOT_ID, "a/b", 0)).toBe("n0.k:a_b");
    expect(childId(ROOT_ID, "héllo", 0)).toBe("n0.k:h_llo");
    expect(childId(ROOT_ID, "a b\tc", 0)).toBe("n0.k:a_b_c");
    expect(childId(ROOT_ID, "///", 0)).toBe("n0.k:___");
    expect(childId(ROOT_ID, "\ud83c\udf89", 0)).toBe("n0.k:__"); // one astral char = two UTF-16 code units
    expect(childId(ROOT_ID, "a:b.c-d_1", 0)).toBe("n0.k:a:b.c-d_1"); // allowed set passes through
    expect(childId(ROOT_ID, "x".repeat(60), 0)).toBe(`n0.k:${"x".repeat(48)}`); // keys are capped at 48
  });

  it("replaces an over-long id with a digest suffix rather than a colliding prefix", () => {
    const long = `n0.${"k:segment-".repeat(12)}`;
    expect(long.length).toBeGreaterThan(MAX_ID_CHARS);
    const shrunk = shrink(long);
    expect(shrunk.length).toBeLessThanOrEqual(MAX_ID_CHARS);
    expect(shrunk).toMatch(/^[A-Za-z0-9_.:-]{1,64}$/u);
    expect(shrunk).toBe(shrink(long)); // deterministic, no randomness
    expect(shrunk.slice(0, 30)).toBe(long.slice(0, 30)); // the readable prefix survives
    // Ids that share a long prefix must not shrink to the same id.
    const a = shrink(`n0.${"k:segment-".repeat(12)}A`);
    const b = shrink(`n0.${"k:segment-".repeat(12)}B`);
    expect(a).not.toBe(b);
    // Short ids are returned untouched.
    expect(shrink("n0.k:a")).toBe("n0.k:a");
    expect(shrink("x".repeat(MAX_ID_CHARS))).toBe("x".repeat(MAX_ID_CHARS));
  });

  it("disambiguates duplicate candidates with .d2, .d3 … without reusing a taken id", () => {
    const used = new Set<string>();
    expect(uniqueId("n0.0", used)).toBe("n0.0");
    expect(uniqueId("n0.0", used)).toBe("n0.0.d2");
    expect(uniqueId("n0.0", used)).toBe("n0.0.d3");
    used.add("n0.0.d4");
    expect(uniqueId("n0.0", used)).toBe("n0.0.d5");
    expect(used.has("n0.0.d5")).toBe(true);
  });
});

describe("node() argument handling (SDK-02)", () => {
  it("accepts numbers as text but rejects junk children with a message naming the parent", () => {
    const withNumber = node("VStack", {}, [42 as unknown as Child]);
    expect(withNumber.children).toEqual([{ type: "Text", props: { text: "42" }, children: [] }]);
    expect(node("VStack", {}, [0 as unknown as Child]).children[0]?.props.text).toBe("0");
    for (const junk of [{}, true, Symbol("s"), () => undefined, [[]], new Date(0)]) {
      expect(() => node("Button", {}, [junk as unknown as Child])).toThrow(/unsupported .* child of Button/);
    }
    // Only one array level is flattened, so a doubly-nested array is junk, and the message names
    // the enclosing node type so the failure points at the call site.
    expect(() => node("List", {}, [[[]]] as unknown as Child[])).toThrow(/unsupported object child of List/);
    expect(node("List", {}, [["a", "b"]]).children.map((c) => c.props.text)).toEqual(["a", "b"]); // one level flattens
  });

  it("drops empty strings and skips the children argument entirely when it is undefined", () => {
    expect(node("VStack", {}, ["", "a"]).children.map((c) => c.props.text)).toEqual(["a"]);
    expect(node("Text", { text: "x" }, undefined).children).toEqual([]);
    expect(node("Text").props).toEqual({});
    expect(node("Screen").type).toBe("Screen");
    expect(() => node(undefined as unknown as NodeType)).toThrow(/unknown node type undefined/);
  });

  it("copies props shallowly and keeps `key` for the id walk", () => {
    const nested = { deep: 1 };
    const props = { label: "x", key: "k", onPress: () => undefined, nested };
    const v = node("Button", props);
    props.label = "changed";
    nested.deep = 2;
    expect(v.props.label).toBe("x");
    expect((v.props.nested as typeof nested).deep).toBe(2); // the copy is shallow: nested objects stay shared
    expect(v.props.key).toBe("k");
    expect(typeof v.props.onPress).toBe("function");
  });

  it("recognizes only real nodes in isVNode", () => {
    expect(isVNode(node("Text", { text: "a" }))).toBe(true);
    for (const junk of [
      null,
      undefined,
      0,
      "Text",
      [],
      {},
      { type: "Nope", props: {}, children: [] },
      { type: "Text", props: {}, children: {} },
      { props: {}, children: [] },
    ]) {
      expect(isVNode(junk)).toBe(false);
    }
    // `props` is not part of the guard: a node() result always has it.
    expect(isVNode({ type: "Text", children: [] })).toBe(true);
  });
});

describe("render budget edges (R-02 quotas)", () => {
  function chain(depth: number): VNode {
    let tree: VNode = node("Text", { text: "leaf" });
    for (let i = 1; i < depth; i += 1) tree = node("VStack", {}, [tree]);
    return tree;
  }

  it("renders exactly MAX_DEPTH levels and refuses one more", () => {
    host = boot({ instanceId: "depth" });
    root = ui.createRoot();
    expect(() => root!.render(chain(32))).not.toThrow();
    expect(ids(host.lastCommit())).toHaveLength(32);
    expect(() => root!.render(chain(33))).toThrow(/tree depth exceeds 32 at /);
    expect(host.commits()).toHaveLength(1); // the rejected render posted nothing
    expect(root!.revision).toBe(1);
  });

  it("renders exactly MAX_NODES nodes and refuses one more", () => {
    host = boot({ instanceId: "nodes" });
    root = ui.createRoot();
    const atBudget = node(
      "VStack",
      {},
      Array.from({ length: MAX_NODES - 1 }, (_unused, i) => node("Text", { text: `t${String(i)}` })),
    );
    expect(() => root!.render(atBudget)).not.toThrow();
    expect(ids(host.lastCommit())).toHaveLength(MAX_NODES);
    const overBudget = node(
      "VStack",
      {},
      Array.from({ length: MAX_NODES }, (_unused, i) => node("Text", { text: `t${String(i)}` })),
    );
    expect(() => root!.render(overBudget)).toThrow(/tree exceeds 500 nodes \(at n0\.499\)/);
    expect(host.commits()).toHaveLength(1);
  });

  it("propagates a serialization failure without committing a partial tree or bumping the revision", () => {
    host = boot({ instanceId: "nan" });
    root = ui.createRoot();
    const seen: unknown[] = [];
    const press = (): void => {
      seen.push(1);
    };
    expect(() => root!.render(node("Button", { label: "x", onPress: press, ratio: Number.NaN }))).toThrow(/not serializable/);
    expect(host.commits()).toEqual([]);
    expect(root!.revision).toBe(0);
    // The handler registered during the aborted render is gone once a good render completes.
    root!.render(node("Text", { text: "ok" }));
    expect(__testing.handlerCount(root)).toBe(0);
    expect(root!.revision).toBe(1);
    host.tap({ handlerId: "h1", nodeId: "n0" });
    void flush(1);
    expect(seen).toEqual([]);
  });
});

describe("root.convert prop handling (SDK-02)", () => {
  it("drops undefined props, passes pre-allocated tokens through and keeps falsy ones", () => {
    host = boot({ instanceId: "props" });
    root = ui.createRoot();
    root.render(
      node("Button", {
        label: "x",
        onPress: "h7" as unknown as () => void, // not a function: must not be treated as a handler
        size: 0,
        hidden: false,
        text: "",
        missing: undefined,
        align: "center",
      }),
    );
    const props = host.lastCommit().root.props;
    expect(props).toEqual({ label: "x", onPress: "h7", size: 0, hidden: false, text: "", align: "center" });
    expect(__testing.handlerCount(root)).toBe(0); // nothing registered: the token was already a string
  });

  it("resolves Text.text from the prop in preference to nested strings", () => {
    host = boot({ instanceId: "text" });
    root = ui.createRoot();
    root.render(node("Text", { text: "prop wins" }, ["ignored"]));
    expect(host.lastCommit().root.props.text).toBe("prop wins");
    root.render(node("Text", {}, ["a", node("Text", { text: "b" })]));
    expect(host.lastCommit().root.props.text).toBe("ab");
    root.render(node("Text", { text: 12 as unknown as string }));
    // A non-string text prop falls back to the merged children, i.e. "" here.
    expect(host.lastCommit().root.props.text).toBe("");
  });

  it("drops non-Text children of a Text node and logs a warning per dropped child", () => {
    host = boot({ instanceId: "drop" });
    root = ui.createRoot();
    root.render(node("Text", { text: "keep" }, [node("Button", { label: "no" }), node("Button", { label: "nope" })]));
    const committed = host.lastCommit().root;
    expect(committed.children).toEqual([]);
    expect(committed.props.text).toBe("keep");
    const warnings = host.logs().filter((entry) => entry.level === "warn");
    expect(warnings).toHaveLength(2);
    expect(warnings[0]?.message).toMatch(/dropping non-Text child of n0/);
  });

  it("clamps Text.text to 4096 code units", () => {
    host = boot({ instanceId: "clamp" });
    root = ui.createRoot();
    root.render(node("Text", { text: "x".repeat(9000) }));
    const text = String(host.lastCommit().root.props.text);
    expect(text).toHaveLength(4096);
    root.render(node("Text", {}, ["y".repeat(4096), "z"]));
    expect(String(host.lastCommit().root.props.text)).toHaveLength(4096); // merged, then clamped
  });

  it("can fill the whole handler budget through render and reports the overflow without a commit", () => {
    host = boot({ instanceId: "budget" });
    root = ui.createRoot();
    const twoProps = (i: number): VNode =>
      node("Button", { key: `b${String(i)}`, label: `b${String(i)}`, onPress: () => undefined, onChange: () => undefined });
    const make = (count: number): VNode => node("VStack", {}, Array.from({ length: count }, (_unused, i) => twoProps(i)));
    expect(() => root!.render(make(MAX_HANDLERS / 2))).not.toThrow();
    expect(__testing.handlerCount(root)).toBe(MAX_HANDLERS);
    expect(() => root!.render(make(MAX_HANDLERS / 2 + 1))).toThrow(/handler table full/);
    expect(host.commits()).toHaveLength(1);
  });
});

describe("root lifecycle (SDK-02)", () => {
  it("re-mounts after unmount and keeps its revision across the gap", async () => {
    host = boot({ instanceId: "remount" });
    root = ui.createRoot();
    let calls = 0;
    const press = (): void => {
      calls += 1;
    };
    root.render(node("Button", { label: "x", onPress: press }));
    root.unmount();
    expect(root.revision).toBe(1); // unmount does not rewind the revision
    root.render(node("Button", { label: "x", onPress: press }));
    expect(root.revision).toBe(2);
    expect(host.commits()).toHaveLength(2);
    host.tap({ handlerId: "h2", nodeId: "n0" });
    await flush(1);
    expect(calls).toBe(1);
    expect(host.logs()).toEqual([]);
  });

  it("keeps two roots independent (separate tokens, separate handler tables)", async () => {
    host = boot({ instanceId: "two" });
    const a = ui.createRoot();
    root = ui.createRoot();
    const order: string[] = [];
    a.render(node("Button", { label: "a", onPress: () => order.push("a") }));
    root.render(node("Button", { label: "b", onPress: () => order.push("b") }));
    const [first, second] = host.commits();
    expect(first?.root.props.onPress).toBe("h1");
    expect(second?.root.props.onPress).toBe("h1"); // tokens restart per table, ids restart per tree
    host.tap({ handlerId: "h1", nodeId: "n0" });
    await flush(1);
    expect(order).toEqual(["a", "b"]); // both roots subscribed to the same event stream
    a.unmount();
    expect(__testing.handlerCount(a)).toBe(0);
    expect(__testing.handlerCount(root)).toBe(1);
  });

  it("reports -1 as the handler count of a foreign Root implementation", () => {
    expect(__testing.handlerCount({ render: () => undefined, unmount: () => undefined, revision: 0 } as unknown as Root)).toBe(-1);
  });

  it("shares one default root across mount() calls and forgets it on unmountDefault()", () => {
    host = boot({ instanceId: "default" });
    expect(__testing.defaultRevision()).toBe(0);
    mount(node("Text", { text: "one" }));
    mount(node("Text", { text: "two" }));
    expect(__testing.defaultRevision()).toBe(2);
    __testing.unmountDefault();
    expect(__testing.defaultRevision()).toBe(0);
    __testing.unmountDefault(); // tolerated when nothing is mounted
    mount(node("Text", { text: "three" }));
    expect(__testing.defaultRevision()).toBe(1); // a fresh root after teardown
    expect(host.commits().map((c) => c.revision)).toEqual([1, 2, 1]);
  });

  it("posts ready exactly once per instance even with several roots committing", () => {
    host = boot({ instanceId: "ready" });
    const a = ui.createRoot();
    root = ui.createRoot();
    a.render(node("Text", { text: "a" }));
    root.render(node("Text", { text: "b" }));
    expect(host.messages("ready")).toEqual([{ type: "ready", entryKind: "script" }]);
    expect(host.messages("fatal")).toEqual([]);
  });
});

describe("known bugs found while adding coverage", () => {
  it("BUG: packages/ui/src/root.ts:166 Text clamping slices by UTF-16 code units and can split an astral character", () => {
    // A surrogate pair straddling the 4096 boundary left an unpaired high surrogate in the
    // committed text, i.e. the "clamp to a safe size" rule could emit a string no strict UTF-8
    // decoder on a native host can represent. Fixed: the cut is moved back to a code-point boundary.
    // The budget keeps its unit: UTF-16 code units (`String.length`), the same count the preview
    // tree validator applies (`packages/preview/src/protocol/validateTree.ts:209`), so a clamped
    // commit is never rejected downstream for being "too long".
    host = boot({ instanceId: "surrogate" });
    root = ui.createRoot();
    root.render(node("Text", { text: `${"x".repeat(4095)}🎉rest` }));
    const text = String(host.lastCommit().root.props.text);
    expect(text.length).toBeLessThanOrEqual(4096); // the pair does not fit, so the clamp stops one code point earlier
    expect(text).toBe("x".repeat(4095));
    root.render(node("Text", { text: `${"x".repeat(4094)}🎉rest` }));
    expect(String(host.lastCommit().root.props.text)).toBe(`${"x".repeat(4094)}🎉`); // fills the budget exactly
    for (const committed of [text, String(host.lastCommit().root.props.text)]) {
      // Walk UTF-16 code units (`split("")`), not code points, so a complete pair is seen as a pair.
      const codes = committed.split("").map((c) => c.charCodeAt(0));
      const high = (c: number): boolean => c >= 0xd800 && c <= 0xdbff;
      const low = (c: number): boolean => c >= 0xdc00 && c <= 0xdfff;
      const loneSurrogate = codes.some((c, i) => (high(c) && !low(codes[i + 1] ?? 0)) || (low(c) && !high(codes[i - 1] ?? 0)));
      expect(loneSurrogate).toBe(false);
    }
  });
});
