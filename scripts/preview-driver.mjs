import { createRequire } from 'node:module';
const { chromium } = createRequire(new URL('../web/package.json', import.meta.url))('@playwright/test');
import { writeFile, unlink } from 'node:fs/promises';

const [origin, id, token, pidFile] = process.argv.slice(2);
if (!origin || !id || !token || !pidFile) throw new Error('usage: preview-driver.mjs <origin> <session> <token> <pid-file>');
const browser = await chromium.launch({ headless: true });
const context = await browser.newContext();
const page = await context.newPage();
let stopping = false;
process.on('SIGTERM', () => { stopping = true; void browser.close(); });
try {
  const redeem = await context.request.post(`${origin}/api/v1/preview/driver/redeem`, { data: { token } });
  if (!redeem.ok()) throw new Error(`driver redemption failed: ${redeem.status()}`);
  const { csrfToken, consoleUrl } = await redeem.json();
  await page.goto(consoleUrl);
  await writeFile(pidFile, `${process.pid}\n`, { mode: 0o600 });
  const base = `${origin}/api/v1/preview/sessions/${encodeURIComponent(id)}`;
  while (!stopping) {
    const next = await context.request.get(`${base}/driver-next?wait=25`);
    if (next.status() === 404) break;
    if (next.status() === 204) continue;
    if (!next.ok()) throw new Error(`driver poll failed: ${next.status()}`);
    const command = await next.json();
    let result;
    try {
      result = { commandId: command.id, ok: true, result: { png: (await page.screenshot({ fullPage: false })).toString('base64') } };
    } catch (error) {
      result = { commandId: command.id, ok: false, error: { code: 'UNAVAILABLE', message: String(error), retryable: true } };
    }
    const response = await context.request.post(`${base}/results`, { headers: { 'X-CSRF-Token': csrfToken }, data: result });
    if (!response.ok()) throw new Error(`driver result failed: ${response.status()}`);
  }
} finally {
  await browser.close();
  await unlink(pidFile).catch(() => {});
}
