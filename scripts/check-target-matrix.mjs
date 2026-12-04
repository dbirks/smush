#!/usr/bin/env node
// SDK-07: compare advertised targets with the host dispatch tables.
import { readFileSync, readdirSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const id = '[a-z][a-zA-Z]*\\.[a-z][a-zA-Z]*';
const strings = (text) => [...text.matchAll(new RegExp(`"(${id})"`, 'g'))].map((m) => m[1]);
function nonempty(values, label) {
  if (!values.length) throw new Error(`${label}: no methods extracted; check source format`);
  return new Set(values);
}

export function extractApple(source) {
  const start = source.search(/switch\s+request\.method\s*\{/);
  if (start < 0) throw new Error('Apple: handle dispatch switch not found');
  // Case labels begin at the switch indentation; nested switches are deeper.
  const body = source.slice(start);
  const labels = [...body.matchAll(/^        case\s+((?:"[^"]+"\s*,?\s*)+):/gm)];
  const end = body.search(/^        default\s*:/m);
  if (end < 0) throw new Error('Apple: dispatch default not found');
  return nonempty(labels.filter((m) => m.index < end).flatMap((m) => strings(m[1])), 'Apple');
}

export function extractAndroid(source) {
  const match = source.match(/\b(?:private\s+)?val\s+SUPPORTED\s*=\s*setOf\s*\(([\s\S]*?)\)/);
  if (!match) throw new Error('Android: SUPPORTED set not found');
  return nonempty(strings(match[1]), 'Android');
}

// Registered provider imports determine which files contribute methods. The current providers
// declare literal id properties, db's method helper, and log's makeLogMethod factory.
export function extractPreview(index, readProvider, host = '') {
  const imports = new Map();
  for (const m of index.matchAll(/import\s*\{([^}]+)\}\s*from\s*["']\.\/([^"']+)\.js["']/g)) {
    for (const name of m[1].split(',')) imports.set(name.trim(), m[2]);
  }
  const registered = [...index.matchAll(/(?:^|\n)\s*register\(\s*(\w+)/g)].map((m) => m[1]);
  if (!registered.length) throw new Error('Preview: no provider registrations found');
  const methods = [];
  for (const symbol of registered) {
    const file = imports.get(symbol);
    if (!file) throw new Error(`Preview: cannot resolve registered provider ${symbol}`);
    const source = readProvider(file);
    const found = [
      ...[...source.matchAll(new RegExp(`\\bid\\s*:\\s*"(${id})"`, 'g'))].map((m) => m[1]),
      ...[...source.matchAll(new RegExp(`\\bmethod\\(\\s*"(${id})"`, 'g'))].map((m) => m[1]),
    ];
    if (/id\s*:\s*`log\.\$\{level\}`/.test(source)) {
      found.push(...[...source.matchAll(/\bmakeLogMethod\(\s*"([a-z]+)"\s*\)/g)].map((m) => `log.${m[1]}`));
    }
    if (!found.length) throw new Error(`Preview: no methods extracted from registered provider ${symbol} (${file})`);
    methods.push(...found);
  }
  // Explicit bridge method dispatches in host.ts, if present; message-type cases are excluded.
  for (const m of host.matchAll(new RegExp(`\\b(?:msg\\.)?method\\s*===?\\s*"(${id})"`, 'g'))) methods.push(m[1]);
  return nonempty(methods, 'Preview');
}

export function compare(methods, hosts, gaps) {
  const errors = [], warnings = [], counts = {};
  for (const target of Object.keys(hosts)) counts[target] = { claimed: 0, implemented: 0, gaps: 0 };
  for (const [name, targets] of methods) {
    for (const [target, implemented] of Object.entries(hosts)) {
      const claimed = targets.includes(target), has = implemented.has(name), gap = gaps[name]?.[target];
      if (claimed) counts[target].claimed++;
      if (has) counts[target].implemented++;
      if (gap && claimed && !has) counts[target].gaps++;
      if (claimed && !has && !gap) errors.push(`${name} / ${target}: claimed but not implemented`);
      if (has && !claimed) warnings.push(`${name} / ${target}: implemented but not claimed`);
    }
  }
  for (const [name, targets] of Object.entries(gaps)) {
    if (!targets || typeof targets !== 'object' || Array.isArray(targets) || !Object.keys(targets).length) { errors.push(`${name}: invalid gap entry`); continue; }
    for (const [target, reason] of Object.entries(targets)) {
      if (typeof reason !== 'string' || !reason.trim()) errors.push(`${name} / ${target}: gap needs a reason and owner task`);
      if (!methods.has(name) || !Object.hasOwn(hosts, target) || !methods.get(name).includes(target)) errors.push(`${name} / ${target}: gap does not match a claimed target`);
      else if (hosts[target].has(name)) errors.push(`${name} / ${target}: remove the stale gap entry`);
    }
  }
  for (const [target, implemented] of Object.entries(hosts)) {
    for (const name of implemented) if (!methods.has(name)) warnings.push(`${name} / ${target}: implemented but not in registry`);
  }
  return { errors, warnings, counts };
}

function main() {
  const read = (p) => readFileSync(join(root, p), 'utf8');
  const dir = join(root, 'protocol/capabilities');
  const methods = new Map();
  for (const file of readdirSync(dir).filter((f) => f.endsWith('.json') && !['catalog.json', 'target-gaps.json'].includes(f)).sort()) {
    const doc = JSON.parse(readFileSync(join(dir, file), 'utf8'));
    if (!Array.isArray(doc.methods) || !doc.methods.length) throw new Error(`${file}: no registry methods`);
    for (const method of doc.methods) {
      if (typeof method.id !== 'string' || !Array.isArray(method.targets) || methods.has(method.id)) throw new Error(`${file}: invalid or duplicate method ${method.id}`);
      methods.set(method.id, method.targets);
    }
  }
  if (!methods.size) throw new Error('No registry methods found');
  const apple = extractApple(read('clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift'));
  const android = extractAndroid(read('clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt'));
  const preview = extractPreview(read('packages/preview/src/providers/index.ts'), (f) => read(`packages/preview/src/providers/${f}.ts`), read('packages/preview/src/host.ts'));
  const gaps = JSON.parse(read('protocol/target-gaps.json'));
  const { errors, warnings, counts } = compare(methods, { watchos: apple, ios: apple, android, preview }, gaps);
  console.log('Target     Claimed  Implemented  Accepted gaps');
  for (const [target, c] of Object.entries(counts)) console.log(`${target.padEnd(10)} ${String(c.claimed).padStart(7)} ${String(c.implemented).padStart(12)} ${String(c.gaps).padStart(14)}`);
  for (const warning of warnings) console.warn(`WARNING: ${warning}`);
  for (const error of errors) console.error(`ERROR: ${error}`);
  if (errors.length) process.exitCode = 1;
  else console.log('target-matrix: OK');
}
if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try { main(); } catch (error) { console.error(`target-matrix: ${error.message}`); process.exitCode = 1; }
}
