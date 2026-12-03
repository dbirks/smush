import { mkdtempSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterAll, describe, expect, it } from "vitest";
import { BANNER } from "../src/lib/json";
import { buildOutputs, defaultRoot, diffOutputs, layoutFor, type Output } from "../src/lib/workspace";

const root = defaultRoot();
const layout = layoutFor(root);

let outputs: Output[] = [];
const generated = async (): Promise<Output[]> => {
  if (outputs.length === 0) outputs = await buildOutputs(root);
  return outputs;
};

function tempRoot(): string {
  const dir = mkdtempSync(path.join(tmpdir(), "smush-tooling-test-"));
  mkdirSync(path.join(dir, "protocol", "schemas"), { recursive: true });
  mkdirSync(path.join(dir, "protocol", "capabilities"), { recursive: true });
  return dir;
}

const scratch: string[] = [];

function scratchRoot(): string {
  const dir = tempRoot();
  scratch.push(dir);
  for (const file of ["error.v1.json", "ui-event.v1.json"]) {
    writeFileSync(
      path.join(dir, "protocol", "schemas", file),
      readFileSync(path.join(root, "protocol", "schemas", file), "utf8"),
    );
  }
  return dir;
}

afterAll(() => {
  void scratch; // temp dirs are cleaned by the OS; nothing persistent is written
});

