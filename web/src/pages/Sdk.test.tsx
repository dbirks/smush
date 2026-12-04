import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen, within } from '@testing-library/react';
import gapsRaw from '../../../protocol/target-gaps.json?raw';
import { Sdk, gapReason } from './Sdk';

type GapMap = { [method: string]: { [target: string]: string | undefined } };
const gaps = JSON.parse(gapsRaw) as GapMap;
const MATRIX = ['watchos', 'ios', 'android'] as const;

const cap = (id: string) => ({
  id,
  version: 1,
  grant: null,
  targets: ['watchos', 'ios', 'android', 'preview'],
  location: 'device' as const,
  interaction: 'none',
  offline: 'allow',
  sensitive: false,
  description: `Fake ${id}.`,
});

const json = (data: unknown) =>
  new Response(JSON.stringify(data), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  });

async function renderCatalog(ids: string[], Page: typeof Sdk = Sdk) {
  vi.stubGlobal('fetch', vi.fn(async () => json(ids.map(cap))));
  render(<Page />);
  await screen.findByRole('table');
  const rows = screen.getAllByRole('row').slice(1); // drop the header row
  return (id: string) => {
    const method = id.slice(id.indexOf('.') + 1);
    const row = rows.find((r) => within(r).queryByText(method)) as HTMLElement;
    expect(row, `row for ${id}`).toBeTruthy();
    return within(row).getAllByRole('cell'); // namespace, method, version, watch, ios, android, grant
  };
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('SDK platform matrix gaps', () => {
  it('reads accepted gaps from protocol/target-gaps.json', () => {
    const gapped = Object.keys(gaps).filter((id) => MATRIX.some((t) => gapReason(id, t)));
    expect(gapped.length, 'expected a gap on a matrix target').toBeGreaterThan(0);
    expect(gapReason('no.suchMethod', 'android')).toBeUndefined();
  });

  it('shows each accepted gap as a dash with the reason as tooltip and accessible label', async () => {
    const gapped = Object.entries(gaps)
      .filter(([, by]) => MATRIX.some((t) => by[t]))
      .slice(0, 3);
    expect(gapped.length, 'expected gaps in protocol/target-gaps.json').toBeGreaterThan(0);

    const rowFor = await renderCatalog(gapped.map(([id]) => id));
    for (const [id, by] of gapped) {
      const cells = rowFor(id);
      MATRIX.forEach((target, index) => {
        const cell = cells[index + 3] as HTMLElement;
        const reason = by[target];
        if (!reason) {
          expect(cell.textContent, `${id} ${target}`).toBe('✓');
          return;
        }
        expect(cell.textContent?.trim().startsWith('—'), `${id} ${target}`).toBe(true);
        expect((cell.firstElementChild as HTMLElement).getAttribute('title'), id).toBe(reason);
        expect(cell.textContent, id).toContain(`not yet implemented on ${target}: ${reason}`);
      });
    }
  });

  it('shows the gap label for a target only once per cell, never as visible text', async () => {
    const entry = Object.entries(gaps).find(([, by]) => by.watchos);
    expect(entry, 'expected a watchos gap').toBeTruthy();
    const [id, by] = entry as [string, GapMap[string]];
    const rowFor = await renderCatalog([id]);
    const cell = (rowFor(id)[3] as HTMLElement).firstElementChild as HTMLElement;
    expect(cell.className).toBe('gap-mark');
    expect(cell.firstElementChild?.className).toBe('sr-only');
    expect(by.watchos).toBeTruthy();
  });

  it('keeps a tick for targets the method is not gapped on', async () => {
    const rowFor = await renderCatalog(['ai.chat']);
    const cells = rowFor('ai.chat');
    for (const index of [3, 4, 5]) {
      const cell = cells[index] as HTMLElement;
      expect(cell.textContent).toBe('✓');
      expect(cell.querySelector('[title]')).toBeNull();
    }
  });

  it('does not let a preview-only gap dim a native target', async () => {
    // Use a fixed gap file: the real one may have no preview-only entry (preview can be complete).
    vi.resetModules();
    vi.doMock('../../../protocol/target-gaps.json?raw', () => ({
      default: JSON.stringify({ 'fake.previewOnly': { preview: 'Preview provider not implemented (test)' } }),
    }));
    const { Sdk: PageWithFixture } = await import('./Sdk');
    const rowFor = await renderCatalog(['fake.previewOnly'], PageWithFixture);
    const cells = rowFor('fake.previewOnly');
    for (const index of [3, 4, 5]) {
      expect((cells[index] as HTMLElement).textContent).toBe('✓');
    }
    vi.doUnmock('../../../protocol/target-gaps.json?raw');
  });
});
