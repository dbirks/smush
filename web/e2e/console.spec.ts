import { test, expect } from '@playwright/test';

test('login, overview and approve pairing', async ({ page }) => {
  let logged = false;
  await page.route('**/api/v1/**', async (route) => {
    const url = new URL(route.request().url());
    let body: unknown = { items: [], nextCursor: null };
    let status = 200;

    if (url.pathname.endsWith('/auth/me')) {
      if (logged) body = { username: 'admin' };
      else {
        status = 401;
        body = { error: { code: 'UNAUTHENTICATED', message: 'Sign in' } };
      }
    } else if (url.pathname.endsWith('/auth/login')) {
      logged = true;
      body = { csrfToken: 'fake-csrf' };
    } else if (url.pathname.endsWith('/info')) {
      body = { serverId: 'server-test', protocolVersion: 1, version: 'test' };
    } else if (url.pathname.endsWith('/admin/enrollments')) {
      body = {
        items: [
          {
            id: 'pairing-test',
            label: 'Watch',
            platform: 'watch',
            fingerprint: 'fake',
            expiresAt: '2099-01-01T00:00:00Z',
            clientIp: '127.0.0.1',
          },
        ],
        nextCursor: null,
      };
    }
    await route.fulfill({ status, json: body });
  });

  await page.goto('/');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('password');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByText('server-test')).toBeVisible();
  await page.getByRole('link', { name: 'Devices', exact: true }).click();
  const request = page.waitForRequest('**/admin/enrollments/pairing-test/approve');
  await page.getByRole('button', { name: 'Approve' }).click();
  expect((await request).headers()['x-csrf-token']).toBe('fake-csrf');
});

test('login appearance in light and dark', async ({ page }) => {
  await page.route('**/api/v1/auth/me', (route) =>
    route.fulfill({ status: 401, json: { error: { code: 'UNAUTHENTICATED' } } }),
  );
  for (const scheme of ['light', 'dark'] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    await page.goto('/');
    await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible();
    await page.screenshot({ path: `test-results/login-${scheme}.png`, fullPage: true });
  }
});

