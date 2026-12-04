#!/usr/bin/env node
// Dependency license audit + SBOM generation for Smush (T-02, AC-20, P-02, M0-004).
//
//   node scripts/license-audit.mjs                   human report, exit 1 on violations/staleness
//   node scripts/license-audit.mjs --json            machine-readable report
//   node scripts/license-audit.mjs --markdown        docs/THIRD-PARTY.md body
//   node scripts/license-audit.mjs --notice          NOTICE generated section to stdout
//   node scripts/license-audit.mjs --notice --write  rewrite the NOTICE generated section
//   node scripts/license-audit.mjs --sbom sbom.json   CycloneDX-ish SBOM (also audits)
//
// Coverage (M0-004):
//   Go      `go list -m -json all` + go.mod require parsing; license text read from the
//           module cache, `// indirect` requires separated from direct ones.
//   JS/TS   `pnpm licenses list --json` plus every workspace manifest for direct scoping.
//   Android every coordinate in clients/android/**/build.gradle.kts and the version catalog,
//           looked up in scripts/license-map-native.json (POM-verified SPDX + URL). An
//           unmapped or re-versioned coordinate fails the audit.
//   Apple   clients/apple/**/Package.swift dependencies/link settings plus the Swift module
//           imports; anything not recorded as first-party, system-provided or in the map
//           fails the audit.
//   Engine  the *fetched* QuickJS-NG tree (engines/quickjs/src after scripts/fetch-quickjs.sh)
//           must carry its MIT text; the `license=` field in engines/quickjs/VERSION is only
//           cross-checked, never trusted. --require-engine-source turns "not fetched" into a
//           failure (CI jobs that fetch the sources should set it). Secondary licenses of
//           shipped components (EXTRA_NOTICES, e.g. the Unicode-3.0 text for the UCD data in
//           the engine's generated Unicode tables) are read from scripts/notices/ and emitted
//           as an extra row in docs/THIRD-PARTY.md plus a full-text block in NOTICE.
//
// Entries we do not redistribute (test-only, Gradle plugins, build toolchains, OS-provided
// frameworks) are recorded with their real license and a `recorded` verdict; the allow-list
// gate applies to shipped components only. Stale docs/THIRD-PARTY.md or NOTICE generated
// sections are reported as violations so the gate catches forgotten regenerations.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import {
  ALLOWED, NOTE, GO_PURPOSES, classifyEntry, detectLicenseText, jsonObjects, licenseCandidates, parseGoModRequires,
} from './license-audit-lib.mjs';
import {
  collectAndroid, collectApple, collectToolchains, verifyEngineLicense,
} from './license-audit-native.mjs';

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
const wantNotice = has('--notice');
const writeNotice = has('--write');
const requireEngineSource = has('--require-engine-source');
const sbomPath = valueOf('--sbom');

export const NOTICE_BEGIN = '# BEGIN generated section (node scripts/license-audit.mjs --notice --write; do not edit)';
export const NOTICE_END = '# END generated section';

// Secondary license texts that travel with a shipped component alongside its primary SPDX
// license. QuickJS-NG is MIT, but its generated Unicode tables (libunicode-table.h in the
// amalgamation, emitted by unicode_gen.c from UCD data downloaded by unicode_download.sh)
// are Unicode Character Database data under the Unicode License v3 (SPDX Unicode-3.0),
// which requires the copyright/permission notice to accompany every copy of the data.
// Upstream annotates exactly that in the table header (quickjs-ng/quickjs#1531); the
// pinned amalgamation carries it verbatim at engines/quickjs/src/quickjs-amalgam.c:2550.
// The text lives in scripts/notices/ so the audit emits upstream's wording verbatim rather
// than a hard-coded copy; a missing file is an audit finding (see loadExtraNotices).
export const EXTRA_NOTICES = [
  {component: 'quickjs-ng', license: 'MIT', title: 'fastschema/qjs binding license', applies: 'vendored fastschema/qjs binding', file: 'third_party/fastschema-qjs/LICENSE', source: 'https://github.com/fastschema/qjs'},
  {component: 'quickjs-ng', license: 'MIT AND BSD-2-Clause', title: 'wasi-libc licenses and notices', applies: 'wasi-sdk 29 libc statically linked into server WASM', file: 'third_party/qjs-wasm/LICENSE.wasi-libc', source: 'https://github.com/WebAssembly/wasi-libc/tree/ac020b86fd44bafe60aa4fa12f407d16e3731329'},
  {component: 'quickjs-ng', license: 'Apache-2.0 WITH LLVM-exception', title: 'LLVM compiler-rt license', applies: 'wasi-sdk 29 compiler-rt statically linked into server WASM', file: 'third_party/qjs-wasm/LICENSE.compiler-rt', source: 'https://github.com/llvm/llvm-project/tree/222fc11f2b8f25f6a0f4976272ef1bb7bf49521d/compiler-rt'},
  {
    component: 'quickjs-ng',
    license: 'Unicode-3.0',
    title: 'UNICODE LICENSE V3 / COPYRIGHT AND PERMISSION NOTICE',
    applies: 'Unicode Character Database data compiled into the engine (the generated libunicode tables)',
    file: 'scripts/notices/unicode-3.0.txt',
    source: 'https://www.unicode.org/license.txt',
  },
];

