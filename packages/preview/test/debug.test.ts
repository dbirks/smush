import { describe, expect, it } from "vitest";
import { PreviewDebugger } from "../src/debug.js";
import { PreviewHost } from "../src/host.js";
import type { UiEvent, UiTree } from "../src/protocol/types.js";

function commitSampleTree(host: PreviewHost, revision = 1): UiTree {
  const tree: UiTree = {
    protocol: 1,
    instanceId: "inst-dbg",
    revision,
    root: {
      id: "scr",
      type: "Screen",
      props: { title: "Demo" },
      children: [
        { id: "count", type: "Text", props: { text: `Rev ${revision}`, testId: "count" }, children: [] },
        { id: "btn", type: "Button", props: { label: "Add", onPress: "h1", testId: "add" }, children: [] },
        { id: "inp", type: "TextInput", props: { value: "", placeholder: "Name", onChange: "h2", onSubmit: "h3" }, children: [] },
        { id: "lst", type: "List", props: { onEndReached: "h4" }, children: [] },
      ],
    },
  };
  host.handleGuestMessage(JSON.stringify({ type: "ui.commit", ...tree }));
  return tree;
}

describe("PreviewDebugger (W-03)", () => {
  it("regenerates refs per snapshot and rejects stale refs with STALE_REVISION", async () => {
    const events: UiEvent[] = [];
    const host = new PreviewHost({
      deliverToGuest: (json) => {
        const msg = JSON.parse(json) as UiEvent & { type: string };
        if (msg.type === "ui.event") events.push(msg);
      },
      onTree: () => {},
      onInvalidTree: () => {},
      onLog: () => {},
      onFatal: () => {},
    });
    host.configure({ profile: "watch" });
    const dbg = new PreviewDebugger({ host });
    commitSampleTree(host, 1);

    const snap1 = await dbg.execute("snapshot");
    expect(snap1.ok).toBe(true);
    const elements = (snap1 as { ok: true; result: { elements: Array<{ ref: string; testId?: string; role: string }> } }).result.elements;
    const btnRef = elements.find((e) => e.testId === "add")!.ref;
    const inpRef = elements.find((e) => e.role === "textbox")!.ref;
    const listRef = elements.find((e) => e.role === "list")!.ref;

    // Tap, input, scroll, inspect all work with current snapshot refs
    expect((await dbg.execute("tap", { ref: btnRef })).ok).toBe(true);
    expect((await dbg.execute("input", { ref: inpRef, text: "hello", submit: true })).ok).toBe(true);
    expect((await dbg.execute("scroll", { ref: listRef, direction: "down" })).ok).toBe(true);
    expect((await dbg.execute("inspect", { ref: btnRef })).ok).toBe(true);
    expect(events.map((e) => e.eventType)).toEqual(["press", "change", "submit", "endReached"]);

    // Taking a new snapshot invalidates previous refs
    const snap2 = await dbg.execute("snapshot");
    expect(snap2.ok).toBe(true);
    const staleTap = await dbg.execute("tap", { ref: btnRef });
    expect(staleTap).toEqual({
      ok: false,
      error: {
        code: "STALE_REVISION",
        message: "ref is stale; take a new snapshot",
        retryable: false,
      },
    });
  });

  it("maintains a 500-entry log ring buffer, wait, and screenshot unavailable", async () => {
    const host = new PreviewHost({
      deliverToGuest: () => {},
      onTree: () => {},
      onInvalidTree: () => {},
      onLog: () => {},
      onFatal: () => {},
    });
    host.configure({ profile: "watch" });
    const dbg = new PreviewDebugger({ host });
    commitSampleTree(host, 1);

    for (let i = 1; i <= 550; i++) {
      host.addLog("info", `entry-${i}`);
    }
    const logsRes = await dbg.execute("logs", { limit: 600 });
    expect(logsRes.ok).toBe(true);
    const logs = (logsRes as { ok: true; result: { logs: Array<{ message: string }> } }).result.logs;
    expect(logs).toHaveLength(500);
    expect(logs[0]!.message).toBe("entry-51");
    expect(logs[499]!.message).toBe("entry-550");

    expect(await dbg.execute("screenshot")).toEqual({
      ok: true,
      result: {
        unavailable: true,
        reason: "Screenshots are captured by Playwright from outside the preview frame",
      },
    });

    expect((await dbg.execute("wait", { testId: "add", timeoutMs: 200 })).ok).toBe(true);
    const waitMiss = await dbg.execute("wait", { testId: "missing", timeoutMs: 40 });
    expect(waitMiss).toMatchObject({ ok: false, error: { code: "TIMEOUT" } });
  });

  it("runs debug eval in an isolated context with no host bridge", async () => {
    const host = new PreviewHost({
      deliverToGuest: () => {},
      onTree: () => {},
      onInvalidTree: () => {},
      onLog: () => {},
      onFatal: () => {},
    });
    host.configure({ profile: "watch" });
    const dbg = new PreviewDebugger({ host });

    const res = await dbg.execute("eval", {
      code: "({ sum: 2 + 3, hasHost: typeof __smushHost, hasSetTimeout: typeof setTimeout })",
    });
    expect(res).toEqual({
      ok: true,
      result: { sum: 5, hasHost: "undefined", hasSetTimeout: "undefined" },
    });

    const loopRes = await dbg.execute("eval", { code: "while (true) {}" });
    expect(loopRes.ok).toBe(false);
  });
});

describe("preview commit ordering", () => {
  it("rejects older, replayed, and foreign commits and resets on replacement", () => {
    const host = new PreviewHost({ deliverToGuest: () => {}, onTree: () => {}, onInvalidTree: () => {}, onLog: () => {}, onFatal: () => {} });
    host.configure({ profile: "watch" });
    commitSampleTree(host, 3);
    commitSampleTree(host, 2);
    commitSampleTree(host, 3);
    const foreign = { ...commitSampleTree(host, 4), instanceId: "foreign", revision: 5 };
    host.handleGuestMessage(JSON.stringify({ type: "ui.commit", tree: foreign }));
    expect(host.getCurrentTree()?.revision).toBe(4);
    host.configure({ profile: "watch" });
    host.handleGuestMessage(JSON.stringify({ type: "ui.commit", tree: { ...foreign, revision: 1 } }));
    expect(host.getCurrentTree()?.revision).toBe(1);
  });
});
