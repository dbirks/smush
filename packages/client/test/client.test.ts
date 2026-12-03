import { createServer } from "node:http";
import { describe, it, expect } from "vitest";
import { createClient, SmushApiError } from "../src/index.js";
describe("control client", () => { it("sends bearer auth and maps errors", async () => {
  const server = createServer((req, res) => { if (req.url === "/api/v1/devices") { res.setHeader("content-type", "application/json"); res.end(JSON.stringify({ items: [{ auth: req.headers.authorization }], nextCursor: null })); } else { res.writeHead(403, { "content-type": "application/json" }); res.end(JSON.stringify({ error: { code: "FORBIDDEN", message: "no" }, requestId: "r1" })); } });
  await new Promise<void>(resolve => server.listen(0, "127.0.0.1", resolve));
  try { const address = server.address(); if (!address || typeof address === "string") throw new Error("address"); const client = createClient({ server: `http://127.0.0.1:${address.port}`, token: "fake-token" }); expect((await client.listDevices()).items[0]).toEqual({ auth: "Bearer fake-token" }); await expect(client.getJob("x")).rejects.toMatchObject({ status: 403, code: "FORBIDDEN", requestId: "r1" } satisfies Partial<SmushApiError>); } finally { await new Promise<void>((resolve, reject) => server.close(err => err ? reject(err) : resolve())); }
}); });
