import { expect, test, type Page } from '@playwright/test';

/**
 * G-02: the console's "approve the migration and resend" panel
 * (web/src/components/MigrationApproval.tsx, driven by AppDetail).
 *
 * The stub answers the first POST /api/v1/apps/app-1/deployments with the exact
 * body the server sends for an unapproved storage-schema downgrade:
 * internal/releases/deploy.go:205-228 builds a `httpx.CodeConflict` problem whose
 * Details are {device, from, to, reason:"migration_approval_required",
 * migrations:{fromSchemaVersion, toSchemaVersion}}, and httpx.WriteError renders it
 * as {"error":{code,message,retryable,details},"requestId":…} with status 409
 * (httpx.Status maps CONFLICT to 409). The approved resend gets 201 Created.
 */

/** The generation the device runs today, and the (older) one being deployed. */
const DEPLOYED_GENERATION = 3;
const TARGET_GENERATION = 2;
const FROM_SCHEMA_VERSION = 5;
const TO_SCHEMA_VERSION = 3;

const APP = {
  id: 'app-1',
  appId: 'org.smush.notes',
  slug: 'notes',
  name: 'Notes',
  latestGeneration: DEPLOYED_GENERATION,
  status: 'active',
  updatedAt: '2026-01-03T00:00:00Z',
};
const DEVICE = {
  id: 'dev-1',
  label: 'Apple Watch',
  platform: 'watchos',
  status: 'active',
  createdAt: '2026-01-01T00:00:00Z',
};
const GENERATIONS = {
  items: [
    {
      generation: DEPLOYED_GENERATION,
      entryObject: 'sha256:3333333333333333',
      pinned: true,
      createdAt: '2026-01-03T00:00:00Z',
    },
    {
      generation: TARGET_GENERATION,
      entryObject: 'sha256:2222222222222222',
      pinned: false,
      createdAt: '2026-01-02T00:00:00Z',
    },
  ],
};
/** The deployment already on the device before the refused downgrade. */
const DEPLOYED = {
  id: 'dep-3',
  deviceId: 'dev-1',
  appId: 'app-1',
  sequence: 3,
  desiredGeneration: DEPLOYED_GENERATION,
  observedGeneration: DEPLOYED_GENERATION,
  status: 'healthy',
  createdAt: '2026-01-03T00:00:00Z',
  updatedAt: '2026-01-03T00:00:00Z',
};
/**
 * The row an approved resend queues (POST /deployments answers 201 with it).
 * `internal/releases/deploy.go:236-241` records `is_rollback` from the request's own
 * `rollback` flag, so the stub mirrors it instead of hard-coding one shape; the
 * sequence is the next one after the deployment already on the device and the status
 * is what a freshly queued deployment has.
 */
function queuedDeployment(rollback: boolean) {
  return {
    id: rollback ? 'dep-4-rollback' : 'dep-4',
    deviceId: DEVICE.id,
    appId: APP.id,
    sequence: DEPLOYED.sequence + 1,
    desiredGeneration: TARGET_GENERATION,
    observedGeneration: null,
    status: 'queued',
    detail: null,
    isRollback: rollback,
    createdBy: 'admin',
    createdAt: '2026-01-04T00:00:00Z',
    updatedAt: '2026-01-04T00:00:00Z',
  };
}

/** The 409 body of internal/releases/deploy.go as httpx.WriteError renders it. */
function migrationConflictBody(requestId: string) {
  return {
    error: {
      code: 'CONFLICT',
      message: 'migration approval is required',
      retryable: false,
      details: {
        device: DEVICE.id,
        from: DEPLOYED_GENERATION,
        to: TARGET_GENERATION,
        reason: 'migration_approval_required',
        migrations: {
          fromSchemaVersion: FROM_SCHEMA_VERSION,
          toSchemaVersion: TO_SCHEMA_VERSION,
        },
      },
    },
    requestId,
  };
}

const DEPLOYMENTS_PATH = '/api/v1/apps/app-1/deployments';

