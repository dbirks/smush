/**
 * Extra a2ui coverage (AC-24, EX-01 stretch): what happens to the parts of an agent
 * payload this renderer refuses. `tests/a2ui.test.ts` proves the single Tabs line in the
 * shipped sample; these tests take the unsupported-node fallback apart — placeholders in
 * position, the components behind them never rendered, the surrounding layout intact, and
 * the committed tree after the app re-renders. Mock evidence only (no real agent).
 */
import { describe, expect, it } from 'vitest';
import type { VNode } from '@smush/ui';
import main from '../src/main.ts';
import { boot, message, methods, nodeOf, propsOf, run, settle, texts, typeInto, typeOf, type Host } from './harness.ts';

function walk(node: VNode, out: VNode[] = []): VNode[] {
  out.push(node);
  for (const child of node.children) walk(child, out);
  return out;
}

/** Every committed/emitted node carrying a placeholder text, with its testId. */
function placeholders(root: VNode): Array<{ id: unknown; text: string }> {
  return walk(root)
    .filter(node => String(node.props['text'] ?? '').startsWith('Unsupported component: '))
    .map(node => ({ id: node.props['testId'], text: String(node.props['text']) }));
}

describe('a2ui unsupported-node fallback (coverage 2)', () => {
  it('keeps the layout when an unsupported component sits among supported siblings', () => {
    const { root, report } = run(
      message([
        { id: 'root', component: 'Column', children: ['greeting', 'chart', 'note', 'rule'] },
        { id: 'greeting', component: 'Text', text: 'Hello' },
        { id: 'chart', component: 'Chart', titles: ['q3'] },
        { id: 'note', component: 'Text', text: 'Bye' },
        { id: 'rule', component: 'Divider' },
      ]),
    );
    const column = root.children[0];
    expect(column?.type).toBe('VStack');
    // Position is preserved: the refusal takes the slot the agent asked for, nothing shifts.
    expect(column?.children.map(child => child.type)).toEqual(['Text', 'Text', 'Text', 'Divider']);
    expect(column?.children.map(child => child.props['text'] ?? child.props['label'] ?? '')).toEqual([
      'Hello',
      'Unsupported component: Chart',
      'Bye',
      '',
    ]);
    expect(placeholders(root)).toEqual([{ id: 'chart', text: 'Unsupported component: Chart' }]);
    expect(report.unsupported).toEqual(['Chart:chart']);
  });

  it('never renders the components behind an unsupported one, and says which', () => {
    const { root, report } = run(
      message([
        { id: 'root', component: 'Modal', title: 'Secrets', children: ['hidden-one', 'hidden-two'] },
        { id: 'hidden-one', component: 'Text', text: 'MUST NOT APPEAR' },
        { id: 'hidden-two', component: 'Text', text: 'ALSO MUST NOT APPEAR' },
      ]),
    );
    const rendered = walk(root).map(node => String(node.props['text'] ?? ''));
    expect(rendered).not.toContain('MUST NOT APPEAR');
    expect(rendered).not.toContain('ALSO MUST NOT APPEAR');
    expect(rendered).toContain('Unsupported component: Modal');
    expect(report.unsupported).toEqual(['Modal:root']);
    expect(report.ignored).toEqual(expect.arrayContaining(['unsupported-child:root->hidden-one', 'unsupported-child:root->hidden-two']));
  });

  it('refuses a nested component with an unsupported component in place', () => {
    const { root, report } = run(
      message([
        { id: 'root', component: 'Card', child: 'panel' },
        { id: 'panel', component: 'Tabs', titles: ['a', 'b'], children: ['tab'] },
        { id: 'tab', component: 'Text', text: 'invisible' },
      ]),
    );
    const card = root.children[0];
    expect(card?.type).toBe('VStack'); // a Card is one styled container
    expect(card?.children).toHaveLength(1);
    expect(card?.children[0]?.type).toBe('Text');
    expect(card?.children[0]?.props['text']).toBe('Unsupported component: Tabs');
    expect(card?.children[0]?.props['testId']).toBe('panel');
    expect(walk(root).map(node => node.props['text'])).not.toContain('invisible');
    expect(report.unsupported).toEqual(['Tabs:panel']);
    expect(report.ignored).toContain('unsupported-child:panel->tab');
  });

  it('labels a Button with the fallback line when its child names an unsupported component', () => {
    const { root, report } = run(
      message([
        { id: 'root', component: 'Button', child: 'icon', action: { event: { name: 'submit' } } },
        { id: 'icon', component: 'Image', alt: 'a picture' },
      ]),
      { actions: ['submit'] },
    );
    const button = root.children[0];
    expect(button?.type).toBe('Button');
    // The image is not rendered; the refusal becomes the button's own label, exactly the
    // fallback every other unsupported component gets, and the button stays pressable.
    expect(button?.props['label']).toBe('Unsupported component: Image');
    expect(typeof button?.props['onPress']).toBe('function');
    expect(button?.props['disabled']).toBeUndefined();
    // Recorded like any other unsupported node: the refusal names the component and its id,
    // and no testId for the child enters the tree (a Button renders a label, not children).
    expect(report.unsupported).toEqual(['Image:icon']);
    expect(report.ignored).toEqual([]);
    expect(walk(root).map(node => node.props['testId'])).not.toContain('icon');
  });

  it('records the children hanging behind an unsupported Button child and renders none of them', () => {
    const { root, report } = run(
      message([
        { id: 'root', component: 'Button', child: 'panel', action: { event: { name: 'submit' } } },
        { id: 'panel', component: 'Tabs', titles: ['a'], children: ['tab'] },
        { id: 'tab', component: 'Text', text: 'MUST NOT APPEAR' },
      ]),
      { actions: ['submit'] },
    );
    expect(root.children[0]?.props['label']).toBe('Unsupported component: Tabs');
    expect(walk(root).map(node => String(node.props['text'] ?? ''))).not.toContain('MUST NOT APPEAR');
    expect(report.unsupported).toEqual(['Tabs:panel']);
    expect(report.ignored).toEqual(['unsupported-child:panel->tab']);
  });

  it('refuses a disabled Button whose unsupported child sits behind an unregistered action', () => {
    const { root, report } = run(
      message([
        { id: 'root', component: 'Button', child: 'icon', action: { event: { name: 'open-treasury' } } },
        { id: 'icon', component: 'Image', alt: 'a picture' },
      ]),
      { actions: ['submit'] },
    );
    // Both refusals stand on their own: the child is unsupported and the action unregistered.
    expect(root.children[0]?.props['label']).toBe('Unsupported component: Image');
    expect(root.children[0]?.props['disabled']).toBe(true);
    expect(report.unsupported).toEqual(['Image:icon']);
    expect(report.ignored).toContain('action:open-treasury:root');
  });

  it('marks a mixed List: supported rows render, the refusal is one more row', () => {
    const { root, report } = run(
      message([
        { id: 'root', component: 'List', direction: 'vertical', children: ['a', 'video', 'b'] },
        { id: 'a', component: 'Text', text: 'First' },
        { id: 'video', component: 'Video', alt: 'a clip' },
        { id: 'b', component: 'Text', text: 'Third' },
      ]),
    );
    const list = root.children[0];
    expect(list?.type).toBe('List');
    expect(list?.children.map(child => child.props['text'])).toEqual(['First', 'Unsupported component: Video', 'Third']);
    expect(report.unsupported).toEqual(['Video:video']);
  });

  it('counts a placeholder as exactly one node', () => {
    const { root, report } = run(
      message([
        { id: 'root', component: 'Column', children: ['x', 'y'] },
        { id: 'x', component: 'AudioPlayer' },
        { id: 'y', component: 'Slider' },
      ]),
    );
    // One component per payload entry (the Screen wrapper is not a payload component),
    // two levels deep: refusing to render never inflates the tree.
    expect(report.nodes).toBe(3);
    expect(walk(root)).toHaveLength(4);
    expect(report.depth).toBe(2);
    expect(placeholders(root).map(row => row.id).sort()).toEqual(['x', 'y']);
    expect(report.unsupported).toEqual(['AudioPlayer:x', 'Slider:y']);
  });

  it('refuses an unsupported root instead of rendering an empty screen', () => {
    const { root, report } = run(message([{ id: 'root', component: 'Accordion', children: ['hidden'] }, { id: 'hidden', component: 'Text', text: 'folded' }]));
    expect(root.type).toBe('Screen');
    expect(root.children).toHaveLength(1);
    expect(root.children[0]?.props['text']).toBe('Unsupported component: Accordion');
    expect(walk(root).map(node => node.props['text'])).not.toContain('folded');
    expect(report.unsupported).toEqual(['Accordion:root']);
  });

  it('drops an unreachable unsupported component as an orphan, not as a placeholder', () => {
    const { root, report } = run(
      message([
        { id: 'root', component: 'Text', text: 'Only this' },
        { id: 'far-away', component: 'Tabs', children: ['tab'] },
        { id: 'tab', component: 'Text', text: 'orphaned' },
      ]),
    );
    expect(placeholders(root)).toEqual([]);
    expect(report.unsupported).toEqual([]); // never rendered, so not reported as a visible refusal
    expect(report.ignored).toContain('orphan:far-away');
    expect(root.children).toHaveLength(1);
  });

  it('gives the fallback line the same inert, caption styling every time', () => {
    const { root } = run(message([{ id: 'root', component: 'Date', value: '2026-01-01' }]));
    const line = root.children[0];
    expect(line?.type).toBe('Text');
    expect(line?.props['style']).toEqual({ fontSize: 'caption', color: 'muted' });
    // No handlers, no bindings: a refusal cannot reach the app or the host.
    expect(line?.props['onPress']).toBeUndefined();
    expect(line?.props['onChange']).toBeUndefined();
    expect(line?.props['value']).toBeUndefined();
  });
});

