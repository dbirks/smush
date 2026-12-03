/**
 * a2ui starter tests (AC-24, EX-01 stretch).
 *
 * Two doors: the translator is called directly with synthetic payloads for the refusal and
 * mapping cases, and the app is booted over the mock guest bridge for the end-to-end checks.
 * Everything here is mock evidence.
 */
import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import type { VNode } from '@smush/ui';
import main from '../src/main.ts';
import { A2uiError, BASIC_CATALOG_ID, MAX_NODES, SUPPORTED_COMPONENTS, clampBytes, translateJson, utf8Bytes } from '../src/a2ui.ts';
import { boot, manifest, message, methods, nodeOf, propsOf, run, settle, texts, typeInto, typeOf } from './harness.ts';
import type { Host, RunResult } from './harness.ts';

/** The payload the app renders, read from disk so the test and the app cannot drift apart. */
const payload = JSON.parse(readFileSync(new URL('../fixtures/agent-ui.json', import.meta.url), 'utf8')) as Record<string, unknown>;

function surface(body: Record<string, unknown>): Record<string, unknown> {
  return { ...payload, createSurface: { ...(payload['createSurface'] as Record<string, unknown>), ...body } };
}

function components(): Record<string, unknown>[] {
  return (payload['createSurface'] as Record<string, unknown>)['components'] as Record<string, unknown>[];
}

/** Add a component that nothing references: the payload must still be refused on its keys. */
function smuggled(component: Record<string, unknown>): Record<string, unknown> {
  return surface({ components: [...components(), component] });
}

function byTestId(node: VNode, testId: string): VNode | undefined {
  if (node.props['testId'] === testId) return node;
  for (const child of node.children) {
    const found = byTestId(child, testId);
    if (found !== undefined) return found;
  }
  return undefined;
}

function refuse(payload: unknown, code: string): void {
  let caught: unknown;
  try {
    run(payload);
  } catch (err) {
    caught = err;
  }
  expect(caught, `expected ${code}`).toBeInstanceOf(A2uiError);
  expect((caught as A2uiError).code).toBe(code);
}