/**
 * Extra-notice rows for one component, with the license text loaded from the repo. The
 * caller's `problems` array gets a finding for every declared notice whose text file is
 * missing, so the audit gate fails instead of silently dropping a required notice.
 */
export function loadExtraNotices(repoDir, component, problems = []) {
  const out = [];
  for (const n of EXTRA_NOTICES) {
    if (n.component !== component) continue;
    const file = path.join(repoDir, n.file);
    if (!fs.existsSync(file)) {
      problems.push(`${n.file} is missing: the ${n.license} notice for ${component} cannot be emitted`);
      continue;
    }
    out.push({ ...n, text: fs.readFileSync(file, 'utf8') });
  }
  return out;
}

function run(cmd, cmdArgs, optional = false) {
  try {
    return execFileSync(cmd, cmdArgs, { cwd: repo, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024 });
  } catch (err) {
    if (optional) return '';
    throw err;
  }
}

const repo = execFileSync('git', ['rev-parse', '--show-toplevel'], { encoding: 'utf8' }).trim();
const goModCache = run('go', ['env', 'GOMODCACHE']).trim();
const problems = []; // hard audit findings (unknown coordinate, stale output file, ...)

function goModuleLicense(dir) {
  const files = licenseCandidates(dir, fs, path);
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
      for (const id of ids) if (ALLOWED.has(id) || id.toUpperCase().includes('GPL') || id.toUpperCase().includes('SSPL')) return id;
    }
  }
  return files.length ? 'UNKNOWN' : 'NO-LICENSE-FILE';
}

// ---------- collect Go dependencies ----------

/**
 * Build list entries with the go.mod require classification applied: `direct` means the
 * module is required without `// indirect`; `declared` means it appears in the require
 * block at all (indirect requires are still resolved, linked and shipped).
 */
