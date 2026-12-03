import { getInstanceId, installGuest } from "@smush/runtime";
import type { GuestMessage, HostGlobals, HostMessage, UiEvent } from "@smush/runtime";
import type { UiTree } from "../src/wire.js";

export interface FakeHost extends HostGlobals {
  readonly sent: GuestMessage[];
  commits(): UiTree[];
  logs(): { level: string; message: string }[];
  messages(type: GuestMessage["type"]): GuestMessage[];
  deliver(msg: HostMessage): void;
  /** deliver a ui.event addressed to this instance and its latest revision */
  tap(event: { handlerId: string; nodeId: string } & Partial<UiEvent>): void;
  lastRevision(): number;
  lastCommit(): UiTree;
}

/** Host + installed guest, capturing every guest → host message (§6.1). */
export function boot(opts: { instanceId?: string } = {}): FakeHost {
  const sent: GuestMessage[] = [];
  const clock = 1_700_000_000_000;
  const host: HostGlobals = {
    post(json: string): void {
      sent.push(JSON.parse(json) as GuestMessage);
    },
    now(): number {
      return clock;
    },
  };
  if (opts.instanceId !== undefined) host.instanceId = opts.instanceId;
  (globalThis as { __smushHost?: HostGlobals }).__smushHost = host;
  installGuest();

  const fake: FakeHost = Object.assign(host, {
    sent,
    commits(): UiTree[] {
      return sent
        .filter((m) => m.type === "ui.commit")
        .map((m) => (m as unknown as { tree: UiTree }).tree);
    },
    logs(): { level: string; message: string }[] {
      return sent.filter((m) => m.type === "log").map((m) => m as unknown as { level: string; message: string });
    },
    messages(type: GuestMessage["type"]): GuestMessage[] {
      return sent.filter((m) => m.type === type);
    },
    deliver(msg: HostMessage): void {
      const guest = (globalThis as { __smushGuest?: { receive(json: string): void } }).__smushGuest;
      if (guest === undefined) throw new Error("guest not installed");
      guest.receive(JSON.stringify(msg));
    },
    tap(event: { handlerId: string; nodeId: string } & Partial<UiEvent>): void {
      fake.deliver({
        type: "ui.event",
        event: {
          instanceId: getInstanceId(),
          revision: fake.lastRevision(),
          eventType: "press",
          ...event,
        },
      });
    },
    lastRevision(): number {
      return fake.lastCommit().revision;
    },
    lastCommit(): UiTree {
      const last = fake.commits().at(-1);
      if (last === undefined) throw new Error("no ui.commit posted yet");
      return last;
    },
  });
  return fake;
}

/** Drain macrotasks so queued handler promises run. */
export async function flush(times = 3): Promise<void> {
  for (let i = 0; i < times; i += 1) {
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
  }
}

/** Ids of a committed tree in document order. */
export function ids(tree: UiTree): string[] {
  const out: string[] = [];
  const walk = (n: UiTree["root"]): void => {
    out.push(n.id);
    for (const child of n.children) walk(child);
  };
  walk(tree.root);
  return out;
}

/** Find a committed node by id. */
export function find(tree: UiTree, id: string): UiTree["root"] | undefined {
  return locate(tree.root, id);
}

function locate(node: UiTree["root"], id: string): UiTree["root"] | undefined {
  if (node.id === id) return node;
  for (const child of node.children) {
    const found = locate(child, id);
    if (found !== undefined) return found;
  }
  return undefined;
}
