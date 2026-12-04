#!/usr/bin/env node
/**
 * e2e-preview.mjs — Playwright driver for scripts/e2e-preview.sh (AC-01, AC-03, W-02).
 *
 * Signs in to the admin console with the administrator password, then opens every preview
 * session URL created by the shell script, waits for the deployed generation to render in
 * the `iframe[title="App preview"]`, runs the app's interaction and saves a full-page
 * screenshot. Prints one PASS/FAIL line per check and exits non-zero on the first mismatch.
 *
 * argv[2]: sessions JSON file path, or the JSON array itself.
 * env: E2E_OUT (screenshot dir), E2E_USER, E2E_PASS, E2E_INBOX_CAPTURE.
 *
 * Diagnostics (RR15-005): every Playwright error, page text, URL and console line printed
 * here goes through redact() first, because a failure message can carry the value just typed
 * into the password box or a credential echoed by the server. redact() lives in
 * scripts/e2e-redact.mjs and mirrors REDACT_SED in scripts/e2e-preview.sh, which also pipes
 * this process's stdout+stderr through `sed` as a second layer. Screenshots cannot be
 * filtered after the fact: they are unredacted artifacts, so the deployed example apps and
 * the login page must never render a credential on screen (the sentinels used by the test
 * scripts are fake values for that reason).
 */
import { createRequire } from 'node:module';
import { readFileSync, mkdirSync } from 'node:fs';

import { redact } from './e2e-redact.mjs';

// @playwright/test is a devDependency of packages/preview; resolve it from there so this
// script needs no dependency of its own.
const playwright = createRequire(new URL('../packages/preview/package.json', import.meta.url))('@playwright/test');
const { chromium, expect } = playwright;

const arg = process.argv[2];
if (!arg) throw new Error('usage: e2e-preview.mjs <sessions.json | json> (E2E_OUT, E2E_USER, E2E_PASS, E2E_INBOX_CAPTURE)');
const sessions = JSON.parse(arg.trimStart().startsWith('[') ? arg : readFileSync(arg, 'utf8'));
if (!Array.isArray(sessions) || sessions.length === 0) throw new Error('sessions must be a non-empty JSON array');

const outDir = process.env.E2E_OUT ?? '.work-e2e-preview';
const user = process.env.E2E_USER ?? 'admin';
const password = process.env.E2E_PASS ?? '';
const inboxCapture = process.env.E2E_INBOX_CAPTURE === '1';
const timeout = Number(process.env.E2E_TIMEOUT_MS ?? 45_000);
mkdirSync(outDir, { recursive: true });

const origin = new URL(sessions[0].consoleUrl).origin;
// Known secret values for this run: the generated admin password is the one credential that
// appears in browser diagnostics as an entered value, so scrub it by literal match too.
const knownSecrets = [password];
/** Redact a diagnostic value before it reaches the console (see the header note). */
const scrub = (value) => redact(String(value), knownSecrets);
const results = [];
let failed = 0;
// Explicit check outcomes (N-08): callers branch on `.status`, never on the truthiness of a
// value a check body happened to capture into an outer variable.
const PASS = 'pass';
const FAIL = 'fail';
/** Run one check; resolves to { status: 'pass' } or { status: 'fail', error }. */
async function check(label, run, failShot) {
  try {
    await run();
    results.push(`PASS ${label}`);
    console.log(`PASS ${label}`);
    return { status: PASS };
  } catch (error) {
    failed += 1;
    const raw = scrub(error && error.message ? error.message : error);
    const lines = raw.split('\n').map((line) => line.trim()).filter(Boolean);
    const detail = (lines.find((line) => /^(Expected|Received|Locator|Timeout|Error)/i.test(line)) ?? lines[0] ?? 'failed')
      .slice(0, 300);
    results.push(`FAIL ${label}: ${detail}`);
    console.error(`FAIL ${label}: ${detail}`);
    console.error(lines.slice(0, 10).join('\n'));
    // Login used to fail evidence-blind (L-01): any check given a shot path dumps too.
    if (failShot) await dumpFailure(failShot);
    return { status: FAIL, error };
  }
}

