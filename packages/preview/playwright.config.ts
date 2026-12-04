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
 *   2. SMUSH_E2E_FIXED_PORTS=1 → the legacy fixed pair 9641 / 9642 (opt-out,
 *      kept for a human debugging against a hand-started server);
 *   3. otherwise (the default) a kernel-assigned free pair, probed by spawning
 *      `node -e` with two net.createServer().listen(0) sockets bound at once;
 *      SMUSH_E2E_FREE_PORTS=1 forces that same path explicitly.
 *
 * The result is written back to SMUSH_E2E_PORT / SMUSH_E2E_HOST_PORT, because
 * Playwright evaluates this file once in the runner process and again in every
 * worker process; workers inherit the runner's environment, so pinning the
 * resolved pair keeps all of them on the ports the servers actually bound.
 *
 * Free ports are now the default: e2e/preview.spec.ts derives its origins from
 * the SMUSH_E2E_PREVIEW_ORIGIN / SMUSH_E2E_HOST_ORIGIN exported below (visible
 * to worker processes via process.env) and always passes `previewOrigin=` to
 * e2e/host.html, so nothing in the run depends on the 9641/9642 literals; they
 * survive only as the fixed-mode pair and as fallbacks of last resort.
 *
 * Probe-then-bind is racy by nature; --strictPort and reuseExistingServer: false
 * keep any collision loud instead of letting Playwright test someone else's server.
 * The preview command additionally passes --bypass-lock, because vite 8 holds one
 * project-wide preview lock per checkout and would otherwise refuse to start the
 * server of a second concurrent run even though that run binds a different port.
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
  // Both sockets are bound before either is closed: probing them one at a time
  // would let the kernel hand the same port back twice.
  const probe =
    "const net = process.getBuiltinModule('node:net');" +
    "const srvs = []; let ready = 0;" +
    "for (let i = 0; i < 2; i++) {" +
    "  const srv = net.createServer(); srvs.push(srv);" +
    "  srv.listen(0, '127.0.0.1', () => {" +
    "    if (++ready < 2) return;" +
    "    process.stdout.write(srvs.map((s) => s.address().port).join(','));" +
    "    for (const s of srvs) s.close();" +
    "  });" +
    "}";
  const out = execFileSync(process.execPath, ["-e", probe], { encoding: "utf8" }).trim();
  const ports: number[] = [];
  for (const raw of out.split(",")) {
    const port = Number(raw);
    if (Number.isInteger(port) && port >= 1 && port <= 65535) ports.push(port);
  }
  const [preview, host] = ports;
  if (preview === undefined || host === undefined || preview === host) {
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
} else if (process.env.SMUSH_E2E_FIXED_PORTS && !process.env.SMUSH_E2E_FREE_PORTS) {
  previewPort = 9641;
  hostPort = 9642;
} else {
  // Default: a free pair, so concurrent checkouts never fight over one port.
  [previewPort, hostPort] = freePortPair();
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
      // --bypass-lock: vite 8 keeps one project-wide preview lock, which would
      // make the second of two concurrent runs fail on startup even though the
      // ports differ. --strictPort still makes a real port collision fatal.
      command: `pnpm exec vite preview --host 127.0.0.1 --port ${previewPort} --strictPort --bypass-lock`,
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
