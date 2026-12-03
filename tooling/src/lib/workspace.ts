// Workspace layout, in-memory generation and drift diffing.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { readCapabilityMethods, readSchemas } from "./inputs";
import { GenerateError } from "./json";
import { buildCapabilityDocs, buildCatalog } from "./output";
import { buildCapabilitiesModule } from "./ts-capabilities";
import { buildSchemasModule } from "./ts-schemas";

export interface Layout {
  /** repo root */
  root: string;
  schemasDir: string;
  capabilitiesDir: string;
  /** repo-relative output paths, in deterministic order */
  outSchemasTs: string;
  outCapabilitiesTs: string;
  outCatalog: string;
  outDocs: string;
}

export interface Output {
  /** repo-relative path */
  path: string;
  text: string;
}

export function layoutFor(root: string): Layout {
  return {
    root,
    schemasDir: path.join(root, "protocol", "schemas"),
    capabilitiesDir: path.join(root, "protocol", "capabilities"),
    outSchemasTs: path.join("packages", "protocol", "src", "generated", "schemas.ts"),
    outCapabilitiesTs: path.join("packages", "protocol", "src", "generated", "capabilities.ts"),
    outCatalog: path.join("protocol", "capabilities", "catalog.json"),
    outDocs: path.join("docs", "sdk", "capabilities.md"),
  };
}

/** Default repo root: three levels up from this file (tooling/src/lib -> repo root). */
export function defaultRoot(): string {
  return path.resolve(fileURLToPath(new URL(".", import.meta.url)), "..", "..", "..");
}

/** Run the whole generator in memory. Throws GenerateError on invalid inputs. */
export async function buildOutputs(root: string): Promise<Output[]> {
  const layout = layoutFor(root);
  const schemas = readSchemas(layout.schemasDir);
  const methods = readCapabilityMethods(layout.capabilitiesDir);
  return [
    { path: layout.outSchemasTs, text: await buildSchemasModule(schemas, layout.schemasDir) },
    { path: layout.outCapabilitiesTs, text: await buildCapabilitiesModule(methods, schemas, layout.schemasDir) },
    { path: layout.outCatalog, text: buildCatalog(methods) },
    { path: layout.outDocs, text: buildCapabilityDocs(methods) },
  ];
}

export interface DiffResult {
  /** outputs whose on-disk content differs or is missing */
  stale: { path: string; reason: "missing" | "different" }[];
  /** files on disk that the generator no longer produces (only reported for our own outputs) */
  errors: string[];
}

export function diffOutputs(root: string, outputs: readonly Output[]): DiffResult {
  const stale: DiffResult["stale"] = [];
  const errors: string[] = [];
  for (const output of outputs) {
    const full = path.join(root, output.path);
    if (!fs.existsSync(full)) {
      stale.push({ path: output.path, reason: "missing" });
      continue;
    }
    let disk: string;
    try {
      disk = fs.readFileSync(full, "utf8");
    } catch (cause) {
      errors.push(`${output.path}: cannot read: ${(cause as Error).message}`);
      continue;
    }
    if (disk.replace(/\r\n/gu, "\n") !== output.text) {
      stale.push({ path: output.path, reason: "different" });
    }
  }
  return { stale, errors };
}

export function writeOutputs(root: string, outputs: readonly Output[]): Output[] {
  const written: Output[] = [];
  for (const output of outputs) {
    const full = path.join(root, output.path);
    if (!fs.existsSync(full) || fs.readFileSync(full, "utf8") !== output.text) {
      fs.mkdirSync(path.dirname(full), { recursive: true });
      fs.writeFileSync(full, output.text, "utf8");
      written.push(output);
    }
  }
  return written;
}

export { GenerateError };
