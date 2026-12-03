#!/usr/bin/env node
// Dependency license audit + SBOM generation for Smush (T-02, AC-20, P-02).
//
//   node scripts/license-audit.mjs                 human report, exit 1 on disallowed licenses
//   node scripts/license-audit.mjs --json          machine-readable report
//   node scripts/license-audit.mjs --markdown      docs/THIRD-PARTY.md body
//   node scripts/license-audit.mjs --sbom sbom.json  CycloneDX-ish SBOM (also audits)
//
// Go: `go list -m -json all`, licenses read from LICENSE/COPYING files in the module cache
// (missing dirs are fetched with `go mod download -json <mod>@<ver>`, which does not touch
// go.mod/go.sum). No go-licenses dependency.
// JS: `pnpm licenses list --json` plus the workspace manifests for direct-dependency scoping.
// Engine: QuickJS-NG pin in engines/quickjs/VERSION.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';

const repo = execFileSync('git', ['rev-parse', '--show-toplevel'], { encoding: 'utf8' }).trim();

// Licenses we distribute against. MPL-2.0 and BlueOak-1.0.0 are copyleft-weak/permissive
// hybrids that are file-level or public-domain-like; they pass but are always annotated.
// Copyleft families (GPL/AGPL/LGPL/SSPL) are always rejected; everything below the line is a
// permissive or public-domain-like license we reviewed for this dependency set.
const ALLOWED = new Set([
  'MIT', 'Apache-2.0', 'BSD-2-Clause', 'BSD-3-Clause', 'BSD-1-Clause', 'ISC', '0BSD',
  'Unlicense', 'MPL-2.0', 'BlueOak-1.0.0', 'Zlib', 'Python-2.0', 'PSF-2.0',
]);
const NOTE = new Set(['MPL-2.0', 'BlueOak-1.0.0', 'Unlicense', 'Python-2.0', 'PSF-2.0', 'Zlib']);
const BANNED_HINTS = ['GPL', 'AGPL', 'LGPL', 'SSPL'];

const args = process.argv.slice(2);
const has = (f) => args.includes(f);
const valueOf = (f) => {
  const i = args.indexOf(f);
  if (i >= 0 && args[i + 1] && !args[i + 1].startsWith('-')) return args[i + 1];
  const eq = args.find((a) => a.startsWith(`${f}=`));
  return eq ? eq.slice(f.length + 1) : null;
};
const wantJson = has('--json');
const wantMarkdown = has('--markdown');
const sbomPath = valueOf('--sbom');

function run(cmd, cmdArgs, optional = false) {
  try {
    return execFileSync(cmd, cmdArgs, { cwd: repo, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024 });
  } catch (err) {
    if (optional) return '';
    throw err;
  }
}

// ---------- license text detection (Go modules) ----------

const LICENSE_FILE_ORDER = [
  /^license$/i, /^license\.(txt|md|rst)$/i, /^copying$/i, /^copying\.txt$/i, /^licence$/i,
  /^licen[cs]e\..*$/i, /^copying\..*$/i, /^unlicen[cs]e$/i, /^copying left$/i,
];

function licenseCandidates(dir) {
  let entries = [];
  try { entries = fs.readdirSync(dir); } catch { return []; }
  const found = [];
  for (const re of LICENSE_FILE_ORDER) {
    for (const e of entries) {
      if (re.test(e) && fs.statSync(path.join(dir, e)).isFile()) found.push(path.join(dir, e));
    }
    if (found.length) return found; // most canonical name wins
  }
  return [];
}

function detectLicenseText(full) {
  // The title block is decisive; whole-text scans false-positive because e.g. the MPL-2.0
  // "Copyleft Compatibility" definition name-drops the GNU Affero GPL.
  const header = detect(full.slice(0, 600), true);
  return header === 'UNKNOWN' ? detect(full) : header;
}