/**
 * Installs the console stub. Every POST body sent to the deployments endpoint is
 * recorded in `deployBodies`, and every row the stub answered 201 with in
 * `queuedRows`, so a test can assert both the refused attempt and the approved
 * resend (and that Cancel sends nothing more).
 */
async function stubConsole(
  page: Page,
  deployBodies: Record<string, unknown>[],
  queuedRows: Record<string, unknown>[] = [],
): Promise<void> {
  let logged = false;
  const deployments: unknown[] = [DEPLOYED];

  await page.route('**/api/v1/**', async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    const method = request.method();

    if (path === '/api/v1/auth/me') {
      return logged
        ? route.fulfill({ json: { username: 'admin', csrfToken: 'fake-csrf' } })
        : route.fulfill({
            status: 401,
            json: { error: { code: 'UNAUTHENTICATED', message: 'Sign in' }, requestId: 'req-1' },
          });
    }
    if (path === '/api/v1/auth/login') {
      logged = true;
      return route.fulfill({ json: { username: 'admin', csrfToken: 'fake-csrf' } });
    }
    if (path === '/api/v1/info') {
      return route.fulfill({
        json: { serverId: 'srv-mig', protocolVersion: 1, version: '0.1.0', uptimeSeconds: 60 },
      });
    }
    if (path === '/api/v1/devices') {
      return route.fulfill({ json: { items: [DEVICE], nextCursor: null } });
    }
    if (path === '/api/v1/apps/app-1/generations') {
      return route.fulfill({ json: GENERATIONS });
    }
    if (path === '/api/v1/apps/app-1') {
      return route.fulfill({ json: APP });
    }
    if (path === DEPLOYMENTS_PATH) {
      if (method === 'POST') {
        const body = request.postDataJSON() as Record<string, unknown>;
        deployBodies.push(body);
        if (body.approveMigration === true) {
          const rollback = body.rollback === true;
          const row = queuedDeployment(rollback);
          deployments.push(row);
          queuedRows.push(row);
          return route.fulfill({ status: 201, json: row });
        }
        return route.fulfill({ status: 409, json: migrationConflictBody('req-mig-e2e-1') });
      }
      return route.fulfill({ json: { items: deployments, nextCursor: null } });
    }
    return route.fulfill({ json: { items: [], nextCursor: null } });
  });
}

/** Signs in and opens the app's Generations tab, where the deploy buttons live. */
async function openGenerationsTab(page: Page): Promise<void> {
  await page.goto('/');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('password');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByText('srv-mig')).toBeVisible();

  await page.goto('/#/apps/app-1');
  await page.getByRole('tab', { name: 'Generations' }).click();
}

/** Opens the deploy dialog for the older generation and sends the first POST. */
async function deployOlderGeneration(page: Page): Promise<void> {
  await page.getByRole('button', { name: 'Deploy…' }).nth(1).click();
  await expect(
    page.getByRole('heading', { name: `Deploy generation v${TARGET_GENERATION}` }),
  ).toBeVisible();
  await page.getByRole('dialog').getByRole('button', { name: 'Deploy', exact: true }).click();
}

function panel(page: Page) {
  return page.getByRole('alert').filter({ hasText: 'Storage migration approval required' });
}

test('the refused downgrade shows a panel naming both schema versions', async ({ page }, testInfo) => {
  const deployBodies: Record<string, unknown>[] = [];
  await stubConsole(page, deployBodies);
  await openGenerationsTab(page);
  await deployOlderGeneration(page);

  const shown = panel(page);
  await expect(shown).toBeVisible();
  await expect(shown).toContainText(/from\s+version\s+5\s+to\s+3/);
  await expect(shown).toContainText('Deploy generation v2 of Notes to Apple Watch.');
  // The versions are the two <strong>s of the panel's warning paragraph.
  await expect(shown.locator('strong')).toHaveText([
    String(FROM_SCHEMA_VERSION),
    String(TO_SCHEMA_VERSION),
  ]);
  // The unapproved attempt was sent without the approval flag.
  expect(deployBodies).toHaveLength(1);
  expect(deployBodies[0]).not.toHaveProperty('approveMigration');

  const screenshot = testInfo.outputPath('migration-approval-panel.png');
  await page.screenshot({ path: screenshot, fullPage: true });
  console.log(`panel screenshot: ${screenshot}`);
});

