/**
 * `files.*` mock-host conformance pieces (Step 3 of docs/research/files-capability.md).
 *
 * Every result here is mock evidence: the fake is an in-memory map, so these tests prove the shape of the
 * registry contract, never a device filesystem (AC-30).
 */

import { describe, expect, it } from "vitest";
import { call } from "@smush/runtime";
import type { BridgeRequest } from "@smush/runtime";
import { createMockHost, FakeError, filesFakes, memoryFakes } from "../src/index.js";
import type { FileEncoding, MemoryFakes, MemoryFakesOptions, MockFileEntry } from "../src/index.js";

const MAX_FILE_BYTES = 1_048_576; // registry: files.* limits.maxFileBytes (1 MiB)
const MAX_APP_BYTES = 20_971_520; // registry: files.write limits.maxAppBytes (20 MiB)
const T0 = 1_700_000_000_000; // 2023-11-14T22:13:20.000Z

const chunk = (n: number, ch = "x") => ch.repeat(n);

const namesOf = (state: MemoryFakes): string[] => [...state.files.keys()].sort();

/** One mock host + memory fakes per test, always disposed. */
async function withState(
  body: (host: ReturnType<typeof createMockHost>, state: MemoryFakes) => Promise<void>,
  options: MemoryFakesOptions = {},
): Promise<void> {
  const host = createMockHost({ now: T0 });
  const state = memoryFakes(host, options);
  try {
    await body(host, state);
  } finally {
    host.dispose();
  }
}

/** Call the fake through the bridge and return the rejection code. */
async function codeOf(promise: Promise<unknown>): Promise<string> {
  try {
    await promise;
  } catch (err) {
    return String((err as { code?: string }).code);
  }
  return "(no error)";
}

