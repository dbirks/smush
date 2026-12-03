// protocol/capabilities/*.json -> packages/protocol/src/generated/capabilities.ts

import { compile } from "json-schema-to-typescript";
import type { CapabilityMethod } from "./inputs";
import { BANNER, GenerateError, asRecord, joinBlocks, pascal, tsJson } from "./json";
import { jsttOptions, smushResolver } from "./ts-schemas";
import { dedupe, splitDeclarations, type Declaration } from "./declarations";
import type { SchemaInput } from "./inputs";

/** Inline schemas we control the name of: strip title/$id so `name` wins. */
function prepareInline(schema: Record<string, unknown>): Record<string, unknown> {
  const copy: Record<string, unknown> = {};
  for (const key of Object.keys(schema).sort()) {
    if (key === "title" || key === "$id" || key === "$schema") continue;
    copy[key] = schema[key];
  }
  return copy;
}

function hasStructure(schema: Record<string, unknown>): boolean {
  for (const key of ["properties", "items", "anyOf", "oneOf", "allOf", "$ref", "$defs", "enum"]) {
    if (schema[key] !== undefined) return true;
  }
  return false;
}

async function compileInline(
  schema: unknown,
  name: string,
  label: string,
  fallback: string,
  options: Record<string, unknown>,
  seen: Map<string, { code: string; source: string }>,
): Promise<Declaration[]> {
  if (schema === undefined || schema === null) {
    return [{ kind: "type", name, text: `export type ${name} = ${fallback};` }];
  }
  const record = asRecord(schema);
  if (!hasStructure(record)) {
    const alias = record["type"] === "object" ? "Record<string, unknown>" : fallback;
    return [{ kind: "type", name, text: `export type ${name} = ${alias};` }];
  }
  let out: string;
  try {
    out = await compile(prepareInline(record) as never, name, options as never);
  } catch (cause) {
    throw new GenerateError(`capability ${label}: could not generate ${name}: ${(cause as Error).message}`);
  }
  return dedupe(seen, splitDeclarations(out).declarations, `capability ${label}`);
}

/** All generated TypeScript for the capability registry. */
export async function buildCapabilitiesModule(
  methods: readonly CapabilityMethod[],
  schemas: readonly SchemaInput[],
  schemasDir: string,
): Promise<string> {
  const options = jsttOptions({ cwd: schemasDir, resolver: smushResolver(schemas) });
  const blocks: string[] = [
    `${BANNER}\n// Source: protocol/capabilities/*.json\n// One entry per capability method; sorted by id. Unknown capabilities must fail closed\n// at runtime (see @smush/sdk), never fall back to a looser call signature.`,
  ];

  const seen = new Map<string, { code: string; source: string }>();
  const typeNames = new Map<string, string>();
  for (const method of methods) {
    const base = pascal(method.id);
    const argsName = `${base}Args`;
    const resultName = `${base}Result`;
    if (typeNames.has(argsName)) {
      throw new GenerateError(
        `capability ids ${typeNames.get(argsName)} and ${method.id} map to the same TS type name ${argsName}`,
      );
    }
    typeNames.set(argsName, method.id);
    blocks.push(
      `/** Args for capability \`${method.id}\` (v${String(method.record["version"] ?? 1)}, ${method.namespace} namespace). */\n` +
        (await compileInline(method.record["input"], argsName, method.id, "Record<string, unknown>", options, seen))
          .map((d) => d.text)
          .join("\n\n"),
    );
    blocks.push(
      `/** Result for capability \`${method.id}\`. */\n` +
        (await compileInline(method.record["output"], resultName, method.id, "unknown", options, seen))
          .map((d) => d.text)
          .join("\n\n"),
    );
  }

  if (methods.length > 0) {
    const mapEntries = methods.map(
      (m) =>
        `  ${JSON.stringify(m.id)}: { args: ${pascal(m.id)}Args; result: ${pascal(m.id)}Result };`,
    );
    blocks.push(`export interface CapabilityMap {\n${mapEntries.join("\n")}\n}`);
    const union = methods.map((m) => `\n  | ${JSON.stringify(m.id)}`).join("");
    blocks.push(`export type CapabilityId =${methods.length === 1 ? ` ${JSON.stringify(methods[0]!.id)}` : union};`);
  } else {
    blocks.push(
      `export interface CapabilityMap {\n  // No capability namespaces published yet; run \`pnpm sdk:generate\` after adding them.\n}`,
    );
    blocks.push(`export type CapabilityId = never;`);
  }

  const registry = methods.map((m) => ({ namespace: m.namespace, ...m.record }));
  if (registry.length === 0) {
    blocks.push(`export const capabilityRegistry = [] as const;`);
  } else {
    const entries = registry.map((record) => `  ${tsJson(record, 2)},`);
    blocks.push(`export const capabilityRegistry = [\n${entries.join("\n")}\n] as const;`);
  }
  return joinBlocks(blocks);
}