const browser = await chromium.launch({ headless: true });
const context = await browser.newContext({ viewport: { width: 1280, height: 1000 } });
const page = await context.newPage();
page.setDefaultTimeout(timeout);
// Kept for failure diagnostics only (a flaky iframe load in CI run 47315236912 left no evidence).
const consoleErrors = [];

/** Console error line tagged with the document that produced it (iframe vs shell, L-07). */
function consoleLine(text, url) {
  const body = scrub(text).slice(0, 300);
  let host = '';
  try {
    if (url) host = ` [${new URL(scrub(url)).host}]`;
  } catch {
    host = '';
  }
  return `${body}${host}`;
}

page.on('console', (message) => {
  if (message.type() === 'error') consoleErrors.push(consoleLine(message.text(), message.location()?.url));
});
page.on('pageerror', (error) => consoleErrors.push(consoleLine(`pageerror: ${error.message}`)));

// ---- Console page tour: /api traffic tracking (e2e-console-tour) --------------------------
// Each sidebar navigation asserts it caused no failed (>= 400) /api request and no console
// error. A request is tagged with the navigation epoch active when it was dispatched, so only
// the page being checked is judged; requests the browser aborts on navigation carry no HTTP
// status and are ignored, matching the spec's "no failed /api request (status >= 400)" rule.
// The single tolerated /api error anywhere is the pre-sign-in GET /auth/me 401 (documented in
// e2e-preview.sh), excluded here so a fresh browser context never trips a page check.
let navEpoch = 0;
const reqEpoch = new Map();
const pendingApi = new Map();
const apiFailures = [];
const AUTH_ME_URL = `${origin}/api/v1/auth/me`;
const isApiUrl = (url) => typeof url === 'string' && url.startsWith(`${origin}/api/`);
page.on('request', (req) => {
  if (!isApiUrl(req.url())) return;
  reqEpoch.set(req, navEpoch);
  pendingApi.set(req, navEpoch);
});
page.on('response', (res) => {
  if (!isApiUrl(res.url()) || res.status() < 400) return;
  if (res.status() === 401 && res.url() === AUTH_ME_URL) return; // the documented pre-login 401
  apiFailures.push({ status: res.status(), url: res.url(), epoch: reqEpoch.get(res.request()) ?? navEpoch });
});
page.on('requestfinished', (req) => { reqEpoch.delete(req); pendingApi.delete(req); });
page.on('requestfailed', (req) => { reqEpoch.delete(req); pendingApi.delete(req); });

/** Failed /api/ responses (status, scrubbed url) recorded for the active navigation epoch. */
function navApiFailures() {
  return apiFailures.filter((f) => f.epoch === navEpoch).map((f) => `${f.status} ${scrub(f.url)}`);
}