describe('supported subset maps onto Smush nodes', () => {
  it('renders the sample agent payload as a Screen tree', () => {
    const { root, report } = run(payload, { title: 'Assistant' });
    expect((payload['createSurface'] as Record<string, unknown>)['catalogId']).toBe(BASIC_CATALOG_ID);
    expect(root.type).toBe('Screen');
    expect(root.props['title']).toBe('Assistant');
    const body = byTestId(root, 'answer-body');
    expect(body?.type).toBe('VStack');
    expect(body?.children.map(child => child.type)).toEqual(['Text', 'TextInput', 'Button', 'Text']);
    expect(byTestId(root, 'prompt')?.props['text']).toBe('Pick the next thing to do, then press Submit.');
    expect(byTestId(root, 'answer-field')?.props['placeholder']).toBe('One line');
    expect(byTestId(root, 'submit-button')?.props['label']).toBe('Submit');
    expect(byTestId(root, 'submit-button')?.props['role']).toBe('primary');
    const list = byTestId(root, 'topics');
    expect(list?.type).toBe('List');
    expect(list?.children.map(child => child.props['text'])).toEqual(['Water the plants', 'Check the homelab', 'Call the bike shop']);
    // A Card is one styled container; nothing supported was dropped and the budgets held.
    expect(byTestId(root, 'answer-card')?.props['style']).toMatchObject({ background: 'surface' });
    expect(report.unsupported).toEqual(['Tabs:about-tabs']);
    expect(report.nodes).toBeLessThanOrEqual(MAX_NODES);
    expect(report.depth).toBeLessThanOrEqual(16);
    expect(report.payloadNodes).toBeLessThanOrEqual(MAX_NODES);
  });

  it('maps every supported component name to a Smush node type', () => {
    const expected: Record<string, string> = {
      Text: 'Text',
      Column: 'VStack',
      Row: 'HStack',
      Card: 'VStack',
      List: 'List',
      Divider: 'Divider',
      TextField: 'TextInput',
      Button: 'Button',
    };
    const props: Record<string, unknown> = {
      Text: { text: 'x' },
      Card: { child: 'leaf' },
      Button: { child: 'leaf', action: { event: { name: 'submit' } } },
      TextField: { label: 'x', value: 'y' },
    };
    for (const name of SUPPORTED_COMPONENTS) {
      const result = run(message([{ id: 'root', component: name, ...(props[name] ?? {}) }, { id: 'leaf', component: 'Text', text: 'leaf' }]));
      expect(result.root.children[0]?.type, name).toBe(expected[name]);
      expect(result.report.unsupported, name).toEqual([]);
    }
  });

  it('reads bindings from the data model and writes keystrokes to local state only', () => {
    const result: RunResult = run(message([{ id: 'root', component: 'TextField', label: 'Note', value: { '@path': '/note' } }], { note: 'from the agent' }));
    expect(result.root.children[0]?.props['value']).toBe('from the agent');
    const handler = result.root.children[0]?.props['onChange'];
    expect(typeof handler).toBe('function');
    (handler as (event?: { value?: string }) => void)({ value: 'typed locally' });
    expect(result.store.values()['/note']).toBe('typed locally');
    // No capability exists in this path: the store is a Map, and that is the whole story.
    expect(result.store.actions()).toEqual(['submit']);
  });

  it('dispatches only to the actions the app registered, with resolved context', () => {
    const result = run(
      message(
        [{ id: 'root', component: 'Button', child: 'label', action: { event: { name: 'submit', context: { answer: { '@path': '/answer' } } } } }, { id: 'label', component: 'Text', text: 'Send' }],
        { answer: 'local value' },
      ),
    );
    const press = result.root.children[0]?.props['onPress'];
    expect(typeof press).toBe('function');
    (press as () => void)();
    expect(result.contexts).toEqual([{ answer: 'local value' }]);
  });
});

describe('unsupported parts are explicit', () => {
  it('shows a named placeholder instead of dropping the component', () => {
    const { root, report } = run(message([{ id: 'root', component: 'Tabs', titles: ['A'], children: ['hidden'] }, { id: 'hidden', component: 'Text', text: 'x' }]));
    expect(root.children[0]?.type).toBe('Text');
    expect(root.children[0]?.props['text']).toBe('Unsupported component: Tabs');
    expect(report.unsupported).toEqual(['Tabs:root']);
    // Its children were not rendered either, and that is recorded rather than silent.
    expect(report.ignored).toContain('unsupported-child:root->hidden');
  });

  it('disables a button whose action the app does not implement', () => {
    const { root, report } = run(
      message([{ id: 'root', component: 'Button', child: 'label', action: { event: { name: 'open-treasury' } } }, { id: 'label', component: 'Text', text: 'Pay' }]),
      { actions: ['submit'] },
    );
    expect(root.children[0]?.props['label']).toBe('Pay');
    expect(root.children[0]?.props['disabled']).toBe(true);
    expect(root.children[0]?.props['onPress']).toBeUndefined();
    expect(report.ignored).toContain('action:open-treasury:root');
  });

  it('says so when children come from a data-bound template', () => {
    const { root, report } = run(message([{ id: 'root', component: 'List', children: { componentId: 'row', path: '/rows' } }, { id: 'row', component: 'Text', text: 'x' }]));
    expect(root.children[0]?.children[0]?.props['text']).toBe('Unsupported component: dynamic list template');
    expect(report.ignored).toContain('children.template:root');
  });

  it('records unknown props and orphan components instead of hiding them', () => {
    const { root, report } = run(message([{ id: 'root', component: 'Text', text: 'ok', flavour: 'vanilla' }, { id: 'orphan', component: 'Text', text: 'unreachable' }]));
    expect(root.children).toHaveLength(1);
    expect(report.ignored).toContain('prop:Text.flavour:root');
    expect(report.ignored).toContain('orphan:orphan');
  });
});

