import type { Handler } from "./node.js";
import { EVENT_FOR_PROP, type HandlerProp, type UiEvent } from "./wire.js";

/** One registered callback: opaque token ↔ function, plus the revision it was (re)registered at. */
export interface HandlerEntry {
  readonly token: string;
  readonly nodeId: string;
  readonly prop: HandlerProp;
  readonly fn: Handler;
  revision: number;
}

/** Upper bound on live callbacks per root; trees are bounded by MAX_NODES anyway (R-01 quotas). */
export const MAX_HANDLERS = 500;

/**
 * Instance-local handler table (SDK-02): functions never cross the wire, only `h<n>` tokens do.
 * Tokens stay stable while the function identity for a (node id, prop) pair is unchanged; a replaced
 * function gets a fresh token so the host can never invoke the previous callback.
 */
export class HandlerTable {
  private readonly byToken = new Map<string, HandlerEntry>();
  private readonly byKey = new Map<string, HandlerEntry>();
  private seq = 0;

  static key(nodeId: string, prop: HandlerProp): string {
    return `${nodeId}|${prop}`;
  }

  register(nodeId: string, prop: HandlerProp, fn: Handler, revision: number): string {
    const key = HandlerTable.key(nodeId, prop);
    const existing = this.byKey.get(key);
    if (existing !== undefined && existing.fn === fn) {
      existing.revision = revision;
      return existing.token;
    }
    if (existing !== undefined) {
      this.byToken.delete(existing.token);
      this.byKey.delete(key);
    }
    if (this.byToken.size >= MAX_HANDLERS) {
      throw new Error(`smush ui: handler table full (max ${MAX_HANDLERS})`);
    }
    this.seq += 1;
    const entry: HandlerEntry = { token: `h${this.seq}`, nodeId, prop, fn, revision };
    this.byToken.set(entry.token, entry);
    this.byKey.set(key, entry);
    return entry.token;
  }

  lookUp(token: string): HandlerEntry | undefined {
    return this.byToken.get(token);
  }

  expectedEvent(entry: HandlerEntry): string {
    return EVENT_FOR_PROP[entry.prop];
  }

  /** Drop handlers that are not present in the latest commit (called after the commit is posted). */
  disposeExcept(alive: ReadonlySet<string>): number {
    let disposed = 0;
    for (const [key, entry] of [...this.byKey]) {
      if (alive.has(key)) continue;
      this.byKey.delete(key);
      this.byToken.delete(entry.token);
      disposed += 1;
    }
    return disposed;
  }

  clear(): void {
    this.byToken.clear();
    this.byKey.clear();
  }

  get size(): number {
    return this.byToken.size;
  }

  matches(entry: HandlerEntry, event: UiEvent): boolean {
    return entry.nodeId === event.nodeId && EVENT_FOR_PROP[entry.prop] === event.eventType;
  }
}
