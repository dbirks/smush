import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";
import { createProviderRegistry } from "../src/providers/index.js";

const MAX_FILE_BYTES = 1_048_576; // registry: files.* limits.maxFileBytes (1 MiB)
const MAX_APP_BYTES = 20_971_520; // registry: files.write limits.maxAppBytes (20 MiB)
const T0 = 1_700_000_000_000; // 2023-11-14T22:13:20.000Z -> truncated to seconds

function makeHost(nowMs = T0) {
  let clock = nowMs;
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: () => {},
    onFatal: () => {},
    onHapticPulse: () => {},
    now: () => clock,
  });
  const setNow = (ms: number) => {
    clock = ms;
  };
  host.configure({ profile: "watch", manifest: { grants: ["storage.files"] } });
  return { host, setNow };
}

function invoke(host: PreviewHost, method: string, args: Record<string, unknown>) {
  return host.invokeProvider(method, args);
}

type Success = Extract<Awaited<ReturnType<PreviewHost["invokeProvider"]>>, { ok: true }>;

function okResult(res: ReturnType<PreviewHost["invokeProvider"]>): Success["result"] {
  if (!res.ok) throw new Error(`expected success for call, got ${res.error.code}: ${res.error.message}`);
  return res.result;
}

function errorCode(res: ReturnType<PreviewHost["invokeProvider"]>): string {
  if (res.ok) throw new Error(`expected failure, got success ${JSON.stringify(res.result)}`);
  return res.error.code;
}

function chunk(size: number, ch = "x"): string {
  return ch.repeat(size);
}

