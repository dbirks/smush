#!/usr/bin/env node
// R-01: fail the build when a QuickJS-NG pin moves without fixtures/engine-versions.json moving with it.
//
// The three runtime surfaces run three different QuickJS-NG versions, pinned in three different
// places (docs/ENGINE-VERSIONS.md). That drift is accepted, undocumented drift is not: this script
// reads each version back from its real source — it never contains a version number of its own —
// and compares the result with fixtures/engine-versions.json. Exit 1 with an actionable message
// when a source and the fixture disagree, or when a source cannot be read at all.
//
// Usage: node scripts/check-engine-versions.mjs [--repo=<path>]
// Pure parsers are exported for scripts/check-engine-versions.test.mjs.

import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const REPO_DEFAULT = path.resolve(HERE, '..');

/** Engine keys, in report order. */
export const ENGINES = ['native', 'preview', 'wasm'];

/** The only keys fixtures/engine-versions.json may contain. */
export const FIXTURE_KEYS = [...ENGINES, 'acceptedDrift'];

/** Version a QuickJS release tag carries (v-prefixed upstream, bare in fixtures). */
export function versionFromTag(tag) {
  const version = String(tag).trim().replace(/^v/i, '');
  if (!/^\d+\.\d+\.\d+$/.test(version)) {
    throw new Error(`not a QuickJS-NG release tag: ${JSON.stringify(tag)}`);
  }
  return version;
}

/**
 * Parse the key=value pin file the native fetch script reads
 * (engines/quickjs/VERSION). Later keys win; blank lines and unknown keys are kept.
 */
export function parseVersionPinFile(text) {
  const out = {};
  for (const line of String(text).split('\n')) {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith('#')) continue;
    const eq = trimmed.indexOf('=');
    if (eq < 1) continue;
    out[trimmed.slice(0, eq).trim()] = trimmed.slice(eq + 1).trim();
  }
  return out;
}

/**
 * Read one Go string constant out of a source file, e.g.
 * `parseGoStringConst(src, 'enginePinnedVersion')`. Matches `name = "value"`
 * in a const block as well as `name: "value"` in a composite literal.
 */
