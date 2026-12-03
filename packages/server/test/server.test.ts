import { describe, it, expect } from "vitest";
import { context, json, router } from "../src/index.js";
describe("backend SDK", () => {
  it("routes parameters and uses sandbox capabilities", async () => {
    const db = { get: async (key: string) => key, set: async () => {}, delete: async () => {}, list: async () => [] as string[] };
    (globalThis as unknown as { smush: unknown }).smush = { db, log: () => {} };
    const ctx = context({ appId: "app", deviceId: "device", generation: 1 });
    const r = router(); r.on("GET", "/notes/:id", async (_req, c, params) => json(200, await c.db.get(params["id"]!)));
    expect(await r.handle({ method: "GET", path: "/notes/a%20b", headers: {}, requestId: "r1" }, ctx)).toMatchObject({ status: 200, body: "a b" });
  });
});