/** /api/ requests dispatched in the active epoch and still in flight. */
function pendingNavApi() {
  let n = 0;
  for (const epoch of pendingApi.values()) if (epoch === navEpoch) n += 1;
  return n;
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

/**
 * Wait for the active epoch's /api/ traffic to drain and stay quiet for `settleMs`, never
 * sooner than `minMs` after `startedAt`. Chained loaders (Permissions fires /apps, then
 * /apps/<id>/permissions once those resolve) get a second burst; `settleMs` covers it. Bounded
 * by E2E_TIMEOUT_MS so a hung request cannot hang the tour.
 */
async function waitForApiIdle(startedAt, { minMs = 800, settleMs = 500 } = {}) {
  const hardStop = Date.now() + Math.min(timeout, 15_000);
  let idleSince = null;
  while (Date.now() < hardStop) {
    const settled = Date.now() - startedAt >= minMs && pendingNavApi() === 0;
    if (settled) {
      if (idleSince === null) idleSince = Date.now();
      if (Date.now() - idleSince >= settleMs) return;
    } else {
      idleSince = null;
    }
    await sleep(50);
  }
}

/** Drain and return the most recent console errors (the array is cleared per session). */
function drainConsoleErrors(limit = 5) {
  return consoleErrors.splice(0).slice(-limit);
}

/**
 * Failure evidence for a check: full-page shot, page text and recent console errors.
 * Every step is guarded so diagnostics can never mask or hang the real failure.
 */
async function dumpFailure(file) {
  await page.screenshot({ path: file, fullPage: true, timeout: 10_000 }).catch(() => {});
  const text = await page.locator('body').innerText({ timeout: 5_000 }).catch(() => '(no body)');
  console.error(`  failure shot ${scrub(file)}; url ${scrub(page.url())}`);
  console.error(`  page text: ${scrub(text).replace(/\s+/g, ' ').slice(0, 300)}`);
  for (const line of drainConsoleErrors()) console.error(`  console: ${scrub(line)}`);
}

/** Logged-in preview surface for the session: the app renders inside the sandboxed iframe. */
function appFrame() {
  return page.frameLocator('iframe[title="App preview"]');
}

/**
 * GET /api/v1/auth/me with this context's session cookie. The response is always disposed
 * (L-04) and the caller gets an explicit `{ status, body }` instead of a live response.
 */
async function authMe() {
  const response = await context.request.get(`${origin}/api/v1/auth/me`);
  try {
    const status = response.status();
    // An unauthenticated /auth/me is a 401 problem document; only parse JSON when served.
    if (status !== 200) return { status, body: {} };
    return { status, body: await response.json() };
  } finally {
    await response.dispose();
  }
}

/** Fail unless GET /auth/me identified the signed-in administrator we expect (L-04). */
function expectUsername(body, when) {
  const who = typeof body?.username === 'string' ? body.username : '';
  if (who !== user) {
    throw new Error(`${when}: GET /auth/me returned username ${JSON.stringify(who)}, want ${JSON.stringify(user)}`);
  }
}

async function login() {
  await page.goto(`${origin}/`, { waitUntil: 'domcontentloaded' });
  // Ask the server, not the DOM: an isVisible() probe before the SPA rendered skipped the
  // sign-in and every preview then hit the login page (flaky CI run 47315236912).
  const probe = await authMe();
  if (probe.status === 200) {
    expectUsername(probe.body, 'reused console session');
    return;
  }
  const signIn = page.getByRole('button', { name: 'Sign in' });
  await signIn.waitFor({ state: 'visible', timeout });
  await page.getByLabel('Username').fill(user);
  await page.getByLabel('Password').fill(password);
  await signIn.click();
  await page.locator('main.login-page').waitFor({ state: 'detached', timeout });
  const me = await authMe();
  if (me.status !== 200) throw new Error(`signed in but GET /auth/me -> ${me.status}`);
  expectUsername(me.body, 'signed in');
}

async function csrfToken() {
  const me = await authMe();
  if (me.status !== 200) throw new Error(`GET /auth/me -> ${me.status}`);
  return String(me.body.csrfToken ?? '');
}

async function simulate(session, args) {
  const response = await context.request.post(`${origin}/api/v1/preview/sessions/${encodeURIComponent(session.id)}/commands`, {
    headers: { 'X-CSRF-Token': await csrfToken() },
    data: { command: 'simulate', args },
  });
  try {
    if (!response.ok()) throw new Error(`simulate command -> ${response.status()} ${await response.text()}`);
  } finally {
    await response.dispose();
  }
}

async function openSession(session) {
  // The console is a hash-routed SPA, so a hash-only goto would not remount the page.
  await page.goto('about:blank');
  await page.goto(session.consoleUrl, { waitUntil: 'domcontentloaded' });
  const frame = appFrame();
  await expect(frame.locator('body'), 'preview iframe content').toBeVisible({ timeout });
  return frame;
}

async function shot(session) {
  const file = `${outDir}/${session.app}-${session.profile}.png`;
  await page.screenshot({ path: file, fullPage: true });
  return file;
}

await check('console login (username admin)', () => login(), `${outDir}/login-FAIL.png`);

// ---------------------------------------------------------------------------
// Console page tour (e2e-console-tour): walk every sidebar page and assert, per page,
//   (a) its <h1> is visible and matches the real title/route from web/src/router.tsx,
//   (b) the clicked sidebar item is the one the app marks active (aria-current="page"),
//   (c) the navigation caused no browser console error and no failed (>= 400) /api request
//       (the only tolerated /api error being the documented pre-sign-in /auth/me 401),
// and save a full-page screenshot console-<slug>.png. Titles/routes mirror web/src exactly:
// the <h1> is the Header `title` prop and equals the sidebar label on every page here.
// The tour runs after login (the app already fetched /auth/me), so no pre-login 401 is in
// scope; Overview is the landing page, so its step reloads the console (network idle) rather
// than re-clicking an already-highlighted link, keeping every step a genuine navigation.
// ---------------------------------------------------------------------------
const CONSOLE_PAGES = [
  { label: 'Overview', path: '/', slug: 'overview' },
  { label: 'Apps', path: '/apps', slug: 'apps' },
  { label: 'Devices', path: '/devices', slug: 'devices' },
  { label: 'Backends & jobs', path: '/jobs', slug: 'jobs' },
  { label: 'Connections & providers', path: '/connections', slug: 'connections' },
  { label: 'Secrets', path: '/secrets', slug: 'secrets' },
  { label: 'Permissions', path: '/permissions', slug: 'permissions' },
  { label: 'Logs & audit', path: '/logs', slug: 'logs' },
  { label: 'SDK', path: '/sdk', slug: 'sdk' },
  { label: 'Settings', path: '/settings', slug: 'settings' },
];

/** The single <h1> the current console page renders (every page has exactly one Header). */
function consoleH1() {
  return page.locator('main.main h1');
}

/** The sidebar link the app renders for a given navigation label. */
function sidebarLink(label) {
  return page.locator('aside.sidebar nav a', { hasText: label }).first();
}

/** The <h1> text each baseline route must show, to prove the baseline page mounted and settled. */
const BASELINE_H1 = new Map([
  ['/', 'Overview'],
  ['/settings', 'Settings'],
]);

/**
 * Start a clean attribution window: bump the epoch and discard prior failure/console records.
 * In-flight maps are intentionally NOT cleared: requests dispatched during the baseline keep
 * their (older) epoch tag, so a late baseline response can never be mis-attributed to the
 * target step; only requests dispatched after this bump carry the target's epoch.
 */
function resetNavTracking() {
  navEpoch += 1;
  apiFailures.length = 0;
  consoleErrors.length = 0;
}

/**
 * Navigate to a console page by clicking its sidebar link. To guarantee the click is a real,
 * observable navigation (not a no-op hash re-set when the link is already active), the SPA is
 * first (re)loaded at a neutral baseline route that is NOT the target, so the target's link is
 * inactive and clicking it always mounts a fresh page. The baseline is awaited (its own heading
 * shown, network idle, then a short settle) BEFORE a clean attribution window opens, so only the
 * target page's /api traffic and console errors are recorded for the step. Returns the h1 text.
 */
async function gotoConsolePage(p) {
  // Neutral baseline: Overview ('/') for most pages, Settings for the Overview target itself.
  const baseline = p.path === '/' ? '/settings' : '/';
  await page.goto('about:blank'); // force a real document load of the baseline (not a hash no-op)
  await page.goto(`${origin}/#${baseline}`, { waitUntil: 'networkidle', timeout });
  await expect(page.locator('main.main h1'), 'baseline page mounted').toHaveText(BASELINE_H1.get(baseline), { timeout });
  await sleep(600); // let the (non-polling) baseline finish dispatching its one-shot fetches
  await page.waitForLoadState('networkidle', { timeout });

  resetNavTracking(); // open the attribution window after the baseline has quiesced
  const startedAt = Date.now();
  await sidebarLink(p.label).click();

  await expect(consoleH1(), 'console h1 visible').toBeVisible({ timeout });
  await waitForApiIdle(startedAt);
  await sleep(150); // let the freshly rendered page paint before the screenshot
  return (await consoleH1().innerText()).trim();
}

for (const p of CONSOLE_PAGES) {
  const label = `console page ${p.label}`;
  const failShot = `${outDir}/console-${p.slug}-FAIL.png`;
  let heading;
  const navigated = await check(`${label}: navigates to its page`, async () => {
    heading = await gotoConsolePage(p);
    // (a) the h1 matches the page's navigation label (the app's real title for this route).
    if (heading !== p.label) throw new Error(`h1 was ${JSON.stringify(heading)}, want ${JSON.stringify(p.label)}`);
  }, failShot);
  if (navigated.status !== PASS) continue;

  await check(`${label}: h1 visible`, () => expect(consoleH1()).toBeVisible(), failShot);

  // (b) the clicked sidebar item is the one the app marks active.
  await check(`${label}: sidebar item is active`, async () => {
    await expect(sidebarLink(p.label)).toHaveAttribute('aria-current', 'page');
  }, failShot);

  // (c) the navigation produced no console error and no failed /api request this epoch.
  await check(`${label}: clean navigation (no console/HTTP errors)`, async () => {
    const errs = drainConsoleErrors();
    if (errs.length) throw new Error(`console error(s): ${errs.join(' | ')}`);
    const fails = navApiFailures();
    if (fails.length) throw new Error(`failed /api request(s): ${fails.join(', ')}`);
  }, failShot);

  await check(`${label}: screenshot`, async () => {
    const file = `${outDir}/console-${p.slug}.png`;
    await page.screenshot({ path: file, fullPage: true });
    console.log(`  shot ${file}`);
  }, failShot);
}

for (const session of sessions) {
  const label = `${session.app}/${session.profile}`;
  const failShot = `${outDir}/${session.app}-${session.profile}-FAIL.png`;
  // Attribute console errors to this session, not to an earlier passing one (L-07).
  consoleErrors.length = 0;
  let frame;
  const loaded = await check(`${label}: preview iframe loads`, async () => {
    frame = await openSession(session);
  }, failShot);
  if (loaded.status !== PASS) continue;

  if (session.check === 'hello') {
    await check(`${label}: text "Hello from Smush" visible`, async () => {
      await expect(frame.getByText('Hello from Smush')).toBeVisible();
    }, failShot);
  } else if (session.check === 'counter') {
    await check(`${label}: counter starts at 0`, async () => {
      await expect(frame.getByTestId('count')).toHaveText('0');
    }, failShot);
    await check(`${label}: click Increment -> 1`, async () => {
      await frame.getByRole('button', { name: 'Increment' }).click();
      await expect(frame.getByTestId('count')).toHaveText('1');
    }, failShot);
  } else if (session.check === 'idea-inbox') {
    await check(`${label}: button "Capture idea" visible`, async () => {
      await expect(frame.getByRole('button', { name: 'Capture idea' })).toBeVisible();
    }, failShot);
    // Guarded: needs the preview outbox simulation (preview-sim-outbox) to be landed.
    if (inboxCapture) {
      await check(`${label}: simulated dictation appears as an idea`, async () => {
        await simulate(session, { dictationText: 'buy oat milk' });
        await frame.getByRole('button', { name: 'Capture idea' }).click();
        await expect(frame.getByTestId('idea-0')).toContainText('buy oat milk');
      }, failShot);
    }
  } else {
    await check(`${label}: unknown check "${session.check}"`, async () => {
      throw new Error('unknown check');
    }, failShot);
  }

  await check(`${label}: screenshot`, async () => {
    const file = await shot(session);
    console.log(`  shot ${file}`);
  }, failShot);
}

await browser.close();
console.log(`\ne2e-preview.mjs: ${results.length - failed}/${results.length} checks passed`);
if (failed > 0) {
  console.error(`e2e-preview.mjs: ${failed} check(s) failed`);
  process.exit(1);
}