function detect(text) {
  const t = text.replace(/\s+/g, ' ');
  const has = (re) => re.test(t);
  if (has(/GNU AFFERO GENERAL PUBLIC LICENSE/i)) return 'AGPL-3.0-or-later';
  if (has(/GNU LESSER GENERAL PUBLIC LICENSE|GNU LESSER\/LIBRARY GENERAL PUBLIC LICENSE/i)) return 'LGPL-2.1-or-later';
  if (has(/GNU GENERAL PUBLIC LICENSE/i)) return has(/version 3/i) ? 'GPL-3.0-or-later' : 'GPL-2.0-or-later';
  if (has(/SERVER SIDE PUBLIC LICENSE/i)) return 'SSPL-1.0';
  if (has(/MOZILLA PUBLIC LICENSE[^.]{0,40}version 2\.0/i)) return 'MPL-2.0';
  if (has(/MOZILLA PUBLIC LICENSE,? Version 1\.1/i)) return 'MPL-1.1';
  if (has(/APACHE LICENSE[, ]+VERSION 2\.0|VERSION 2\.0, JANUARY 2004/i)) return 'Apache-2.0';
  if (has(/free and unencumbered software released into the public domain/i)) return 'Unlicense';
  if (has(/CC0 1\.0 UNIVERSAL|Creative Commons CC0 1\.0/i)) return 'CC0-1.0';
  if (has(/BOOST SOFTWARE LICENSE/i)) return 'BSL-1.0';
  if (has(/zlib\.org\/license|This software is provided .?as-is.? and any/i)) return 'Zlib';
  if (has(/permission is hereby granted, free of charge/i)) return 'MIT';
  if (has(/with or without fee is hereby granted/i)) {
    return has(/provided that the above copyright notice/i) ? 'ISC' : '0BSD';
  }
  if (has(/neither the name of.{0,160}nor the names of|may not be used to endorse/i)) return 'BSD-3-Clause';
  if (has(/redistributions? (of source code )?must (retain|reproduce)/i)) {
    return has(/either the name of the copyright holders|redistributions of source code must retain/i) ? 'BSD-3-Clause' : 'BSD-2-Clause';
  }
  if (has(/MIT license|SPDX-License-Identifier: MIT/i)) return 'MIT';
  if (has(/SPDX-License-Identifier: Apache-2\.0/i)) return 'Apache-2.0';
  if (has(/SPDX-License-Identifier: BSD-3-Clause/i)) return 'BSD-3-Clause';
  if (has(/SPDX-License-Identifier: BSD-2-Clause/i)) return 'BSD-2-Clause';
  if (has(/SPDX-License-Identifier: ISC/i)) return 'ISC';
  return 'UNKNOWN';
}

// Purpose strings for the notices file; unknown entries fall back to their role in the build list.
const GO_PURPOSES = {
  'github.com/BurntSushi/toml': 'smush.toml parsing',
  'github.com/evanw/esbuild': 'Go-API bundler for app builds (ARCHITECTURE §8)',
  'github.com/fastschema/qjs': 'QuickJS-NG Go binding (backend engine spike, ADR-0002)',
  'github.com/go-jose/go-jose/v4': 'JWK thumbprints and DPoP JWS verification',
  'github.com/google/uuid': 'UUIDv7 identifiers',
  'github.com/gowebpki/jcs': 'RFC 8785 canonical manifest bytes',
  'github.com/santhosh-tekuri/jsonschema/v6': 'wire-schema validation',
  'github.com/spf13/cobra': 'CLI command tree',
  'github.com/spf13/pflag': 'CLI flags (cobra dependency)',
  'github.com/tetratelabs/wazero': 'WASM backend sandbox',
  'golang.org/x/crypto': 'Argon2id password hashing',
  'golang.org/x/sys': 'platform syscalls (pure Go)',
  'golang.org/x/text': 'text/Unicode support (transitive)',
  'modernc.org/sqlite': 'pure-Go SQLite driver (driver name "sqlite")',
  'github.com/inconshreveable/mousetrap': 'cobra Windows helper (transitive)',
};

