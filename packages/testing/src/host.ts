import { installGuest, __testing } from "@smush/runtime";
import type { BridgeRequest, BridgeResponse, UiEvent, UiNode, UiTree } from "@smush/runtime";
import {
  FakeError,
  allCapabilityRows,
  capabilityRow,
  formatErrors,
  validateInput,
  validateOutput,
} from "./registry.js";
import type { CapabilityRow } from "./registry.js";

/** Mock results are not native hardware or simulator evidence. */
export const EVIDENCE_LEVEL = "mock" as const;
/** Build systems must reject bundles containing this marker. */
export const __smushTestingMarker = "__smushTestingMarker";

/** A mock capability implementation. Throw `FakeError` (or `fail()`) to answer with a registry code. */
export type Fake = (args: Record<string, unknown>, request: BridgeRequest) => unknown | Promise<unknown>;

export interface MockOptions {
  /** Start of the deterministic millisecond clock. */
  now?: number;
  /** Seed for the guest `instanceId` (the guest prefixes it with `i`). */
  instanceId?: string;
  /** Schema-check every bridge request/response against the registry (default true). */
  validate?: boolean;
}

export interface IgnoredEvent {
  event: UiEvent;
  reason: "no-tree" | "stale-instance" | "stale-revision" | "future-revision" | "unknown-handler";
}

export interface RecordedLog {
  level: unknown;
  message: unknown;
}

const HANDLER_PROPS = ["onPress", "onChange", "onSubmit", "onToggle"] as const;

function findNode(node: UiNode | undefined, key: string): UiNode | undefined {
  if (!node) return undefined;
  if (node.id === key || node.props["testId"] === key) return node;
  for (const child of node.children) {
    const match = findNode(child, key);
    if (match) return match;
  }
  return undefined;
}

function knowsHandler(tree: UiTree, handlerId: unknown): boolean {
  if (typeof handlerId !== "string") return false;
  const stack: UiNode[] = [tree.root];
  while (stack.length > 0) {
    const node = stack.pop() as UiNode;
    stack.push(...node.children);
    for (const prop of HANDLER_PROPS) {
      if (node.props[prop] === handlerId) return true;
    }
  }
  return false;
}

/**
 * In-process mock host for the §6.1 bridge: it installs `globalThis.__smushHost`, owns a virtual clock,
 * serves bridge requests from registered fakes, and applies the registry's availability rules
 * (SDK-03, AC-30). Every answer is mock evidence only.
 */