describe('a2ui app with the shipped payload (coverage 2)', () => {
  it('commits exactly one unsupported line, in place, and nothing behind it', async () => {
    const host = await boot(main);
    try {
      const lines = texts(host).filter(line => line.startsWith('Unsupported component: '));
      expect(lines).toEqual(['Unsupported component: Tabs']);
      // The two tab bodies the payload declared are not on screen.
      expect(texts(host)).not.toContain('The agent wrote this layout; Smush only rendered it.');
      expect(texts(host)).not.toContain("Your text stays in this app's memory.");
      // The Tabs node is a caption Text with the payload's own id, and it is inert.
      expect(typeOf(host, 'about-tabs')).toBe('Text');
      expect(propsOf(host, 'about-tabs')['style']).toMatchObject({ fontSize: 'caption' });
      expect(propsOf(host, 'about-tabs')['onPress']).toBeUndefined();
      // Everything the payload asked for that IS supported is still there.
      expect(texts(host)).toContain('Pick the next thing to do, then press Submit.');
      expect(textOfList(host)).toEqual(['Water the plants', 'Check the homelab', 'Call the bike shop']);
    } finally {
      host.dispose();
    }
  });

  it('keeps the refusal visible after a local submit re-renders the surface', async () => {
    const host = await boot(main);
    try {
      typeInto(host, 'answer-field', 'Tabs still missing after submit');
      host.tap('submit-button');
      await settle(6);
      expect(texts(host)).toContain('Submitted locally: Tabs still missing after submit');
      // The re-render keeps the layout the agent chose, refusal line and all.
      expect(texts(host).filter(line => line.startsWith('Unsupported component: '))).toEqual(['Unsupported component: Tabs']);
      expect(typeOf(host, 'topics')).toBe('List');
      expect(nodeOf(host, 'about-tabs').type).toBe('Text');
      // Rendering a refusal is still rendering nothing: no capability was ever requested.
      expect(methods(host)).toEqual([]);
    } finally {
      host.dispose();
    }
  });
});

/** The shipped payload's List rows, read from the committed tree. */
function textOfList(host: Host): string[] {
  const list = host.find('topics');
  return (list?.children ?? []).map(child => String(child.props['text'] ?? ''));
}