export function collectGo() {
  const mainModule = run('go', ['list', '-m']).trim();
  const mods = jsonObjects(run('go', ['list', '-m', '-json', 'all']))
    .filter((m) => m.Path && m.Path !== mainModule && m.Version);
  const declared = parseGoModRequires(fs.readFileSync(path.join(repo, 'go.mod'), 'utf8'));
  const out = [];
  for (const m of mods) {
    let dir = m.Dir || '';
    if (!dir) {
      const j = run('go', ['mod', 'download', '-json', `${m.Path}@${m.Version}`], true);
      const parsed = j ? JSON.parse(j) : null;
      dir = parsed?.Dir || '';
    }
    const license = dir ? goModuleLicense(dir) : 'NO-LICENSE-FILE';
    const req = declared.get(m.Path);
    const indirect = req ? req.indirect : Boolean(m.Indirect);
    out.push({
      manager: 'go',
      name: m.Path,
      version: m.Version.replace(/^v/, ''),
      versionRaw: m.Version,
      license,
      direct: Boolean(req) && !indirect,
      declared: Boolean(req),
      indirect,
      replaced: m.Replacement ? String(m.Replacement.Path) : '',
      purpose: GO_PURPOSES[m.Path] || (m.Replace ? 'module replaced in go.mod' : indirect ? 'indirect Go require (go.mod // indirect)' : 'Go dependency'),
      redistributed: true,
      scope: 'runtime',
      scopeLabel: 'linked into the smush server/CLI binary',
      purl: `pkg:golang/${m.Path}${m.Version ? `@${m.Version}` : ''}`,
      cache: dir ? dir.replace(goModCache, '$GOMODCACHE') : '',
    });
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

export function collectJs() {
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
  const out = [...installed.values()].map((e) => {
    const declaredIn = direct.get(e.name)?.declaredIn ?? [];
    return {
      ...e,
      direct: direct.has(e.name),
      declared: direct.has(e.name),
      indirect: !direct.has(e.name),
      declaredIn,
      // runtime-declared packages can reach a shipped bundle; devDependencies cannot.
      runtimeDeclared: declaredIn.some((s) => /\((dependencies|peerDependencies|optionalDependencies)\)$/.test(s)),
      redistributed: true,
      scope: 'runtime',
      scopeLabel: 'npm dependency of the workspace install',
    };
  });
  out.sort((a, b) => a.name.localeCompare(b.name));
  return out;
}

// ---------- collect engine, Android, Apple ----------

export function collectEngine(repoDir, engineProblems, requireSrc = requireEngineSource) {
  const f = path.join(repoDir, 'engines', 'quickjs', 'VERSION');
  if (!fs.existsSync(f)) return null;
  const kv = Object.fromEntries(
    fs.readFileSync(f, 'utf8').split('\n').map((l) => l.match(/^(\w+)=(.*)$/)).filter(Boolean).map((m) => [m[1], m[2].trim()]),
  );
  const src = verifyEngineLicense(repoDir, detectLicenseText, kv.name || 'quickjs-ng');
  for (const p of src.problems) engineProblems.push(p);
  if (src.missing) {
    engineProblems.push(requireSrc
      ? 'engines/quickjs/src is not fetched: run scripts/fetch-quickjs.sh (required here by --require-engine-source)'
      : 'engines/quickjs/src is not fetched: license text unverified this run, run scripts/fetch-quickjs.sh (set --require-engine-source in jobs that fetch)');
  }
  const license = src.license || kv.license || 'UNKNOWN';
  if (src.verified && kv.license && kv.license !== src.license) {
    engineProblems.push(`engines/quickjs/VERSION license=${kv.license} disagrees with the fetched source (${src.license})`);
  }
  return {
    manager: 'source',
    licenseVerified: src.verified,
    licenseEvidence: src.evidence,
    name: kv.name || 'quickjs-ng',
    version: (kv.tag || '').replace(/^v/, ''),
    license,
    direct: true,
    declared: true,
    indirect: false,
    redistributed: true,
    scope: 'runtime',
    scopeLabel: 'statically linked into the Apple and Android hosts and the preview WASM',
    description: `embedded JS engine, ${kv.url || ''} (sha256-pinned, sources fetched not committed; `
      + `license ${src.verified ? `verified in fetched source at ${src.evidence[0]}` : 'NOT verified against fetched source'})`,
    purl: `pkg:github/quickjs-ng/quickjs${kv.tag ? `@${kv.tag}` : ''}`,
    extraNotices: loadExtraNotices(repoDir, kv.name || 'quickjs-ng', engineProblems),
  };
}

function collectNative(repoDir) {
  const mapPath = path.join(repoDir, 'scripts', 'license-map-native.json');
  if (!fs.existsSync(mapPath)) {
    problems.push('scripts/license-map-native.json is missing (native dependency license evidence)');
    return { entries: [], toolchains: [] };
  }
  const map = JSON.parse(fs.readFileSync(mapPath, 'utf8'));
  const and = collectAndroid(repoDir, map);
  const apple = collectApple(repoDir, map);
  const tools = collectToolchains(repoDir, map, [...and.toolchains, ...apple.toolchains]);
  problems.push(...and.problems, ...apple.problems, ...tools.problems);
  return { entries: [...and.entries, ...apple.entries, ...tools.entries] };
}

// ---------- audit ----------

export function audit(repoDir, opts = {}) {
  const requireSource = opts.requireEngineSource ?? requireEngineSource;
  const engineProblems = [];
  const go = collectGo();
  const js = collectJs();
  const engine = collectEngine(repoDir, engineProblems, requireSource);
  const native = collectNative(repoDir);
  const all = [...go, ...js, ...(engine ? [engine] : []), ...native.entries];
  for (const e of all) {
    const c = classifyEntry(e);
    e.verdict = c.verdict;
    e.reason = c.reason;
    if (e.verdict === 'disallowed') e.note = c.reason;
  }
  problems.push(...engineProblems);
  const violations = all.filter((e) => e.verdict === 'disallowed').map((e) => ({ ...e, kind: 'license' }));
  // engineProblems is returned as well as folded into the module findings, so a
  // caller (and scripts/test-license-audit.mjs) can check that the audit actually
  // applied opts.requireEngineSource to the engine step.
  return { all, go, js, engine, native: native.entries, violations, requireSource, engineProblems };
}

const esc = (s) => String(s).replace(/\|/g, '\\|').replace(/\s+/g, ' ').trim();
const purpose = (e) => esc(e.description || e.purpose || (e.manager === 'go' && e.indirect ? 'indirect Go require' : ''));
const lic = (r) => `${r.license}${r.verdict === 'allowed' && r.reason ? ' (note)' : ''}${r.verdict === 'recorded' ? ' (recorded)' : ''}`;

export function markdown(rep) {
  const lines = [];
  lines.push('# Third-party notices and license audit');
  lines.push('');
  lines.push('Generated by `node scripts/license-audit.mjs --markdown`. Do not edit by hand;');
  lines.push('regenerate when dependencies change (the NOTICE generated section comes from');
  lines.push('`node scripts/license-audit.mjs --notice --write`). The audit gate is `make license-audit`');
  lines.push('(also run in `.github/workflows/security.yml`), which fails on disallowed or unknown');
  lines.push('licenses, on native coordinates missing from `scripts/license-map-native.json`, and on');
  lines.push('a stale copy of this file or of NOTICE.');
  lines.push('');
  lines.push('Approved licenses: MIT, BSD-2-Clause, BSD-3-Clause, Apache-2.0, ISC, 0BSD, Unlicense,');
  lines.push('Zlib, Python-2.0/PSF-2.0, MPL-2.0 and BlueOak-1.0.0 (the last four are always annotated).');
  lines.push('GPL, AGPL, LGPL and SSPL are rejected for anything we ship: they would force reciprocal');
  lines.push('source disclosure on a self-hosted server binary we distribute as a single Go executable.');
  lines.push('');
  lines.push('Components we do not redistribute are listed with their real license and marked');
  lines.push('*(recorded)*: Gradle plugins and build toolchains run at build time, `test`/`androidTest`');
  lines.push('dependencies never reach an APK, and Apple system frameworks plus the OS `sqlite3` are');
  lines.push('provided by watchOS/iOS/macOS and linked dynamically. Native license evidence is the');
  lines.push('checked-in `scripts/license-map-native.json` (SPDX ids read from published Maven POMs).');
  lines.push('');
  const table = (title, rows, cols, intro = []) => {
    lines.push(`## ${title}`);
    lines.push('');
    if (intro.length) { lines.push(...intro); lines.push(''); }
    if (!rows.length) { lines.push('_none_'); lines.push(''); return; }
    lines.push(`| ${cols.map((c) => c.head).join(' | ')} |`);
    lines.push(`| ${cols.map(() => '---').join(' | ')} |`);
    for (const r of rows) lines.push(`| ${cols.map((c) => esc(c.cell(r))).join(' | ')} |`);
    lines.push('');
  };
  const scope = (r) => (r.manager === 'go' || r.manager === 'npm' ? 'shipped' : r.scopeLabel || r.scope);
  table('Direct Go requires (`go.mod`, no `// indirect`)', rep.go.filter((e) => e.direct), [
    { head: 'Module', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.versionRaw },
    { head: 'License', cell: lic },
    { head: 'Purpose', cell: (r) => purpose(r) || '—' },
  ]);
  table('Indirect Go requires (`// indirect` in `go.mod`)', rep.go.filter((e) => e.declared && !e.direct), [
    { head: 'Module', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.versionRaw },
    { head: 'License', cell: lic },
    { head: 'Purpose', cell: (r) => purpose(r) || 'required module, imported transitively' },
  ],
  ['Still shipped: a `// indirect` require is part of the build list and gets linked into the',
   'server binary whenever a first-party package imports it transitively.']);
  table('Go modules in the build list, not required in `go.mod`', rep.go.filter((e) => !e.declared), [
    { head: 'Module', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.versionRaw },
    { head: 'License', cell: lic },
  ],
  ['In the module graph but not required in go.mod (dependencies of test-only or tool packages);',
   'shipped only if a built package imports them.']);
  table('Direct JS/TS dependencies (every workspace `package.json`)', rep.js.filter((e) => e.direct), [
    { head: 'Package', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.version },
    { head: 'License', cell: lic },
    { head: 'Purpose', cell: (r) => purpose(r) || '—' },
    { head: 'Declared in', cell: (r) => r.declaredIn.join('<br>') || '—' },
  ]);
  table('Transitive npm packages (resolved install)', rep.js.filter((e) => !e.direct), [
    { head: 'Package', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.version },
    { head: 'License', cell: lic },
  ]);
  const gradle = rep.native.filter((e) => e.manager === 'gradle');
  table('Android Gradle dependencies (`clients/android/**/build.gradle.kts`, version catalog)', gradle, [
    { head: 'Coordinate', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.version },
    { head: 'License', cell: lic },
    { head: 'Scope', cell: scope },
    { head: 'Evidence (POM)', cell: (r) => r.source || '—' },
  ],
  ['Declared versions must match `scripts/license-map-native.json`, which records the SPDX id',
   'read from the artifact POM at the evidence URL (M0-004).']);
  const apple = rep.native.filter((e) => e.manager === 'apple' || e.manager === 'spm' || e.manager === 'first-party');
  table('Apple Swift package and platform dependencies (`clients/apple`)', apple, [
    { head: 'Item', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.version },
    { head: 'License', cell: lic },
    { head: 'Scope', cell: scope },
    { head: 'Purpose', cell: (r) => purpose(r) || '—' },
  ],
  ['`clients/apple/Packages/SmushCore/Package.swift` declares no external SwiftPM package: the',
   'client depends on the first-party CQuickJS target over the pinned amalgamation, on Apple',
   'system frameworks, and on the OS-provided `sqlite3`. Adding an import of an unknown module',
   'or a `.package(url:)` dependency fails this audit until it is recorded in the map.']);
  const tools = rep.native.filter((e) => e.manager === 'toolchain');
  table('Build toolchains (not redistributed)', tools, [
    { head: 'Tool', cell: (r) => r.name },
    { head: 'Version', cell: (r) => r.version },
    { head: 'License', cell: lic },
    { head: 'Declared in', cell: (r) => r.declaredIn.join('<br>') || '—' },
  ]);
  if (rep.engine) {
    const engineRows = [rep.engine];
    for (const n of rep.engine.extraNotices || []) {
      engineRows.push({
        name: `↳ ${n.component}: ${n.applies}`,
        version: 'data',
        license: n.license,
        description: `secondary license of the embedded engine; text stored verbatim in ${n.file}, reproduced in full in NOTICE (upstream: ${n.source})`,
      });
    }
    table('Embedded native/browser engine', engineRows, [
      { head: 'Component', cell: (r) => r.name },
      { head: 'Version', cell: (r) => r.version },
      { head: 'License', cell: lic },
      { head: 'Purpose', cell: (r) => purpose(r) },
    ],
    ['A row starting with `↳` is a secondary license of the component above it, listed',
     'because redistributing the built engine also redistributes that data.']);
  }
  const recorded = rep.all.filter((e) => e.verdict === 'recorded');
  lines.push(`Audit summary: ${rep.all.length} components (${rep.go.length} Go, ${rep.js.length} npm, `
    + `${rep.native.length} native/toolchain${rep.engine ? ', 1 embedded engine' : ''}), `
    + `${recorded.length} recorded-only, ${rep.violations.length} violations.`);
  return `${lines.join('\n')}\n`;
}

export function renderNotice(rep) {
  const shipped = rep.all.filter((e) => e.redistributed && e.verdict !== 'recorded' && e.manager !== 'first-party' && !e.firstParty);
  const groups = [
    ['Go modules directly required by the server binary (indirect and transitive requires are in docs/THIRD-PARTY.md)',
      shipped.filter((e) => e.manager === 'go' && e.direct)],
    ['Go modules required indirectly (still linked into the server binary)',
      shipped.filter((e) => e.manager === 'go' && e.declared && !e.direct)],
    ['npm packages declared by workspace manifests (bundled into the web console and SDK builds)',
      shipped.filter((e) => e.manager === 'npm' && e.direct && e.runtimeDeclared)],
    ['Android (Gradle/Maven) dependencies shipped in the app',
      shipped.filter((e) => e.manager === 'gradle')],
    ['Apple system libraries and frameworks (platform-provided, linked dynamically, never redistributed)',
      rep.all.filter((e) => e.manager === 'apple')],
    ['Embedded JavaScript engine',
      shipped.filter((e) => e.manager === 'source')],
  ];
  const lines = [
    NOTICE_BEGIN,
    '',
    'Third-party components bundled or linked by Smush. SPDX identifiers only; copyright',
    'holders and the complete transitive closures are in docs/THIRD-PARTY.md (generated',
    'from this same audit). The only full license text reproduced below is a secondary',
    'license that must travel with data shipped inside a component (see EXTRA_NOTICES).',
    '',
  ];
  for (const [title, rows] of groups) {
    if (!rows.length) continue;
    lines.push(`${title}:`);
    for (const e of rows) {
      lines.push(`  - ${e.name} ${e.versionRaw || e.version} — ${e.license}${e.source ? ` <${e.source}>` : ''}`);
    }
    lines.push('');
  }
  for (const e of rep.all.filter((c) => (c.extraNotices || []).length)) {
    for (const n of e.extraNotices) {
      lines.push(`Secondary license of ${e.name} (SPDX ${n.license}): ${n.title}`);
      lines.push(`  Applies to: ${n.applies}.`);
      lines.push(`  Source: ${n.source} (verbatim copy in ${n.file}).`);
      lines.push('  Required because that data is redistributed inside the engine binary;');
      lines.push('  the engine is otherwise MIT — the requirement is the notice travelling with');
      lines.push('  the data, not a change of the engine license.');
      lines.push('');
      lines.push(`  Full license text, reproduced verbatim from ${n.file}:`);
      lines.push('');
      lines.push(`---- BEGIN ${n.license} LICENSE TEXT ----`);
      const body = n.text.replace(/\s+$/, '');
      lines.push(body);
      lines.push(`----- END ${n.license} LICENSE TEXT -----`);
      lines.push('');
    }
  }
  lines.push(NOTICE_END);
  return `${lines.join('\n')}\n`;
}

export function spliceNotice(text, block) {
  const body = `${block.trimEnd()}\n`;
  const b = text.indexOf(NOTICE_BEGIN);
  const e = text.indexOf(NOTICE_END);
  if (b >= 0 && e > b) {
    const tail = text.slice(e + NOTICE_END.length).replace(/^[ \t]*\n/, '');
    return `${text.slice(0, b)}${body}${tail}`;
  }
  return `${text.replace(/\s*$/, '')}\n\n${body}`;
}

export function checkFreshness(rep, stale, repoDir = repo) {
  const mdPath = path.join(repoDir, 'docs', 'THIRD-PARTY.md');
  const noticePath = path.join(repoDir, 'NOTICE');
  const wantNotice = renderNotice(rep);
  if (fs.existsSync(noticePath)) {
    const cur = fs.readFileSync(noticePath, 'utf8');
    const b = cur.indexOf(NOTICE_BEGIN);
    if (b < 0 || cur.indexOf(NOTICE_END) < b) {
      stale.push('NOTICE has no generated license section: run `node scripts/license-audit.mjs --notice --write`');
    } else if (!writeNotice && wantNotice.trim() !== extractBlock(cur).trim()) {
      stale.push('NOTICE generated section is stale: run `node scripts/license-audit.mjs --notice --write`');
    }
  } else {
    stale.push('NOTICE is missing');
  }
  if (!fs.existsSync(mdPath)) {
    stale.push('docs/THIRD-PARTY.md is missing: run `node scripts/license-audit.mjs --markdown > docs/THIRD-PARTY.md`');
  } else if (!wantMarkdown && !writeNotice && fs.readFileSync(mdPath, 'utf8') !== markdown(rep)) {
    stale.push('docs/THIRD-PARTY.md is stale: run `node scripts/license-audit.mjs --markdown > docs/THIRD-PARTY.md`');
  }
  return wantNotice;
}

export function extractBlock(text) {
  const b = text.indexOf(NOTICE_BEGIN);
  const e = text.indexOf(NOTICE_END);
  return b >= 0 && e > b ? text.slice(b, e + NOTICE_END.length) : '';
}

// ---------- report ----------

export function main(repoDir = repo) {
  const stale = [];
  const rep = audit(repoDir);
  const violations = [...rep.violations];
  const notes = rep.all.filter((e) => e.verdict === 'allowed' && e.reason);
  const recorded = rep.all.filter((e) => e.verdict === 'recorded');
  const counts = {};
  for (const e of rep.all) counts[e.license] = (counts[e.license] || 0) + 1;

  const wantNoticeText = checkFreshness(rep, stale, repoDir);
  violations.push(...stale.map((s) => ({ manager: 'audit', name: s, version: '', license: '', reason: s, kind: 'freshness' })));
  violations.push(...problems.map((s) => ({ manager: 'audit', name: s, version: '', license: '', reason: s, kind: 'mapping' })));

  if (writeNotice) {
    const p = path.join(repoDir, 'NOTICE');
    fs.writeFileSync(p, spliceNotice(fs.readFileSync(p, 'utf8'), wantNoticeText));
    process.stdout.write(`notice: rewrote generated section in ${path.relative(repo, p)}\n`);
  }

  if (wantMarkdown) {
    process.stdout.write(markdown(rep));
  }

  if (wantNotice && !writeNotice) process.stdout.write(wantNoticeText);

  if (wantJson) {
    process.stdout.write(`${JSON.stringify({
      generatedBy: 'scripts/license-audit.mjs',
      counts,
      problems: [...new Set([...problems, ...stale])],
      violations,
      components: rep.all,
    }, null, 2)}\n`);
  }

  if (sbomPath) {
    const sbom = {
      bomFormat: 'CycloneDX',
      specVersion: '1.6',
      version: 1,
      metadata: {
        timestamp: new Date().toISOString(),
        tools: [{ vendor: 'smush', name: 'license-audit.mjs', version: '2' }],
        component: { type: 'application', name: 'smush', version: '0.1.0-dev', 'bom-ref': 'smush' },
      },
      components: rep.all.map((e) => ({
        type: e.manager === 'source' ? 'application' : 'library',
        'bom-ref': e.purl || `pkg:generic/${e.name}@${e.version}`,
        name: e.name,
        version: e.version,
        purl: e.purl || undefined,
        licenses: [{ license: { id: e.license } }],
        properties: [
          { name: 'smush:manager', value: e.manager },
          { name: 'smush:direct', value: String(e.direct) },
          { name: 'smush:redistributed', value: String(Boolean(e.redistributed)) },
          { name: 'smush:audit', value: e.verdict },
        ],
      })),
    };
    const out = path.resolve(repo, sbomPath);
    fs.mkdirSync(path.dirname(out), { recursive: true });
    fs.writeFileSync(out, `${JSON.stringify(sbom, null, 2)}\n`);
    process.stderr.write(`sbom: wrote ${path.relative(repo, out)} (${rep.all.length} components)\n`);
  }

  if (!wantJson && !wantMarkdown && !wantNotice) {
    process.stdout.write(`license audit: ${rep.all.length} components (go ${rep.go.length}, npm ${rep.js.length}, `
      + `native ${rep.native.filter((e) => e.manager !== 'toolchain').length}, toolchain `
      + `${rep.native.filter((e) => e.manager === 'toolchain').length}${rep.engine ? ', engine 1' : ''})\n`);
    for (const [lic, n] of Object.entries(counts).sort((a, b) => b[1] - a[1])) {
      process.stdout.write(`  ${lic}: ${n}${NOTE.has(lic) ? '  (annotated)' : ''}\n`);
    }
    if (notes.length) {
      process.stdout.write('annotated shipped components:\n');
      for (const e of notes.slice(0, 40)) process.stdout.write(`  ${e.name} ${e.version} — ${e.license}: ${e.reason}\n`);
    }
    if (recorded.length) {
      process.stdout.write('recorded, not redistributed (build/test/platform):\n');
      for (const e of recorded) process.stdout.write(`  [${e.scope}] ${e.name} ${e.version} — ${e.license}\n`);
    }
    if (rep.engine) {
      process.stdout.write(`engine license text: ${rep.engine.license ? '' : 'NOT DETECTED '}${rep.engine.description}\n`);
    }
    if (violations.length) {
      process.stdout.write(`VIOLATIONS (${violations.length}):\n`);
      for (const e of violations) {
      const line = e.kind === 'license'
        ? `  [${e.manager}] ${e.name} ${e.version} — ${e.license}: ${e.reason}`
        : `  [${e.kind}] ${e.reason}`;
      process.stdout.write(`${line}\n`);
    }
    } else {
      process.stdout.write('license audit: clean\n');
    }
  }
    return violations.length ? 1 : 0;
  }

// Importable (see scripts/test-license-audit.mjs); only the CLI run reports and exits.
const isMain = process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href;
// exitCode, not exit(): exit() drops whatever is still queued on a piped stdout (the --json report is
// larger than a pipe buffer and was cut off mid-string under CI).
if (isMain) process.exitCode = main();
