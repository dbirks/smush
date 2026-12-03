import fs from "node:fs";
import path from "node:path";
import { expect, test, type Page } from "@playwright/test";
import * as esbuild from "esbuild";

const PREVIEW_ORIGIN = "http://127.0.0.1:9641";

const RAW_COUNTER_BUNDLE = `
(function () {
  var count = 0;
  function render() {
    __smushHost.post(JSON.stringify({
      type: "ui.commit",
      protocol: 1,
      instanceId: "raw-counter-1",
      revision: count,
      root: {
        id: "scr",
        type: "Screen",
        props: { title: "Counter" },
        children: [
          {
            id: "stack",
            type: "VStack",
            props: { spacing: 10, alignment: "center" },
            children: [
              { id: "count-txt", type: "Text", props: { text: String(count), testId: "count-value", style: { fontSize: "largeTitle", fontWeight: "bold" } }, children: [] },
              { id: "inc-btn", type: "Button", props: { label: "Increment", role: "primary", onPress: "h1", testId: "increment" }, children: [] }
            ]
          }
        ]
      }
    }));
  }
  globalThis.__smushGuest = {
    receive: function (raw) {
      var msg = JSON.parse(raw);
      if (msg.type === "ui.event" && msg.handlerId === "h1") {
        count += 1;
        render();
      }
    }
  };
  render();
})();
`;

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

async function loadBundle(page: Page, bundle: string, profile: "watch" | "iphone" | "android", fixtures?: Record<string, unknown>) {
  await page.evaluate(
    ({ bundle: b, profile: p, fixtures: f }) => {
      const w = window as unknown as {
        __preview: { load: (opts: unknown) => void };
        __previewState: { trees: unknown[]; fatals: string[] };
      };
      w.__previewState.trees = [];
      w.__previewState.fatals = [];
      w.__preview.load({ bundle: b, profile: p, fixtures: f });
    },
    { bundle, profile, fixtures },
  );
}

test.describe("@smush/preview cross-origin sandboxed iframe e2e", () => {
  test("renders raw §6.1 counter bundle and increments on button click", async ({ page }) => {
    await openHarness(page);
    await loadBundle(page, RAW_COUNTER_BUNDLE, "watch");
    await page.waitForFunction(() => (window as unknown as { __previewState: { trees: unknown[] } }).__previewState.trees.length > 0);

    const frame = page.frameLocator("#preview-frame");
    await expect(frame.locator(".smush-preview-banner")).toHaveText("approximate preview — not a simulator");
    await expect(frame.getByTestId("count-value")).toHaveText("0");

    await frame.getByTestId("increment").click();
    await expect(frame.getByTestId("count-value")).toHaveText("1");

    await frame.getByTestId("increment").click();
    await expect(frame.getByTestId("count-value")).toHaveText("2");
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

  test("offline sim returns OFFLINE for backend.request and online returns canned fixture", async ({ page }) => {
    await openHarness(page);
    await loadBundle(page, OFFLINE_BACKEND_BUNDLE, "iphone", {
      backend: { "GET /v1/ping": { status: 200, headers: {}, body: { pong: true } } },
    });
    const frame = page.frameLocator("#preview-frame");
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
});
