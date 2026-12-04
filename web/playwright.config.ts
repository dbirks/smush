import { execFileSync } from 'node:child_process';
import { defineConfig } from '@playwright/test';

/**
 * E2E port selection (e2e-port-isolation).
 *
 * A hard-coded port collides whenever two checkouts run `make verify` at the
 * same time: the loser gets a `--strictPort` startup failure or
 * ERR_CONNECTION_REFUSED / ERR_CONNECTION_RESET. So the port is resolved once,
 * synchronously, at config load:
 *
 *   1. `process.env.SMUSH_E2E_PORT` when set (lets CI pin an explicit port);
 *   2. otherwise a kernel-assigned free 127.0.0.1 port, probed by spawning
 *      `node -e` with net.createServer().listen(0).
 *
 * The probe has to be synchronous because Playwright requires a static number in
 * `webServer.port` / `use.baseURL` (no async config resolution). Playwright then
 * evaluates this file once in the runner process and again in every worker
 * process, so the resolved port is written back to SMUSH_E2E_PORT: workers
 * inherit the runner's environment, so they all land on the same port (and a
 * CI-pinned port takes exactly the same path).
 *
 * Probe-then-bind leaves a small race window; `--strictPort` plus
 * `reuseExistingServer: false` keep it loud instead of silently testing
 * somebody else's server.
 */
function resolvePort(): number {
  const raw = process.env.SMUSH_E2E_PORT?.trim();
  if (raw) {
    const port = Number(raw);
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      throw new Error(`SMUSH_E2E_PORT must be an integer port number, got ${JSON.stringify(raw)}`);
    }
    return port;
  }
  const probe =
    'const net = process.getBuiltinModule("node:net");' +
    'const srv = net.createServer();' +
    'srv.listen(0, "127.0.0.1", () => { process.stdout.write(String(srv.address().port)); srv.close(); });';
  const out = execFileSync(process.execPath, ['-e', probe], { encoding: 'utf8' }).trim();
  const port = Number(out);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error(`free-port probe returned ${JSON.stringify(out)}`);
  }
  return port;
}

const port = resolvePort();
process.env.SMUSH_E2E_PORT = String(port); // pin it for the worker re-evaluations

export default defineConfig({
  testDir: './e2e',
  use: {
    baseURL: `http://127.0.0.1:${port}`,
    browserName: 'chromium',
    screenshot: 'on',
  },
  webServer: {
    command: `pnpm build && pnpm vite preview --host 127.0.0.1 --port ${port} --strictPort`,
    port,
    reuseExistingServer: false,
  },
});