const goModCache = run('go', ['env', 'GOMODCACHE']).trim();

function escapePath(p) {
  return p.replace(/[A-Z]/g, (c) => `!${c.toLowerCase()}`);
}

function goModuleLicense(dir) {
  const files = licenseCandidates(dir);
  for (const f of files) {
    const text = fs.readFileSync(f, 'utf8').slice(0, 200000);
    const id = detectLicenseText(text);
    if (id !== 'UNKNOWN') return id;
  }
  // Some modules ship a LICENSES/ dir (REUSE layout) or a NOTICE with the identifier.
  for (const rel of ['LICENSES', 'licenses']) {
    const d = path.join(dir, rel);
    if (fs.existsSync(d)) {
      const ids = fs.readdirSync(d).map((f) => f.replace(/\.txt$/i, '')).filter((f) => /^[A-Za-z0-9.\-+]+$/.test(f));
      for (const id of ids) if (ALLOWED.has(id) || BANNED_HINTS.some((b) => id.toUpperCase().includes(b))) return id;
    }
  }
  return files.length ? 'UNKNOWN' : 'NO-LICENSE-FILE';
}

// ---------- collect Go dependencies ----------

function jsonObjects(raw) {
  const out = [];
  let depth = 0, start = -1, inStr = false, esc = false;
  for (let i = 0; i < raw.length; i++) {
    const c = raw[i];
    if (inStr) {
      if (esc) esc = false;
      else if (c === '\\') esc = true;
      else if (c === '"') inStr = false;
      continue;
    }
    if (c === '"') { inStr = true; continue; }
    if (c === '{') { if (depth === 0) start = i; depth++; continue; }
    if (c === '}') {
      depth--;
      if (depth === 0 && start >= 0) { out.push(JSON.parse(raw.slice(start, i + 1))); start = -1; }
      continue;
    }
  }
  return out;
}

function goModRequires() {
  const src = fs.readFileSync(path.join(repo, 'go.mod'), 'utf8');
  const direct = new Map();
  const block = /require\s*\(([^)]*)\)/g;
  let m;
  while ((m = block.exec(src))) {
    for (const line of m[1].split('\n')) {
      const t = line.trim();
      if (!t || t.startsWith('//')) continue;
      const [modPath, version, ...rest] = t.split(/\s+/);
      const indirect = rest.join(' ').includes('indirect');
      if (!direct.has(modPath)) direct.set(modPath, { version, indirect });
    }
  }
  for (const one of src.matchAll(/^require\s+(\S+)\s+(\S+)/gm)) {
    if (!direct.has(one[1])) direct.set(one[1], { version: one[2], indirect: false });
  }
  return direct;
}

function collectGo() {
  const mainModule = run('go', ['list', '-m']).trim();
  const mods = jsonObjects(run('go', ['list', '-m', '-json', 'all']))
    .filter((m) => m.Path && m.Path !== mainModule && m.Version);
  const declared = goModRequires();
  const out = [];
  for (const m of mods) {
    let dir = m.Dir || '';
    if (!dir) {
      const j = run('go', ['mod', 'download', '-json', `${m.Path}@${m.Version}`], true);
      const parsed = j ? JSON.parse(j) : null;
      dir = parsed?.Dir || '';
    }
    const license = dir ? goModuleLicense(dir) : 'NO-LICENSE-FILE';
    const entry = {
      manager: 'go',
      name: m.Path,
      version: m.Version.replace(/^v/, ''),
      versionRaw: m.Version,
      license,
      direct: declared.has(m.Path),
      replaced: m.Replacement ? String(m.Replacement.Path) : '',
      purpose: GO_PURPOSES[m.Path] || (m.Replace ? 'module replaced in go.mod' : m.Indirect ? 'indirect Go module' : 'Go dependency'),
      purl: `pkg:golang/${m.Path}${m.Version ? `@${m.Version}` : ''}`,
      cache: dir ? dir.replace(goModCache, '$GOMODCACHE') : '',
    };
    out.push(entry);
  }
  out.sort((a, b) => a.name.localeCompare(b.name));
  return out;
}

