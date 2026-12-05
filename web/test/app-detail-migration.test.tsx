import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { AppDetail } from '../src/pages/AppDetail';

const json = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } });

// The server's answer to a storage-schema downgrade that was not approved
// (G-02): 409 CONFLICT, reason and versions in details, and untrusted message
// text that the console must never render as markup.
const MIGRATION_CONFLICT = {
  error: {
    code: 'CONFLICT',
    message: 'migration approval is required',
    retryable: false,
    details: {
      reason: 'migration_approval_required',
      from: 3,
      to: 1,
      migrations: { fromSchemaVersion: 5, toSchemaVersion: 3 },
    },
  },
  requestId: 'req-mig-1',
};

const APP = {
  id: 'a1',
  appId: 'org.test.notes',
  slug: 'notes',
  name: 'Notes',
  latestGeneration: 3,
  status: 'active',
  updatedAt: '2026-01-01T00:00:00Z',
};
const GENERATIONS = {
  items: [
    { generation: 3, entryObject: 'sha256:1111111111111111', pinned: false, createdAt: '2026-01-03T00:00:00Z' },
    { generation: 1, entryObject: 'sha256:2222222222222222', pinned: false, createdAt: '2026-01-01T00:00:00Z' },
  ],
};
const DEVICES = {
  items: [{ id: 'd1', label: 'MyWatch', platform: 'watchos', status: 'active', createdAt: '2026-01-01T00:00:00Z' }],
};

/**
 * Fetch stub answering the AppDetail reads; every POST /deployments answer comes
 * from `deployAnswers` (409 first, then 201).
 */
function stubFetch(deployAnswers: (() => Response)[]) {
  return vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
    const u = String(url);
    if (init?.method === 'POST' && u.includes('/deployments')) {
      const next = deployAnswers.shift();
      if (!next) throw new Error(`unexpected deployment POST: ${u}`);
      return next();
    }
    if (u.endsWith('/apps/a1')) return json(APP);
    if (u.endsWith('/apps/a1/deployments')) {
      return json({
        items: [
          {
            id: 'dep1',
            deviceId: 'd1',
            appId: 'a1',
            sequence: 3,
            desiredGeneration: 3,
            observedGeneration: 3,
            status: 'healthy',
            createdAt: '2026-01-03T00:00:00Z',
            updatedAt: '2026-01-03T00:00:00Z',
          },
        ],
      });
    }
    if (u.endsWith('/apps/a1/generations')) return json(GENERATIONS);
    if (u.endsWith('/devices')) return json(DEVICES);
    return json({});
  });
}

function deployBodies(fetcher: ReturnType<typeof stubFetch>): Record<string, unknown>[] {
  return fetcher.mock.calls
    .filter(([url, init]) => String(url).includes('/deployments') && (init as RequestInit | undefined)?.method === 'POST')
    .map(([, init]) => JSON.parse(String((init as RequestInit).body)) as Record<string, unknown>);
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

/** Wait for the Overview tab to render, then switch to Generations. */
async function openGenerations() {
  expect(await screen.findByText('MyWatch')).toBeTruthy();
  fireEvent.click(screen.getByRole('tab', { name: 'Generations' }));
}

describe('AppDetail migration approval (G-02)', () => {
  it('offers an explicit approve button that resends with approveMigration', async () => {
    const fetcher = stubFetch([
      () => json(MIGRATION_CONFLICT, 409),
      () => json({ id: 'dep2', status: 'queued' }, 201),
    ]);
    vi.stubGlobal('fetch', fetcher);

    const { container } = render(<AppDetail id="a1" />);
    await openGenerations();
    fireEvent.click((await screen.findAllByRole('button', { name: 'Deploy…' }))[0]);
    fireEvent.click(screen.getByRole('button', { name: 'Deploy' }));

    // The conflict turns into an inline confirmation naming both schema versions.
    const heading = await screen.findByText('Storage migration approval required');
    const panel = heading.closest('section');
    expect(panel?.textContent).toMatch(/from version 5 to 3/i);
    expect(panel?.textContent).toMatch(/migrated/i);
    const approve = screen.getByRole('button', { name: 'Approve migration and deploy' });

    // Server text/markup is never rendered into the panel.
    expect(container.querySelector('img')).toBeNull();

    fireEvent.click(approve);
    await waitFor(() => expect(deployBodies(fetcher).length).toBe(2));
    const [first, second] = deployBodies(fetcher);
    expect(first.approveMigration).toBeUndefined();
    expect(second).toMatchObject({ deviceId: 'd1', generation: 3, rollback: false, approveMigration: true });
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: 'Approve migration and deploy' })).toBeNull(),
    );
  });

  it('keeps the rollback shape when approving', async () => {
    const fetcher = stubFetch([
      () => json(MIGRATION_CONFLICT, 409),
      () => json({ id: 'dep3', status: 'queued' }, 201),
    ]);
    vi.stubGlobal('fetch', fetcher);

    render(<AppDetail id="a1" />);
    await openGenerations();
    const rollbackButtons = screen.getAllByRole('button', { name: 'Roll back to this…' });
    fireEvent.click(rollbackButtons[1]); // generation 1
    fireEvent.change(screen.getByLabelText(/Type notes/i), { target: { value: 'notes' } });
    fireEvent.click(screen.getByRole('button', { name: 'Confirm rollback' }));

    expect(await screen.findByText(/Storage migration approval required/i)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Approve migration and deploy' }));
    await waitFor(() => expect(deployBodies(fetcher).length).toBe(2));
    expect(deployBodies(fetcher)[1]).toMatchObject({
      deviceId: 'd1',
      generation: 1,
      rollback: true,
      confirm: true,
      approveMigration: true,
    });
  });

  it('cancel dismisses the confirmation and sends nothing', async () => {
    const fetcher = stubFetch([() => json(MIGRATION_CONFLICT, 409)]);
    vi.stubGlobal('fetch', fetcher);

    render(<AppDetail id="a1" />);
    await openGenerations();
    fireEvent.click((await screen.findAllByRole('button', { name: 'Deploy…' }))[0]);
    fireEvent.click(screen.getByRole('button', { name: 'Deploy' }));
    expect(await screen.findByText(/Storage migration approval required/i)).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByText(/Storage migration approval required/i)).toBeNull();
    expect(deployBodies(fetcher)).toHaveLength(1);
  });

  it('shows the plain banner for a conflict that is not about a migration', async () => {
    const fetcher = stubFetch([
      () =>
        json(
          { error: { code: 'CONFLICT', message: 'device is paired elsewhere', retryable: false } },
          409,
        ),
    ]);
    vi.stubGlobal('fetch', fetcher);

    render(<AppDetail id="a1" />);
    await openGenerations();
    fireEvent.click((await screen.findAllByRole('button', { name: 'Deploy…' }))[0]);
    fireEvent.click(screen.getByRole('button', { name: 'Deploy' }));

    expect(await screen.findByText('device is paired elsewhere')).toBeTruthy();
    expect(screen.queryByText(/Storage migration approval required/i)).toBeNull();
  });
});
