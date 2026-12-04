import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { expect, test, type Page } from "@playwright/test";
import * as esbuild from "esbuild";

// Ports are resolved by playwright.config.ts and pinned into process.env before
// workers run; the literals are only the SMUSH_E2E_FIXED_PORTS=1 legacy pair.
const PREVIEW_ORIGIN = process.env.SMUSH_E2E_PREVIEW_ORIGIN ?? "http://127.0.0.1:9641";

const RAW_COUNTER_BUNDLE = fs.readFileSync(
  path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../protocol/fixtures/bundles/counter/bundle.js"),
  "utf8",
);

const SDK_COUNTER_BUNDLE = fs.readFileSync(
  path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../protocol/fixtures/bundles/sdk-counter/bundle.js"),
  "utf8",
);

const OFFLINE_BACKEND_BUNDLE = `
(function () {
  var statusText = "Idle";
  var reqSeq = 1;
  function render(rev) {
    __smushHost.post(JSON.stringify({
      type: "ui.commit",
      protocol: 1,
      instanceId: "offline-test-1",
      revision: rev,
      root: {
        id: "scr",
        type: "Screen",
        props: { title: "Backend Test" },
        children: [
          { id: "status", type: "Text", props: { text: statusText, testId: "backend-status" }, children: [] },
          { id: "call-btn", type: "Button", props: { label: "Fetch", role: "primary", onPress: "h1", testId: "call-backend" }, children: [] }
        ]
      }
    }));
  }
  globalThis.__smushGuest = {
    receive: function (raw) {
      var msg = JSON.parse(raw);
      if (msg.type === "ui.event" && msg.handlerId === "h1") {
        var rid = "r" + (reqSeq++);
        __smushHost.post(JSON.stringify({
          type: "bridge.request",
          v: 1,
          requestId: rid,
          method: "backend.request",
          methodVersion: 1,
          args: { method: "GET", path: "/v1/ping" }
        }));
      } else if (msg.type === "bridge.response") {
        var resp = msg.response || msg;
        statusText = resp.ok ? "OK:" + JSON.stringify(resp.result.body) : "ERR:" + resp.error.code;
        render(reqSeq);
      }
    }
  };
  render(0);
})();
`;

async function openHarness(page: Page) {
  await page.goto(`/?previewOrigin=${encodeURIComponent(PREVIEW_ORIGIN)}`);
  await page.waitForFunction(() => Boolean((window as unknown as { __previewState?: { ready: boolean } }).__previewState?.ready));
}

async function loadBundle(
  page: Page,
  bundle: string,
  profile: "watch" | "iphone" | "android",
  fixtures?: Record<string, unknown>,
  manifest?: Record<string, unknown>,
) {
  await page.evaluate(
    ({ bundle: b, profile: p, fixtures: f, manifest: m }) => {
      const w = window as unknown as {
        __preview: { load: (opts: unknown) => void };
        __previewState: { trees: unknown[]; fatals: string[] };
      };
      w.__previewState.trees = [];
      w.__previewState.fatals = [];
      w.__preview.load({ bundle: b, profile: p, fixtures: f, manifest: m });
    },
    { bundle, profile, fixtures, manifest },
  );
}

