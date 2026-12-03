// pnpm sdk:check — the generator in memory, diffed against the tree.
// Fails when a committed artifact is stale, when a capability id is duplicated,
// or when any protocol/*.json input is not valid JSON.

import { GenerateError } from "./lib/json";
import { buildOutputs, defaultRoot, diffOutputs } from "./lib/workspace";

const root = process.argv[2] === undefined ? defaultRoot() : process.argv[2]!;

try {
  const outputs = await buildOutputs(root);
  const { stale, errors } = diffOutputs(root, outputs);
  for (const message of errors) console.error(`sdk:check: ${message}`);
  for (const entry of stale) {
    console.error(`sdk:check: ${entry.reason === "missing" ? "missing" : "stale   "} ${entry.path}`);
  }
  if (stale.length > 0) {
    console.error(`sdk:check: ${stale.length} generated file(s) out of date — run pnpm sdk:generate`);
    process.exitCode = 1;
  } else if (errors.length > 0) {
    process.exitCode = 1;
  } else {
    console.log(`sdk:check: ${outputs.length} generated files up to date`);
  }
} catch (error) {
  const message = error instanceof GenerateError ? error.message : (error as Error).stack ?? String(error);
  console.error(`sdk:check failed: ${message}`);
  process.exitCode = 1;
}
