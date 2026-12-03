import { afterEach, describe, expect, it } from "vitest";
import { SmushError } from "@smush/runtime";
import { backend, db, files, storage } from "../src/index.ts";
import { type MockHost } from "./mockHost.ts";
import { setup, settled } from "./helper.ts";

let host: MockHost | undefined;
afterEach(() => {
  host?.dispose();
  host = undefined;
});

describe("host errors (SDK-04, AC-27)", () => {
  it("DENIED surfaces as a SmushError coded DENIED", async () => {
    host = setup({
      errors: { "storage.get": { code: "DENIED", message: "grant storage.local is denied for this install", retryable: false } },
    });
    const err = (await storage.get("counter").then(() => null, (e: unknown) => e)) as SmushError;
    expect(err).toBeInstanceOf(SmushError);
    expect(err.code).toBe("DENIED");
    expect(err.retryable).toBe(false);
    expect(host.requests()).toHaveLength(1);
  });

  it("carries code, retryable and details from the host", async () => {
    host = setup({
      errors: { "backend.request": { code: "QUOTA", message: "daily budget reached", retryable: true, details: { retryAfterMs: 5000 } } },
    });
    const err = (await backend.request({ method: "POST", path: "/v1/entries" }).catch((e: unknown) => e)) as SmushError;
    expect(err.code).toBe("QUOTA");
    expect(err.retryable).toBe(true);
    expect(err.details).toEqual({ retryAfterMs: 5000 });
  });

  it("unsupported, denied and missing stay distinct", async () => {
    host = setup({ auto: false });
    const seen: string[] = [];
    const a = db.update("entries", "id-1", { body: "x" }).then(() => "resolved", (e: { code: string }) => e.code);
    await settled();
    host.respond(host.lastRequest().requestId, { ok: true });
    const b = db.update("entries", "gone", { body: "x" }).then(() => "resolved", (e: { code: string }) => e.code);
    await settled();
    host.respondError(host.lastRequest().requestId, { code: "DENIED", message: "no grant", retryable: false });
    const c = db.update("entries", "old", { body: "x" }).then(() => "resolved", (e: { code: string }) => e.code);
    await settled();
    host.respondError(host.lastRequest().requestId, { code: "STALE_REVISION", message: "record changed", retryable: false });
    seen.push(...(await Promise.all([a, b, c])));
    expect(seen).toEqual(["resolved", "DENIED", "STALE_REVISION"]);
  });

  it("client-side rejections use the same error contract", async () => {
    host = setup();
    const err = (await files.read("../x").catch((e: unknown) => e)) as SmushError;
    expect(err).toBeInstanceOf(SmushError);
    expect(err.code).toBe("INVALID_ARGUMENT");
    expect(err.retryable).toBe(false);
  });
});
