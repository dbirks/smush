// Generate the expected trees from the exact signed bundle using the TS mock host.
import { readFile, writeFile } from 'node:fs/promises';
import { runInThisContext } from 'node:vm';
import { createMockHost, memoryFakes } from '../packages/testing/dist/index.js';

const dir = new URL('../fixtures/parity/counter/', import.meta.url);
const realTimeout = globalThis.setTimeout;
const host = createMockHost({ instanceId: 'parity' });
memoryFakes(host);
const settle = async () => { for (let i = 0; i < 10; i++) await new Promise(resolve => realTimeout(resolve, 0)); };
try {
  runInThisContext(await readFile(new URL('bundle.js', dir), 'utf8'));
  await globalThis.__smushGuest.start();
  await settle();
  if (!host.tree()) throw new Error('Counter did not commit its initial tree');
  const initial = JSON.stringify(host.tree(), null, 2) + '\n';
  host.tap('increment');
  await settle();
  if (!host.tree() || host.tree().revision < 2) throw new Error('Counter did not commit after the press');
  const updated = JSON.stringify(host.tree(), null, 2) + '\n';
  for (const [name, contents] of [['expected-tree.json', initial], ['expected-tree-after-press.json', updated]]) {
    const path = new URL(name, dir);
    if (process.argv.includes('--update')) await writeFile(path, contents);
    else if (await readFile(path, 'utf8') !== contents) throw new Error(`${name} differs; run with --update`);
  }
  process.stdout.write('Counter parity trees match\n');
} finally {
  host.dispose();
}
