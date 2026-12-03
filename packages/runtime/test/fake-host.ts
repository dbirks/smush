import type { GuestMessage, HostGlobals, HostMessage } from "../src/index.js";

export interface FakeHost extends HostGlobals {
  /** every posted message, decoded, in order */
  readonly sent: GuestMessage[];
  /** raw JSON strings as posted */
  readonly raw: string[];
  /** messages of a given envelope type */
  ofType(type: GuestMessage["type"]): GuestMessage[];
  /** deliver a host → guest message through globalThis.__smushGuest.receive */
  deliver(msg: HostMessage): void;
  /** deliver a raw string (for malformed-input tests) */
  deliverRaw(json: string): void;
  /** move the host clock */
  advance(ms: number): void;
}

/**
 * Minimal host per docs/ARCHITECTURE.md §6.1: post/now, and the engine's own setTimeout/clearTimeout.
 * The runtime itself references nothing DOM- or Node-specific.
 */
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
    deliver(msg: HostMessage): void {
      guestReceive(JSON.stringify(msg));
    },
    deliverRaw: guestReceive,
    advance(ms: number): void {
      clock += ms;
    },
  });
  (globalThis as { __smushHost?: HostGlobals }).__smushHost = fake;
  return fake;
}

/** A wire-shaped UiTree for commit tests. */
export function fakeTree(revision: number, text = "hello"): unknown {
  return {
    protocol: 1,
    instanceId: "itest",
    revision,
    root: { id: "n0", type: "Text", props: { text }, children: [] },
  };
}

/** Drain macrotasks so host timers and queued handlers can run. */
export async function tick(times = 2): Promise<void> {
  for (let i = 0; i < times; i += 1) {
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
  }
}
