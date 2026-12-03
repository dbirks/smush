/**
 * Test harness for the a2ui starter. Two doors in, matching the two halves of the example:
 *
 * - `boot()` drives `src/main.ts` through the real guest bridge with @smush/testing's mock
 *   host, as a native host would, and records every bridge request the app posts;
 * - `run()` calls the translator directly with a synthetic payload and a local store —
 *   that is where the rejection cases live.
 *
 * Mock evidence only (never hardware, never a real agent).
 */
import { readFileSync } from 'node:fs';
import { installGuest } from '@smush/runtime';
import { createMockHost } from '@smush/testing';
import type { UiNode } from '@smush/ui';
import { createStore, translate } from '../src/a2ui.ts';
import type { LocalStore, TranslateResult } from '../src/a2ui.ts';

/** Real timer, captured before createMockHost() replaces the global one. */
const realSetTimeout = globalThis.setTimeout;

export type Host = ReturnType<typeof createMockHost>;

/** Flush queued bridge replies and UI work with real macrotasks. */
export async function settle(hops = 3): Promise<void> {
  for (let i = 0; i < hops; i += 1) {
    await new Promise<void>(resolve => realSetTimeout(resolve, 0));
  }
}

/** Start an `entry_kind = "script"` app and wait for its first commit. */
export async function boot(main: () => Promise<void>): Promise<Host> {
  const host = createMockHost();
  (globalThis as Record<string, unknown>).__smushApp = { kind: 'script', default: main };
  await installGuest().start();
  await settle();
  return host;
}

/** Bridge request method ids the app posted, in order (an empty list is the point here). */
export function methods(host: Host): string[] {
  return host
    .messages()
    .filter(message => message['type'] === 'bridge.request')
    .map(message => String((message['request'] as { method?: string } | undefined)?.method ?? ''));
}

/** Committed node by testId or node id; throws when absent. */
export function nodeOf(host: Host, testId: string): UiNode {
  const node = host.find(testId);
  if (node === undefined) throw new Error(`no committed node with testId ${testId}`);
  return node;
}

/** Props of one committed node, looked up by testId or node id. */
export function propsOf(host: Host, testId: string): Record<string, unknown> {
  return nodeOf(host, testId).props;
}

/** Committed node type by testId. */
export function typeOf(host: Host, testId: string): string {
  return nodeOf(host, testId).type;
}

/** Send keystrokes to a committed TextInput through the bridge, as a host dispatches them. */
export function typeInto(host: Host, testId: string, value: string): void {
  const tree = host.tree();
  const node = nodeOf(host, testId);
  const handlerId = node.props['onChange'];
  if (tree === undefined || typeof handlerId !== 'string') throw new Error(`no change handler on ${testId}`);
  host.deliver({
    instanceId: tree.instanceId,
    revision: tree.revision,
    nodeId: node.id,
    eventType: 'change',
    handlerId,
    payload: { value },
  });
}

/** Every committed `Text` string, in tree order. */
export function texts(host: Host): string[] {
  const out: string[] = [];
  const walk = (node: UiNode): void => {
    if (node.type === 'Text') out.push(String(node.props['text'] ?? ''));
    for (const child of node.children) walk(child);
  };
  const tree = host.tree();
  if (tree !== undefined) walk(tree.root);
  return out;
}

/** The project's own manifest text, so tests can assert the declared capability set. */
export function manifest(): string {
  return readFileSync(new URL('../smush.toml', import.meta.url), 'utf8');
}

/** Read the data model a payload ships with (mirrors what src/main.ts seeds the store from). */
export function payloadDataModel(payload: unknown): Record<string, unknown> | undefined {
  if (payload === null || typeof payload !== 'object') return undefined;
  const record = payload as Record<string, unknown>;
  for (const key of ['createSurface', 'updateComponents']) {
    const body = record[key];
    if (body !== null && typeof body === 'object') {
      const model = (body as Record<string, unknown>)['dataModel'];
      if (model !== null && typeof model === 'object') return model as Record<string, unknown>;
    }
  }
  return undefined;
}

export interface RunResult extends TranslateResult {
  store: LocalStore;
  /** Context objects the locally registered actions received, in call order. */
  contexts: Record<string, unknown>[];
}

/**
 * Translate a payload against a fresh local store, the way the app does. `actions` names the
 * handlers the "app" registers itself (default: just `submit`); nothing else can be triggered.
 */
export function run(
  payload: unknown,
  options: { actions?: string[]; dataModel?: Record<string, unknown>; title?: string } = {},
): RunResult {
  const contexts: Record<string, unknown>[] = [];
  const handlers: Record<string, (context: Record<string, unknown>) => void> = {};
  for (const name of options.actions ?? ['submit']) {
    handlers[name] = context => {
      contexts.push(context);
    };
  }
  const local = createStore(options.dataModel ?? payloadDataModel(payload), { actions: handlers });
  const result = translate(payload, local, { title: options.title });
  return { ...result, store: local, contexts };
}

/** A minimal `createSurface` message wrapping the given flat component list. */
export function message(components: unknown[], dataModel: Record<string, unknown> = {}): Record<string, unknown> {
  return { version: '1.0', createSurface: { surfaceId: 'test-surface', components, dataModel } };
}
