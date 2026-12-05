/**
 * Coverage round 2 for @smush/react (R-03, SDK-01, SDK-02, SDK-07): the exports
 * `test/react.test.tsx` never reaches directly — `formatErrorMessage` / `safeLogError` /
 * `SmushErrorBoundary` as standalone units (`errorBoundary.ts`), `containerToVNode` and the
 * reconciler's instance rules (`reconciler.ts`), `installReact()` re-registration (`mount.ts`),
 * and the latest-closure rule of `useLifecycle` (`hooks.ts`). JSX is avoided so the file can be
 * plain `.ts`: everything goes through `createElement`.
 */

import React, { Component, createElement, Fragment, useState } from "react";
import type { Dispatch, ReactNode, SetStateAction } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { __testing, installGuest } from "@smush/runtime";
import type { UiNode } from "@smush/runtime";
import {
  EmptyState,
  REACT_VERSION_REQUIRED,
  SmushErrorBoundary,
  Text,
  installReact,
  mount,
  useLifecycle,
} from "../src/index.js";
import { formatErrorMessage, safeLogError } from "../src/errorBoundary.js";
import { containerToVNode } from "../src/reconciler.js";
import type { RootContainer, UiRoot } from "../src/reconciler.js";
import { installFakeHost, tick } from "./fake-host.js";

function freshHost(instanceId: string) {
  __testing.resetForTests();
  const host = installFakeHost({ instanceId });
  installGuest();
  return host;
}

afterEach(() => {
  __testing.resetForTests();
  vi.restoreAllMocks();
});

describe("formatErrorMessage (errorBoundary.ts)", () => {
  it("returns Error.message for Error and subclass instances, never the stack", () => {
    expect(formatErrorMessage(new Error("boom"))).toBe("boom");
    class AppError extends Error {
      constructor() {
        super("subclassed");
        this.name = "AppError";
      }
    }
    expect(formatErrorMessage(new AppError())).toBe("subclassed");
    expect(formatErrorMessage(new Error(""))).toBe("");
  });

  it("passes strings through and JSON-encodes plain values", () => {
    expect(formatErrorMessage("plain string")).toBe("plain string");
    expect(formatErrorMessage("")).toBe("");
    expect(formatErrorMessage({ a: 1, b: [1, 2] })).toBe('{"a":1,"b":[1,2]}');
    expect(formatErrorMessage([1, "two"])).toBe('[1,"two"]');
    expect(formatErrorMessage(null)).toBe("null");
    expect(formatErrorMessage(true)).toBe("true");
    expect(formatErrorMessage(0)).toBe("0");
    expect(formatErrorMessage(Number.NaN)).toBe("null"); // JSON.stringify(NaN) === "null"
    // A Date serialises, so the JSON branch wins over String().
    expect(formatErrorMessage(new Date("2020-01-02T03:04:05.000Z"))).toBe('"2020-01-02T03:04:05.000Z"');
  });

  it("falls back to String() when JSON.stringify throws or returns undefined", () => {
    const circular: Record<string, unknown> = { name: "loop" };
    circular["self"] = circular;
    expect(formatErrorMessage(circular)).toBe("[object Object]");

    expect(formatErrorMessage(undefined)).toBe("undefined");
    expect(formatErrorMessage(Symbol("sym"))).toBe("Symbol(sym)");
    expect(formatErrorMessage(10n)).toBe("10"); // BigInt is not JSON-serialisable
    const fn = function named(): number {
      return 1;
    };
    expect(formatErrorMessage(fn)).toBe(String(fn));

    const badToJSON = {
      toJSON(): unknown {
        throw new Error("toJSON exploded");
      },
    };
    expect(formatErrorMessage(badToJSON)).toBe("[object Object]");
  });
});

describe("safeLogError (errorBoundary.ts)", () => {
  it("forwards the formatted message to the runtime log at level error", () => {
    const host = freshHost("safe");
    safeLogError(new Error("render failed"));
    safeLogError({ code: 42 });
    const errors = host.logs("error");
    expect(errors.map((l) => l.message)).toEqual(["render failed", '{"code":42}']);
  });

  it("clamps the message to the runtime's log budget", () => {
    const host = freshHost("clamp");
    safeLogError("x".repeat(9000));
    const errors = host.logs("error");
    expect(errors).toHaveLength(1);
    expect(errors[0]?.message).toBe("x".repeat(4096));
  });

  it("swallows the failure when no host bridge is installed", () => {
    __testing.resetForTests();
    delete (globalThis as { __smushHost?: unknown }).__smushHost;
    expect(() => safeLogError(new Error("no bridge"))).not.toThrow();
  });
});

