/**
 * Test harness for this example (EX-01, react entry): mounts the default export
 * through the same path the native hosts use — `@smush/react`'s mounter plus
 * `globalThis.__smushApp = { kind: "react", default: Component }` and
 * `installGuest().start()` — over @smush/testing's mock host. Mock evidence only.
 */
import { readFileSync } from 'node:fs';
import { installGuest } from '@smush/runtime';
import { installReact } from '@smush/react';
import { createMockHost, memoryFakes } from '@smush/testing';
import type { Fake } from '@smush/testing';

/** Real timer, captured before createMockHost() replaces the global one. */
const realSetTimeout = globalThis.setTimeout;

export type Host = ReturnType<typeof createMockHost>;

/** Flush queued bridge replies and scheduled React work with real macrotasks. */
export async function settle(hops = 3): Promise<void> {
  for (let i = 0; i < hops; i += 1) {
    await new Promise<void>(resolve => realSetTimeout(resolve, 0));
  }
}

/** Preview fixture data (fixtures/<name>.json). */
export function fixture<T = Record<string, unknown>>(name = 'preview'): T {
  return JSON.parse(readFileSync(new URL(`../fixtures/${name}.json`, import.meta.url), 'utf8')) as T;
}

export interface BootOptions {
  /** Answers for voice.dictate, in call order. */
  dictation?: string[];
  /** Extra per-method answers, applied after the in-memory capability fakes. */
  fakes?: Record<string, Fake>;
}

/** Mount a `entry_kind = "react"` component and wait for its first commit. */
export async function bootReact(component: unknown, options: BootOptions = {}): Promise<Host> {
  const host = createMockHost();
  memoryFakes(host, options.dictation ?? []);
  for (const level of ['debug', 'info', 'warn', 'error'] as const) {
    host.fake(`log.${level}`, () => ({ written: true }));
  }
  for (const [method, fake] of Object.entries(options.fakes ?? {})) {
    host.fake(method, fake);
  }
  installReact();
  (globalThis as Record<string, unknown>).__smushApp = { kind: 'react', default: component };
  await installGuest().start();
  await settle();
  return host;
}

/** Bridge request method ids in the order the app posted them. */
export function methods(host: Host): string[] {
  return host
    .messages()
    .filter(message => message['type'] === 'bridge.request')
    .map(message => String((message['request'] as { method?: string } | undefined)?.method ?? ''));
}

/** props.text of one committed node (Text nodes carry their content there). */
export function textOf(host: Host, testId: string): string {
  const node = host.find(testId);
  if (node === undefined) throw new Error(`no committed node with testId ${testId}`);
  return String(node.props['text'] ?? '');
}

/** Props of one committed node, looked up by testId or node id. */
export function propsOf(host: Host, testId: string): Record<string, unknown> {
  const node = host.find(testId);
  if (node === undefined) throw new Error(`no committed node with testId ${testId}`);
  return node.props;
}

/**
 * Type into a TextInput through the bridge: `ui.event` with the handler token
 * the committed tree advertises, exactly as a host dispatches keystrokes.
 */
export function type(host: Host, testId: string, value: string): void {
  const tree = host.tree();
  const node = host.find(testId);
  const handlerId = node?.props['onChange'];
  if (tree === undefined || node === undefined || typeof handlerId !== 'string') {
    throw new Error(`no change handler on committed node ${testId}`);
  }
  host.send({
    type: 'ui.event',
    event: { instanceId: tree.instanceId, revision: tree.revision, nodeId: node.id, eventType: 'change', handlerId, payload: { value } },
  });
}
