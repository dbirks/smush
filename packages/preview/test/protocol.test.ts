import { describe, expect, it } from "vitest";
import {
  assertJsonSafeAndSized,
  parseGuestToHostMessage,
  validateFrameToParentMessage,
  validateParentToFrameMessage,
} from "../src/protocol/messages.js";
import { MAX_MESSAGE_BYTES, type UiTree } from "../src/protocol/types.js";
import { validateTree } from "../src/protocol/validateTree.js";

function makeValidTree(overrides: Partial<UiTree> = {}): UiTree {
  return {
    protocol: 1,
    instanceId: "inst-1",
    revision: 0,
    root: {
      id: "root",
      type: "Screen",
      props: { title: "Counter" },
      children: [
        {
          id: "txt-1",
          type: "Text",
          props: { text: "0" },
          children: [],
        },
        {
          id: "btn-1",
          type: "Button",
          props: { label: "Increment", role: "primary", onPress: "h1", testId: "increment" },
          children: [],
        },
      ],
    },
    ...overrides,
  };
}

describe("validateTree", () => {
  it("accepts a valid UI tree", () => {
    const res = validateTree(makeValidTree(), "watch");
    expect(res.ok).toBe(true);
    if (res.ok) {
      expect(res.nodeCount).toBe(3);
    }
  });

  it("rejects duplicate node IDs", () => {
    const tree = makeValidTree();
    tree.root.children[1]!.id = "txt-1";
    const res = validateTree(tree, "phone");
    expect(res.ok).toBe(false);
    if (!res.ok) expect(res.code).toBe("DUPLICATE_NODE_ID");
  });

  it("rejects invalid handler tokens", () => {
    const tree = makeValidTree();
    tree.root.children[1]!.props["onPress"] = "javascript:alert(1)";
    const res = validateTree(tree, "watch");
    expect(res.ok).toBe(false);
    if (!res.ok) expect(res.code).toBe("INVALID_HANDLER_TOKEN");
  });

  it("rejects leaf nodes with children", () => {
    const tree = makeValidTree();
    tree.root.children[0]!.children.push({
      id: "nested",
      type: "Spacer",
      props: {},
      children: [],
    });
    const res = validateTree(tree, "watch");
    expect(res.ok).toBe(false);
    if (!res.ok) expect(res.code).toBe("LEAF_NODE_HAS_CHILDREN");
  });

  it("enforces watch 500-node limit while allowing >500 on phone", () => {
    const makeBigTree = (count: number): UiTree => ({
      protocol: 1,
      instanceId: "inst-big",
      revision: 1,
      root: {
        id: "root",
        type: "Screen",
        props: {},
        children: [
          {
            id: "stack1",
            type: "VStack",
            props: {},
            children: Array.from({ length: 450 }, (_, i) => ({
              id: `t-${i}`,
              type: "Text",
              props: { text: "x" },
              children: [],
            })),
          },
          {
            id: "stack2",
            type: "VStack",
            props: {},
            children: Array.from({ length: count - 453 }, (_, i) => ({
              id: `t2-${i}`,
              type: "Text",
              props: { text: "y" },
              children: [],
            })),
          },
        ],
      },
    });
    const tree501 = makeBigTree(501);
    expect(validateTree(tree501, "watch").ok).toBe(false);
    expect(validateTree(tree501, "phone").ok).toBe(true);
  });

  it("enforces depth <= 32", () => {
    let cur: UiTree["root"] = { id: "leaf", type: "Text", props: { text: "deep" }, children: [] };
    for (let i = 32; i >= 1; i--) {
      cur = { id: `n-${i}`, type: "VStack", props: {}, children: [cur] };
    }
    const res = validateTree({ protocol: 1, instanceId: "d", revision: 0, root: cur }, "phone");
    expect(res.ok).toBe(false);
    if (!res.ok) expect(res.code).toBe("MAX_DEPTH_EXCEEDED");
  });
});

describe("message validation", () => {
  it("rejects NaN, Infinity, cyclic objects, and >1 MiB messages", () => {
    expect(assertJsonSafeAndSized({ n: Number.NaN }).ok).toBe(false);
    expect(assertJsonSafeAndSized({ n: Number.POSITIVE_INFINITY }).ok).toBe(false);

    const cyclic: Record<string, unknown> = {};
    cyclic["self"] = cyclic;
    expect(assertJsonSafeAndSized(cyclic).ok).toBe(false);

    const oversized = { t: "log", level: "info", message: "a".repeat(MAX_MESSAGE_BYTES + 10) };
    expect(assertJsonSafeAndSized(oversized).ok).toBe(false);
    expect(validateFrameToParentMessage(oversized)).toBeNull();
  });

  it("validates parent->frame and guest->host messages", () => {
    expect(
      validateParentToFrameMessage({
        t: "load",
        transferId: 1, chunks: 1, sha256: "a".repeat(64),
        profile: "watch",
      }),
    ).not.toBeNull();
    expect(validateParentToFrameMessage({ t: "load", bundle: "x", profile: "tablet" })).toBeNull();

    const parsed = parseGuestToHostMessage(
      JSON.stringify({
        type: "bridge.request",
        v: 1,
        requestId: "r1",
        method: "device.info",
        methodVersion: 1,
        args: {},
      }),
    );
    expect(parsed.ok).toBe(true);

    const badReq = parseGuestToHostMessage(
      JSON.stringify({
        type: "bridge.request",
        v: 1,
        requestId: "bad",
        method: "device.info",
        methodVersion: 1,
        args: {},
      }),
    );
    expect(badReq.ok).toBe(false);
  });
});