describe("SmushErrorBoundary as a unit (errorBoundary.ts)", () => {
  it("keeps an Error as-is and wraps every other throw value in one", () => {
    const err = new Error("real error");
    expect(SmushErrorBoundary.getDerivedStateFromError(err)).toEqual({ error: err });

    const fromString = SmushErrorBoundary.getDerivedStateFromError("just a string");
    expect(fromString.error).toBeInstanceOf(Error);
    expect(fromString.error?.message).toBe("just a string");

    const fromObject = SmushErrorBoundary.getDerivedStateFromError({ why: "nope" });
    expect(fromObject.error?.message).toBe('{"why":"nope"}');

    const fromNull = SmushErrorBoundary.getDerivedStateFromError(null);
    expect(fromNull.error?.message).toBe("null");
  });

  it("logs the caught value on componentDidCatch and swallows a missing bridge", () => {
    const host = freshHost("boundary");
    const boundary = new SmushErrorBoundary({ children: null });
    boundary.componentDidCatch(new Error("caught one"));
    boundary.componentDidCatch({ code: "X" });
    expect(host.logs("error").map((l) => l.message)).toEqual(["caught one", '{"code":"X"}']);

    __testing.resetForTests();
    delete (globalThis as { __smushHost?: unknown }).__smushHost;
    expect(() => boundary.componentDidCatch("no bridge either")).not.toThrow();
  });

  it("renders children while healthy and an EmptyState diagnostic once errored", () => {
    const child = createElement(Text, { text: "hi" });
    const healthy = new SmushErrorBoundary({ children: child });
    expect(healthy.render()).toBe(child);

    const noChildren = new SmushErrorBoundary({});
    expect(noChildren.render()).toBeNull();

    const errored = new SmushErrorBoundary({ children: child });
    errored.state = SmushErrorBoundary.getDerivedStateFromError("kaboom");
    const shown = errored.render() as { type: unknown; props: Record<string, unknown> };
    expect(shown.type).toBe(EmptyState);
    expect(shown.props["title"]).toBe("Something went wrong");
    expect(shown.props["message"]).toBe("kaboom");
  });

  it("is a React Component subclass with a null-error initial state", () => {
    const boundary = new SmushErrorBoundary({ children: null });
    expect(boundary).toBeInstanceOf(Component);
    expect(boundary.state).toEqual({ error: null });
    expect(boundary.state.error).not.toBeInstanceOf(Error);
  });
});

describe("containerToVNode (reconciler.ts instance rules)", () => {
  const root = { render: () => undefined, unmount: () => undefined } as unknown as UiRoot;
  const container = (children: unknown[]): RootContainer =>
    ({ children: children as RootContainer["children"], root, unmounted: false }) as RootContainer;
  const instance = (type: string, props: Record<string, unknown>, children: unknown[] = []) => ({
    type,
    props,
    children,
  });
  const text = (value: string) => ({ text: value });

  it("wraps zero or several root children in a bare VStack and passes one child through", () => {
    expect(containerToVNode(container([]))).toEqual({ type: "VStack", props: {}, children: [] });

    const two = containerToVNode(container([instance("Text", { text: "a" }), text("b")]));
    expect(two.type).toBe("VStack");
    expect(two.children).toHaveLength(2);
    expect(two.children[0]?.props["text"]).toBe("a");
    expect(two.children[1]?.props["text"]).toBe("b");

    const one = containerToVNode(container([instance("Screen", { title: "T" })]));
    expect(one.type).toBe("Screen");
    expect(one.props["title"]).toBe("T");
  });

  it("joins a Text instance's children into its text prop and coerces a missing one", () => {
    const joined = containerToVNode(
      container([instance("Text", { text: "a" }, [text("b"), instance("Text", { text: "c" })])]),
    );
    expect(joined.props["text"]).toBe("bc");
    expect(joined.children).toEqual([]);

    const numberish = containerToVNode(container([instance("Text", { text: 7 })]));
    expect(numberish.props["text"]).toBe("7");
    for (const value of [undefined, null]) {
      const coerced = containerToVNode(container([instance("Text", { text: value })]));
      expect(coerced.props["text"]).toBe("");
    }
  });

  it("maps a Button's plain-text children to label, but keeps element children as children", () => {
    const labelOnly = containerToVNode(container([instance("Button", {}, [text("Sa"), text("ve")])]));
    expect(labelOnly.props["label"]).toBe("Save");
    expect(labelOnly.children).toEqual([]);

    // A label prop already set wins over the children.
    const explicit = containerToVNode(container([instance("Button", { label: "Keep" }, [text("Ignored")])]));
    expect(explicit.props["label"]).toBe("Keep");

    // Mixed (non-text) children fall through to the normal child path.
    const mixed = containerToVNode(
      container([instance("Button", {}, [text("Go "), instance("Icon", { name: "star" })])]),
    );
    expect(mixed.props["label"]).toBeUndefined();
    expect(mixed.children.map((c) => c.type)).toEqual(["Text", "Icon"]);
  });

  it("drops children of every leaf type and drops undefined/children/ref props", () => {
    const leaf = containerToVNode(
      container([instance("Icon", { name: "star", hidden: undefined, children: "x", ref: {} }, [text("nope")])]),
    );
    expect(leaf.type).toBe("Icon");
    expect(leaf.children).toEqual([]);
    expect(Object.keys(leaf.props).sort()).toEqual(["name"]);

    for (const type of ["Text", "Image", "Divider", "Spacer", "TextInput", "Toggle", "Picker", "Slider", "Progress", "EmptyState"]) {
      const node = containerToVNode(container([instance(type, {}, [text("dropped")])]));
      expect(node.children, type).toEqual([]);
    }
  });

  it("recurses through containers, preserving key and hidden metadata only when known", () => {
    const nested = containerToVNode(
      container([
        instance("VStack", { spacing: 4 }, [
          instance("HStack", {}, [instance("Text", { text: "deep", hidden: true })]),
        ]),
      ]),
    );
    expect(nested.children[0]?.children[0]?.props["text"]).toBe("deep");
    expect(nested.children[0]?.children[0]?.props["hidden"]).toBe(true);
  });
});