// ---------- collect JS dependencies ----------

function workspaceManifests() {
  const skip = new Set(['node_modules', '.git', 'dist', '.pnpm', 'coverage', '.work-ci', 'src']);
  const found = [];
  const walk = (dir, depth) => {
    if (depth > 3) return;
    const pj = path.join(dir, 'package.json');
    if (fs.existsSync(pj)) found.push(pj);
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
      if (!e.isDirectory() || skip.has(e.name) || e.name.startsWith('.')) continue;
      walk(path.join(dir, e.name), depth + 1);
    }
  };
  walk(repo, 0);
  return found;
}

function collectJs() {
  // -r: every workspace project, not just the root manifest tree.
  const raw = run('pnpm', ['-r', 'licenses', 'list', '--json'], true);
  const byLicense = raw ? JSON.parse(raw) : {};
  const installed = new Map();
  for (const [licenseKey, pkgs] of Object.entries(byLicense)) {
    for (const p of pkgs || []) {
      const lic = p.license || licenseKey;
      const prev = installed.get(p.name);
      if (prev) {
        if (!prev.licenses.includes(lic)) prev.licenses.push(lic);
        continue;
      }
      installed.set(p.name, {
        manager: 'npm',
        name: p.name,
        version: (p.versions || ['?'])[0],
        licenses: [lic],
        description: (p.description || '').trim(),
        purl: `pkg:npm/${p.name.replace(/^@/, '').replace('/', '%2f')}@${(p.versions || ['?'])[0]}`,
      });
    }
  }
  for (const e of installed.values()) e.license = e.licenses.join(' OR ');
  const direct = new Map();
  for (const mf of workspaceManifests()) {
    const j = JSON.parse(fs.readFileSync(mf, 'utf8'));
    const rel = path.relative(repo, mf) || 'package.json';
    for (const field of ['dependencies', 'devDependencies', 'optionalDependencies', 'peerDependencies']) {
      for (const [name, spec] of Object.entries(j[field] || {})) {
        if (String(spec).startsWith('workspace:')) continue;
        const rec = direct.get(name) || { declaredIn: [], specs: new Set() };
        rec.declaredIn.push(`${rel} (${field})`);
        rec.specs.add(String(spec));
        direct.set(name, rec);
      }
    }
  }
  for (const [name, rec] of direct) {
    if (installed.has(name)) continue;
    // not installed (platform-optional or missing install): resolve from a local manifest
    const local = path.join(repo, 'node_modules', name, 'package.json');
    const license = fs.existsSync(local)
      ? (JSON.parse(fs.readFileSync(local, 'utf8')).license || 'UNKNOWN')
      : 'UNKNOWN'; // declared but not installed: run `make deps` before auditing
    installed.set(name, { manager: 'npm', name, version: [...rec.specs][0], license, description: '', purl: `pkg:npm/${name}` });
  }
  const out = [...installed.values()].map((e) => ({
    ...e,
    direct: direct.has(e.name),
    declaredIn: direct.get(e.name)?.declaredIn ?? [],
  }));
  out.sort((a, b) => a.name.localeCompare(b.name));
  return out;
}

