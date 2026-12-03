// protocol/capabilities/catalog.json and docs/sdk/capabilities.md.

import type { CapabilityMethod } from "./inputs";
import { BANNER_MD, asRecord, canonicalJson, pascal, readString, readStringArray } from "./json";

export const CATALOG_FIELDS = [
  "id",
  "version",
  "grant",
  "targets",
  "location",
  "interaction",
  "offline",
  "sensitive",
  "description",
] as const;

function grantOf(method: CapabilityMethod): string | null {
  const value = method.record["grant"];
  if (value === null) return null;
  return readString(value);
}

/** Compact machine-readable catalog for agents (SDK-06): one object per method, sorted by id. */
export function buildCatalog(methods: readonly CapabilityMethod[]): string {
  const rows = methods.map((m) => {
    const record = m.record;
    return {
      id: m.id,
      version: record["version"],
      grant: grantOf(m),
      targets: readStringArray(record["targets"]),
      location: readString(record["location"]),
      interaction: readString(record["interaction"]),
      offline: readString(record["offline"]),
      sensitive: record["sensitive"],
      description: readString(record["description"]),
    };
  });
  return `${canonicalJson(rows)}\n`;
}

function cell(value: unknown): string {
  if (value === null || value === undefined) return "—";
  if (Array.isArray(value)) return value.map((v) => `\`${String(v)}\``).join(", ");
  if (typeof value === "object") return `\`${canonicalJson(value).replace(/\s+/gu, " ")}\``;
  if (typeof value === "string") return value.replace(/\|/gu, "\\|").replace(/\n/gu, " ");
  return `\`${String(value)}\``;
}

function methodSection(method: CapabilityMethod): string {
  const record = method.record;
  const errors = readStringArray(record["errors"]);
  const lines = [
    `### \`${method.id}\` — ${readString(record["description"])}`,
    "",
    "| Field | Value |",
    "|---|---|",
    `| id | \`${method.id}\` |`,
    `| version | ${cell(record["version"])} |`,
    `| grant | ${cell(grantOf(method))} |`,
    `| targets | ${cell(record["targets"])} |`,
    `| location | ${cell(record["location"])} |`,
    `| interaction | ${cell(record["interaction"])} |`,
    `| offline | ${cell(record["offline"])} |`,
    `| timeoutMs | ${cell(record["timeoutMs"])} |`,
    `| sensitive | ${cell(record["sensitive"])} |`,
    `| idempotent | ${cell(record["idempotent"])} |`,
    record["consent"] === undefined ? null : `| consent | ${cell(record["consent"])} |`,
    record["limits"] === undefined ? null : `| limits | ${cell(record["limits"])} |`,
    record["deprecated"] === undefined ? null : `| deprecated | ${cell(record["deprecated"])} |`,
    `| errors | ${errors.length === 0 ? "—" : errors.map((e) => `\`${e}\``).join(", ")} |`,
    "",
    `Generated TypeScript: see \`${pascal(method.id)}Args\` and \`${pascal(method.id)}Result\` in \`packages/protocol/src/generated/capabilities.ts\`.`,
    "",
  ].filter((line): line is string => line !== null);

  const input = record["input"];
  lines.push("Args schema:", "", "```json", canonicalJson(asRecord(input)), "```", "");
  const output = record["output"];
  lines.push("Result schema:", "", "```json", canonicalJson(asRecord(output)), "```", "");

  const examples = record["examples"];
  if (Array.isArray(examples) && examples.length > 0) {
    lines.push("Example:", "", "```json", canonicalJson(examples), "```", "");
  }
  return lines.join("\n");
}

/** Human capability reference (SDK-06), one section per namespace file. */
export function buildCapabilityDocs(methods: readonly CapabilityMethod[]): string {
  const namespaces = new Map<string, { description: string; methods: CapabilityMethod[] }>();
  for (const method of methods) {
    const existing = namespaces.get(method.namespace);
    if (existing === undefined) {
      namespaces.set(method.namespace, {
        description: method.namespaceDescription,
        methods: [method],
      });
    } else {
      existing.methods.push(method);
    }
  }
  const lines = [
    BANNER_MD,
    "",
    "# Smush capability reference",
    "",
    "Generated from `protocol/capabilities/*.json` by `pnpm sdk:generate`.",
    `Every method is a bridge call: \`{v:1, requestId, method, methodVersion, args}\` in,`,
    "`{v:1, requestId, ok, result|error}` out (see `docs/ARCHITECTURE.md` §6.1).",
    "The compact machine-readable version is `protocol/capabilities/catalog.json`.",
    "",
    `Total methods: ${String(methods.length)}.`,
    "",
  ];
  for (const namespace of [...namespaces.keys()].sort()) {
    const group = namespaces.get(namespace)!;
    lines.push(`## ${namespace}`, "", group.description, "");
    for (const method of group.methods) {
      lines.push(methodSection(method));
    }
  }
  if (methods.length === 0) {
    lines.push("_No capability namespaces published yet._", "");
  }
  return `${lines.join("\n").replace(/\n+$/u, "")}\n`;
}