test.describe("@smush/preview cross-origin sandboxed iframe e2e", () => {
  test("renders raw §6.1 counter bundle and increments on button click", async ({ page }) => {
    await openHarness(page);
    await loadBundle(page, RAW_COUNTER_BUNDLE, "watch");
    await page.waitForFunction(() => (window as unknown as { __previewState: { trees: unknown[] } }).__previewState.trees.length > 0);

    const frame = page.frameLocator("#preview-frame");
    await expect(frame.locator("#smush-preview-root")).toHaveAttribute("data-smush-vm-mode", "worker");
    await expect(frame.locator(".smush-preview-banner")).toHaveText("APPROX · NOT A SIMULATOR");
    await expect(frame.locator(".smush-preview-banner")).toHaveAttribute("aria-label", "approximate preview — not a simulator");
    await expect(frame.getByTestId("count-value")).toHaveText("0");

    await frame.getByTestId("increment").click();
    await expect(frame.getByTestId("count-value")).toHaveText("1");

    await frame.getByTestId("increment").click();
    await expect(frame.getByTestId("count-value")).toHaveText("2");
  });

  test("boots the SDK-built counter and handles a tap", async ({ page }) => {
    await openHarness(page);
    await loadBundle(page, SDK_COUNTER_BUNDLE, "watch", undefined, { grants: ["storage.local"] });
    const frame = page.frameLocator("#preview-frame");
    await expect(frame.getByTestId("count")).toHaveText("0");
    await frame.getByTestId("increment").click();
    await expect(frame.getByTestId("count")).toHaveText("1");
  });

  test("terminates infinite-loop bundle with fatal message and keeps preview responsive", async ({ page }) => {
    await openHarness(page);
    await loadBundle(page, "while (true) {}", "watch");

    await page.waitForFunction(
      () => (window as unknown as { __previewState: { fatals: string[] } }).__previewState.fatals.length > 0,
    );
    const fatals = await page.evaluate(
      () => (window as unknown as { __previewState: { fatals: string[] } }).__previewState.fatals,
    );
    expect(fatals[0]).toContain("Script exceeded time slice");

    const frame = page.frameLocator("#preview-frame");
    await expect(frame.locator(".smush-diagnostic-panel")).toContainText("Script exceeded time slice");

    // Host and preview frame recover immediately when a valid bundle is loaded afterward
    await loadBundle(page, RAW_COUNTER_BUNDLE, "watch");
    await expect(frame.getByTestId("count-value")).toHaveText("0");
    await frame.getByTestId("increment").click();
    await expect(frame.getByTestId("count-value")).toHaveText("1");
  });

  test("supports debug snapshot, tap, stale-ref rejection, inspect, logs, screenshot, and eval", async ({ page }) => {
    await openHarness(page);
    await loadBundle(page, RAW_COUNTER_BUNDLE, "iphone");
    await page.waitForFunction(() => (window as unknown as { __previewState: { trees: unknown[] } }).__previewState.trees.length > 0);

    const result = await page.evaluate(async () => {
      const w = window as unknown as {
        __preview: { sendDebug: (cmd: string, args?: Record<string, unknown>) => Promise<unknown> };
      };
      const snap1 = (await w.__preview.sendDebug("snapshot")) as {
        revision: number;
        elements: Array<{ ref: string; testId?: string; role: string }>;
      };
      const btnRef = snap1.elements.find((e) => e.testId === "increment")!.ref;
      const tapRes = await w.__preview.sendDebug("tap", { ref: btnRef });
      // Wait for revision 1 to commit
      await new Promise((r) => setTimeout(r, 150));
      const snap2 = (await w.__preview.sendDebug("snapshot")) as {
        revision: number;
        elements: Array<{ ref: string; testId?: string; label: string }>;
      };
      let staleErr: { code?: string; message?: string } | null = null;
      try {
        await w.__preview.sendDebug("tap", { ref: btnRef });
      } catch (err) {
        const e = err as { code?: string; message?: string };
        staleErr = { code: e.code, message: e.message };
      }
      const screenshotRes = await w.__preview.sendDebug("screenshot");
      const evalRes = await w.__preview.sendDebug("eval", { code: "6 * 7" });
      return { snap1, tapRes, snap2, staleErr, screenshotRes, evalRes };
    });

    expect(result.snap1.revision).toBe(0);
    expect(result.tapRes).toMatchObject({ tapped: true });
    expect(result.snap2.revision).toBe(1);
    expect(result.snap2.elements.find((e) => e.testId === "count-value")?.label).toBe("1");
    expect(result.staleErr).toEqual({ code: "STALE_REVISION", message: "ref is stale; take a new snapshot" });
    expect(result.screenshotRes).toMatchObject({ unavailable: true });
    expect(result.evalRes).toBe(42);
  });

  test("default-deny blocks ungranted backend.request, offline sim returns OFFLINE, and granted online returns canned fixture", async ({ page }) => {
    await openHarness(page);
    await loadBundle(page, OFFLINE_BACKEND_BUNDLE, "iphone", {
      backend: { "GET /v1/ping": { status: 200, headers: {}, body: { pong: true } } },
    });
    const frame = page.frameLocator("#preview-frame");
    await expect(frame.getByTestId("backend-status")).toHaveText("Idle");
    await frame.getByTestId("call-backend").click();
    await expect(frame.getByTestId("backend-status")).toHaveText("ERR:DENIED");

    await loadBundle(
      page,
      OFFLINE_BACKEND_BUNDLE,
      "iphone",
      {
        backend: { "GET /v1/ping": { status: 200, headers: {}, body: { pong: true } } },
      },
      { grants: ["backend"] },
    );
    await expect(frame.getByTestId("backend-status")).toHaveText("Idle");

    await page.evaluate(() => {
      (window as unknown as { __preview: { simulate: (s: unknown) => void } }).__preview.simulate({ offline: true });
    });
    await frame.getByTestId("call-backend").click();
    await expect(frame.getByTestId("backend-status")).toHaveText("ERR:OFFLINE");

    await page.evaluate(() => {
      (window as unknown as { __preview: { simulate: (s: unknown) => void } }).__preview.simulate({ offline: false });
    });
    await frame.getByTestId("call-backend").click();
    await expect(frame.getByTestId("backend-status")).toHaveText('OK:{"pong":true}');
  });

  test("bundles TypeScript counter with esbuild + __smushApp wrapper and counts", async ({ page }) => {
    const repoRoot = path.resolve(process.cwd(), "../..");
    const tmpDir = path.join(repoRoot, ".work-preview/e2e-bundle");
    fs.mkdirSync(tmpDir, { recursive: true });
    const appPath = path.join(tmpDir, "counter.ts");
    const entryPath = path.join(tmpDir, "entry.ts");

    fs.writeFileSync(
      appPath,
      `declare const __smushHost: { post(json: string): void; now(): number };
declare const __smushGuest: { receive(json: string): void };

export interface UiEventMsg {
  type: string;
  handlerId?: string;
}

export default function main(): void {
  let count = 0;
  function commit(): void {
    __smushHost.post(JSON.stringify({
      type: "ui.commit",
      tree: {
        protocol: 1,
        instanceId: "ts-counter-1",
        revision: count,
        root: {
          id: "scr",
          type: "Screen",
          props: { title: "TS Counter" },
          children: [
            { id: "lbl", type: "Text", props: { text: String(count), testId: "ts-count" }, children: [] },
            { id: "btn", type: "Button", props: { label: "Add", role: "primary", onPress: "h1", testId: "increment" }, children: [] }
          ]
        }
      }
    }));
  }
  (globalThis as Record<string, unknown>).__smushGuest = {
    receive(raw: string): void {
      const msg = JSON.parse(raw) as UiEventMsg;
      if (msg.type === "ui.event" && msg.handlerId === "h1") {
        count += 1;
        commit();
      }
    }
  };
  commit();
}
`,
    );

    // Matches docs/ARCHITECTURE.md §8 __smushApp wrapper + start bootstrap
    fs.writeFileSync(
      entryPath,
      `import * as m from "./counter.ts";
(globalThis as Record<string, unknown>).__smushApp = { kind: "script", default: m.default };
(m.default as () => void)();
`,
    );

    const built = await esbuild.build({
      entryPoints: [entryPath],
      bundle: true,
      format: "iife",
      platform: "neutral",
      target: "es2020",
      mainFields: ["module", "main"],
      conditions: ["smush", "import"],
      write: false,
      legalComments: "none",
      charset: "utf8",
    });

    const bundleCode = built.outputFiles[0]!.text;
    await openHarness(page);
    await loadBundle(page, bundleCode, "watch");

    const frame = page.frameLocator("#preview-frame");
    await expect(frame.getByTestId("ts-count")).toHaveText("0");
    await frame.getByTestId("increment").click();
    await expect(frame.getByTestId("ts-count")).toHaveText("1");
  });

  test("captures full-viewport screenshots for watch, iphone, and android profiles", async ({ page }) => {
    const shotsDir = path.resolve(process.cwd(), "../../.work-preview/screenshots");
    fs.mkdirSync(shotsDir, { recursive: true });
    await page.setViewportSize({ width: 1280, height: 1020 });
    await openHarness(page);

    for (const profile of ["watch", "iphone", "android"] as const) {
      await loadBundle(page, RAW_COUNTER_BUNDLE, profile);
      const frame = page.frameLocator("#preview-frame");
      await expect(frame.getByTestId("count-value")).toHaveText("0");
      await frame.getByTestId("increment").click();
      await expect(frame.getByTestId("count-value")).toHaveText("1");
      await page.screenshot({ path: path.join(shotsDir, `profile-${profile}.png`), fullPage: true });
    }
  });

  test("hostile page on third origin is ignored (no tree, no eval) while legitimate console works under strict CSP", async ({ page }) => {
    const distRoot = path.resolve(process.cwd(), "dist");
    const legitimateOrigin = process.env.SMUSH_E2E_HOST_ORIGIN ?? "http://127.0.0.1:9642";
    const cspMime: Record<string, string> = {
      ".html": "text/html; charset=utf-8",
      ".js": "text/javascript; charset=utf-8",
      ".css": "text/css; charset=utf-8",
      ".wasm": "application/wasm",
      ".json": "application/json; charset=utf-8",
    };

    // Preview server enforcing the exact production CSP from internal/web/embed.go
    const cspPreviewSrv = http.createServer((req, res) => {
      const urlPath = (req.url ?? "/").split("?")[0] ?? "/";
      const rel = urlPath === "/" ? "index.html" : urlPath.replace(/^\/+/, "");
      const filePath = path.resolve(distRoot, rel);
      if (!filePath.startsWith(distRoot) || !fs.existsSync(filePath) || fs.statSync(filePath).isDirectory()) {
        res.writeHead(404);
        res.end("Not found");
        return;
      }
      const ext = path.extname(filePath);
      res.writeHead(200, {
        "Content-Type": cspMime[ext] ?? "application/octet-stream",
        "Access-Control-Allow-Origin": "*",
        "X-Content-Type-Options": "nosniff",
        "Referrer-Policy": "no-referrer",
        "Content-Security-Policy":
          `default-src 'none'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors ${legitimateOrigin}`,
      });
      fs.createReadStream(filePath).pipe(res);
    });

    const hostileSrv = http.createServer((_req, res) => {
      res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
      res.end(`<!doctype html><html><body>
        <iframe id="evil-no-parent" sandbox="allow-scripts" src="${PREVIEW_ORIGIN}/index.html"></iframe>
        <iframe id="evil-spoof-parent" sandbox="allow-scripts" src="${PREVIEW_ORIGIN}/index.html#parent=${encodeURIComponent(legitimateOrigin)}"></iframe>
        <iframe id="evil-csp-blocked" sandbox="allow-scripts"></iframe>
        <script>
          window.__evilMessages = [];
          window.addEventListener("message", (ev) => {
            window.__evilMessages.push({ origin: ev.origin, data: ev.data });
          });
          window.__attack = (cspPreviewOrigin, bundle) => {
            document.getElementById("evil-csp-blocked").src = cspPreviewOrigin + "/index.html#parent=" + encodeURIComponent(window.location.origin);
            for (const id of ["evil-no-parent", "evil-spoof-parent", "evil-csp-blocked"]) {
              const win = document.getElementById(id).contentWindow;
              if (!win) continue;
              win.postMessage({ t: "load", profile: "watch", bundle }, "*");
              win.postMessage({ t: "debug", id: "evil-dbg-" + id, command: "eval", args: { code: "6 * 7" } }, "*");
            }
          };
        </script>
      </body></html>`);
    });

    await new Promise<void>((r) => cspPreviewSrv.listen(0, "127.0.0.1", r));
    await new Promise<void>((r) => hostileSrv.listen(0, "127.0.0.1", r));
    const cspPreviewPort = (cspPreviewSrv.address() as { port: number }).port;
    const hostilePort = (hostileSrv.address() as { port: number }).port;
    const cspPreviewOrigin = `http://127.0.0.1:${cspPreviewPort}`;
    const hostileOrigin = `http://127.0.0.1:${hostilePort}`;

    try {
      // 1. Hostile third-origin page frames preview and posts load/debug -> ignored (no tree, no eval result)
      await page.goto(hostileOrigin);
      await page.waitForTimeout(300);
      await page.evaluate(
        ({ origin, bundle }) => {
          (window as unknown as { __attack: (o: string, b: string) => void }).__attack(origin, bundle);
        },
        { origin: cspPreviewOrigin, bundle: RAW_COUNTER_BUNDLE },
      );
      await page.waitForTimeout(400);

      const evilMsgs = await page.evaluate(
        () => (window as unknown as { __evilMessages: unknown[] }).__evilMessages,
      );
      expect(evilMsgs).toEqual([]);
      for (const frameId of ["#evil-no-parent", "#evil-spoof-parent"]) {
        await expect(page.frameLocator(frameId).locator(".smush-node-Screen")).toHaveCount(0);
      }

      // 2. Legitimate console origin works against the strict-CSP preview origin (worker mode + eval)
      const cspErrors: string[] = [];
      page.on("console", (m) => {
        if (m.type() === "error") cspErrors.push(m.text());
      });
      await page.goto(`/?previewOrigin=${encodeURIComponent(cspPreviewOrigin)}`);
      await page.waitForFunction(() => Boolean((window as unknown as { __previewState?: { ready: boolean } }).__previewState?.ready));
      await loadBundle(page, RAW_COUNTER_BUNDLE, "watch");
      await page.waitForFunction(() => (window as unknown as { __previewState: { trees: unknown[] } }).__previewState.trees.length > 0);

      const legitFrame = page.frameLocator("#preview-frame");
      await expect(legitFrame.locator("#smush-preview-root")).toHaveAttribute("data-smush-vm-mode", "worker");
      await expect(legitFrame.getByTestId("count-value")).toHaveText("0");
      const evalRes = await page.evaluate(async () => {
        const w = window as unknown as {
          __preview: { sendDebug: (cmd: string, args?: Record<string, unknown>) => Promise<unknown> };
        };
        return w.__preview.sendDebug("eval", { code: "6 * 7" });
      });
      expect(evalRes).toBe(42);
      expect(cspErrors).toEqual([]);
    } finally {
      cspPreviewSrv.close();
      hostileSrv.close();
    }
  });
});

