// Reading and validating the canonical inputs: protocol/schemas/*.json and
// protocol/capabilities/*.json.

import fs from "node:fs";
import path from "node:path";
import { GenerateError, asRecord, readString, readStringArray } from "./json";

export interface SchemaInput {
  /** file name, e.g. "ui-tree.v1.json" */
  file: string;
  /** registry/catalog key, e.g. "ui-tree.v1" */
  id: string;
  /** absolute path */
  source: string;
  schema: Record<string, unknown>;
  text: string;
}

export interface CapabilityMethod {
  /** "storage.get" */
  id: string;
  /** namespace file name without extension, e.g. "storage" */
  namespace: string;
  /** description of the owning namespace file */
  namespaceDescription: string;
  /** absolute path of the namespace file it came from */
  source: string;
  /** the raw method record */
  record: Record<string, unknown>;
}

const ID_PATTERN = /^[a-z][a-zA-Z]*\.[a-z][a-zA-Z]*$/;
const NAMESPACE_PATTERN = /^[a-z][a-zA-Z]*$/;

export function listJsonFiles(dir: string): string[] {
  if (!fs.existsSync(dir)) return [];
  return fs
    .readdirSync(dir)
    .filter((name) => name.endsWith(".json"))
    .sort();
}

function parseJsonFile(file: string): string {
  let text: string;
  try {
    text = fs.readFileSync(file, "utf8");
  } catch (cause) {
    throw new GenerateError(`cannot read ${file}: ${(cause as Error).message}`);
  }
  try {
    JSON.parse(text);
  } catch (cause) {
    throw new GenerateError(`${file} is not valid JSON: ${(cause as Error).message}`);
  }
  return text;
}

/** Every protocol/schemas/*.json, sorted by file name. */
export function readSchemas(schemasDir: string): SchemaInput[] {
  const files = listJsonFiles(schemasDir);
  if (files.length === 0) {
    throw new GenerateError(`no schema files found in ${schemasDir}`);
  }
  return files.map((file) => {
    const full = path.join(schemasDir, file);
    const text = parseJsonFile(full);
    const schema = asRecord(JSON.parse(text));
    return { file, id: file.replace(/\.json$/u, ""), source: full, schema, text };
  });
}

/**
 * Every method record from every capability namespace file.
 * Namespace files that are not valid JSON / not objects are hard errors.
 * Unknown extra namespace files (e.g. catalog.json) are skipped by name.
 */
export function readCapabilityMethods(capabilitiesDir: string): CapabilityMethod[] {
  const methods: CapabilityMethod[] = [];
  for (const file of listJsonFiles(capabilitiesDir)) {
    if (file === "catalog.json") continue; // generator output, never an input
    const full = path.join(capabilitiesDir, file);
    const text = parseJsonFile(full);
    const doc = asRecord(JSON.parse(text));
    const namespace = readString(doc["namespace"]);
    if (!NAMESPACE_PATTERN.test(namespace)) {
      throw new GenerateError(`${file}: invalid namespace ${JSON.stringify(namespace)}`);
    }
    if (typeof doc["description"] !== "string") {
      throw new GenerateError(`${file}: missing string "description"`);
    }
    const rawMethods = doc["methods"];
    if (!Array.isArray(rawMethods) || rawMethods.length === 0) {
      throw new GenerateError(`${file}: "methods" must be a non-empty array`);
    }
    for (const item of rawMethods) {
      const record = asRecord(item);
      const id = readString(record["id"]);
      if (!ID_PATTERN.test(id)) {
        throw new GenerateError(`${file}: invalid method id ${JSON.stringify(id)}`);
      }
      if (!Array.isArray(record["errors"]) || (record["errors"] as unknown[]).some((e) => typeof e !== "string")) {
        throw new GenerateError(`${file}: method ${id}: "errors" must be an array of strings`);
      }
      readStringArray(record["targets"]);
      methods.push({ id, namespace, namespaceDescription: readString(doc["description"]), source: full, record });
    }
  }
  const seen = new Map<string, string>();
  for (const method of methods) {
    const previous = seen.get(method.id);
    if (previous !== undefined) {
      throw new GenerateError(`duplicate capability id ${method.id} in ${previous} and ${method.source}`);
    }
    seen.set(method.id, method.source);
  }
  return methods.sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}