describe("mount() instance rules and lifecycle wiring", () => {
  it("never throws for a non-component argument: React's error reaches the boundary", () => {
    const host = freshHost("bad-arg");
    for (const bad of [undefined, "str", 42, {}, []]) {
      expect(() => mount(bad as never)).not.toThrow();
    }
    // Each bad entrypoint produced one logged error and one EmptyState diagnostic tree.
    expect(host.commits()).toHaveLength(5);
    expect(host.latestTree().root.type).toBe("EmptyState");
    expect(host.logs("error")).toHaveLength(5);
    expect(host.logs("error")[1]?.message).toContain('Unknown Smush UI component "str"');
  });

  it("catches an unknown host type in the top-level boundary and names the type", () => {
    const host = freshHost("bogus");
    const app = mount(() => createElement("Bogus" as unknown as string, null));
    const tree = host.latestTree();
    expect(tree.root.type).toBe("EmptyState");
    expect(tree.root.props["message"]).toContain("Bogus");
    expect(host.logs("error").some((l) => l.message.includes("Bogus"))).toBe(true);
    app.unmount();
  });

  it("commits an EmptyState for a React version other than the pinned one", () => {
    const host = freshHost("ver2");
    const react = React as unknown as { version: string };
    const original = react.version;
    try {
      react.version = "19.3.0";
      expect(REACT_VERSION_REQUIRED).toBe("19.3.1");
      const app = mount(() => createElement(Text, { text: "never" }));
      expect(host.latestTree().root.props["title"]).toBe("React version mismatch");
      expect(host.logs("error").some((l) => l.message.includes("19.3.0"))).toBe(true);
      app.unmount();
    } finally {
      react.version = original;
    }
  });

  it("keeps a generated key per instance and reuses the React key when it fits the budget", async () => {
    const host = freshHost("keys");
    let toggle: Dispatch<SetStateAction<number>> | undefined;

    function App(): ReactNode {
      const [n, setN] = useState(0);
      toggle = setN;
      return createElement(
        Fragment,
        null,
        createElement(Text, { key: "short-key", text: `k${n}` }),
        createElement(Text, { key: "x".repeat(200), text: `l${n}` }),
        createElement(Text, { text: `u${n}` }),
      );
    }

    const app = mount(App);
    const nodes0 = findAllTextNodes(host.latestTree().root);
    expect(nodes0.map((n) => n.props["key"])).toEqual(["short-key", expect.any(String), expect.any(String)]);
    expect(String(nodes0[2]?.props["key"])).toMatch(/^rk\d+$/);

    toggle?.((n) => n + 1);
    await tick();
    const nodes1 = findAllTextNodes(host.latestTree().root);
    expect(nodes1.map((n) => n.props["text"])).toEqual(["k1", "l1", "u1"]);
    // Ids and generated keys survive the re-render.
    expect(nodes1.map((n) => n.id)).toEqual(nodes0.map((n) => n.id));
    expect(nodes1.map((n) => n.props["key"])).toEqual(nodes0.map((n) => n.props["key"]));
    app.unmount();
  });

  it("drops undefined props and renders falsy children as nothing", async () => {
    const host = freshHost("undefined-props");
    let toggle: Dispatch<SetStateAction<number>> | undefined;

    function App(): ReactNode {
      const [n, setN] = useState(0);
      toggle = setN;
      return createElement(
        Text,
        { text: String(n), testId: n === 0 ? "shown" : undefined, accessibilityLabel: "label" },
        n === 0 ? "suffix" : null,
        false,
        [],
      );
    }

    const app = mount(App);
    expect(host.latestTree().root.props["testId"]).toBe("shown");

    toggle?.((n) => n + 1);
    await tick();
    const root = host.latestTree().root;
    expect(root.props["text"]).toBe("1");
    expect("testId" in root.props).toBe(false);
    expect(root.props["accessibilityLabel"]).toBe("label");
    app.unmount();
  });

  it("renders the number 0 as a text node (0 is not skipped like false)", () => {
    const host = freshHost("zero");
    const app = mount(() => createElement(Text, {}, 0 as unknown as string));
    expect(host.latestTree().root.props["text"]).toBe("0");
    app.unmount();
  });

  it("ignores commits that arrive after unmount and stops lifecycle callbacks", async () => {
    const host = freshHost("post-unmount");
    let toggle: Dispatch<SetStateAction<number>> | undefined;
    const phases: string[] = [];

    function App(): ReactNode {
      const [, setN] = useState(0);
      toggle = setN;
      useLifecycle((phase) => {
        phases.push(phase);
      });
      return createElement(Text, { text: "a" });
    }

    const app = mount(App);
    const commits = host.commits().length;
    host.deliver({ type: "lifecycle", phase: "resume" });
    expect(phases).toEqual(["resume"]);

    app.unmount();
    app.unmount(); // idempotent: the second call must not touch the root again
    host.deliver({ type: "lifecycle", phase: "stop" });
    expect(phases).toEqual(["resume"]);

    toggle?.((n) => n + 1);
    await tick();
    expect(host.commits()).toHaveLength(commits);
  });
});