test('Approve resends the same deployment with approveMigration', async ({ page }) => {
  const deployBodies: Record<string, unknown>[] = [];
  const queuedRows: Record<string, unknown>[] = [];
  await stubConsole(page, deployBodies, queuedRows);
  await openGenerationsTab(page);
  await deployOlderGeneration(page);
  await expect(panel(page)).toBeVisible();

  await panel(page)
    .getByRole('button', { name: 'Approve migration and deploy' })
    .click();

  await expect.poll(() => deployBodies.length).toBe(2);
  expect(deployBodies[1]).toMatchObject({
    deviceId: 'dev-1',
    generation: TARGET_GENERATION,
    rollback: false,
    approveMigration: true,
  });
  // The row the server answered with is an ordinary (non-rollback) deployment.
  expect(queuedRows).toHaveLength(1);
  expect(queuedRows[0]).toMatchObject({ isRollback: false, status: 'queued', sequence: 4 });

  // The panel and the plain conflict banner are both gone; the queued deployment
  // that the approved resend created is the state the console now shows.
  await expect(panel(page)).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Approve migration and deploy' })).toHaveCount(0);
  await page.getByRole('tab', { name: 'Overview' }).click();
  await expect(page.getByText('queued', { exact: true })).toBeVisible();
});

test('Approve keeps the rollback shape of the refused request', async ({ page }) => {
  const deployBodies: Record<string, unknown>[] = [];
  const queuedRows: Record<string, unknown>[] = [];
  await stubConsole(page, deployBodies, queuedRows);
  await openGenerationsTab(page);

  // A rollback is the ordinary way to lower the storage schema, so the refused
  // request carries rollback+confirm and the resend must keep both.
  await page.getByRole('button', { name: 'Roll back to this…' }).nth(1).click();
  await page.getByLabel(/Type notes to confirm rollback/).fill('notes');
  await page.getByRole('dialog').getByRole('button', { name: 'Confirm rollback' }).click();
  await expect(panel(page)).toBeVisible();
  expect(deployBodies[0]).toMatchObject({
    deviceId: 'dev-1',
    generation: TARGET_GENERATION,
    rollback: true,
    confirm: true,
  });
  expect(deployBodies[0]).not.toHaveProperty('approveMigration');

  await panel(page)
    .getByRole('button', { name: 'Approve migration and deploy' })
    .click();
  await expect.poll(() => deployBodies.length).toBe(2);
  expect(deployBodies[1]).toMatchObject({
    deviceId: 'dev-1',
    generation: TARGET_GENERATION,
    rollback: true,
    confirm: true,
    approveMigration: true,
  });
  // A rollback:true deployment is recorded with is_rollback = 1 (deploy.go), so the
  // row this resend is answered with must say it is a rollback — this is the row a
  // later assertion would copy.
  expect(queuedRows).toHaveLength(1);
  expect(queuedRows[0]).toMatchObject({
    isRollback: true,
    status: 'queued',
    sequence: DEPLOYED.sequence + 1,
    desiredGeneration: TARGET_GENERATION,
  });
  await expect(panel(page)).toHaveCount(0);
});

test('Cancel dismisses the panel and sends nothing more', async ({ page }) => {
  const deployBodies: Record<string, unknown>[] = [];
  await stubConsole(page, deployBodies);
  await openGenerationsTab(page);
  await deployOlderGeneration(page);
  await expect(panel(page)).toBeVisible();

  await panel(page).getByRole('button', { name: 'Cancel' }).click();
  await expect(panel(page)).toHaveCount(0);

  // Cancelling changes nothing: no second request, and the device still runs gen 3.
  expect(deployBodies).toHaveLength(1);
  await page.getByRole('tab', { name: 'Overview' }).click();
  await expect(page.getByText('healthy', { exact: true })).toBeVisible();
  await expect(page.getByText('queued', { exact: true })).toHaveCount(0);
});
