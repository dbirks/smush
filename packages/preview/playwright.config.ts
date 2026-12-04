import { execFileSync } from "node:child_process";
import { defineConfig } from "@playwright/test";

/**
 * E2E port selection (e2e-port-isolation) — see web/playwright.config.ts for the
 * same problem statement: a hard-coded port makes two concurrent checkouts fight
 * over it and the loser dies with ERR_CONNECTION_REFUSED / a --strictPort failure.
 *
 * Two ports are needed here: the static preview origin (vite preview) and the host
 * harness origin (e2e/host-server.mjs, which reads HOST_PORT).
 *
 * Precedence, resolved synchronously at config load:
 *   1. SMUSH_E2E_PORT (static origin) and, optionally, SMUSH_E2E_HOST_PORT
 *      (host origin; defaults to SMUSH_E2E_PORT + 1);
 *   2. SMUSH_E2E_FREE_PORTS=1 → a kernel-assigned free pair, probed with
 *      `node -e` + net.createServer().listen(0);
 *   3. otherwise the legacy fixed pair 9641 / 9642.
 *
 * The result is written back to SMUSH_E2E_PORT / SMUSH_E2E_HOST_PORT, because
 * Playwright evaluates this file once in the runner process and again in every
 * worker process; workers inherit the runner's environment, so pinning the
 * resolved pair keeps all of them on the ports the servers actually bound.
 *
 * Mode 3 is still the default *for this package only* because the harness reads
 * its origins from literals we do not own here: e2e/preview.spec.ts:8 and :319 and
 * the `previewOrigin` fallback in e2e/host.html:30. A dynamic port without those
 * switched to the origins this config exports (SMUSH_E2E_PREVIEW_ORIGIN /
 * SMUSH_E2E_HOST_ORIGIN, visible to worker processes via process.env) just moves
 * the server out from under the spec. Flip the default to mode 2 once they do.
 *
 * Probe-then-bind is racy by nature; --strictPort and reuseExistingServer: false
 * keep any collision loud instead of letting Playwright test someone else's server.
 */
function parsePort(raw: string | undefined, name: string): number | undefined {
  const value = raw?.trim();
  if (!value) return undefined;
  const port = Number(value);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error(`${name} must be an integer port number, got ${JSON.stringify(raw)}`);
  }
  return port;
}

/** Synchronously ask the kernel for two free 127.0.0.1 ports. */
function freePortPair(): [number, number] {
  const probe =
    "const net = process.getBuiltinModule('node:net');" +
    "const ports = []; let taken = 0;" +
    "function next() {" +
    "  const srv = net.createServer();" +
    "  srv.listen(0, '127.0.0.1', () => {" +
    "    ports.push(srv.address().port); srv.close();" +
    "    if (++taken < 2) next(); else process.stdout.write(ports.join(','));" +
    "  });" +
    "} next();";
  const out = execFileSync(process.execPath, ["-e", probe], { encoding: "utf8" }).trim();
  const ports: number[] = [];
  for (const raw of out.split(",")) {
    const port = Number(raw);
    if (Number.isInteger(port) && port >= 1 && port <= 65535) ports.push(port);
  }
  const [preview, host] = ports;
  if (preview === undefined || host === undefined) {
    throw new Error(`free-port probe returned ${JSON.stringify(out)}`);
  }
  return [preview, host];
}

const envHostPort = parsePort(process.env.SMUSH_E2E_HOST_PORT, "SMUSH_E2E_HOST_PORT");
const envPort = parsePort(process.env.SMUSH_E2E_PORT, "SMUSH_E2E_PORT");

let previewPort: number;
let hostPort: number;
if (envPort !== undefined) {
  previewPort = envPort;
  hostPort = envHostPort ?? envPort + 1;
} else if (envHostPort !== undefined) {
  hostPort = envHostPort;
  previewPort = hostPort - 1;
} else if (process.env.SMUSH_E2E_FREE_PORTS) {
  [previewPort, hostPort] = freePortPair();
} else {
  previewPort = 9641;
  hostPort = 9642;
}

// Pin the resolved pair (worker re-evaluations must agree) and let the spec and
// the host harness derive their origins from the ports actually bound.
process.env.SMUSH_E2E_PORT = String(previewPort);
process.env.SMUSH_E2E_HOST_PORT = String(hostPort);
process.env.SMUSH_E2E_PREVIEW_ORIGIN = `http://127.0.0.1:${previewPort}`;
process.env.SMUSH_E2E_HOST_ORIGIN = `http://127.0.0.1:${hostPort}`;

export default defineConfig({
  testDir: "./e2e",
  timeout: 30_000,
  use: {
    browserName: "chromium",
    headless: true,
    baseURL: `http://127.0.0.1:${hostPort}`,
  },
  webServer: [
    {
      command: `pnpm exec vite preview --host 127.0.0.1 --port ${previewPort} --strictPort`,
      url: `http://127.0.0.1:${previewPort}/index.html`,
      reuseExistingServer: false,
    },
    {
      command: "node e2e/host-server.mjs",
      env: { HOST_PORT: String(hostPort) },
      url: `http://127.0.0.1:${hostPort}/host.html`,
      reuseExistingServer: false,
    },
  ],
});