function collectEngine() {
  const f = path.join(repo, 'engines', 'quickjs', 'VERSION');
  if (!fs.existsSync(f)) return null;
  const kv = Object.fromEntries(
    fs.readFileSync(f, 'utf8').split('\n').map((l) => l.match(/^(\w+)=(.*)$/)).filter(Boolean).map((m) => [m[1], m[2].trim()]),
  );
  return {
    manager: 'source',
    name: kv.name || 'quickjs-ng',
    version: (kv.tag || '').replace(/^v/, ''),
    license: kv.license || 'UNKNOWN',
    direct: true,
    description: `embedded JS engine, ${kv.url || ''} (sha256-pinned, sources fetched not committed)`,
    purl: `pkg:github/quickjs-ng/quickjs${kv.tag ? `@${kv.tag}` : ''}`,
  };
}

// ---------- classify ----------

function normalize(expr) {
  // "(MIT OR Apache-2.0)" / "ISC" / "BSD-3-Clause OR GPL-2.0" -> alternatives
  return expr.replace(/^\(|\)$/g, '').split(/\s+OR\s+/i).map((s) => s.trim()).filter(Boolean);
}

function classify(id) {
  const alts = normalize(id || 'UNKNOWN');
  const banned = alts.filter((a) => BANNED_HINTS.some((b) => a.toUpperCase().includes(b)));
  if (banned.length) return { verdict: 'disallowed', reason: `copyleft/strong-copyleft license: ${banned.join(', ')}`, alts };
  const allowed = alts.filter((a) => ALLOWED.has(a));
  if (!allowed.length) return { verdict: 'disallowed', reason: `license not on the approved list: ${alts.join(', ') || 'UNKNOWN'}`, alts };
  const note = allowed.some((a) => NOTE.has(a)) ? `reviewed exception: ${allowed.filter((a) => NOTE.has(a)).join(', ')}` : '';
  return { verdict: 'allowed', reason: note, alts };
}

const go = collectGo();
const js = collectJs();
const engine = collectEngine();
const all = [...go, ...js, ...(engine ? [engine] : [])];
for (const e of all) {
  const c = classify(e.license);
  e.verdict = c.verdict;
  e.reason = c.reason;
  if (e.verdict === 'disallowed') e.note = c.reason;
}

const violations = all.filter((e) => e.verdict === 'disallowed');
const notes = all.filter((e) => e.verdict === 'allowed' && e.reason);
const counts = {};
for (const e of all) counts[e.license] = (counts[e.license] || 0) + 1;

const esc = (s) => String(s).replace(/\|/g, '\\|').replace(/\s+/g, ' ').trim();
const purpose = (e) => esc(e.description || e.purpose || (e.manager === 'go' && !e.direct ? 'transitive Go module' : ''));