describe("files.* preview provider (Step 0 of docs/research/files-capability.md)", () => {
  it("registers the four methods with the registry grant and metadata", () => {
    const registry = createProviderRegistry();
    const byId = new Map(registry.listMethods().map((m) => [m.id, m] as const));
    for (const id of ["files.read", "files.write", "files.list", "files.remove"]) {
      const meta = byId.get(id);
      expect(meta, id).toBeDefined();
      expect(meta?.version).toBe(1);
      expect(meta?.grant).toBe("storage.files");
      expect(meta?.location).toBe("device");
      expect(meta?.offline).toBe("works");
    }
  });

  it("round-trips utf8 data and reports size and RFC 3339 modifiedAt", () => {
    const { host } = makeHost();
    expect(invoke(host, "files.write", { path: "notes/2026-02.txt", data: "idea: retry bridge\n" })).toEqual({
      ok: true,
      result: { path: "notes/2026-02.txt", sizeBytes: 19, created: true },
    });
    expect(invoke(host, "files.read", { path: "notes/2026-02.txt" })).toEqual({
      ok: true,
      result: {
        path: "notes/2026-02.txt",
        encoding: "utf8",
        data: "idea: retry bridge\n",
        sizeBytes: 19,
        modifiedAt: "2023-11-14T22:13:20Z",
      },
    });
    // Multi-byte characters count as UTF-8 bytes, not code units.
    invoke(host, "files.write", { path: "emoji.txt", data: "é😊" });
    const res = invoke(host, "files.read", { path: "emoji.txt" });
    expect(okResult(res)).toMatchObject({ data: "é😊", sizeBytes: 6 });
  });

  it("round-trips base64 data and transcodes between encodings", () => {
    const { host } = makeHost();
    invoke(host, "files.write", { path: "bin/blob.bin", data: "aGVsbG8=", encoding: "base64" });
    expect(invoke(host, "files.read", { path: "bin/blob.bin", encoding: "base64" })).toMatchObject({
      ok: true,
      result: { encoding: "base64", data: "aGVsbG8=", sizeBytes: 5 },
    });
    // Reading the same file as utf8 decodes the stored bytes.
    expect(invoke(host, "files.read", { path: "bin/blob.bin", encoding: "utf8" })).toMatchObject({
      ok: true,
      result: { encoding: "utf8", data: "hello", sizeBytes: 5 },
    });
    // Binary that is not valid UTF-8 still survives a base64 round trip.
    invoke(host, "files.write", { path: "bin/raw.bin", data: "/8Ku", encoding: "base64" });
    expect(invoke(host, "files.read", { path: "bin/raw.bin", encoding: "base64" })).toMatchObject({
      ok: true,
      result: { data: "/8Ku", sizeBytes: 3 },
    });
    // utf8 writes are readable as base64.
    invoke(host, "files.write", { path: "txt/hello.txt", data: "hello" });
    expect(invoke(host, "files.read", { path: "txt/hello.txt", encoding: "base64" })).toMatchObject({
      ok: true,
      result: { data: "aGVsbG8=", sizeBytes: 5 },
    });
    // Malformed base64 input is an argument error, not corrupt storage.
    expect(errorCode(invoke(host, "files.write", { path: "bin/bad.bin", data: "aGVsbG8", encoding: "base64" }))).toBe(
      "INVALID_ARGUMENT",
    );
    expect(errorCode(invoke(host, "files.write", { path: "bin/bad.bin", data: "!!!!", encoding: "base64" }))).toBe(
      "INVALID_ARGUMENT",
    );
    expect(errorCode(invoke(host, "files.read", { path: "bin/bad.bin" }))).toBe("NOT_FOUND");
  });

  it("rejects escaping and invalid paths with INVALID_ARGUMENT", () => {
    const { host } = makeHost();
    const badPaths = [
      "/etc/passwd",
      "../outside.txt",
      "notes/../../escape.txt",
      "..",
      "a//b",
      "a/./b",
      "./rel.txt",
      "~home/x.txt",
      "notes/..secret",
      ".hidden",
      "",
      " leading-space",
      "bad\\slash",
      "sub dir/file",
      "ünïcode.txt",
      `a${chunk(253)}.txt`, // 256 chars plus dots -> over the 256-char bound
      "notes/" + chunk(300, "b"),
    ];
    for (const path of badPaths) {
      expect(errorCode(invoke(host, "files.write", { path, data: "x" })), path).toBe("INVALID_ARGUMENT");
      expect(errorCode(invoke(host, "files.read", { path })), path).toBe("INVALID_ARGUMENT");
      expect(errorCode(invoke(host, "files.remove", { path })), path).toBe("INVALID_ARGUMENT");
    }
    for (const dir of ["/etc", "..", "notes/..", ".hidden", "a//b", "sub dir"]) {
      expect(errorCode(invoke(host, "files.list", { dir })), dir).toBe("INVALID_ARGUMENT");
    }
    // Nothing escaped the sandbox: the store stayed empty.
    expect(invoke(host, "files.list", {})).toEqual({ ok: true, result: [] });
  });

  it("accepts registry-legal paths including dots and nested segments", () => {
    const { host } = makeHost();
    for (const path of ["a.txt", "notes/2026-02.txt", "weird-_name.ok", "a.b.c/d-e_f"]) {
      expect(invoke(host, "files.write", { path, data: "x" }).ok, path).toBe(true);
    }
  });

  it("returns NOT_FOUND for missing files, missing dirs and dirs-as-files", () => {
    const { host } = makeHost();
    expect(errorCode(invoke(host, "files.read", { path: "missing.txt" }))).toBe("NOT_FOUND");
    expect(errorCode(invoke(host, "files.list", { dir: "missing" }))).toBe("NOT_FOUND");
    invoke(host, "files.write", { path: "plain.txt", data: "x" });
    // A file is not a directory, and remove only accepts file paths.
    expect(errorCode(invoke(host, "files.list", { dir: "plain.txt" }))).toBe("NOT_FOUND");
    // A path below a plain file is simply absent, never a leaked traversal.
    expect(errorCode(invoke(host, "files.read", { path: "plain.txt/deeper" }))).toBe("NOT_FOUND");
    expect(invoke(host, "files.remove", { path: "plain.txt/deeper" })).toEqual({
      ok: true,
      result: { path: "plain.txt/deeper", deleted: false },
    });
    // A directory path is not a file either: files.remove answers NOT_FOUND, as on Android and watchOS.
    invoke(host, "files.write", { path: "nest/deep/leaf.txt", data: "y" });
    expect(errorCode(invoke(host, "files.remove", { path: "nest" }))).toBe("NOT_FOUND");
    expect(errorCode(invoke(host, "files.remove", { path: "nest/deep" }))).toBe("NOT_FOUND");
    expect(invoke(host, "files.list", { dir: "nest" })).toMatchObject({ ok: true, result: [{ path: "nest/deep" }] });
  });

  it("reports QUOTA at 1 MiB per file and at the 20 MiB app budget, leaving prior content intact", () => {
    const { host } = makeHost();
    // Exactly 1 MiB is accepted, one byte more is refused.
    invoke(host, "files.write", { path: "big.bin", data: chunk(MAX_FILE_BYTES) });
    expect(errorCode(invoke(host, "files.write", { path: "big.bin", data: chunk(MAX_FILE_BYTES + 1) }))).toBe("QUOTA");
    // The failed replace left the previous content untouched.
    expect(okResult(invoke(host, "files.read", { path: "big.bin" }))).toMatchObject({ sizeBytes: MAX_FILE_BYTES });

    // Fill the shared app budget with 1 MiB files, then verify one more is refused.
    invoke(host, "files.write", { path: "big.bin", data: "" }); // shrink the test file
    for (let i = 0; i < MAX_APP_BYTES / MAX_FILE_BYTES; i++) {
      const path = `fill/f${String(i).padStart(3, "0")}.bin`;
      const res = invoke(host, "files.write", { path, data: chunk(MAX_FILE_BYTES) });
      expect(res.ok, path).toBe(true);
    }
    expect(errorCode(invoke(host, "files.write", { path: "fill/overflow.bin", data: "x" }))).toBe("QUOTA");
    // Prior content survived the budget breach attempt.
    expect(okResult(invoke(host, "files.read", { path: "fill/f019.bin" }))).toMatchObject({ sizeBytes: MAX_FILE_BYTES });
    // Removing a file frees budget for a new write.
    expect(invoke(host, "files.remove", { path: "fill/f000.bin" }).ok).toBe(true);
    expect(invoke(host, "files.write", { path: "fill/free.bin", data: chunk(MAX_FILE_BYTES) }).ok).toBe(true);
  });

  it("reports created true for new files and false for replacements", () => {
    const { host, setNow } = makeHost();
    expect(okResult(invoke(host, "files.write", { path: "a.txt", data: "one" }))).toMatchObject({ created: true });
    setNow(T0 + 60_000);
    expect(okResult(invoke(host, "files.write", { path: "a.txt", data: "two" }))).toMatchObject({
      created: false,
      sizeBytes: 3,
    });
    const read = okResult(invoke(host, "files.read", { path: "a.txt" }));
    expect(read).toMatchObject({ data: "two", modifiedAt: "2023-11-14T22:14:20Z" });
  });

  it("removes idempotently and updates the list", () => {
    const { host } = makeHost();
    invoke(host, "files.write", { path: "del.txt", data: "bye" });
    expect(invoke(host, "files.remove", { path: "del.txt" })).toEqual({
      ok: true,
      result: { path: "del.txt", deleted: true },
    });
    // Removing an absent file succeeds with deleted:false (registry idempotent:true).
    expect(invoke(host, "files.remove", { path: "del.txt" })).toEqual({
      ok: true,
      result: { path: "del.txt", deleted: false },
    });
    expect(errorCode(invoke(host, "files.read", { path: "del.txt" }))).toBe("NOT_FOUND");
    invoke(host, "files.write", { path: "dir/keep.txt", data: "k" });
    // A directory is not a file: the call fails with NOT_FOUND and the directory survives.
    expect(errorCode(invoke(host, "files.remove", { path: "dir" }))).toBe("NOT_FOUND");
    expect(invoke(host, "files.list", { dir: "dir" })).toMatchObject({ ok: true, result: [{ path: "dir/keep.txt" }] });
  });

  it("lists deterministically with synthetic dir rows and honours limit", () => {
    const { host, setNow } = makeHost();
    invoke(host, "files.write", { path: "alpha.txt", data: "aaa" });
    invoke(host, "files.write", { path: "zulu.txt", data: "z" });
    invoke(host, "files.write", { path: "notes/2026-02.txt", data: "idea: retry bridge\n" });
    invoke(host, "files.write", { path: "notes/todo.md", data: "todos" });
    invoke(host, "files.write", { path: "archive/2025/old.txt", data: "old" });
    const expectedDirsFirst = [
      { path: "archive", kind: "dir", sizeBytes: 3, modifiedAt: "2023-11-14T22:13:20Z" },
      { path: "notes", kind: "dir", sizeBytes: 24, modifiedAt: "2023-11-14T22:13:20Z" },
      { path: "alpha.txt", kind: "file", sizeBytes: 3, modifiedAt: "2023-11-14T22:13:20Z" },
      { path: "zulu.txt", kind: "file", sizeBytes: 1, modifiedAt: "2023-11-14T22:13:20Z" },
    ];
    expect(invoke(host, "files.list", {})).toEqual({ ok: true, result: expectedDirsFirst });
    // Deterministic across repeated calls.
    expect(invoke(host, "files.list", {})).toEqual(invoke(host, "files.list", {}));
    // limit keeps the leading slice of the deterministic order.
    expect(invoke(host, "files.list", { limit: 2 })).toMatchObject({ ok: true, result: expectedDirsFirst.slice(0, 2) });
    expect(errorCode(invoke(host, "files.list", { limit: 0 }))).toBe("INVALID_ARGUMENT");
    expect(errorCode(invoke(host, "files.list", { limit: 2001 }))).toBe("INVALID_ARGUMENT");
    // Nested listing shows the next level only.
    expect(invoke(host, "files.list", { dir: "notes" })).toMatchObject({
      ok: true,
      result: [
        { path: "notes/2026-02.txt", kind: "file", sizeBytes: 19 },
        { path: "notes/todo.md", kind: "file", sizeBytes: 5 },
      ],
    });
    expect(invoke(host, "files.list", { dir: "archive" })).toMatchObject({
      ok: true,
      result: [{ path: "archive/2025", kind: "dir", sizeBytes: 3 }],
    });
    // A synthetic directory's modifiedAt follows its newest descendant; the byte
    // aggregate counts every descendant.
    setNow(T0 + 5 * 60_000);
    invoke(host, "files.write", { path: "notes/newer.txt", data: "n" });
    expect(invoke(host, "files.list", { dir: "notes", limit: 3 })).toMatchObject({
      ok: true,
      result: [{ path: "notes/2026-02.txt" }, { path: "notes/newer.txt" }, { path: "notes/todo.md" }],
    });
    const rootAfter = okResult(invoke(host, "files.list", {})) as Array<{
      path: string;
      kind: string;
      sizeBytes: number;
      modifiedAt: string;
    }>;
    expect(rootAfter.length).toBe(4);
    expect(rootAfter.slice(0, 2)).toEqual([
      { path: "archive", kind: "dir", sizeBytes: 3, modifiedAt: "2023-11-14T22:13:20Z" },
      { path: "notes", kind: "dir", sizeBytes: 25, modifiedAt: "2023-11-14T22:18:20Z" },
    ]);
  });

  it("validates argument shapes", () => {
    const { host } = makeHost();
    expect(errorCode(invoke(host, "files.read", {}))).toBe("INVALID_ARGUMENT");
    expect(errorCode(invoke(host, "files.read", { path: "a.txt", encoding: "hex" }))).toBe("INVALID_ARGUMENT");
    expect(errorCode(invoke(host, "files.write", { path: "a.txt" }))).toBe("INVALID_ARGUMENT");
    expect(errorCode(invoke(host, "files.write", { path: "a.txt", data: 42 }))).toBe("INVALID_ARGUMENT");
    expect(errorCode(invoke(host, "files.list", { dir: 7 }))).toBe("INVALID_ARGUMENT");
    expect(errorCode(invoke(host, "files.remove", {}))).toBe("INVALID_ARGUMENT");
  });

  it("gates on the storage.files permission and reports status honestly", () => {
    const host = new PreviewHost({
      deliverToGuest: () => {},
      onTree: () => {},
      onInvalidTree: () => {},
      onLog: () => {},
      onFatal: () => {},
      onHapticPulse: () => {},
      now: () => T0,
    });
    // Ungranted: DENIED (never UNAVAILABLE) and capabilities.status says so.
    host.configure({ profile: "watch" });
    expect(errorCode(invoke(host, "files.read", { path: "a.txt" }))).toBe("DENIED");
    expect(errorCode(invoke(host, "files.write", { path: "a.txt", data: "x" }))).toBe("DENIED");
    expect(invoke(host, "capabilities.status", { method: "files.read" })).toMatchObject({
      ok: true,
      result: { supported: true, configured: true, granted: false, available: false, reason: "not_granted" },
    });

    // Granted through manifest.grants (by grant name).
    host.configure({ profile: "watch", manifest: { grants: ["storage.files"] } });
    expect(invoke(host, "files.write", { path: "a.txt", data: "x" }).ok).toBe(true);
    expect(invoke(host, "capabilities.status", { method: "files.read" })).toMatchObject({
      ok: true,
      result: { supported: true, granted: true, available: true },
    });

    // Granted through manifest.grants using the method id (server accepts both).
    host.configure({ profile: "watch", manifest: { grants: ["files.write"] } });
    expect(invoke(host, "files.write", { path: "b.txt", data: "x" }).ok).toBe(true);

    // Sim denial overrides a manifest grant, per-method denial too.
    host.updateSim({ permissions: { "storage.files": "denied" } });
    expect(errorCode(invoke(host, "files.read", { path: "a.txt" }))).toBe("DENIED");
    host.updateSim({ permissions: { "files.read": "denied" } });
    expect(errorCode(invoke(host, "files.read", { path: "a.txt" }))).toBe("DENIED");
    expect(invoke(host, "files.write", { path: "c.txt", data: "x" }).ok).toBe(true);

    // Device-located and offline:works -> offline simulation keeps files working.
    host.updateSim({ permissions: undefined, offline: true });
    expect(invoke(host, "files.read", { path: "c.txt" }).ok).toBe(true);
  });

  it("resets state when the preview session is reconfigured", () => {
    const { host } = makeHost();
    invoke(host, "files.write", { path: "notes/a.txt", data: "a" });
    expect(invoke(host, "files.list", { dir: "notes" }).ok).toBe(true);
    host.configure({ profile: "iphone", manifest: { grants: ["storage.files"] } });
    expect(invoke(host, "files.list", {})).toEqual({ ok: true, result: [] });
    expect(errorCode(invoke(host, "files.read", { path: "notes/a.txt" }))).toBe("NOT_FOUND");
  });
});
