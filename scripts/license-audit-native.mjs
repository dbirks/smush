#!/usr/bin/env node
// Native (Android/Apple) and engine dependency collection for scripts/license-audit.mjs
// (M0-004). Pure parsing + checked-in evidence lookup: this module never touches the network,
// so the audit gate stays deterministic offline. License evidence lives in
// scripts/license-map-native.json and must be verified against published Maven POMs by hand.
import fs from 'node:fs';
import path from 'node:path';

// Gradle configuration -> dependency scope. `shipped` scopes are what actually reaches an
// artifact we distribute, so they are gated on the approved license list; the others are
// recorded with their license but are not part of a shipped APK/AOT product.
export const GRADLE_SCOPES = {
  api: 'runtime',
  implementation: 'runtime',
  runtimeOnly: 'runtime',
  coreLibraryDesugaring: 'runtime',
  releaseImplementation: 'runtime',
  compileOnly: 'build',
  kapt: 'build',
  annotationProcessor: 'build',
  lintChecks: 'build',
  lintPublish: 'build',
  testImplementation: 'test',
  testRuntimeOnly: 'test',
  androidTestImplementation: 'test',
  debugImplementation: 'debug',
};

export const SCOPE_SHIPPED = {
  runtime: true,
  debug: true,
  test: false,
  bom: false,
  plugin: false,
  build: false,
  toolchain: false,
  platform: false,
};

export const SCOPE_LABEL = {
  runtime: 'shipped in the release APK',
  debug: 'shipped in debug builds only',
  test: 'test-only, never shipped',
  bom: 'version-metadata BOM import, no code',
  plugin: 'build-time Gradle plugin, not shipped',
  build: 'compile-only, not shipped',
  toolchain: 'build-time toolchain, not shipped',
  platform: 'provided by the operating system, not shipped',
};

// ---------- gradle: version catalog ----------

export function parseLibsVersionsToml(src) {
  const sections = {};
  let cur = null;
  for (const line of src.split('\n')) {
    const s = line.trim();
    if (!s || s.startsWith('#')) continue;
    const sec = s.match(/^\[([^\]]+)\]$/);
    if (sec) { cur = sec[1]; sections[cur] = sections[cur] || {}; continue; }
    if (!cur) continue;
    const kv = s.match(/^([\w-]+)\s*=\s*(.+)$/);
    if (!kv) continue;
    const key = kv[1];
    const inline = kv[2].match(/^\{\s*(.*?)\s*\}$/);
    if (inline) {
      const rec = {};
      for (const part of inline[1].split(',')) {
        const m = part.trim().match(/^([\w.-]+)\s*=\s*"?([^",]*)"?\s*$/);
        if (m) rec[m[1]] = m[2].trim();
      }
      sections[cur][key] = rec;
    } else {
      sections[cur][key] = { value: kv[2].replace(/^"|"$/g, '').trim() };
    }
  }
  const versions = {};
  for (const [k, v] of Object.entries(sections.versions || {})) versions[k] = v.value ?? v;
  const libraries = {};
  for (const [k, v] of Object.entries(sections.libraries || {})) {
    if (!v.module) continue;
    libraries[k] = { module: v.module, version: v['version.ref'] ? versions[v['version.ref']] : v.version ?? '' };
  }
  const plugins = {};
  for (const [k, v] of Object.entries(sections.plugins || {})) {
    if (!v.id) continue;
    plugins[k] = { id: v.id, version: v['version.ref'] ? versions[v['version.ref']] : v.version ?? '' };
  }
  return { versions, libraries, plugins };
}

// ---------- gradle: build scripts ----------

function splitCoord(coord) {
  const parts = coord.split(':');
  if (parts.length === 3) return { group: parts[0], artifact: parts[1], version: parts[2] };
  if (parts.length === 2) return { group: parts[0], artifact: parts[1], version: '' };
  return null;
}

/**
 * Extract declared dependencies from one build.gradle.kts.
 * Returns [{ coordinate, version, scope, declared }] where `declared` names the syntax used.
 */