test('console flow: login -> overview -> apps -> app detail -> secrets set -> logs', async ({ page }) => {
  let logged = false;
  const secrets = [
    { name: 'existing_key', version: 1, createdAt: '2026-01-01T00:00:00Z' },
  ];

  await page.route('**/api/v1/**', async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname;

    if (path.endsWith('/auth/me')) {
      if (logged) return route.fulfill({ json: { username: 'admin' } });
      return route.fulfill({ status: 401, json: { error: { code: 'UNAUTHENTICATED', message: 'Sign in' } } });
    }
    if (path.endsWith('/auth/login')) {
      logged = true;
      return route.fulfill({ json: { csrfToken: 'fake-csrf' } });
    }
    if (path.endsWith('/info')) {
      return route.fulfill({ json: { serverId: 'srv-e2e', protocolVersion: 1, version: '0.1.0', uptimeSeconds: 120 } });
    }
    if (path.endsWith('/devices')) {
      return route.fulfill({
        json: {
          items: [
            { id: 'dev-1', label: 'Apple Watch', platform: 'watchos', status: 'active', createdAt: '2026-01-01T00:00:00Z' },
          ],
          nextCursor: null,
        },
      });
    }
    if (path.endsWith('/admin/enrollments')) {
      return route.fulfill({ json: [] });
    }
    if (path.endsWith('/admin/audit')) {
      return route.fulfill({
        json: {
          items: [
            { seq: 1, at: '2026-01-01T00:00:00Z', actorKind: 'admin', actorId: 'adm-1', action: 'app.deploy', target: 'app-1', outcome: 'ok' },
          ],
          nextCursor: null,
        },
      });
    }
    if (path.endsWith('/apps')) {
      return route.fulfill({
        json: [
          { id: 'app-1', appId: 'org.smush.notes', slug: 'notes', name: 'Notes', latestGeneration: 2, status: 'active', updatedAt: '2026-01-02T00:00:00Z' },
        ],
      });
    }
    if (path.endsWith('/apps/app-1')) {
      return route.fulfill({
        json: { id: 'app-1', appId: 'org.smush.notes', slug: 'notes', name: 'Notes', latestGeneration: 2, status: 'active', updatedAt: '2026-01-02T00:00:00Z' },
      });
    }
    if (path.endsWith('/apps/app-1/deployments')) {
      return route.fulfill({
        json: {
          items: [
            { id: 'dep-1', deviceId: 'dev-1', appId: 'app-1', sequence: 2, desiredGeneration: 2, observedGeneration: 1, status: 'failed', createdAt: '2026-01-02T00:00:00Z', updatedAt: '2026-01-02T00:00:00Z' },
          ],
        },
      });
    }
    if (path.endsWith('/apps/app-1/generations')) {
      return route.fulfill({
        json: {
          items: [
            { generation: 2, entryObject: 'sha256:abcdef1234567890', pinned: false, createdAt: '2026-01-02T00:00:00Z' },
            { generation: 1, entryObject: 'sha256:1234567890abcdef', pinned: true, createdAt: '2026-01-01T00:00:00Z' },
          ],
        },
      });
    }
    if (path.endsWith('/admin/secrets') && req.method() === 'POST') {
      const body = req.postDataJSON() as { name: string };
      secrets.push({ name: body.name, version: 1, createdAt: '2026-01-03T00:00:00Z' });
      return route.fulfill({ status: 201, json: { name: body.name, version: 1 } });
    }
    if (path.endsWith('/admin/secrets')) {
      return route.fulfill({ json: { items: secrets, nextCursor: null } });
    }
    if (path.endsWith('/admin/connections') || path.endsWith('/admin/providers')) {
      return route.fulfill({ json: { items: [], nextCursor: null } });
    }
    if (path.endsWith('/admin/logs')) {
      return route.fulfill({
        json: {
          items: [
            { id: 1, appId: 'app-1', source: 'device', level: 'error', message: 'Unhandled rejection', createdAt: '2026-01-02T00:00:00Z' },
          ],
          nextCursor: null,
        },
      });
    }
    return route.fulfill({ json: { items: [], nextCursor: null } });
  });

  await page.goto('/');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('password');
  await page.getByRole('button', { name: 'Sign in' }).click();

  await expect(page.getByText('srv-e2e')).toBeVisible();
  await expect(page.getByText('app.deploy')).toBeVisible();

  await page.getByRole('link', { name: 'Apps', exact: true }).click();
  await expect(page.getByRole('link', { name: 'Notes' })).toBeVisible();
  await page.getByRole('link', { name: 'Notes' }).click();

  await expect(page.getByText('Apple Watch')).toBeVisible();
  await page.getByRole('tab', { name: 'Generations' }).click();
  await expect(page.getByText('abcdef123456')).toBeVisible();

  await page.getByRole('link', { name: 'Secrets', exact: true }).click();
  await page.getByLabel('Secret name').fill('llm_api_key');
  await page.getByLabel('Secret value', { exact: true }).fill('sk-test-12345');
  await page.getByLabel('Confirm secret value').fill('sk-test-12345');
  await page.getByRole('button', { name: 'Set secret' }).click();

  await expect(page.getByText('Stored secret llm_api_key (version 1).')).toBeVisible();
  await expect(page.getByLabel('Secret value', { exact: true })).toHaveValue('');
  await expect(page.getByRole('cell', { name: 'llm_api_key' })).toBeVisible();

  await page.getByRole('link', { name: 'Logs & audit', exact: true }).click();
  await expect(page.getByText('Unhandled rejection')).toBeVisible();
});

