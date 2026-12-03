import { createRequire } from 'node:module';
const { chromium } = createRequire(new URL('../web/package.json', import.meta.url))('@playwright/test');
import { writeFile, unlink } from 'node:fs/promises';

const [origin, id, pidFile] = process.argv.slice(2);
if (!origin || !id || !pidFile) throw new Error('usage: preview-driver.mjs <origin> <session> <pid-file> (driver token on stdin)');
// The one-time driver token arrives on stdin (M8-002): command arguments are world
// readable, so an argument would let a local user race the redemption. The parent
// writes the token and closes its end before the browser starts, so this read ends
// at EOF instead of staying open.
const chunks = [];
for await (const chunk of process.stdin) chunks.push(chunk);
const token = Buffer.concat(chunks).toString('utf8').trim();
if (!token) throw new Error('driver token missing on stdin');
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
