import { ui, node } from '@smush/ui';
import { storage } from '@smush/sdk';

/**
 * Counter (EX-01, SDK-02): the raw-TypeScript model, verbatim from the spec
 * snippet (plus `testId` props so tests and the preview driver can find the
 * two nodes). State lives in `storage.local`, so it survives restarts.
 */
export default async function main() {
  let count = (await storage.get<number>('count')) ?? 0;
  const root = ui.createRoot();
  async function increment() {
    const next = count + 1;
    await storage.set('count', next);
    count = next;
    render();
  }
  function render() {
    root.render(node('VStack', { spacing: 8 }, [
      node('Text', { text: String(count), key: 'count', testId: 'count', style: { fontSize: 'title' } }),
      node('Button', { label: 'Increment', onPress: increment, key: 'increment', testId: 'increment' }),
    ]));
  }
  render();
}
