// pnpm sdk:generate — regenerate every derived artifact from protocol/schemas
// and protocol/capabilities. Output is deterministic: run it twice, nothing changes.

import { GenerateError } from "./lib/json";
import { buildOutputs, defaultRoot, writeOutputs } from "./lib/workspace";

const root = process.argv[2] === undefined ? defaultRoot() : process.argv[2]!;

try {
  const outputs = await buildOutputs(root);
  const written = writeOutputs(root, outputs);
  for (const output of outputs) {
    const changed = written.some((w) => w.path === output.path);
    console.log(`${changed ? "wrote " : "ok    "} ${output.path}`);
  }
  if (written.length === 0) {
    console.log("all outputs already up to date");
  }
} catch (error) {
  const message = error instanceof GenerateError ? error.message : (error as Error).stack ?? String(error);
  console.error(`sdk:generate failed: ${message}`);
  process.exitCode = 1;
}
