import { afterEach, describe, expect, it } from "vitest";
import { SmushError } from "@smush/runtime";
import { db, files, haptics, storage, voice } from "../src/index.ts";
import { type MockHost } from "./mockHost.ts";
import { setup } from "./helper.ts";

let host: MockHost | undefined;
afterEach(() => {
  host?.dispose();
  host = undefined;
});

async function expectInvalid(promise: Promise<unknown>, fragment: RegExp): Promise<SmushError> {
  const err = (await promise.then(() => null, (e: unknown) => e)) as SmushError;
  expect(err).toBeInstanceOf(SmushError);
  expect(err.code).toBe("INVALID_ARGUMENT");
  expect(err.retryable).toBe(false);
  expect(err.message).toMatch(fragment);
  return err;
}

describe("client-side argument checks (nothing is posted) (SDK-04)", () => {
  it("rejects a '../' file path", async () => {
    host = setup();
    await expectInvalid(files.read("../x"), /\.\./);
    expect(host.requests()).toHaveLength(0);
  });

  it("rejects absolute and traversal file paths", async () => {
    host = setup();
    await expectInvalid(files.write("/etc/passwd", "boom"), /app-relative|absolute/);
    await expectInvalid(files.remove("notes/../../etc/shadow"), /\.\./);
    expect(host.requests()).toHaveLength(0);
  });

  it("rejects malformed storage keys using the registry pattern", async () => {
    host = setup();
    await expectInvalid(storage.get("bad key with spaces"), /key/);
    expect(host.requests()).toHaveLength(0);
  });

  it("enforces registry numeric bounds for limits", async () => {
    host = setup();
    await expectInvalid(db.query("entries", { limit: 0 }), /limit/);
    await expectInvalid(db.query("entries", { limit: 501 }), /limit/);
    await db.query("entries", { limit: 500 }); // registry maximum is fine
    expect(host.requests()).toHaveLength(1);
  });

  it("enforces registry enums for bounded string args", async () => {
    host = setup();
    await expectInvalid(haptics.play("convulse" as never), /pattern/);
    await expectInvalid(voice.dictate({ mode: "always-on" as never }), /mode/);
    expect(host.requests()).toHaveLength(0);
  });

  it("enforces registry patterns for opaque handles", async () => {
    host = setup();
    await expectInvalid(voice.transcribe("rec"), /handle/);
    expect(host.requests()).toHaveLength(0);
  });

  it("reports which constraints failed", async () => {
    host = setup();
    const err = await expectInvalid(files.list("bad dir"), /dir/);
    expect(err.details?.errors).toBeTruthy();
  });
});