describe('unsafe or oversized payloads are refused', () => {
  it('rejects script keys at any depth', () => {
    refuse(smuggled({ id: 'sneaky', component: 'Text', text: 'hi', script: 'x' }), 'unsafe');
    refuse(smuggled({ id: 'sneaky', component: 'Text', text: 'hi', scripts: ['x'] }), 'unsafe');
    refuse(smuggled({ id: 'sneaky', component: 'Text', text: 'hi', Style: {} }), 'unsafe');
    refuse(JSON.parse('{"version":"1.0","createSurface":{"surfaceId":"s","components":[{"id":"root","component":"Text","text":"x"},{"id":"p","component":"Text","text":"y","__proto__":{"a":1}}]}}'), 'unsafe');
    expect(Object.keys(JSON.parse('{"__proto__":{"a":1}}'))).toEqual(['__proto__']);
    refuse(message([{ id: 'root', component: 'Column', children: ['a'] }, { id: 'a', component: 'Text', text: 'x', nested: { deeper: { scriptSrc: 'x' } } }]), 'unsafe');
  });

  it('rejects inline event handlers and script schemes', () => {
    refuse(smuggled({ id: 'sneaky', component: 'Text', text: 'hi', onClick: 'javascript:alert(1)' }), 'unsafe');
    refuse(smuggled({ id: 'sneaky', component: 'Text', text: 'hi', onSubmit: 'submit()' }), 'unsafe');
    refuse(message([{ id: 'root', component: 'Text', text: 'javascript:alert(1)' }]), 'unsafe');
    refuse(message([{ id: 'root', component: 'Text', text: 'eval(alert(1))' }]), 'unsafe');
    refuse(message([{ id: 'root', component: 'Text', text: 'x', label: 'data:text/html,<script>bad()</script>' }]), 'unsafe');
  });

  it('rejects function calls, remote actions and the reserved Surface component', () => {
    refuse(message([{ id: 'root', component: 'Text', text: { '@call': 'openUrl', args: { url: 'https://target.example' } } }]), 'unsafe');
    refuse(message([{ id: 'root', component: 'Button', child: 'l', action: { functionCall: { '@call': 'openUrl' } } }, { id: 'l', component: 'Text', text: 'x' }]), 'unsafe');
    refuse(message([{ id: 'root', component: 'Surface', child: 'root' }]), 'unsafe');
    refuse(message([{ id: 'root', component: 'Button', child: 'l', action: { event: { name: 'two words' } } }, { id: 'l', component: 'Text', text: 'x' }]), 'shape');
  });

  it('rejects excessive depth, node count and string size', () => {
    // Node budget: root + 200 text components is more than 500 JSON nodes.
    const many: unknown[] = [{ id: 'root', component: 'List', children: [] }];
    const refs: string[] = [];
    for (let index = 0; index < 200; index += 1) {
      refs.push(`c${String(index)}`);
      many.push({ id: `c${String(index)}`, component: 'Text', text: 'x' });
    }
    (many[0] as Record<string, unknown>)['children'] = refs;
    refuse(message(many), 'budget');

    // Depth budget: 30 nested containers, deeper than the translator allows.
    const chain: unknown[] = [];
    for (let index = 0; index < 30; index += 1) {
      chain.push({ id: index === 0 ? 'root' : `n${String(index)}`, component: 'Column', children: [index === 29 ? 'leaf' : `n${String(index + 1)}`] });
    }
    chain.push({ id: 'leaf', component: 'Text', text: 'x' });
    refuse(message(chain), 'budget');

    refuse(message([{ id: 'root', component: 'Text', text: 'y'.repeat(4097) }]), 'budget');
    expect(utf8Bytes('日本語')).toBe(9);
    refuse(message([{ id: 'root', component: 'Text', text: 'あ'.repeat(1366) }]), 'budget'); // 4098 UTF-8 bytes
    // Local writes are clamped to the same 4 KiB, without splitting a surrogate pair.
    const typed = run(message([{ id: 'root', component: 'TextField', value: { '@path': '/answer' } }]));
    (typed.root.children[0]?.props['onChange'] as (event?: { value?: string }) => void)({ value: 'あ'.repeat(2000) });
    const kept = typed.store.values()['/answer'] ?? '';
    expect(utf8Bytes(kept)).toBe(4095); // 1365 characters, one short of the cap
    expect(clampBytes('abc', 4096)).toBe('abc');
  });

  it('rejects cycles, missing roots and foreign versions', () => {
    refuse(message([{ id: 'root', component: 'Column', children: ['root'] }]), 'reference');
    refuse(message([{ id: 'elsewhere', component: 'Text', text: 'x' }]), 'reference');
    refuse(message([{ id: 'root', component: 'Column', children: ['missing'] }]), 'reference');
    refuse({ ...payload, version: undefined }, 'version');
    refuse({ version: '0.9', createSurface: { surfaceId: 's', components: [{ id: 'root', component: 'Text', text: 'x' }] } }, 'version');
    refuse({ version: '1.0', deleteSurface: { surfaceId: 's' } }, 'shape');
    refuse({ version: '1.0', createSurface: { surfaceId: 's', components: [] } }, 'shape');
    refuse({ version: '1.0', createSurface: { surfaceId: 's', components: [{ component: 'Text', text: 'x' }] } }, 'shape');
    let caught: unknown;
    try {
      translateJson('not json', run(payload).store);
    } catch (err) {
      caught = err;
    }
    expect((caught as A2uiError).code).toBe('shape');
  });
});