export function createMockHost(opts: MockOptions = {}) {
  __testing.resetForTests();
  const check = opts.validate !== false;
  const globals = globalThis as unknown as {
    __smushHost?: { post(json: string): void; now(): number; instanceId?: string };
    __smushGuest?: { receive(json: string): void };
    setTimeout: typeof setTimeout;
    clearTimeout: typeof clearTimeout;
  };
  const oldSet = globals.setTimeout;
  const oldClear = globals.clearTimeout;
  let now = opts.now ?? 0;
  let seq = 0;
  const timers = new Map<number, { at: number; fn: () => void }>();
  const fakes = new Map<string, Fake>();
  const messages: Record<string, unknown>[] = [];
  const requests: BridgeRequest[] = [];
  const responses: BridgeResponse[] = [];
  const ignored: IgnoredEvent[] = [];
  let tree: UiTree | undefined;

  const send = (message: unknown): void => globals.__smushGuest?.receive(JSON.stringify(message));

  globals.setTimeout = ((fn: () => void, ms: number) => {
    const id = (seq += 1);
    timers.set(id, { at: now + ms, fn });
    return id;
  }) as unknown as typeof setTimeout;
  globals.clearTimeout = ((id: number) => {
    timers.delete(id);
  }) as unknown as typeof clearTimeout;

  function respond(response: BridgeResponse): void {
    responses.push(response);
    send({ type: "bridge.response", response });
  }

  function answer(request: BridgeRequest, code: string, message: string, details?: Record<string, unknown>): void {
    respond({
      v: 1,
      requestId: request.requestId,
      ok: false,
      error: {
        code,
        message,
        retryable: code === "TIMEOUT" || code === "QUOTA",
        details: { method: request.method, ...(details ?? {}) },
      },
    });
  }

  globals.__smushHost = {
    now: () => now,
    instanceId: opts.instanceId,
    post(raw: string) {
      const message = JSON.parse(raw) as Record<string, unknown>;
      messages.push(message);
      if (message["type"] === "ui.commit") tree = message["tree"] as UiTree;
      if (message["type"] !== "bridge.request") return;
      const request = message["request"] as BridgeRequest;
      requests.push(request);
      void Promise.resolve()
        .then(() => dispatch(request))
        .catch((err: unknown) => {
          const e = err as FakeError;
          answer(request, typeof e.code === "string" ? e.code : "INTERNAL", e.message ?? String(err), e.details);
        });
    },
  };

  /** Registry-driven routing: availability first, then arguments, then the fake itself (SDK-03/SDK-04). */
  function dispatch(request: BridgeRequest): Promise<unknown> | unknown {
    const row: CapabilityRow | undefined = capabilityRow(request.method);
    if (row === undefined) {
      return answer(
        request,
        "UNAVAILABLE",
        `${request.method} is not in the capability registry`,
        { method: request.method, reason: "unknown-method" },
      );
    }
    if (request.methodVersion !== row.version) {
      return answer(request, "INCOMPATIBLE", `${request.method} v${String(request.methodVersion)} is not supported`, {
        method: request.method,
        requested: request.methodVersion,
        supported: row.version,
      });
    }
    const fake = fakes.get(request.method);
    if (fake === undefined) {
      return answer(request, "UNAVAILABLE", `${request.method} is registered but has no mock fake installed`, {
        method: request.method,
        namespace: row.namespace,
        grant: row.grant,
        reason: "not-faked",
      });
    }
    if (check) {
      const errors = validateInput(row, request.args);
      if (errors.length > 0) {
        return answer(request, "INVALID_ARGUMENT", `${request.method}: ${formatErrors(errors)}`, {
          method: request.method,
          errors: errors.slice(0, 8),
        });
      }
    }
    return Promise.resolve()
      .then(() => fake(request.args, request))
      .then(
        (result) => {
          const value = result ?? null;
          if (check) {
            const errors = validateOutput(row, value);
            if (errors.length > 0) {
              return answer(
                request,
                "INTERNAL",
                `${request.method}: mock result violates the registry output schema: ${formatErrors(errors)}`,
                { method: request.method, errors: errors.slice(0, 8) },
              );
            }
          }
          respond({ v: 1, requestId: request.requestId, ok: true, result: value });
        },
        (err: unknown) => {
          const e = err as FakeError;
          const code = typeof e.code === "string" && row.errors.includes(e.code) ? e.code : "INTERNAL";
          answer(request, code, e.message ?? String(err), e.details);
        },
      );
  }

  const guest = installGuest();

  const host = {
    evidence: EVIDENCE_LEVEL,
    /** Register a fake; the method must exist in the registry (the default answers come from it). */
    fake(method: string, fn: Fake) {
      if (capabilityRow(method) === undefined) {
        throw new Error(`createMockHost: ${method} is not in the capability registry; refusing to fake it`);
      }
      fakes.set(method, fn);
      return host;
    },
    fakeResult(method: string, result: unknown) {
      return host.fake(method, () => result);
    },
    fakeError(method: string, code: string, message: string, details?: Record<string, unknown>) {
      return host.fake(method, () => {
        throw new FakeError(code, message, details);
      });
    },
    unfake(method: string) {
      fakes.delete(method);
      return host;
    },
    /** Registry rows the host routes on, for tests that assert availability behaviour. */
    capabilities: () => allCapabilityRows(),
    tree: () => tree,
    find: (key: string) => findNode(tree?.root, key),
    logs: (): RecordedLog[] =>
      messages
        .filter((m) => m["type"] === "log")
        .map((m) => ({ level: m["level"], message: m["message"] })),
    messages: () => messages.slice(),
    requests: () => requests.slice(),
    responses: () => responses.slice(),
    /** Host→guest events the staleness gate dropped, in delivery order. */
    ignored: () => ignored.slice(),
    /**
     * Host-side dispatch with §6.1/AC-30 staleness rules: only events addressing the current instance
     * and the current (or immediately previous) revision of the committed tree reach the guest.
     */
    deliver(event: UiEvent): boolean {
      if (tree === undefined) {
        ignored.push({ event, reason: "no-tree" });
        return false;
      }
      if (event.instanceId !== tree.instanceId) {
        ignored.push({ event, reason: "stale-instance" });
        return false;
      }
      if (event.revision > tree.revision) {
        ignored.push({ event, reason: "future-revision" });
        return false;
      }
      if (event.revision < tree.revision - 1) {
        ignored.push({ event, reason: "stale-revision" });
        return false;
      }
      if (!knowsHandler(tree, event.handlerId)) {
        ignored.push({ event, reason: "unknown-handler" });
        return false;
      }
      send({ type: "ui.event", event });
      return true;
    },
    /** Press the node addressed by `key` (node id or testId) through the staleness gate. */
    tap(key: string, overrides: Partial<UiEvent> = {}) {
      const node = findNode(tree?.root, key);
      const handlerId = node?.props["onPress"];
      if (!node || typeof handlerId !== "string" || tree === undefined) {
        throw new Error(`No press handler for ${key}`);
      }
      return host.deliver({
        instanceId: tree.instanceId,
        revision: tree.revision,
        nodeId: node.id,
        eventType: "press",
        handlerId,
        ...overrides,
      });
    },
    now: () => now,
    /** Run due timers in order, then move the clock to `now + ms`. */
    advance(ms: number) {
      if (!Number.isFinite(ms) || ms < 0) throw new RangeError("advance: ms must be a finite, non-negative number");
      const target = now + ms;
      for (;;) {
        const next = [...timers.entries()]
          .filter(([, t]) => t.at <= target)
          .sort((a, b) => a[1].at - b[1].at || a[0] - b[0])[0];
        if (next === undefined) break;
        now = next[1].at;
        timers.delete(next[0]);
        next[1].fn();
      }
      now = target;
    },
    pendingTimers: () => timers.size,
    /** Raw host→guest injection, bypassing the staleness gate (malformed-message tests). */
    send,
    shutdown: () => guest.shutdown(),
    dispose() {
      guest.shutdown();
      __testing.resetForTests();
      globals.setTimeout = oldSet;
      globals.clearTimeout = oldClear;
    },
  };
  return host;
}

export type MockHost = ReturnType<typeof createMockHost>;