if (wantMarkdown) {
  const lines = [];
  lines.push('# Third-party notices and license audit');
  lines.push('');
  lines.push('Generated by `node scripts/license-audit.mjs --markdown`. Do not edit by hand;');
  lines.push('regenerate when dependencies change. The audit gate is `make license-audit`');
  lines.push('(also run in `.github/workflows/security.yml`), which fails on copyleft or unknown licenses.');
  lines.push('');
  lines.push('Approved licenses: MIT, BSD-2-Clause, BSD-3-Clause, Apache-2.0, ISC, 0BSD, Unlicense,');
  lines.push('Zlib, Python-2.0/PSF-2.0, MPL-2.0 and BlueOak-1.0.0 (the last four are always annotated).');
  lines.push('GPL, AGPL, LGPL and SSPL are rejected: they would force reciprocal source disclosure');
  lines.push('on a self-hosted server binary we distribute as a single Go executable.');
  lines.push('');
  const table = (title, rows, cols) => {
    lines.push(`## ${title}`);
    lines.push('');
    if (!rows.length) { lines.push('_none_'); lines.push(''); return; }
    lines.push(`| ${cols.map((c) => c.head).join(' | ')} |`);
    lines.push(`| ${cols.map(() => '---').join(' | ')} |`);
    for (const r of rows) lines.push(`| ${cols.map((c) => esc(c.cell(r))).join(' | ')} |`);
    lines.push('');
  };
  const lic = (r) => `${r.license}${r.verdict === 'allowed' && r.reason ? ' (note)' : ''}`;
  table('Direct Go dependencies (`go.mod` require block)', go.filter((e) => e.direct), [
    { head: 'Module', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.versionRaw },
    { head: 'License', cell: lic },
    { head: 'Purpose', cell: (r) => purpose(r) || '—' },
  ]);
  table('Transitive Go modules in the build list', go.filter((e) => !e.direct), [
    { head: 'Module', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.versionRaw },
    { head: 'License', cell: lic },
  ]);
  table('Direct JS/TS dependencies (every workspace `package.json`)', js.filter((e) => e.direct), [
    { head: 'Package', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.version },
    { head: 'License', cell: lic },
    { head: 'Purpose', cell: (r) => purpose(r) || '—' },
    { head: 'Declared in', cell: (r) => r.declaredIn.join('<br>') || '—' },
  ]);
  table('Transitive npm packages (resolved install)', js.filter((e) => !e.direct), [
    { head: 'Package', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.version },
    { head: 'License', cell: lic },
  ]);
  if (engine) {
    table('Embedded native/browser engine', [engine], [
      { head: 'Component', cell: (r) => r.name },
      { head: 'Version', cell: (r) => r.version },
      { head: 'License', cell: lic },
      { head: 'Purpose', cell: (r) => purpose(r) },
    ]);
  }
  lines.push(`Audit summary: ${all.length} components, ${violations.length} violations.`);
  process.stdout.write(`${lines.join('\n')}\n`);
}

if (wantJson) {
  process.stdout.write(`${JSON.stringify({ generatedBy: 'scripts/license-audit.mjs', counts, violations, components: all }, null, 2)}\n`);
}

if (sbomPath) {
  const sbom = {
    bomFormat: 'CycloneDX',
    specVersion: '1.6',
    version: 1,
    metadata: {
      timestamp: new Date().toISOString(),
      tools: [{ vendor: 'smush', name: 'license-audit.mjs', version: '1' }],
      component: { type: 'application', name: 'smush', version: '0.1.0-dev', 'bom-ref': 'smush' },
    },
    components: all.map((e) => ({
      type: 'library',
      'bom-ref': e.purl,
      name: e.name,
      version: e.version,
      purl: e.purl,
      licenses: [{ license: { id: e.license } }],
      properties: [
        { name: 'smush:manager', value: e.manager },
        { name: 'smush:direct', value: String(e.direct) },
        { name: 'smush:audit', value: e.verdict },
      ],
    })),
  };
  const out = path.resolve(repo, sbomPath);
  fs.mkdirSync(path.dirname(out), { recursive: true });
  fs.writeFileSync(out, `${JSON.stringify(sbom, null, 2)}\n`);
  process.stderr.write(`sbom: wrote ${path.relative(repo, out)} (${all.length} components)\n`);
}

if (!wantJson && !wantMarkdown) {
  process.stdout.write(`license audit: ${all.length} components (go ${go.length}, npm ${js.length}${engine ? ', engine 1' : ''})\n`);
  for (const [lic, n] of Object.entries(counts).sort((a, b) => b[1] - a[1])) {
    process.stdout.write(`  ${lic}: ${n}${NOTE.has(lic) ? '  (annotated)' : ''}\n`);
  }
  if (notes.length) {
    process.stdout.write('annotated components:\n');
    for (const e of notes.slice(0, 40)) process.stdout.write(`  ${e.name} ${e.version} — ${e.license}: ${e.reason}\n`);
  }
  if (violations.length) {
    process.stdout.write(`VIOLATIONS (${violations.length}):\n`);
    for (const e of violations) process.stdout.write(`  ${e.manager} ${e.name} ${e.version} — ${e.license} (${e.reason})\n`);
  } else {
    process.stdout.write('license audit: clean\n');
  }
}
process.exit(violations.length ? 1 : 0);