describe("useLifecycle latest-closure rule (hooks.ts)", () => {
  it("calls the newest listener closure without resubscribing when the component re-renders", async () => {
    const host = freshHost("lifecycle-ref");
    const seen: Array<{ phase: string; count: number }> = [];
    let bump: Dispatch<SetStateAction<number>> | undefined;

    function App(): ReactNode {
      const [count, setCount] = useState(0);
      bump = () => setCount((c) => c + 1);
      useLifecycle((phase) => {
        seen.push({ phase, count });
      });
      return createElement(Text, { text: `c${count}` });
    }

    const app = mount(App);
    host.deliver({ type: "lifecycle", phase: "start" });
    expect(seen).toEqual([{ phase: "start", count: 0 }]);

    bump?.((n) => n + 1);
    await tick();
    host.deliver({ type: "lifecycle", phase: "suspend" });
    // The same subscription now reports the *current* render's state, not the first one.
    expect(seen.map((s) => s.count)).toEqual([0, 1]);
    expect(seen[1]?.phase).toBe("suspend");

    app.unmount();
    host.deliver({ type: "lifecycle", phase: "stop" });
    expect(seen).toHaveLength(2);
  });

  it("notifies every mounted subscriber once per phase and skips unknown phases", () => {
    const host = freshHost("lifecycle-many");
    const hits: string[] = [];

    function Listener({ tag }: { tag: string }): ReactNode {
      useLifecycle((phase) => {
        hits.push(`${tag}:${phase}`);
      });
      return createElement(Text, { text: tag });
    }

    const first = mount(() => createElement(Listener, { tag: "a" }));
    const second = mount(() => createElement(Listener, { tag: "b" }));
    host.deliver({ type: "lifecycle", phase: "resume" });
    expect(hits).toEqual(["a:resume", "b:resume"]);

    host.deliver({ type: "lifecycle", phase: "not-a-phase" as never });
    expect(hits).toHaveLength(2);

    first.unmount();
    host.deliver({ type: "lifecycle", phase: "suspend" });
    expect(hits).toEqual(["a:resume", "b:resume", "b:suspend"]);
    second.unmount();
  });
});

describe("installReact (mount.ts registration)", () => {
  it("is idempotent: re-installing the mounter still mounts a react entrypoint", async () => {
    __testing.resetForTests();
    const host = installFakeHost({ instanceId: "reinstall" });
    installReact();
    installReact();
    (globalThis as { __smushApp?: unknown }).__smushApp = {
      kind: "react",
      default: () => createElement(Text, { text: "mounted twice" }),
    };
    await installGuest().start();
    expect(host.ofType("ready")).toEqual([{ type: "ready", entryKind: "react" }]);
    expect(host.latestTree().root.props["text"]).toBe("mounted twice");
    __testing.resetForTests();
  });
});

function findAllTextNodes(root: UiNode): Array<{ id: string; props: Record<string, unknown> }> {
  const out: Array<{ id: string; props: Record<string, unknown> }> = [];
  const walk = (node: UiNode): void => {
    if (node.type === "Text") out.push({ id: node.id, props: node.props });
    for (const child of node.children) walk(child);
  };
  walk(root);
  return out;
}