export function parseGoStringConst(text, name) {
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const re = new RegExp(`^[ \\t]*(?:(?:var|const|let)[ \\t]+)?${escaped}[ \\t]*[:=][ \\t]*"((?:[^"\\\\]|\\\\.)*)"[ \\t]*`, 'm');
  const match = re.exec(String(text));
  if (!match) throw new Error(`Go string constant ${name} not found`);
  return match[1].replace(/\\([nrt"\\])/g, (_, c) => ({ n: '\n', r: '\r', t: '\t', '"': '"', '\\': '\\' })[c]);
}

/** Extract a dependency version from a package.json text (dependencies/devDependencies). */
export function parsePackageJsonDeps(jsonText) {
  let parsed;
  try {
    parsed = JSON.parse(String(jsonText));
  } catch (err) {
    throw new Error(`package.json is not valid JSON: ${err.message}`);
  }
  return {
    ...(parsed?.devDependencies ?? {}),
    ...(parsed?.dependencies ?? {}),
  };
}

/**
 * Find the dependency that ships the QuickJS-NG WASM blob we execute, without naming it:
 * it is the direct dependency whose name mentions quickjs and a wasm file variant.
 */
export function findQuickjsWasmDependency(deps) {
  const candidates = Object.entries(deps).filter(
    ([name]) => /quickjs/i.test(name) && /wasm/i.test(name),
  );
  if (candidates.length !== 1) {
    const names = Object.keys(deps).filter((n) => /quickjs/i.test(n)).join(', ');
    throw new Error(
      `expected exactly one quickjs WASM dependency, found ${candidates.length} ` +
        `(quickjs deps in package.json: ${names || 'none'})`,
    );
  }
  const [name, specifier] = candidates[0];
  return { name, specifier };
}

/**
 * Read `specifier`/`version` for one dependency of one importer out of pnpm-lock.yaml
 * (lockfileVersion 9 `importers:` block, indentation-based, no YAML dependency).
 */
export function parsePnpmLockDependency(lockText, importer, depName) {
  const lines = String(lockText).split('\n');
  const keyPlain = `${depName}:`;
  const keyQuoted = `'${depName}':`;
  let inImporters = false;
  let blockIndent = -1;
  let depIndent = -1;
  const out = {};
  for (const line of lines) {
    if (!line.trim()) continue;
    const indent = line.length - line.trimStart().length;
    const body = line.trim();
    if (indent === 0) {
      inImporters = body === 'importers:';
      blockIndent = -1;
      depIndent = -1;
      continue;
    }
    if (!inImporters) continue;
    if (blockIndent === -1) {
      if (body === `${importer}:`) blockIndent = indent;
      continue;
    }
    if (indent <= blockIndent) break; // next importer
    if (depIndent === -1) {
      if (body === keyPlain || body === keyQuoted) depIndent = indent;
      continue;
    }
    if (indent <= depIndent) break; // next dependency
    for (const field of ['specifier', 'version']) {
      if (body.startsWith(`${field}:`)) out[field] = body.slice(field.length + 1).trim();
    }
  }
  if (blockIndent === -1) throw new Error(`pnpm-lock.yaml has no importer ${importer}`);
  if (depIndent === -1) throw new Error(`pnpm-lock.yaml: ${importer} does not depend on ${depName}`);
  for (const field of ['specifier', 'version']) {
    if (!out[field]) throw new Error(`pnpm-lock.yaml: no ${field} for ${depName} in ${importer}`);
  }
  // A peer-suffixed or aliased resolution looks like `1.2.3_peer@1` or `/name@1.2.3`; keep the plain version.
  out.version = out.version.split('_')[0].replace(/^\//, '');
  return out;
}

/**
 * Pull the engine version out of a QuickJS binary: the version literal is emitted as its
 * own NUL-delimited string in rodata (NUL + X.Y.Z + NUL). Requires exactly one such token so an
 * unexpected second candidate fails loudly instead of guessing.
 */
export function engineVersionFromBinary(bytes) {
  const text = Buffer.isBuffer(bytes) ? bytes.toString('latin1') : String(bytes);
  const found = [...text.matchAll(/\0(\d+\.\d+\.\d+)\0/g)].map((m) => m[1]);
  const unique = [...new Set(found)];
  if (unique.length === 0) {
    throw new Error('no NUL-delimited version string found in the engine binary');
  }
  if (unique.length > 1) {
    throw new Error(`engine binary reports ${unique.length} candidate versions: ${unique.join(', ')}`);
  }
  return unique[0];
}

/** Read fixtures/engine-versions.json: three versions plus a one-sentence drift note. */
export function parseFixture(jsonText) {
  let parsed;
  try {
    parsed = JSON.parse(String(jsonText));
  } catch (err) {
    throw new Error(`fixtures/engine-versions.json is not valid JSON: ${err.message}`);
  }
  const keys = Object.keys(parsed ?? {});
  const missing = FIXTURE_KEYS.filter((k) => !keys.includes(k));
  const extra = keys.filter((k) => !FIXTURE_KEYS.includes(k));
  if (missing.length) throw new Error(`fixtures/engine-versions.json is missing ${missing.join(', ')}`);
  if (extra.length) throw new Error(`fixtures/engine-versions.json has unknown keys ${extra.join(', ')}`);
  for (const engine of ENGINES) {
    if (typeof parsed[engine] !== 'string' || !/^\d+\.\d+\.\d+$/.test(parsed[engine])) {
      throw new Error(`fixtures/engine-versions.json: ${engine} must be "X.Y.Z", got ${JSON.stringify(parsed[engine])}`);
    }
  }
  const drift = String(parsed.acceptedDrift).trim();
  if (drift.length < 20) {
    throw new Error('fixtures/engine-versions.json: acceptedDrift must be a sentence explaining the drift');
  }
  return parsed;
}

/**
 * Compare recorded fixture versions with what the sources say.
 * `found` maps engine -> { version, source }; an engine may instead carry `{ error }`.
 * Returns `{ ok, problems }` with human-readable problem strings.
 */
export function compare(found, fixture) {
  const problems = [];
  for (const engine of ENGINES) {
    const entry = found[engine];
    if (!entry) {
      problems.push(`${engine}: no source was read`);
      continue;
    }
    if (entry.error) {
      problems.push(`${engine}: cannot read its pin (${entry.source}): ${entry.error}`);
      continue;
    }
    if (entry.version !== fixture[engine]) {
      problems.push(
        `${engine}: ${entry.source} says ${entry.version} but fixtures/engine-versions.json says ` +
          `${fixture[engine]} — if the change is intended, update fixtures/engine-versions.json ` +
          `and docs/ENGINE-VERSIONS.md; otherwise revert the pin`,
      );
      continue;
    }
    for (const check of entry.crossChecks ?? []) {
      if (!check.ok) problems.push(`${engine}: ${check.message}`);
    }
  }
  return { ok: problems.length === 0, problems };
}

/** Read the three sources from a repository tree. Missing files become `{ error }` entries. */
export function collect(repo, { readFileSync = (p) => fs.readFileSync(p) } = {}) {
  const rel = (p) => path.join(repo, p);
  const text = (p) => readFileSync(rel(p)).toString('utf8');
  // fn returns a version string, or { version, source?, crossChecks? }.
  const read = (source, fn) => {
    try {
      const out = fn();
      if (typeof out === 'string') return { version: out, source };
      return { version: out.version, source: out.source ?? source, crossChecks: out.crossChecks };
    } catch (err) {
      return { error: err.message, source };
    }
  };

  const found = {};

  found.native = read('engines/quickjs/VERSION tag', () => {
    const pin = parseVersionPinFile(text('engines/quickjs/VERSION'));
    if (pin.name !== 'quickjs-ng') throw new Error(`pin file names ${JSON.stringify(pin.name)}`);
    if (!pin.sha256) throw new Error('pin file has no sha256');
    if (!/^(?:https:\/\/)?github\.com\/quickjs-ng\/quickjs\/releases\/download\/v/.test(pin.url ?? '')) {
      throw new Error(`pin url is not a quickjs-ng release download: ${JSON.stringify(pin.url)}`);
    }
    return versionFromTag(pin.tag);
  });

  found.wasm = read('internal/backend/wasm/engine.go enginePinnedVersion', () => {
    const go = text('internal/backend/wasm/engine.go');
    const version = versionFromTag(parseGoStringConst(go, 'enginePinnedVersion'));
    const modulePath = parseGoStringConst(go, 'engineDepModule');
    const depVersion = parseGoStringConst(go, 'engineDepVersionPinned');
    const goMod = text('go.mod');
    const line = goMod.split('\n').map((l) => l.trim()).find((l) => l.startsWith(`${modulePath} `));
    const crossChecks = [];
    if (!line) {
      crossChecks.push({ ok: false, message: `go.mod does not require ${modulePath} (engine.go pins ${depVersion})` });
    } else {
      const got = line.slice(modulePath.length).trim();
      crossChecks.push({
        ok: got === depVersion,
        message: `engine.go engineDepVersionPinned is ${depVersion} but go.mod requires ${modulePath} ${got} — update both`,
      });
    }
    return { version, crossChecks };
  });

  found.preview = read('packages/preview QuickJS WASM', () => {
    const deps = parsePackageJsonDeps(text('packages/preview/package.json'));
    const dep = findQuickjsWasmDependency(deps);
    const lock = parsePnpmLockDependency(text('pnpm-lock.yaml'), 'packages/preview', dep.name);
    const crossChecks = [{
      // A registry pin locks to itself; a vendored `file:./x.tgz` pin (ADR-0033 preview build) locks to the
      // same file spelled relative to the workspace root (`file:packages/preview/x.tgz`).
      ok: lock.specifier === dep.specifier && (lock.version === lock.specifier ||
        (dep.specifier.startsWith('file:./') && lock.version === `file:packages/preview/${dep.specifier.slice('file:./'.length)}`)),
      message: `packages/preview/package.json asks for ${dep.name}@${dep.specifier} but pnpm-lock.yaml resolves ` +
        `${lock.specifier}/${lock.version} — the engine version above was read from the locked resolution`,
    }];
    const binary = readQuickjsWasmBinary(repo, dep.name, readFileSync);
    return {
      version: engineVersionFromBinary(binary.bytes),
      crossChecks,
      source: `${binary.path} (via ${dep.name}@${lock.version})`,
    };
  });

  return found;
}

/**
 * Locate the preview engine binary: the installed npm copy is authoritative, a copy left in the
 * vite build output (packages/preview/dist/assets) is only used when nothing is installed, so a
 * stale build can neither mask nor fake a pin change.
 */
export function readQuickjsWasmBinary(repo, depName, readFileSync = (p) => fs.readFileSync(p)) {
  const installed = [
    path.join('node_modules', depName, 'dist', 'emscripten-module.wasm'),
    path.join('packages', 'preview', 'node_modules', depName, 'dist', 'emscripten-module.wasm'),
  ];
  const built = [];
  const previewAssets = path.join(repo, 'packages', 'preview', 'dist', 'assets');
  try {
    for (const name of fs.readdirSync(previewAssets).sort()) {
      if (/^emscripten-module-.*\.wasm$/.test(name)) {
        built.push(path.join('packages', 'preview', 'dist', 'assets', name));
      }
    }
  } catch {
    // no preview build in this tree
  }

  const readable = [];
  for (const rel of installed.filter((r) => fs.existsSync(path.join(repo, r)))) {
    readable.push({ rel, bytes: readFileSync(path.join(repo, rel)) });
  }
  const source = readable.length > 0 ? 'installed' : 'built';
  if (readable.length === 0) {
    for (const rel of built.filter((r) => fs.existsSync(path.join(repo, r)))) {
      readable.push({ rel, bytes: readFileSync(path.join(repo, rel)) });
    }
  }
  if (readable.length === 0) {
    throw new Error(
      `no QuickJS WASM binary found (looked for ${installed.concat(built).join(', ')}); ` +
        'run `pnpm install` in the repo root — the check cannot verify the preview engine without it',
    );
  }
  const versions = new Map();
  for (const item of readable) {
    try {
      versions.set(item.rel, engineVersionFromBinary(item.bytes));
    } catch (err) {
      throw new Error(`${item.rel}: ${err.message}`);
    }
  }
  const distinct = [...new Set(versions.values())];
  if (distinct.length > 1) {
    const detail = [...versions].map(([rel, ver]) => `${ver} (${rel})`).join(' vs ');
    throw new Error(`${source} preview engine copies disagree: ${detail}`);
  }
  const first = readable[0];
  return {
    bytes: first.bytes,
    path: source === 'installed' ? first.rel : `${first.rel} [build output; run pnpm install for the installed copy]`,
  };
}

export function parseArgs(argv) {
  const opts = { repo: REPO_DEFAULT };
  for (const arg of argv) {
    const match = /^--repo=(.*)$/.exec(arg);
    if (!match) throw new Error(`unknown argument ${arg} (only --repo=<path> is accepted)`);
    opts.repo = path.resolve(match[1]);
  }
  return opts;
}

export function main(argv = process.argv.slice(2)) {
  const { repo } = parseArgs(argv);
  let fixture;
  try {
    fixture = parseFixture(fs.readFileSync(path.join(repo, 'fixtures', 'engine-versions.json'), 'utf8'));
  } catch (err) {
    console.error(`check-engine-versions: ${err.message}`);
    return 1;
  }
  const found = collect(repo);
  for (const engine of ENGINES) {
    const entry = found[engine];
    console.log(
      `${engine.padEnd(7)} ${(entry.version ?? 'unreadable').padEnd(8)} ${entry.source}` +
        (entry.error ? `  <- ${entry.error}` : ''),
    );
  }
  console.log(`drift note: ${fixture.acceptedDrift}`);
  const { ok, problems } = compare(found, fixture);
  for (const problem of problems) console.error(`check-engine-versions: ${problem}`);
  if (!ok) return 1;
  console.log(`check-engine-versions: ${ENGINES.length}/${ENGINES.length} engine pins match fixtures/engine-versions.json`);
  return 0;
}

if (process.argv[1] && path.resolve(process.argv[1]) === path.resolve(fileURLToPath(import.meta.url))) {
  process.exit(main());
}