test('source editor types local drafts and sends only GETs (AC-31)', async ({ page }) => {
  const SOURCE = 'export const app = {\n  name: "Notes",\n};\n';
  const FILES_TEXT_URL = '/api/v1/apps/app-1/generations/2/files?path=src%2Findex.tsx';
  const DRAFT_KEY = 'smush.editor.draft.v1.app-1.2.src/index.tsx';
  const TYPED = '// typed in the console editor';
  let logged = false;
  let recording = false;
  const apiRequests: Array<{ method: string; path: string; search: string }> = [];

  // Only API traffic originating from the editor page is recorded: the login POST that
  // precedes it is a separate concern (and the console cannot be used unauthenticated).
  page.on('request', (request) => {
    if (!recording) return;
    const url = new URL(request.url());
    if (url.pathname.startsWith('/api/')) {
      apiRequests.push({ method: request.method(), path: url.pathname, search: url.search });
    }
  });

  await page.route('**/api/v1/**', async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname;

    if (path.endsWith('/auth/me')) {
      return logged
        ? route.fulfill({ json: { username: 'admin' } })
        : route.fulfill({ status: 401, json: { error: { code: 'UNAUTHENTICATED', message: 'Sign in' } } });
    }
    if (path.endsWith('/auth/login')) {
      logged = true;
      return route.fulfill({ json: { csrfToken: 'fake-csrf' } });
    }
    if (path.endsWith('/info')) {
      return route.fulfill({
        json: { serverId: 'srv-editor-e2e', protocolVersion: 1, version: '0.1.0', uptimeSeconds: 60 },
      });
    }
    if (path.endsWith('/apps/app-1/generations')) {
      return route.fulfill({
        json: {
          items: [
            { generation: 2, entryObject: 'sha256:abcdef1234567890', pinned: false, createdAt: '2026-01-02T00:00:00Z' },
            { generation: 1, entryObject: 'sha256:1234567890abcdef', pinned: true, createdAt: '2026-01-01T00:00:00Z' },
          ],
        },
      });
    }
    if (
      path.endsWith('/generations/2/files') &&
      url.searchParams.get('path') === 'src/index.tsx'
    ) {
      return route.fulfill({ contentType: 'text/plain', body: SOURCE });
    }
    if (path.endsWith('/generations/2/files')) {
      return route.fulfill({ json: { files: ['src/index.tsx', 'smush.json'] } });
    }
    if (path.endsWith('/apps/app-1')) {
      return route.fulfill({
        json: {
          id: 'app-1',
          appId: 'org.smush.notes',
          slug: 'notes',
          name: 'Notes',
          latestGeneration: 2,
          status: 'active',
          updatedAt: '2026-01-02T00:00:00Z',
        },
      });
    }
    return route.fulfill({ json: { items: [], nextCursor: null } });
  });

  const writes = () => apiRequests.filter((entry) => entry.method !== 'GET');
  const reads = () =>
    [...new Set(apiRequests.map((entry) => `${entry.path}${entry.search}`))].sort();

  await page.goto('/');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('password');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByText('srv-editor-e2e')).toBeVisible();

  recording = true;
  await page.goto('/#/apps/app-1/edit');
  const editor = page.getByRole('textbox', { name: 'Source editor for src/index.tsx' });
  await expect(editor).toHaveValue(SOURCE);
  await expect(page.getByText('0 files modified locally')).toBeVisible();

  // There is no save / build / deploy / privileged-execution control on the page.
  await expect(page.getByRole('button', { name: /save|build|deploy|publish|preview|activate/i })).toHaveCount(0);

  // Opening the editor produced reads only.
  expect(writes()).toEqual([]);

  // Typing writes a browser-local draft, not a server write.
  await editor.click();
  await page.keyboard.press('End');
  await page.keyboard.type(`${TYPED}\n`);
  await expect(page.getByText('1 file modified locally')).toBeVisible();
  await expect
    .poll(async () => page.evaluate((key) => localStorage.getItem(key), DRAFT_KEY), { timeout: 5_000 })
    .toContain(TYPED);
  expect(writes()).toEqual([]);

  // The editor's explicit "save" gesture is the local patch export; it sends nothing at all.
  const requestsBeforeSave = apiRequests.length;
  const [download] = await Promise.all([
    page.waitForEvent('download'),
    page.getByRole('button', { name: 'Download changes' }).click(),
  ]);
  expect(download.suggestedFilename()).toBe('smush-drafts-app-1-v2.patch');
  expect(apiRequests.length).toBe(requestsBeforeSave);
  expect(writes()).toEqual([]);

  // Every request the editor page made is a GET of a read-only endpoint (the hash-only
  // navigation does not re-authenticate, so these four are the complete set).
  expect(reads()).toEqual([
    '/api/v1/apps/app-1',
    '/api/v1/apps/app-1/generations',
    '/api/v1/apps/app-1/generations/2/files',
    FILES_TEXT_URL,
  ]);
});
