/**
 * a2ui (EX-01 stretch, AC-24): render an agent-generated A2UI interface.
 *
 * The A2UI message in `fixtures/agent-ui.json` is what a remote assistant would send. It
 * ships with the project instead of arriving over the wire, so this app asks the host for
 * *nothing*: `capabilities = []` in smush.toml and zero bridge calls at runtime. The
 * assistant picks the layout (heading, text field, submit button, list); the app owns the
 * only thing that layout can trigger — the `submit` action registered below. Nothing in
 * the payload is compiled, eval'd, fetched, or turned into a capability call; src/a2ui.ts
 * refuses a payload that tries.
 */
import { node, ui } from '@smush/ui';
import type { Root, VNode } from '@smush/ui';
import { A2uiError, createStore, translate } from './a2ui.ts';
import type { LocalStore } from './a2ui.ts';
import agentUi from '../fixtures/agent-ui.json';

/** The payload as an untyped message: `translate` validates every field it reads. */
const payload: unknown = agentUi;

/** `dataModel` of the createSurface message, or undefined when the payload has none. */
function dataModel(value: unknown): Record<string, unknown> | undefined {
  if (value === null || typeof value !== 'object') return undefined;
  const surface = (value as Record<string, unknown>)['createSurface'];
  if (surface === null || typeof surface !== 'object') return undefined;
  const model = (surface as Record<string, unknown>)['dataModel'];
  return model === null || typeof model !== 'object' ? undefined : (model as Record<string, unknown>);
}

/** Screen shown when the payload is refused; the reason is on screen, never silent. */
function refused(code: string, message: string): VNode {
  return node('Screen', { title: 'Assistant', testId: 'screen' }, [
    node('VStack', { spacing: 8, testId: 'refused' }, [
      node('Text', { text: 'This agent interface was not rendered.', testId: 'refused-title', style: { fontSize: 'headline' } }),
      node('Text', { text: `${code}: ${message}`, testId: 'refused-reason', style: { fontSize: 'caption', color: 'textSecondary' } }),
    ]),
  ]);
}

export default async function main(): Promise<void> {
  const root: Root = ui.createRoot();

  const store: LocalStore = createStore(dataModel(payload), {
    actions: {
      /** The single action the payload may reach: keep the answer in local memory, show it. */
      submit: (context: Record<string, unknown>) => {
        const answer = typeof context['answer'] === 'string' ? context['answer'].trim() : '';
        store.write('/answer', '');
        store.write('/echo', answer === '' ? 'Nothing to submit.' : `Submitted locally: ${answer}`);
        render();
      },
    },
  });

  function render(): void {
    try {
      root.render(translate(payload, store, { title: 'Assistant' }).root);
    } catch (err) {
      if (!(err instanceof A2uiError)) throw err;
      root.render(refused(err.code, err.message));
    }
  }

  render();
}