export function parseGradleBuild(src, catalog, file = 'build.gradle.kts') {
  const out = [];
  const byKey = new Map();
  const push = (rec) => {
    const k = `${rec.key ?? `${rec.group}:${rec.artifact}`}|${rec.scope}|${rec.version}`;
    const cur = byKey.get(k);
    if (cur) {
      if (!cur.files.includes(rec.file)) cur.files.push(rec.file);
      if (!cur.occurrences.includes(rec.declared)) cur.occurrences.push(rec.declared);
      return;
    }
    rec = { ...rec, files: [rec.file], occurrences: [rec.declared] };
    byKey.set(k, rec);
    out.push(rec);
  };
  for (const m of src.matchAll(/(?:^|[^\w.])(platform|([\w]+))\(\s*"([^"]+)"/g)) {
    const config = m[2] || m[1];
    if (!GRADLE_SCOPES[config] && config !== 'platform') continue;
    const coord = splitCoord(m[3]);
    if (!coord) continue;
    const scope = config === 'platform' ? 'bom' : GRADLE_SCOPES[config];
    push({ ...coord, key: `${coord.group}:${coord.artifact}`, scope, file, declared: `${config}("${m[3]}")` });
  }
  for (const m of src.matchAll(/(?:^|[^\w.])(platform|[\w]+)\(\s*(?:\(?\s*)?libs\.([A-Za-z0-9_.]+)/g)) {
    const config = m[1] === 'platform' ? 'platform' : m[1];
    const accessor = m[2];
    const isPlugin = config === 'alias' || accessor.startsWith('plugins.');
    const alias = (isPlugin ? accessor.replace(/^plugins\./, '') : accessor).replace(/\./g, '-');
    const rec = isPlugin ? catalog.plugins[alias] : catalog.libraries[alias];
    if (!rec) continue;
    if (isPlugin) {
      push({ pluginId: rec.id, version: rec.version || '', scope: 'plugin', key: `plugin:${rec.id}`, file, declared: `${config}(libs.${accessor})` });
      continue;
    }
    const coord = splitCoord(rec.module);
    if (!coord) continue;
    // platform(...) is a BOM import whatever the coordinate syntax is (literal or catalog
    // accessor): it contributes version metadata only, matching scope "bom" in the map.
    const scope = config === 'platform' ? 'bom' : GRADLE_SCOPES[config] ?? 'runtime';
    push({ ...coord, version: coord.version || rec.version || '', scope, key: `${coord.group}:${coord.artifact}`, file, declared: `${config}(libs.${accessor})` });
  }
  for (const m of src.matchAll(/(?:^|[^\w.])([\w]+)\(\s*project\(\s*"([^"]+)"/g)) {
    const artifact = m[2].replace(/^:+/, '');
    if (!artifact) continue;
    push({ group: 'smush', artifact, version: '', scope: GRADLE_SCOPES[m[1]] ?? 'runtime', key: `smush:${artifact}`, file, declared: `${m[1]}(project("${m[2]}"))` });
  }
  return out;
}

/** Build-time toolchain versions declared in Android/Apple build configuration. */
export function parseToolchains({ androidFiles = [], projectYml = '', wrapperProps = '', workflowYml = '' }) {
  const found = [];
  const add = (key, version, source) => { if (version) found.push({ key, version, source }); };
  const wrapper = (wrapperProps || '').match(/distributionUrl=.*gradle-(\d[^-]*)-(?:bin|all)\.zip/);
  add('gradle', wrapper ? wrapper[1] : '', 'clients/android/gradle/wrapper/gradle-wrapper.properties');
  for (const f of androidFiles) {
    const sdk = f.src.match(/compileSdk\s*=\s*(\d+)|compileSdk\s*\{\s*version\s*=\s*release\((\d+)\)(?:\s*\{\s*minorApiLevel\s*=\s*(\d+)\s*\})?/);
    if (sdk) {
      const major = sdk[1] || sdk[2];
      const minor = sdk[3];
      add('android-platform', minor && minor !== '0' ? `${major}.${minor}` : major, f.file);
    }
    const bt = f.src.match(/buildToolsVersion\s*=\s*"([^"]+)"/);
    add('android-build-tools', bt ? bt[1] : '', f.file);
    const ndk = f.src.match(/ndkVersion\s*=\s*"([^"]+)"/);
    add('android-ndk', ndk ? ndk[1] : '', f.file);
    const cm = f.src.match(/cmake\s*\{[^{}]*version\s*=\s*"([^"]+)"/);
    add('cmake', cm ? cm[1] : '', f.file);
    const jdk = f.src.match(/jvmToolchain\(\s*(\d+)\s*\)/);
    add('jdk', jdk ? jdk[1] : '', f.file);
  }
  const swift = (projectYml || '').match(/SWIFT_VERSION:\s*"?([\d.]+)"?/);
  add('swift-language-mode', swift ? swift[1] : '', 'clients/apple/project.yml');
  const xg = (workflowYml || '').match(/XcodeGen\/releases\/download\/([^/]+)\//);
  add('xcodegen', xg ? xg[1] : '', '.github/actions/apple-setup/action.yml');
  return dedupe(found);
}

function dedupe(rows) {
  const by = new Map();
  for (const r of rows) {
    const k = `${r.key}@${r.version}`;
    const cur = by.get(k);
    if (cur) { if (!cur.sources.includes(r.source)) cur.sources.push(r.source); continue; }
    by.set(k, { ...r, sources: [r.source] });
  }
  return [...by.values()];
}

// ---------- Swift Package Manager ----------

/** Dependencies and link settings from a Package.swift. */
export function parsePackageSwift(src) {
  const external = [];
  for (const m of src.matchAll(/\.package\(\s*(?:name:\s*"([^"]+)",\s*)?url:\s*"([^"]+)"([^)]*)\)/g)) {
    const identity = (m[1] || m[2].split('/').pop().replace(/\.git$/, '')).toLowerCase();
    const from = m[3].match(/from:\s*"([^"]+)"/) || m[3].match(/exact:\s*"([^"]+)"/) || m[3].match(/branch:\s*"([^"]+)"/);
    external.push({ identity, url: m[2], requirement: from ? from[1] : '' });
  }
  const linkedLibraries = [...src.matchAll(/\.linkedLibrary\(\s*"([^"]+)"/g)].map((m) => m[1]);
  const linkedFrameworks = [...src.matchAll(/\.linkedFramework\(\s*"([^"]+)"/g)].map((m) => m[1]);
  const systemLibraries = [...src.matchAll(/type:\s*"system",\s*pkgConfig:\s*"([^"]+)"/g)].map((m) => m[1]);
  return { external, linkedLibraries, linkedFrameworks, systemLibraries };
}

/** Top-level `import X` module names in Swift sources. */
export function parseSwiftImports(files) {
  const names = new Set();
  for (const f of files) {
    for (const m of f.matchAll(/^import[ \t]+([A-Za-z_][\w.]*)/gm)) names.add(m[1].split('.')[0]);
  }
  return [...names].sort();
}

function walk(dir, skip, out, exts) {
  let entries = [];
  try { entries = fs.readdirSync(dir, { withFileTypes: true }); } catch { return out; }
  for (const e of entries) {
    if (e.name.startsWith('.')) continue;
    const p = path.join(dir, e.name);
    if (e.isDirectory()) { if (!skip.has(e.name)) walk(p, skip, out, exts); continue; }
    if (exts.some((x) => e.name.endsWith(x))) out.push(p);
  }
  return out;
}

export function listFiles(repo, rel, exts, skip = new Set(['.build', 'DerivedData', 'build'])) {
  return walk(path.join(repo, rel), skip, [], exts).sort();
}

// ---------- engine license text ----------

/**
 * Confirm the fetched QuickJS-NG tree carries its own MIT text instead of trusting
 * the hand-written `license=` field in engines/quickjs/VERSION.
 */
export function verifyEngineLicense(repo, detectLicenseText, engineName = 'quickjs-ng') {
  const dir = path.join(repo, 'engines', 'quickjs', 'src');
  const problems = [];
  if (!fs.existsSync(dir)) {
    return { verified: false, license: '', evidence: [], problems, missing: true };
  }
  const files = walk(dir, new Set(['.git']), [], ['.h', '.c', '.txt', 'LICENSE']).filter((f) => {
    const b = path.basename(f);
    return /^(LICENSE|COPYING|quickjs\.h|quickjs\.c|quickjs-amalgam\.c|quickjs-libc\.h)$/.test(b);
  });
  const evidence = [];
  const ids = new Set();
  for (const f of files) {
    const text = fs.readFileSync(f, 'utf8');
    const head = text.slice(0, 4000);
    const id = detectLicenseText(head);
    if (id === 'UNKNOWN') continue;
    ids.add(id);
    const line = text.slice(0, 4000).split('\n').findIndex((l) => /Permission is hereby granted/i.test(l)) + 1;
    evidence.push(`${path.relative(repo, f)}${line ? `:${line}` : ''} (${id})`);
  }
  if (!evidence.length) problems.push(`no license text found in fetched ${engineName} sources under engines/quickjs/src`);
  if (ids.size > 1) problems.push(`fetched ${engineName} sources advertise more than one license: ${[...ids].join(', ')}`);
  const license = ids.size === 1 ? [...ids][0] : '';
  if (license && license !== 'MIT') problems.push(`fetched ${engineName} source license is ${license}, not MIT`);
  return { verified: Boolean(license) && !problems.length, license, evidence, problems };
}

// ---------- collect native entries ----------

export function collectAndroid(repo, map) {
  const problems = [];
  const entries = [];
  const dir = path.join(repo, 'clients', 'android');
  const catFile = path.join(dir, 'gradle', 'libs.versions.toml');
  const catalog = fs.existsSync(catFile)
    ? parseLibsVersionsToml(fs.readFileSync(catFile, 'utf8'))
    : { versions: {}, libraries: {}, plugins: {} };
  const buildFiles = walk(dir, new Set(['build', '.gradle', 'node_modules']), [], ['.gradle.kts'])
    .filter((f) => !f.endsWith('settings.gradle.kts'));
  if (!buildFiles.length) return { entries, problems: [`no build.gradle.kts under ${path.relative(repo, dir)}`], toolchains: [] };
  const toolchains = parseToolchains({
    androidFiles: buildFiles.map((f) => ({ file: path.relative(repo, f), src: fs.readFileSync(f, 'utf8') })),
    wrapperProps: fs.existsSync(path.join(dir, 'gradle/wrapper/gradle-wrapper.properties'))
      ? fs.readFileSync(path.join(dir, 'gradle/wrapper/gradle-wrapper.properties'), 'utf8')
      : '',
  });
  for (const f of buildFiles) {
    const rel = path.relative(repo, f);
    for (const d of parseGradleBuild(fs.readFileSync(f, 'utf8'), catalog, rel)) {
      if (d.group === 'smush') {
        entries.push(nativeEntry({
          manager: 'gradle', name: `smush:${d.artifact}`, version: '0.1.0-dev', license: map.firstParty?.spdx || 'Apache-2.0',
          scope: d.scope, purpose: 'first-party Android module, not third-party', source: '', purl: '',
          scopeLabel: 'first-party code, not a third-party dependency',
          declaredIn: d.files, direct: true, firstParty: true,
        }));
        continue;
      }
      const key = d.pluginId ? map.gradlePluginIds?.[d.pluginId] : `${d.group}:${d.artifact}`;
      if (!key) { problems.push(`${rel}: Gradle plugin id "${d.pluginId}" has no Maven coordinate in scripts/license-map-native.json (gradlePluginIds)`); continue; }

      const rec = map.maven?.[key];
      if (!rec) { problems.push(`${rel}: ${key} is not in scripts/license-map-native.json — fetch its POM <licenses> and add it`); continue; }
      if (d.version && rec.version && d.version !== rec.version) {
        problems.push(`${d.files.join(', ')}: ${key} declared v${d.version} but scripts/license-map-native.json records v${rec.version} — re-verify the POM and update the map`);
      }
      if (!d.version && !rec.version) problems.push(`${d.files.join(', ')}: ${key} has no declared version and none recorded in the map`);
      if (rec.scope !== d.scope) problems.push(`${d.files.join(', ')}: ${key} declared with scope ${d.scope} but the map records ${rec.scope}`);
      const group = (d.group || key.split(':')[0]);
      const artifact = (d.artifact || key.split(':')[1]);
      entries.push(nativeEntry({
        manager: 'gradle', name: key, version: d.version || rec.version, license: rec.spdx,
        scope: d.scope, purpose: rec.purpose || '', source: rec.pom || rec.licenseText || '',
        purl: d.pluginId ? '' : `pkg:maven/${group}/${artifact}@${d.version || rec.version}`,
        declaredIn: d.files, occurrences: d.occurrences, direct: true, firstParty: false,
      }));
    }
  }
  return { entries: mergeEntries(entries), problems, toolchains };
}

export function collectApple(repo, map) {
  const problems = [];
  const entries = [];
  const sys = map.appleSystem || {};
  const dir = path.join(repo, 'clients', 'apple');
  if (!fs.existsSync(dir)) return { entries, problems: [`missing ${path.relative(repo, dir)}`], toolchains: [] };
  const manifests = listFiles(repo, 'clients/apple', ['Package.swift']).filter((f) => !f.includes('.build'));
  for (const f of manifests) {
    const rel = path.relative(repo, f);
    const pkg = parsePackageSwift(fs.readFileSync(f, 'utf8'));
    for (const dep of pkg.external) {
      const rec = map.swiftpm?.[dep.identity];
      if (!rec) { problems.push(`${rel}: SwiftPM dependency ${dep.identity} (${dep.url}) is not in scripts/license-map-native.json`); continue; }
      entries.push(nativeEntry({
        manager: 'spm', name: dep.identity, version: dep.requirement || rec.version || '', license: rec.spdx,
        scope: rec.scope || 'runtime', purpose: rec.purpose || '', source: rec.url || dep.url,
        purl: `pkg:swift/${dep.identity}@${dep.requirement || rec.version || ''}`, declaredIn: [rel], direct: true,
      }));
    }
    for (const lib of [...pkg.linkedLibraries, ...pkg.systemLibraries]) {
      const rec = sys.linkedLibraries?.[lib];
      if (!rec) { problems.push(`${rel}: linkedLibrary "${lib}" is not recorded in scripts/license-map-native.json (appleSystem.linkedLibraries)`); continue; }
      entries.push(nativeEntry({
        manager: 'apple', name: `system:${lib}`, version: 'os-provided', license: rec.spdx, scope: 'platform',
        purpose: rec.purpose || 'platform-provided system library', source: rec.licenseText || sys.licenseText || '',
        purl: `pkg:generic/${lib}`, declaredIn: [rel], direct: true,
      }));
    }
    const name = (fs.readFileSync(f, 'utf8').match(/name:\s*"([^"]+)"/) || [, 'SmushCore'])[1];
    entries.push(nativeEntry({
      manager: 'first-party', name: `spm:${name}`, version: '0.1.0-dev', license: map.firstParty?.spdx || 'Apache-2.0',
      scope: 'runtime', purpose: 'first-party Swift package (hosts the pinned QuickJS-NG amalgamation)',
      scopeLabel: 'built into the iOS/watchOS apps (first-party code)', source: '',
      purl: '', declaredIn: [rel], direct: true,
    }));
  }
  const known = new Set([...(sys.frameworks || []), ...(sys.firstPartyModules || [])]);
  const swiftFiles = listFiles(repo, 'clients/apple', ['.swift'])
    .filter((f) => !f.endsWith('Package.swift') && !f.includes(`${path.sep}Package.resolved`));
  const imports = parseSwiftImports(swiftFiles.map((f) => fs.readFileSync(f, 'utf8')));
  for (const mod of imports) {
    if (!/^[A-Z]/.test(mod)) continue; // lowercase modules are Swift/Clang stdlib names, not dependencies
    const sysMod = sys.systemModules?.[mod];
    if (sysMod) {
      entries.push(nativeEntry({
        manager: 'apple', name: `system:${mod.toLowerCase()}`, version: 'os-provided', license: sysMod.spdx, scope: 'platform',
        purpose: sysMod.purpose || 'platform-provided system module', source: sysMod.licenseText || sys.licenseText || '',
        purl: `pkg:generic/${mod.toLowerCase()}`, declaredIn: ['clients/apple Swift sources'], direct: true,
      }));
      continue;
    }
    if (known.has(mod)) {
      if ((sys.firstPartyModules || []).includes(mod)) continue;
      entries.push(nativeEntry({
        manager: 'apple', name: `framework:${mod}`, version: 'os-provided', license: sys.spdx || 'NOASSERTION',
        scope: 'platform', purpose: 'Apple system framework, dynamically linked, not redistributed',
        source: sys.licenseText || '', purl: `pkg:apple/${mod}`, declaredIn: ['clients/apple Swift sources'], direct: true,
      }));
      continue;
    }
    problems.push(`clients/apple imports unknown Swift module "${mod}" — record it in scripts/license-map-native.json (appleSystem.frameworks, appleSystem.systemModules, swiftpm, or firstPartyModules)`);
  }
  const toolchains = parseToolchains({
    projectYml: readIf(path.join(dir, 'project.yml')),
    workflowYml: readIf(path.join(repo, '.github', 'workflows', 'apple-simulator.yml'))
      + '\n' + readIf(path.join(repo, '.github', 'actions', 'apple-setup', 'action.yml')),
  });
  return { entries: mergeEntries(entries), problems, toolchains };
}

function readIf(p) { return fs.existsSync(p) ? fs.readFileSync(p, 'utf8') : ''; }

/** Merge rows that are the same component+scope, unioning the files that declare them. */
export function mergeEntries(entries) {
  const by = new Map();
  for (const e of entries) {
    const k = `${e.manager}|${e.name}|${e.scope}|${e.version}`;
    const cur = by.get(k);
    if (cur) {
      for (const f of e.declaredIn) if (!cur.declaredIn.includes(f)) cur.declaredIn.push(f);
      for (const o of e.occurrences || []) if (!cur.occurrences.includes(o)) cur.occurrences.push(o);
      continue;
    }
    by.set(k, { ...e, declaredIn: [...e.declaredIn], occurrences: [...(e.occurrences || [])] });
  }
  return [...by.values()].sort((a, b) => a.name.localeCompare(b.name));
}

function nativeEntry(e) {
  return {
    ...e,
    redistributed: SCOPE_SHIPPED[e.scope] === true,
    scopeLabel: e.scopeLabel || SCOPE_LABEL[e.scope] || e.scope,
  };
}

export function collectToolchains(repo, map, toolchains) {
  const problems = [];
  const entries = [];
  for (const t of toolchains) {
    const rec = map.toolchain?.[t.key];
    if (!rec) { problems.push(`${t.sources.join(', ')}: build toolchain "${t.key}" is not in scripts/license-map-native.json`); continue; }
    entries.push(nativeEntry({
      manager: 'toolchain', name: rec.name || t.key, version: t.version, license: rec.spdx,
      scope: 'toolchain', purpose: rec.purpose || 'build-time toolchain, not redistributed',
      source: rec.licenseText || '', purl: '', declaredIn: t.sources, direct: false,
    }));
  }
  return { entries, problems };
}
