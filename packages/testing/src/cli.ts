#!/usr/bin/env node
import { runConformance } from "./conformance.js";
const dir = process.argv[2] === "--" ? process.argv[3] : process.argv[2];
if (!dir) { process.stderr.write("Usage: smush-conformance <fixtures-dir>\n"); process.exitCode = 1; }
else { try { const results = await runConformance(dir); if (results.some(r => !r.passed)) process.exitCode = 1; } catch (err) { process.stderr.write(`${String(err)}\n`); process.exitCode = 1; } }