test.describe("W-02 labelling badge chrome", () => {
  const FULL_LABEL = "approximate preview — not a simulator";

  async function loadProfile(page: Page, profile: "watch" | "iphone" | "android") {
    await page.setViewportSize({ width: 1280, height: 1020 });
    await openHarness(page);
    await loadBundle(page, RAW_COUNTER_BUNDLE, profile);
    await page.waitForFunction(
      () => (window as unknown as { __previewState: { trees: unknown[] } }).__previewState.trees.length > 0,
    );
    return page.frameLocator("#preview-frame");
  }

  test("watch: single-line badge, <=16px of chrome, content keeps the rest of 224px", async ({ page }) => {
    const frame = await loadProfile(page, "watch");
    const banner = frame.locator(".smush-preview-banner");

    await expect(banner).toHaveText("APPROX · NOT A SIMULATOR");
    await expect(banner).toHaveAttribute("aria-label", FULL_LABEL);
    await expect(banner).toBeVisible();
    await expect(frame.getByRole("note", { name: FULL_LABEL })).toHaveCount(1);

    const bannerBox = (await banner.boundingBox())!;
    const screenBox = (await frame.locator(".smush-device-screen").boundingBox())!;
    const viewportBox = (await frame.locator(".smush-screen-viewport").boundingBox())!;

    // box-sizing is border-box, so height includes padding/border: no wrapping.
    expect(bannerBox.height).toBeLessThanOrEqual(14);
    const chrome = bannerBox.y + bannerBox.height - screenBox.y;
    expect(chrome).toBeLessThanOrEqual(16);
    // Pinned top-centre.
    expect(Math.abs(bannerBox.x + bannerBox.width / 2 - (screenBox.x + screenBox.width / 2))).toBeLessThanOrEqual(1);
    // Content area gets the remaining screen height.
    expect(Math.round(viewportBox.height)).toBeGreaterThanOrEqual(224 - 16);
    expect(Math.round(viewportBox.y + viewportBox.height - (screenBox.y + screenBox.height))).toBeLessThanOrEqual(1);
  });

  for (const profile of ["iphone", "android"] as const) {
    test(`${profile}: keeps the full badge text`, async ({ page }) => {
      const frame = await loadProfile(page, profile);
      const banner = frame.locator(".smush-preview-banner");
      await expect(banner).toHaveText(FULL_LABEL);
      await expect(banner).toHaveAttribute("aria-label", FULL_LABEL);
      await expect(frame.locator(".smush-device-screen .smush-preview-banner")).toHaveCount(0);
      expect(await frame.locator(".smush-preview-banner").count()).toBe(1);
    });
  }
});
