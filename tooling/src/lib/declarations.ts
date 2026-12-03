// Split json-schema-to-typescript output into top-level declarations so several
// compiled schemas can be concatenated into one file without duplicate names.

import { GenerateError } from "./json";

export interface Declaration {
  kind: string;
  name: string;
  text: string;
}

const DECL_START = /^export\s+(interface|type|const|enum)\s+([A-Za-z0-9_$]+)/u;

function endsWith(text: string, suffix: string): boolean {
  return text.trimEnd().endsWith(suffix);
}

function isTopLevelComment(line: string): boolean {
  return line.startsWith("/**") || line.startsWith(" *") || line === " */" || line.startsWith("//");
}

/** Strip string literals and comments so brace counting is not fooled by them. */
function stripForDepth(line: string): string {
  return line
    .replace(/"(?:[^"\\]|\\.)*"/gu, '""')
    .replace(/'(?:[^'\\]|\\.)*'/gu, "''")
    .replace(/\/\*.*?\*\//gu, "")
    .replace(/\/\/.*$/gu, "");
}

function depthDelta(line: string): number {
  const text = stripForDepth(line);
  let delta = 0;
  for (const char of text) {
    if (char === "{" || char === "[" || char === "(") delta += 1;
    else if (char === "}" || char === "]" || char === ")") delta -= 1;
  }
  return delta;
}

/** Top-level declarations in source order, each with its preceding doc comment. */
export function splitDeclarations(compiled: string): { declarations: Declaration[]; preamble: string } {
  const lines = compiled.replace(/\s+$/u, "").split("\n");
  const declarations: Declaration[] = [];
  const pending: string[] = [];
  const preamble: string[] = [];
  let open: Declaration | undefined;
  let depth = 0;
  for (const line of lines) {
    const start = DECL_START.exec(line);
    if (start !== null && depth === 0 && open === undefined) {
      open = { kind: start[1]!, name: start[2]!, text: [...pending, line].join("\n") };
      pending.length = 0;
      depth = depthDelta(line);
      if (depth === 0 && endsWith(stripForDepth(line), ";")) {
        declarations.push(open);
        open = undefined;
      }
      continue;
    }
    if (open !== undefined) {
      open.text += `\n${line}`;
      depth += depthDelta(line);
      const code = stripForDepth(line);
      if (depth <= 0 && (endsWith(code, ";") || (open.kind !== "type" && endsWith(code, "}")))) {
        declarations.push(open);
        open = undefined;
        depth = 0;
      }
      continue;
    }
    if (isTopLevelComment(line)) {
      pending.push(line);
      continue;
    }
    if (line.trim() === "") continue;
    preamble.push(line);
  }
  if (open !== undefined) declarations.push(open);
  if (pending.length > 0) preamble.push(...pending);
  return { declarations, preamble: preamble.join("\n").trim() };
}

function codeOf(text: string): string {
  return text
    .split("\n")
    .filter((line) => !isTopLevelComment(line))
    .join("\n")
    .trim();
}

/**
 * Register declarations from `source`; identical re-declarations (two schemas
 * referencing the same sub-schema) are dropped, conflicting ones fail the build.
 */
export function dedupe(
  seen: Map<string, { code: string; source: string }>,
  declarations: readonly Declaration[],
  source: string,
): Declaration[] {
  const kept: Declaration[] = [];
  for (const declaration of declarations) {
    const code = codeOf(declaration.text);
    const previous = seen.get(declaration.name);
    if (previous === undefined) {
      seen.set(declaration.name, { code, source });
      kept.push(declaration);
      continue;
    }
    if (previous.code === code) continue;
    throw new GenerateError(
      `${source}: type ${declaration.name} was already generated from ${previous.source} with a different shape; ` +
        `give the two schema definitions distinct names so every generated type name is unique`,
    );
  }
  return kept;
}
