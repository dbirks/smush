/**
 * AC-26 / P-17: the Counter contract.
 *
 * `examples/counter` (raw `@smush/sdk`, `entry_kind = "script"`) and `examples/counter-react`
 * (`@smush/react`, `entry_kind = "react"`) must behave identically: same texts, same `testId`s, same
 * capability usage, same persistence. `counterContract` registers the shared vitest cases once; each
 * example runs them by handing back a harness that mounts its own entry on a fresh mock host.
 *
 * Mock evidence only (SDK-07): this never stands in for a native host, a simulator or the server.
 */

import { describe, expect, it } from "vitest";
import type { UiNode } from "@smush/runtime";
import type { MockHost } from "../host.js";

/** One mounted Counter example, as the contract sees it. */
export interface CounterHarness {
  /** The mock host the app is mounted on; `restart` replaces it, so always read it fresh. */
  readonly host: MockHost;
  /** Flush queued bridge replies (and scheduled React work) with real macrotasks. */
  settle(): Promise<void>;
  /** Unmount the app and mount the same entry again against the same storage. */
  restart(): Promise<void>;
}

/** The `testId`s and texts both Counter examples commit (EX-01; keep the examples in step). */
const TITLE = "Counter";
const COUNT_ID = "count";
const BUTTON_ID = "increment";
const BUTTON_LABEL = "Increment";

function rootOf(harness: CounterHarness): UiNode {
  const tree = harness.host.tree();
  if (tree === undefined) throw new Error("counter contract: the app committed no tree");
  return tree.root;
}

function nodeOf(harness: CounterHarness, testId: string): UiNode {
  const node = harness.host.find(testId);
  if (node === undefined) throw new Error(`counter contract: no committed node with testId "${testId}"`);
  return node;
}

/** Revision of the committed tree; a cold start restarts this counter, a re-render does not. */
function revisionOf(harness: CounterHarness): number {
  const tree = harness.host.tree();
  if (tree === undefined) throw new Error("counter contract: the app committed no tree");
  return tree.revision;
}

/** `props.text` of a committed node — Text nodes carry their content there (R-02). */
function textOf(harness: CounterHarness, testId: string): string {
  return String(nodeOf(harness, testId).props["text"] ?? "");
}

/** Press through the bridge (host dispatch, staleness gate included) and let the app re-commit. */
async function press(harness: CounterHarness, testId: string): Promise<void> {
  harness.host.tap(testId);
  await harness.settle();
}

/**
 * Register the shared Counter cases. Call it from a vitest file in each example with a loader that
 * mounts that example's entry on a fresh mock host over fresh storage.
 */
export function counterContract(load: () => Promise<CounterHarness>): void {
  describe("counter contract (AC-26, P-17)", () => {
    it("commits the same shell: title, a zero count and an increment button", async () => {
      const harness = await load();
      try {
        const root = rootOf(harness);
        expect(root.type).toBe("Screen");
        expect(root.props["title"]).toBe(TITLE);
        expect(nodeOf(harness, COUNT_ID).type).toBe("Text");
        expect(textOf(harness, COUNT_ID)).toBe("0");
        const button = nodeOf(harness, BUTTON_ID);
        expect(button.type).toBe("Button");
        expect(button.props["label"]).toBe(BUTTON_LABEL);
        expect(typeof button.props["onPress"]).toBe("string");
      } finally {
        harness.host.dispose();
      }
    });

    it("renders 1 after one press", async () => {
      const harness = await load();
      try {
        await press(harness, BUTTON_ID);
        expect(textOf(harness, COUNT_ID)).toBe("1");
      } finally {
        harness.host.dispose();
      }
    });

    it("restores the persisted count after a restart", async () => {
      const harness = await load();
      try {
        await press(harness, BUTTON_ID);
        expect(textOf(harness, COUNT_ID)).toBe("1");
        const revisionBefore = revisionOf(harness);
        await harness.restart();
        // Guard against a restart that is really a re-render: a fresh mount commits at a lower
        // revision, and only a fresh mount can prove the value came back from storage.
        expect(revisionOf(harness)).toBeLessThan(revisionBefore);
        expect(textOf(harness, COUNT_ID)).toBe("1");
      } finally {
        harness.host.dispose();
      }
    });

    it("renders 2 after a second press", async () => {
      const harness = await load();
      try {
        await press(harness, BUTTON_ID);
        expect(textOf(harness, COUNT_ID)).toBe("1");
        await press(harness, BUTTON_ID);
        expect(textOf(harness, COUNT_ID)).toBe("2");
      } finally {
        harness.host.dispose();
      }
    });
  });
}