describe('the app itself (AC-24)', () => {
  it('declares no capabilities', () => {
    const toml = manifest();
    expect(toml).toMatch(/^entry_kind = "script"$/m);
    expect(toml).toMatch(/^capabilities = \[\]$/m);
  });

  it('renders the agent payload without asking the host for anything', async () => {
    const host: Host = await boot(main);
    try {
      expect(host.tree()?.root.type).toBe('Screen');
      expect(propsOf(host, 'prompt')['text']).toBe('Pick the next thing to do, then press Submit.');
      expect(typeOf(host, 'answer-card')).toBe('VStack');
      expect(typeOf(host, 'answer-field')).toBe('TextInput');
      expect(typeOf(host, 'submit-button')).toBe('Button');
      expect(typeOf(host, 'topics')).toBe('List');
      expect(texts(host)).toContain('Unsupported component: Tabs');
      // No capability, no grant, no fetch: the app posts commits and nothing else.
      expect(methods(host)).toEqual([]);
    } finally {
      host.dispose();
    }
  });

  it('submits into local state only and shows the stored text back', async () => {
    const host: Host = await boot(main);
    try {
      expect(texts(host)).toContain('Nothing submitted yet.');
      typeInto(host, 'answer-field', 'Ship the a2ui starter');
      host.tap('submit-button');
      await settle(6);
      expect(texts(host)).toContain('Submitted locally: Ship the a2ui starter');
      // The field was cleared locally and the agent's layout is still the layout.
      expect(propsOf(host, 'answer-field')['value']).toBe('');
      expect(typeOf(host, 'topics')).toBe('List');
      expect(texts(host).filter(text => text.startsWith('Unsupported component: '))).toEqual(['Unsupported component: Tabs']);
      expect(methods(host)).toEqual([]);
    } finally {
      host.dispose();
    }
  });

  it('wires the payload button to the app action and to nothing else', async () => {
    const host: Host = await boot(main);
    try {
      expect(propsOf(host, 'submit-button')['disabled']).toBeUndefined();
      expect(typeof propsOf(host, 'submit-button')['onPress']).toBe('string'); // an opaque handler token
      expect(nodeOf(host, 'about-tabs').props['style']).toMatchObject({ fontSize: 'caption' });
      expect(methods(host)).toEqual([]);
    } finally {
      host.dispose();
    }
  });
});