describe("files fakes (AC-09 mock evidence)", () => {
  it("round-trips utf8 and base64 files with sizes, mtimes and created flags", async () => {
    await withState(async (host, state) => {
      expect(await call("files.write", { path: "notes/2026-02.txt", data: "idea: retry bridge\n" })).toEqual({
        path: "notes/2026-02.txt",
        sizeBytes: 19,
        created: true,
      });
      expect(await call("files.read", { path: "notes/2026-02.txt" })).toEqual({
        path: "notes/2026-02.txt",
        encoding: "utf8",
        data: "idea: retry bridge\n",
        sizeBytes: 19,
        modifiedAt: "2023-11-14T22:13:20.000Z",
      });
      expect(state.files.get("notes/2026-02.txt")).toBeInstanceOf(Object);
      expect(state.filesUsedBytes()).toBe(19);

      // A replacement keeps the path, says so, and moves the clock-forward mtime.
      host.advance(60_000);
      expect(await call("files.write", { path: "notes/2026-02.txt", data: "short" })).toEqual({
        path: "notes/2026-02.txt",
        sizeBytes: 5,
        created: false,
      });
      expect(await call<{ modifiedAt: string }>("files.read", { path: "notes/2026-02.txt" })).toMatchObject({
        modifiedAt: "2023-11-14T22:14:20.000Z",
      });
      expect(state.filesUsedBytes()).toBe(5);

      // Multibyte utf8 is counted in bytes, not characters.
      await call("files.write", { path: "emoji.txt", data: "é😊" });
      expect(await call<{ sizeBytes: number }>("files.read", { path: "emoji.txt" })).toMatchObject({ sizeBytes: 6 });

      // base64 round-trips and transcodes both ways.
      await call("files.write", { path: "bin/blob.bin", data: "aGVsbG8=", encoding: "base64" });
      expect(await call("files.read", { path: "bin/blob.bin", encoding: "base64" })).toMatchObject({
        encoding: "base64",
        data: "aGVsbG8=",
        sizeBytes: 5,
      });
      expect(await call("files.read", { path: "bin/blob.bin", encoding: "utf8" })).toMatchObject({ data: "hello" });
      expect((state.files.get("bin/blob.bin") as MockFileEntry).bytes).toEqual(new Uint8Array([104, 101, 108, 108, 111]));
      await expect(call("files.write", { path: "bin/bad.bin", data: "aGVsbG8", encoding: "base64" })).rejects.toMatchObject({
        code: "INVALID_ARGUMENT",
      });
      await expect(call("files.write", { path: "bin/bad.bin", data: "!!!!", encoding: "base64" })).rejects.toMatchObject({
        code: "INVALID_ARGUMENT",
      });
      expect(await codeOf(call("files.write", { path: "x.txt", data: "x", encoding: "hex" }))).toBe("INVALID_ARGUMENT");
    });
  });

  it("rejects escaping and invalid app-relative paths with INVALID_ARGUMENT", async () => {
    await withState(async (_host, state) => {
      const badPaths = [
        "/etc/passwd",
        "../outside.txt",
        "notes/../../escape.txt",
        "..",
        "a//b",
        "a/./b",
        "./rel.txt",
        ".hidden",
        "notes/..secret",
        "%2e%2e%2fetc",
        "..\\..\\windows\\win.ini",
        "sub dir/file",
        "ünïcode.txt",
        "",
        " leading-space",
        chunk(257, "a"),
        `notes/${chunk(300, "b")}`,
      ];
      for (const path of badPaths) {
        expect(await codeOf(call("files.write", { path, data: "x" })), path).toBe("INVALID_ARGUMENT");
        expect(await codeOf(call("files.read", { path })), path).toBe("INVALID_ARGUMENT");
        expect(await codeOf(call("files.remove", { path })), path).toBe("INVALID_ARGUMENT");
      }
      for (const dir of ["/etc", "..", "notes/..", ".hidden", "a//b", "sub dir"]) {
        expect(await codeOf(call("files.list", { dir })), dir).toBe("INVALID_ARGUMENT");
      }
      // Nothing escaped the sandbox: the store stayed empty.
      expect(await call("files.list", {})).toEqual([]);
      expect(state.files.size).toBe(0);
      expect(state.filesUsedBytes()).toBe(0);

      // Registry-legal paths, including dots and nested segments, are accepted.
      for (const path of ["a.txt", "notes/2026-02.txt", "weird-_name.ok", "a.b.c/d-e_f"]) {
        expect(await codeOf(call("files.write", { path, data: "x" })), path).toBe("(no error)");
      }
    });
  });

  it("answers NOT_FOUND for missing files, missing dirs and dirs-as-files", async () => {
    await withState(async (_host, _state) => {
      expect(await codeOf(call("files.read", { path: "missing.txt" }))).toBe("NOT_FOUND");
      expect(await codeOf(call("files.list", { dir: "missing" }))).toBe("NOT_FOUND");
      await call("files.write", { path: "plain.txt", data: "x" });
      // A file is not a directory, and a path below a plain file is simply absent.
      expect(await codeOf(call("files.list", { dir: "plain.txt" }))).toBe("NOT_FOUND");
      expect(await codeOf(call("files.read", { path: "plain.txt/deeper" }))).toBe("NOT_FOUND");
      // Below a plain file there is simply nothing to delete (registry: removing an absent file succeeds).
      expect(await call("files.remove", { path: "plain.txt/deeper" })).toEqual({ path: "plain.txt/deeper", deleted: false });
    });
  });

  it("reports QUOTA at 1 MiB per file and at the per-app budget, leaving prior content intact", async () => {
    // One bridge message is capped at 1 MiB, so the registry's 1 MiB file ceiling is exercised on the
    // fake itself (mock evidence of the ceiling, and a real constraint worth knowing about).
    const direct = filesFakes({ now: () => T0 });
    const bridgeRequest = (method: string, args: Record<string, unknown>): BridgeRequest => ({
      v: 1,
      requestId: "t1",
      method,
      methodVersion: 1,
      args,
    });
    const invokeFake = <T,>(method: string, args: Record<string, unknown>): T => {
      const fake = direct.fakes[method];
      if (fake === undefined) throw new Error(`no files fake for ${method}`);
      return fake(args, bridgeRequest(method, args)) as T;
    };
    const writeDirect = (path: string, bytes: number, encoding: FileEncoding = "utf8") =>
      invokeFake<{ sizeBytes: number; created: boolean }>("files.write", {
        path,
        data: encoding === "utf8" ? chunk(bytes) : Buffer.alloc(bytes, 0x41).toString("base64"),
        encoding,
      });
    const codeOfThrow = (fn: () => unknown): string => {
      try {
        fn();
      } catch (err) {
        return String((err as FakeError).code);
      }
      return "(no error)";
    };
    expect(writeDirect("big.bin", MAX_FILE_BYTES)).toMatchObject({ sizeBytes: MAX_FILE_BYTES, created: true });
    expect(codeOfThrow(() => writeDirect("big.bin", MAX_FILE_BYTES + 1))).toBe("QUOTA");
    // The refused replace left the previous content untouched, in both encodings.
    expect(invokeFake("files.read", { path: "big.bin" })).toMatchObject({ sizeBytes: MAX_FILE_BYTES });
    expect(codeOfThrow(() => writeDirect("big.bin", MAX_FILE_BYTES + 1, "base64"))).toBe("QUOTA");
    expect(direct.state.usedBytes()).toBe(MAX_FILE_BYTES);
    expect(direct.state.maxFileBytes).toBe(MAX_FILE_BYTES);
    expect(direct.state.maxAppBytes).toBe(MAX_APP_BYTES);

    await withState(
      async (_host, state) => {
        // A smaller budget behaves the same way: the refused write changes nothing and frees space on remove.
        await call("files.write", { path: "big.bin", data: "" });
        await call("files.write", { path: "fill/a.bin", data: chunk(4096) });
        await call("files.write", { path: "fill/b.bin", data: chunk(4096) });
        expect(await codeOf(call("files.write", { path: "fill/c.bin", data: chunk(4096) }))).toBe("QUOTA");
        expect(namesOf(state)).toEqual(["big.bin", "fill/a.bin", "fill/b.bin"]);
        expect(state.filesUsedBytes()).toBe(8192);
        // Replacing a file with same-sized data stays inside the budget.
        await call("files.write", { path: "fill/a.bin", data: chunk(4096, "y") });
        await call("files.remove", { path: "fill/a.bin" });
        await call("files.write", { path: "fill/c.bin", data: chunk(4096) });
      },
      { filesMaxAppBytes: 8192 },
    );
    // The defaults are the registry limits, not invented numbers.
    await withState(async (_host, state) => {
      expect(state.filesLimits).toEqual({ maxFileBytes: MAX_FILE_BYTES, maxAppBytes: MAX_APP_BYTES });
    });
  });

  it("answers CONFLICT when a path component collides with a file or a directory", async () => {
    await withState(async (_host, state) => {
      await call("files.write", { path: "plain.txt", data: "x" });
      await call("files.write", { path: "notes/deep/a.txt", data: "y" });
      // Writing below a plain file, or over a directory, is a conflict rather than a silent shadow.
      expect(await codeOf(call("files.write", { path: "plain.txt/inside", data: "z" }))).toBe("CONFLICT");
      expect(await codeOf(call("files.write", { path: "notes/deep/a.txt/b.txt", data: "z" }))).toBe("CONFLICT");
      expect(await codeOf(call("files.write", { path: "notes", data: "z" }))).toBe("CONFLICT");
      expect(await codeOf(call("files.write", { path: "notes/deep", data: "z" }))).toBe("CONFLICT");
      // The refused writes created nothing.
      expect(namesOf(state)).toEqual(["notes/deep/a.txt", "plain.txt"]);
      // A sibling with the same prefix is not a collision.
      expect(await codeOf(call("files.write", { path: "notes/deep/a.txt.bak", data: "z" }))).toBe("(no error)");
      expect(namesOf(state)).toEqual(["notes/deep/a.txt", "notes/deep/a.txt.bak", "plain.txt"]);
    });
  });

  it("answers DENIED without the storage.files grant, distinctly from UNAVAILABLE", async () => {
    await withState(
      async (host, _state) => {
        await expect(call("files.read", { path: "notes/a.txt" })).rejects.toMatchObject({
          code: "DENIED",
          details: { grant: "storage.files", reason: "missing-grant" },
        });
        await expect(call("files.write", { path: "notes/a.txt", data: "x" })).rejects.toMatchObject({ code: "DENIED" });
        await expect(call("files.list", {})).rejects.toMatchObject({ code: "DENIED" });
        await expect(call("files.remove", { path: "notes/a.txt" })).rejects.toMatchObject({ code: "DENIED" });
        // An ungranted app never sees a result and never sees UNAVAILABLE for a registered method.
        const errors = host.responses().flatMap((response) => (response.ok === false ? [response.error] : []));
        const denial = errors.find((error) => error.code === "DENIED");
        const unavailable = errors.find((error) => error.code === "UNAVAILABLE");
        expect(denial?.message).toContain("storage.files");
        expect(denial?.details).toMatchObject({ grant: "storage.files", reason: "missing-grant" });
        expect(unavailable).toBeUndefined();
        // `navigation.openApp` is registered but has no fake: the distinct UNAVAILABLE answer.
        expect(await codeOf(call("navigation.openApp", { appId: "other" }))).toBe("UNAVAILABLE");
      },
      { filesGrants: ["storage.local"] },
    );
  });

  it("removes idempotently and lists deterministically with synthetic dir rows and a limit", async () => {
    await withState(async (_host, state) => {
      for (const path of ["b.txt", "a.txt", "notes/two.txt", "notes/one.txt", "deep/x/y.txt"]) {
        await call("files.write", { path, data: chunk(8) });
      }
      expect(await call("files.list", {})).toEqual([
        { path: "deep", kind: "dir", sizeBytes: 8, modifiedAt: "2023-11-14T22:13:20.000Z" },
        { path: "notes", kind: "dir", sizeBytes: 16, modifiedAt: "2023-11-14T22:13:20.000Z" },
        { path: "a.txt", kind: "file", sizeBytes: 8, modifiedAt: "2023-11-14T22:13:20.000Z" },
        { path: "b.txt", kind: "file", sizeBytes: 8, modifiedAt: "2023-11-14T22:13:20.000Z" },
      ]);
      expect(await call("files.list", { dir: "notes" })).toHaveLength(2);
      expect(await call("files.list", { dir: "notes", limit: 1 })).toEqual([
        { path: "notes/one.txt", kind: "file", sizeBytes: 8, modifiedAt: "2023-11-14T22:13:20.000Z" },
      ]);
      expect(await codeOf(call("files.list", { limit: 0 }))).toBe("INVALID_ARGUMENT");
      expect(await codeOf(call("files.list", { limit: 2001 }))).toBe("INVALID_ARGUMENT");

      expect(await call("files.remove", { path: "notes/one.txt" })).toEqual({ path: "notes/one.txt", deleted: true });
      expect(await call("files.remove", { path: "notes/one.txt" })).toEqual({ path: "notes/one.txt", deleted: false });
      expect(state.filesUsedBytes()).toBe(32);
      expect(await call<{ path: string }[]>("files.list", { dir: "notes" })).toEqual([
        { path: "notes/two.txt", kind: "file", sizeBytes: 8, modifiedAt: "2023-11-14T22:13:20.000Z" },
      ]);
      // The last file under a directory takes the synthetic directory row with it.
      await call("files.remove", { path: "notes/two.txt" });
      expect(await codeOf(call("files.list", { dir: "notes" }))).toBe("NOT_FOUND");
      expect(await codeOf(call("files.remove", { path: "deep" }))).toBe("NOT_FOUND");
    });
  });
});
