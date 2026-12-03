import type { GuestMessage, HostGlobals, HostMessage, UiNode, UiTree } from "@smush/runtime";

export interface FakeHost extends HostGlobals {
  readonly sent: GuestMessage[];
  readonly raw: string[];
  ofType(type: GuestMessage["type"]): GuestMessage[];
  commits(): UiTree[];
  latestTree(): UiTree;
  logs(level?: "debug" | "info" | "warn" | "error"): Array<{ level: string; message: string }>;
  deliver(msg: HostMessage): void;
  advance(ms: number): void;
}

export function installFakeHost(opts: { instanceId?: string; now?: number } = {}): FakeHost {
  const sent: GuestMessage[] = [];
  const raw: string[] = [];
  let clock = opts.now ?? 1_700_000_000_000;

  const host: HostGlobals = {
    post(json: string): void {
      raw.push(json);
      sent.push(JSON.parse(json) as GuestMessage);
    },
    now(): number {
      return clock;
    },
  };
  if (opts.instanceId !== undefined) host.instanceId = opts.instanceId;

  function guestReceive(json: string): void {
    const guest = (globalThis as { __smushGuest?: { receive(json: string): void } }).__smushGuest;
    if (guest === undefined) throw new Error("guest not installed: call installGuest() first");
    guest.receive(json);
  }

  const fake: FakeHost = Object.assign(host, {
    sent,
    raw,
    ofType(type: GuestMessage["type"]): GuestMessage[] {
      return sent.filter((m) => m.type === type);
    },
    commits(): UiTree[] {
      return sent
        .filter((m): m is Extract<GuestMessage, { type: "ui.commit" }> => m.type === "ui.commit")
        .map((m) => m.tree);
    },
    latestTree(): UiTree {
      const all = fake.commits();
      const last = all[all.length - 1];
      if (last === undefined) throw new Error("no ui.commit posted yet");
      return last;
    },
    logs(level?: "debug" | "info" | "warn" | "error"): Array<{ level: string; message: string }> {
      return sent
        .filter((m): m is Extract<GuestMessage, { type: "log" }> => m.type === "log")
        .filter((m) => level === undefined || m.level === level)
        .map((m) => ({ level: m.level, message: m.message }));
    },
    deliver(msg: HostMessage): void {
      guestReceive(JSON.stringify(msg));
    },
    advance(ms: number): void {
      clock += ms;
    },
  });

  (globalThis as { __smushHost?: HostGlobals }).__smushHost = fake;
  return fake;
}

export function findNode(root: UiNode, predicate: (n: UiNode) => boolean): UiNode | undefined {
  if (predicate(root)) return root;
  for (const child of root.children) {
    const found = findNode(child, predicate);
    if (found !== undefined) return found;
  }
  return undefined;
}

export function findAllNodes(root: UiNode, predicate: (n: UiNode) => boolean): UiNode[] {
  const out: UiNode[] = [];
  if (predicate(root)) out.push(root);
  for (const child of root.children) {
    out.push(...findAllNodes(child, predicate));
  }
  return out;
}

export async function tick(times = 3): Promise<void> {
  for (let i = 0; i < times; i += 1) {
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
  }
}
