#!/usr/bin/env node
import { formatConformance, runConformance } from "./conformance.js";

const args = process.argv.slice(2);
const dir = args[0] === "--" ? args[1] : args[0];
if (!dir) {
  process.stderr.write("Usage: smush-conformance [--] <fixtures-dir>\n");
  process.exitCode = 1;
} else {
  try {
    const results = await runConformance(dir);
    process.stdout.write(`${formatConformance(results)}\n`);
    if (results.some((result) => !result.passed)) process.exitCode = 1;
  } catch (err) {
    process.stderr.write(`${String(err)}\n`);
    process.exitCode = 1;
  }
}
