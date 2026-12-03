// protocol/schemas/*.json -> packages/protocol/src/generated/schemas.ts

import { compile } from "json-schema-to-typescript";
import type { SchemaInput } from "./inputs";
import { BANNER, GenerateError, joinBlocks, tsJson } from "./json";
import { dedupe, splitDeclarations } from "./declarations";

/**
 * Custom $ref resolver: sibling schema files are read straight from the schema
 * directory, never over the network (the schemas declare https://smush.local
 * base URIs). Only refs whose last path segment matches a known file resolve.
 */
export function smushResolver(schemas: readonly SchemaInput[]) {
  const byName = new Map(schemas.map((s) => [s.file, s.text]));
  const nameOf = (url: string): string => {
    const withoutHash = url.split("#")[0] ?? "";
    return withoutHash.split("/").pop() ?? "";
  };
  return {
    order: 1,
    canRead: (file: { url: string }): boolean => byName.has(nameOf(file.url)),
    read: (file: { url: string }): string => {
      const text = byName.get(nameOf(file.url));
      if (text === undefined) throw new GenerateError(`unresolvable $ref ${file.url}`);
      return text;
    },
  };
}

export interface CompileOptions {
  cwd: string;
  resolver: { order: number; canRead: (file: { url: string }) => boolean; read: (file: { url: string }) => string };
}

export function jsttOptions(o: CompileOptions): Record<string, unknown> {
  return {
    cwd: o.cwd,
    bannerComment: "",
    unknownAny: true,
    declareExternallyReferenced: true,
    ignoreMinAndMaxItems: true,
    enableConstEnums: false,
    inferStringEnumKeysFromValues: false,
    additionalProperties: true,
    $refOptions: { resolve: { http: false, file: false, smush: o.resolver }, continueOnParse: false },
  };
}

/** Compile every schema into one TS file: types first, raw schema objects last. */
export async function buildSchemasModule(schemas: readonly SchemaInput[], schemasDir: string): Promise<string> {
  const options = jsttOptions({ cwd: schemasDir, resolver: smushResolver(schemas) });
  const blocks: string[] = [
    `${BANNER}\n// Source: protocol/schemas/*.json\n// Types derived from JSON Schema 2020-12; the raw schemas are exported as\n// \`schemas\` so runtime validators can derive allowlists from them.`,
  ];
  const seen = new Map<string, { code: string; source: string }>();
  for (const input of [...schemas].sort((a, b) => (a.file < b.file ? -1 : 1))) {
    let out: string;
    try {
      out = await compile(input.schema as never, input.id, options as never);
    } catch (cause) {
      throw new GenerateError(`${input.file}: json-schema-to-typescript failed: ${(cause as Error).message}`);
    }
    const { declarations } = splitDeclarations(out);
    const kept = dedupe(seen, declarations, input.file);
    if (kept.length === 0) continue;
    blocks.push(`// ---- ${input.file} ----\n${kept.map((d) => d.text).join("\n\n")}`);
  }
  const entries = [...schemas]
    .sort((a, b) => (a.id < b.id ? -1 : 1))
    .map((s) => `  ${JSON.stringify(s.id)}: ${tsJson(s.schema, 2)},`);
  blocks.push(
    `export const schemas = {\n${entries.join("\n")}\n} as const;\n\n` +
      `export type SchemaId = keyof typeof schemas;`,
  );
  return joinBlocks(blocks);
}
