import { createServer } from "node:http";
import { describe, it, expect, vi } from "vitest";
import { createClient } from "../src/index.js";
describe("control client", () => {
  it("sends each route, JSON body, escaped IDs, and bearer authorization without logging", async () => {
    const seen: { method?: string; url?: string; auth?: string; body: string }[] = [];
    const server = createServer(async (req, res) => { let body = ""; for await (const chunk of req) body += String(chunk); seen.push({ method: req.method, url: req.url, auth: req.headers.authorization, body }); res.setHeader("content-type", "application/json"); res.end(JSON.stringify({ items: [], nextCursor: null })); });
    await new Promise<void>(resolve => server.listen(0, "127.0.0.1", resolve));
    const log = vi.spyOn(console, "log"); const error = vi.spyOn(console, "error");
    try {
      const address = server.address(); if (!address || typeof address === "string") throw new Error("address");
      const c = createClient({ server: `http://127.0.0.1:${address.port}/`, token: "fake-token" }); const b = { name: "sample" };
      await c.listApps(); await c.createApp(b); await c.listGenerations("a/b"); await c.listDeployments("a/b"); await c.createDeployment("a/b", b); await c.listDevices(); await c.revokeDevice("a/b"); await c.approvePhrase(b); await c.listJobs("a/b"); await c.createJob("a/b", b); await c.getJob("a/b"); await c.cancelJob("a/b"); await c.inspectPermissions("a/b"); await c.listCapabilities(); await c.getCapability("a/b"); await c.createPreviewSession(b); await c.getPreviewSession("a/b"); await c.closePreviewSession("a/b"); await c.previewCommand("a/b", b);
      expect(seen.map(x => `${x.method} ${x.url}`)).toEqual(["GET /api/v1/apps", "POST /api/v1/apps", "GET /api/v1/apps/a%2Fb/generations", "GET /api/v1/apps/a%2Fb/deployments", "POST /api/v1/apps/a%2Fb/deployments", "GET /api/v1/devices", "POST /api/v1/devices/a%2Fb/revoke", "POST /api/v1/enrollments/approve-phrase", "GET /api/v1/apps/a%2Fb/jobs", "POST /api/v1/apps/a%2Fb/jobs", "GET /api/v1/jobs/a%2Fb", "POST /api/v1/jobs/a%2Fb/cancel", "GET /api/v1/apps/a%2Fb/permissions", "GET /api/v1/sdk/capabilities", "GET /api/v1/sdk/capabilities/a%2Fb", "POST /api/v1/preview/sessions", "GET /api/v1/preview/sessions/a%2Fb", "POST /api/v1/preview/sessions/a%2Fb/close", "POST /api/v1/preview/sessions/a%2Fb/commands"]);
      expect(seen.every(x => x.auth === "Bearer fake-token")).toBe(true); expect(seen[1]?.body).toBe(JSON.stringify(b)); expect(log).not.toHaveBeenCalled(); expect(error).not.toHaveBeenCalled();
    } finally { log.mockRestore(); error.mockRestore(); await new Promise<void>((resolve, reject) => server.close(err => err ? reject(err) : resolve())); }
  });
  it("maps problem responses and falls back to the request ID header", async () => {
    const server = createServer((req, res) => { if (req.url?.endsWith("one")) { res.writeHead(403); res.end(JSON.stringify({ error: { code: "FORBIDDEN", message: "no" }, requestId: "r1" })); } else { res.writeHead(500, { "x-request-id": "r2" }); res.end("bad JSON"); } });
    await new Promise<void>(resolve => server.listen(0, "127.0.0.1", resolve));
    try { const a = server.address(); if (!a || typeof a === "string") throw new Error("address"); const c = createClient({ server: `http://127.0.0.1:${a.port}`, token: "fake-token" }); await expect(c.getJob("one")).rejects.toMatchObject({ status: 403, code: "FORBIDDEN", message: "no", requestId: "r1" }); await expect(c.getJob("two")).rejects.toMatchObject({ status: 500, code: "INTERNAL", requestId: "r2" }); } finally { await new Promise<void>((resolve, reject) => server.close(err => err ? reject(err) : resolve())); }
  });
});