describe("generator output", () => {
  it("produces the four derived files", async () => {
    const built = await generated();
    expect(built.map((output) => output.path).sort()).toEqual(
      [layout.outSchemasTs, layout.outCapabilitiesTs, layout.outCatalog, layout.outDocs].sort(),
    );
  });

  it("is deterministic: a second run is byte-identical", async () => {
    const first = await buildOutputs(root);
    const second = await buildOutputs(root);
    expect(second).toEqual(first);
  });

  it("every output starts with the banner and ends with one newline", async () => {
    for (const output of await generated()) {
      if (output.path.endsWith(".ts")) expect(output.text.startsWith(BANNER), output.path).toBe(true);
      expect(output.text.endsWith("\n"), output.path).toBe(true);
      expect(output.text.includes("\r\n"), output.path).toBe(false);
    }
  });

  it("schemas.ts declares the wire types and the raw schema map", async () => {
    const built = await generated();
    const text = built.find((output) => output.path === layout.outSchemasTs)?.text ?? "";
    for (const name of ["UiTree", "UiEvent", "BridgeRequest", "BridgeResponse", "SmushError", "ReleaseManifest"]) {
      expect(new RegExp(`export (interface|type) ${name}\\b`, "u").test(text), name).toBe(true);
    }
    expect(text).toContain("export const schemas = {");
    expect(text).toContain('"ui-tree.v1"');
    expect(text).toContain("export type SchemaId = keyof typeof schemas;");
    // no duplicate type declarations
    const names = [...text.matchAll(/^export (?:interface|type|const|enum) ([A-Za-z0-9_$]+)/gmu)].map((m) => m[1]!);
    expect(new Set(names).size).toBe(names.length);
  });

  it("honours additionalProperties:false in the generated types", async () => {
    const built = await generated();
    const text = built.find((output) => output.path === layout.outSchemasTs)?.text ?? "";
    const signed = text.slice(text.indexOf("export interface SignedRelease")).split("\n\n")[0]!;
    expect(signed).toContain("manifest: string;");
    expect(signed).not.toContain("[k: string]: unknown;");
    expect(signed.trim().endsWith("}")).toBe(true);
  });

  it("capabilities.ts has typed args/results, CapabilityMap and a sorted registry", async () => {
    const text = (await generated()).find((output) => output.path === layout.outCapabilitiesTs)?.text ?? "";
    expect(text).toContain("export interface StorageGetArgs");
    expect(text).toContain("export interface StorageGetResult");
    expect(text).toContain('"storage.get": { args: StorageGetArgs; result: StorageGetResult };');
    expect(text).toContain("export type CapabilityId =");
    expect(text).toContain("export const capabilityRegistry = [");
    const ids = [...text.matchAll(/^ {2}"([a-z][a-zA-Z]*\.[a-z][a-zA-Z]*)": \{ args: /gmu)].map((m) => m[1]!);
    expect(ids.length).toBeGreaterThan(10);
    expect(ids).toEqual([...ids].sort());
  });

  it("catalog.json is compact, sorted and parses", async () => {
    const text = (await generated()).find((output) => output.path === layout.outCatalog)?.text ?? "";
    const rows = JSON.parse(text) as Record<string, unknown>[];
    expect(Array.isArray(rows)).toBe(true);
    expect(rows.length).toBeGreaterThan(10);
    expect(Object.keys(rows[0]!).sort()).toEqual(
      ["description", "grant", "id", "interaction", "location", "offline", "sensitive", "targets", "version"].sort(),
    );
    expect(rows.map((row) => row["id"])).toEqual([...rows.map((row) => row["id"])].sort());
  });

  it("capabilities.md has one section per namespace and a table per method", async () => {
    const text = (await generated()).find((output) => output.path === layout.outDocs)?.text ?? "";
    expect(text).toContain("<!-- GENERATED by tooling/src/generate.ts — do not edit -->");
    expect(text).toContain("## storage");
    expect(text).toContain("### `storage.get`");
    expect(text).toContain("| grant |");
    expect(text).toContain("| errors |");
    expect(text).toContain("| offline |");
    expect(text).toContain("```json");
  });
});

describe("drift check", () => {
  it("reports nothing stale for the committed tree", async () => {
    const built = await generated();
    expect(diffOutputs(root, built).stale).toEqual([]);
  });

  it("reports generated files that are missing or edited", async () => {
    const built = await generated();
    const dir = scratchRoot();
    expect(diffOutputs(dir, built).stale.map((entry) => entry.reason)).toEqual([
      "missing",
      "missing",
      "missing",
      "missing",
    ]);
    mkdirSync(path.dirname(path.join(dir, layout.outSchemasTs)), { recursive: true });
    writeFileSync(path.join(dir, layout.outSchemasTs), "// hand edited\n", "utf8");
    const stale = diffOutputs(dir, built).stale;
    expect(stale.some((entry) => entry.reason === "different")).toBe(true);
  });
});

describe("input validation", () => {
  it("fails on a duplicate capability id", async () => {
    const dir = scratchRoot();
    const method = {
      id: "dup.method",
      version: 1,
      grant: null,
      targets: ["preview"],
      location: "preview",
      interaction: "query",
      offline: "works",
      timeoutMs: 1000,
      input: { type: "object" },
      output: {},
      errors: [],
      sensitive: false,
      idempotent: true,
      description: "duplicate method",
    };
    const namespace = (methods: unknown[]) => ({ namespace: "dup", description: "test", methods });
    writeFileSync(
      path.join(dir, "protocol", "capabilities", "dup.json"),
      JSON.stringify(namespace([method, method]), null, 2),
      "utf8",
    );
    await expect(buildOutputs(dir)).rejects.toThrow(/duplicate capability id/u);
  });

  it("fails when a schema file is not valid JSON", async () => {
    const dir = scratchRoot();
    writeFileSync(path.join(dir, "protocol", "schemas", "broken.v1.json"), "{not json", "utf8");
    await expect(buildOutputs(dir)).rejects.toThrow(/not valid JSON/u);
  });

  it("handles zero capability namespace files", async () => {
    const dir = scratchRoot();
    const built = await buildOutputs(dir);
    const capabilities = built.find((output) => output.path === layout.outCapabilitiesTs)?.text ?? "";
    expect(capabilities).toContain("export const capabilityRegistry = [] as const;");
    expect(capabilities).toContain("export type CapabilityId = never;");
    const catalog = built.find((output) => output.path === layout.outCatalog)?.text ?? "";
    expect(catalog.trim()).toBe("[]");
  });
});
