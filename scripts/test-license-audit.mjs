#!/usr/bin/env node
// Tests for the license audit (M0-004): go.mod `// indirect` classification, the native
// (Android/Apple) coordinate pipeline, engine license-text verification against the fetched
// QuickJS-NG tree, the engine's secondary Unicode-3.0 notice (P-02 / M0-004), and NOTICE
// splicing. Run: node --test scripts/test-license-audit.mjs
// Fixtures are synthetic and written to temp dirs; the one integration test shells out to the
// real audit against this repository.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import { classifyEntry, detectLicenseText, parseGoModRequires } from './license-audit-lib.mjs';
import {
  collectAndroid, parseGradleBuild, parseLibsVersionsToml, parsePackageSwift, parseToolchains, verifyEngineLicense,
} from './license-audit-native.mjs';
import { NOTICE_BEGIN, NOTICE_END, audit, collectEngine, markdown, renderNotice, spliceNotice } from './license-audit.mjs';

const MIT = `/*
 * FakeEngine
 *
 * Copyright (c) 2026 Example Author
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in
 * all copies or substantial portions of the Software.
 */
`;

function tmp(label) {
  return fs.mkdtempSync(path.join(os.tmpdir(), `licaudit-${label}-`));
}

function engineTree(label, { licenseFile = false, headers = true, version = 'name=quickjs-ng\ntag=v9.9.9\nlicense=MIT\n' } = {}) {
  const dir = tmp(label);
  fs.mkdirSync(path.join(dir, 'engines', 'quickjs', 'src'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'engines', 'quickjs', 'VERSION'), version);
  if (headers) fs.writeFileSync(path.join(dir, 'engines', 'quickjs', 'src', 'quickjs.h'), MIT);
  if (licenseFile) fs.writeFileSync(path.join(dir, 'engines', 'quickjs', 'src', 'LICENSE'), MIT);
  return dir;
}

test('go.mod require parsing keeps // indirect separate from direct', () => {
  const src = `module example

go 1.27

require (
 github.com/spf13/cobra v1.10.2
 github.com/spf13/pflag v1.0.9 // indirect
 modernc.org/sqlite v1.64.0
)

require github.com/google/uuid v1.6.0 // indirect
`;
  const req = parseGoModRequires(src);
  assert.equal(req.get('github.com/spf13/cobra').indirect, false);
  assert.equal(req.get('modernc.org/sqlite').indirect, false);
  assert.equal(req.get('github.com/spf13/pflag').indirect, true);
  assert.equal(req.get('github.com/google/uuid').indirect, true);
  assert.equal(req.get('github.com/google/uuid').version, 'v1.6.0');
  assert.equal(req.get('github.com/nope/absent'), undefined);
});

test('gate applies to shipped components; non-shipped ones are recorded', () => {
  const shipped = (license) => classifyEntry({ license, redistributed: true, scope: 'runtime' });
  assert.equal(shipped('MIT').verdict, 'allowed');
  assert.equal(shipped('Apache-2.0').verdict, 'allowed');
  assert.equal(shipped('MIT OR Apache-2.0').verdict, 'allowed');
  assert.equal(shipped('NOASSERTION').verdict, 'disallowed');
  assert.match(shipped('GPL-2.0-or-later').reason, /copyleft/);
  assert.match(shipped('LGPL-2.1-or-later').reason, /copyleft/);
  assert.match(shipped('MPL-2.0').reason, /reviewed exception/);

  const recorded = (license, scope, scopeLabel) => classifyEntry({ license, redistributed: false, scope, scopeLabel });
  assert.equal(recorded('EPL-1.0', 'test', 'test-only, never shipped').verdict, 'recorded');
  assert.equal(recorded('Apache-2.0', 'plugin', 'build-time Gradle plugin').verdict, 'recorded');
  assert.equal(recorded('NOASSERTION', 'platform', 'provided by the operating system').verdict, 'recorded');
  // A copyleft build tool must still be visible in the reason, not silently blessed.
  assert.match(recorded('GPL-2.0-with-classpath-exception', 'toolchain', 'build toolchain').reason, /never ships/);
});

test('gradle version catalog + build script parsing', () => {
  const toml = `
[versions]
okhttp = "5.5.1"
androidx-test-ext = "1.3.0"
agp = "9.5.3"
compose-bom = "2026.12.00"

[libraries]
androidx-test-ext = { module = "androidx.test.ext:junit", version.ref = "androidx-test-ext" }
compose-bom = { module = "androidx.compose:compose-bom", version.ref = "compose-bom" }

[plugins]
android-library = { id = "com.android.library", version.ref = "agp" }
`;
  const catalog = parseLibsVersionsToml(toml);
  assert.deepEqual(catalog.libraries['androidx-test-ext'], { module: 'androidx.test.ext:junit', version: '1.3.0' });
  assert.deepEqual(catalog.plugins['android-library'], { id: 'com.android.library', version: '9.5.3' });

  const build = `
plugins { alias(libs.plugins.android.library) }
dependencies {
    implementation(platform("androidx.compose:compose-bom:2026.12.00"))
    implementation("com.squareup.okhttp3:okhttp:5.5.1")
    implementation("androidx.compose.material3:material3")
    implementation(project(":core"))
    testImplementation("junit:junit:4.13.2")
    androidTestImplementation(platform(libs.compose.bom))
    androidTestImplementation(libs.androidx.test.ext)
}
`;
  const deps = parseGradleBuild(build, catalog, 'app/build.gradle.kts');
  const byCoord = Object.fromEntries(deps.map((d) => [d.key, d]));
  assert.equal(byCoord['com.squareup.okhttp3:okhttp'].version, '5.5.1');
  assert.equal(byCoord['com.squareup.okhttp3:okhttp'].scope, 'runtime');
  assert.equal(byCoord['androidx.compose:compose-bom'].scope, 'bom');
  assert.equal(byCoord['androidx.compose.material3:material3'].version, '');
  assert.equal(byCoord['junit:junit'].scope, 'test');
  assert.equal(byCoord['smush:core'].group, 'smush');
  assert.equal(byCoord['androidx.test.ext:junit'].version, '1.3.0');
  assert.equal(byCoord['plugin:com.android.library'].scope, 'plugin');

  // A platform() BOM import keeps scope "bom" when the coordinate comes from the catalog,
  // so it merges with the literal form instead of being mislabelled as the config's scope.
  const boms = deps.filter((d) => d.key === 'androidx.compose:compose-bom');
  assert.equal(boms.length, 1);
  assert.equal(boms[0].scope, 'bom');
  assert.equal(boms[0].version, '2026.12.00');
  assert.deepEqual(boms[0].occurrences.sort(), [
    'platform("androidx.compose:compose-bom:2026.12.00")',
    'platform(libs.compose.bom)',
  ]);
});

test('build toolchain versions are read out of the build configuration', () => {
  const tools = parseToolchains({
    androidFiles: [{
      file: 'app/build.gradle.kts',
      src: `android {\n compileSdk { version = release(37) { minorApiLevel = 1 } }\n buildToolsVersion = "37.0.0"\n}\n`,
    }, {
      file: 'core/build.gradle.kts',
      src: 'kotlin { jvmToolchain(21) }\n',
    }, {
      file: 'quickjs/build.gradle.kts',
      src: 'externalNativeBuild { cmake { path = file("c/CMakeLists.txt"); version = "4.1.2" } }\nndkVersion = "30.0.16248370"\n',
    }],
    wrapperProps: 'distributionUrl=https\\://services.gradle.org/distributions/gradle-9.9.3-bin.zip\n',
    projectYml: 'settings:\n  base:\n    SWIFT_VERSION: "6.0"\n',
    workflowYml: 'curl -o x.zip "https://github.com/yonaskolb/XcodeGen/releases/download/2.49.0/xcodegen.zip"\n',
  });
  const v = Object.fromEntries(tools.map((t) => [t.key, t.version]));
  assert.equal(v['gradle'], '9.9.3');
  assert.equal(v['android-platform'], '37.1');
  assert.equal(v['android-build-tools'], '37.0.0');
  assert.equal(v['android-ndk'], '30.0.16248370');
  assert.equal(v['cmake'], '4.1.2');
  assert.equal(v['jdk'], '21');
  assert.equal(v['swift-language-mode'], '6.0');
  assert.equal(v['xcodegen'], '2.49.0');
});

test('Package.swift external deps and link settings', () => {
  const pkg = `
let package = Package(
    name: "SmushCore",
    dependencies: [
        .package(url: "https://github.com/example/GrdbSwift.git", from: "6.29.0")
    ],
    targets: [
        .target(name: "SmushCore", linkerSettings: [.linkedLibrary("sqlite3"), .linkedFramework("Security")])
    ]
)
`;
  const p = parsePackageSwift(pkg);
  assert.equal(p.external.length, 1);
  assert.equal(p.external[0].identity, 'grdbswift');
  assert.equal(p.external[0].requirement, '6.29.0');
  assert.deepEqual(p.linkedLibraries, ['sqlite3']);
  assert.deepEqual(p.linkedFrameworks, ['Security']);

  // The repository's own manifest must not advertise an external SwiftPM dependency.
  const repo = execFileSync('git', ['rev-parse', '--show-toplevel'], { encoding: 'utf8' }).trim();
  const real = parsePackageSwift(fs.readFileSync(path.join(repo, 'clients/apple/Packages/SmushCore/Package.swift'), 'utf8'));
  assert.deepEqual(real.external, []);
  assert.deepEqual(real.linkedLibraries, ['sqlite3']);
});

test('engine license comes from the fetched source, not the VERSION field', () => {
  const good = engineTree('good');
  const ok = verifyEngineLicense(good, detectLicenseText, 'fake-engine');
  assert.equal(ok.verified, true);
  assert.equal(ok.license, 'MIT');
  assert.match(ok.evidence[0], /quickjs\.h:\d+ \(MIT\)/);

  const stripped = engineTree('stripped', { headers: false });
  const bad = verifyEngineLicense(stripped, detectLicenseText, 'fake-engine');
  assert.equal(bad.verified, false);
  assert.equal(bad.license, '');
  assert.match(bad.problems[0], /no license text found/);

  const gpl = engineTree('gpl', { headers: false });
  fs.writeFileSync(
    path.join(gpl, 'engines/quickjs/src/quickjs.h'),
    '/* GNU GENERAL PUBLIC LICENSE\n   Version 3, 29 June 2007 */\n',
  );
  const gplRes = verifyEngineLicense(gpl, detectLicenseText, 'fake-engine');
  assert.notEqual(gplRes.license, 'MIT');
  assert.ok(gplRes.problems.some((p) => /not MIT/.test(p)));

  // A VERSION file that claims MIT while the source disagrees must be reported.
  const mismatched = engineTree('mismatch', { version: 'name=fake-engine\ntag=v1\nlicense=BSD-3-Clause\n' });
  const problems = [];
  const entry = collectEngine(mismatched, problems, true);
  assert.equal(entry.license, 'MIT');
  assert.ok(problems.some((p) => /disagrees with the fetched source/.test(p)));

  // Not fetched at all: soft by default, hard with --require-engine-source.
  const notFetched = tmp('notfetched');
  fs.mkdirSync(path.join(notFetched, 'engines/quickjs'), { recursive: true });
  fs.writeFileSync(path.join(notFetched, 'engines/quickjs/VERSION'), 'name=fake-engine\ntag=v1\nlicense=MIT\n');
  const soft = [];
  const softEntry = collectEngine(notFetched, soft, false);
  assert.equal(softEntry.licenseVerified, false);
  assert.ok(soft.some((p) => /not fetched/.test(p) && /unverified/.test(p)));
  const hard = [];
  collectEngine(notFetched, hard, true);
  assert.ok(hard.some((p) => /--require-engine-source/.test(p)));
});

// RR8-005: audit() must hand its own requireSource decision to the engine step,
// so a programmatic opts.requireEngineSource is not silently dropped (the CLI
// flag path reads the same value from argv).
test('audit passes opts.requireEngineSource into the engine collection', () => {
  const dir = tmp('audit-require-source');
  fs.mkdirSync(path.join(dir, 'engines', 'quickjs'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'engines/quickjs/VERSION'), 'name=fake-engine\ntag=v1\nlicense=MIT\n');

  const strict = audit(dir, { requireEngineSource: true });
  assert.equal(strict.requireSource, true);
  assert.equal(strict.engine.licenseVerified, false);
  assert.ok(
    strict.engineProblems.some((p) => /not fetched/.test(p) && /required here by --require-engine-source/.test(p)),
    `hard finding missing from ${strict.engineProblems.join(' | ')}`,
  );

  const relaxed = audit(dir, { requireEngineSource: false });
  assert.equal(relaxed.requireSource, false);
  assert.ok(
    relaxed.engineProblems.some((p) => /not fetched/.test(p) && /unverified this run/.test(p)),
    `soft finding missing from ${relaxed.engineProblems.join(' | ')}`,
  );
  assert.ok(
    !relaxed.engineProblems.some((p) => /required here by --require-engine-source/.test(p)),
    'opts.requireEngineSource: false must stay soft',
  );
});

test('the engine emits its secondary Unicode-3.0 notice from scripts/notices', () => {
  // Full-text data file: byte-identical to upstream, and to the blurb the pinned
  // amalgamation embeds above the generated Unicode tables.
  const repo = execFileSync('git', ['rev-parse', '--show-toplevel'], { encoding: 'utf8' }).trim();
  const want = fs.readFileSync(path.join(repo, 'scripts/notices/unicode-3.0.txt'), 'utf8');
  assert.match(want, /^UNICODE LICENSE V3\n\nCOPYRIGHT AND PERMISSION NOTICE\n/);
  assert.match(want, /Copyright © 1991-\d{4} Unicode, Inc\./);
  const amalgam = path.join(repo, 'engines/quickjs/src/quickjs-amalgam.c');
  if (fs.existsSync(amalgam)) {
    const src = fs.readFileSync(amalgam, 'utf8');
    const m = src.match(/\/\*\n(UNICODE LICENSE V3[\s\S]*?)\n\*\//);
    assert.ok(m, 'the fetched engine must embed the Unicode license blurb next to its UCD tables');
    assert.equal(m[1], want.replace(/\s+$/, ''), 'scripts/notices/unicode-3.0.txt must match the text upstream ships');
  }

  // Wired into the engine entry and emitted by both renderers.
  const dir = engineTree('extranotice');
  fs.mkdirSync(path.join(dir, 'scripts/notices'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'scripts/notices/unicode-3.0.txt'), want);
  // The self-built server engine (ADR-0033) also carries the binding, wasi-libc and
  // compiler-rt notices; copy them so only the Unicode wiring is under test here.
  for (const f of ['third_party/fastschema-qjs/LICENSE', 'third_party/qjs-wasm/LICENSE.wasi-libc', 'third_party/qjs-wasm/LICENSE.compiler-rt']) {
    fs.mkdirSync(path.dirname(path.join(dir, f)), { recursive: true });
    fs.copyFileSync(path.join(repo, f), path.join(dir, f));
  }
  const problems = [];
  const entry = collectEngine(dir, problems, false);
  assert.deepEqual(problems, []);
  const uni = entry.extraNotices.filter((n) => n.license === 'Unicode-3.0');
  assert.equal(uni.length, 1);
  assert.equal(uni[0].text, want);
  const rep = { all: [entry], go: [], js: [], native: [], engine: entry, violations: [] };
  const md = markdown(rep);
  assert.match(md, /\| Unicode-3\.0 \|/);
  assert.match(md, /scripts\/notices\/unicode-3\.0\.txt/);
  const block = renderNotice(rep);
  assert.ok(block.indexOf('Unicode-3.0') < block.indexOf('UNICODE LICENSE V3'), 'row before the full text');
  assert.ok(block.indexOf('UNICODE LICENSE V3') < block.indexOf(NOTICE_END), 'full text inside the generated section');
  assert.equal(block.includes(`${want.trimEnd()}
`), true, 'the NOTICE block must contain the license text verbatim');

  // A missing data file is an audit finding, not a silently dropped notice.
  const bare = tmp('extranotice-missing');
  fs.mkdirSync(path.join(bare, 'engines/quickjs'), { recursive: true });
  fs.writeFileSync(path.join(bare, 'engines/quickjs/VERSION'), 'name=quickjs-ng\ntag=v1\nlicense=MIT\n');
  const missing = [];
  collectEngine(bare, missing, false);
  assert.ok(missing.some((p) => /unicode-3\.0\.txt is missing/.test(p)));
});

test('Android coordinates must be mapped, at the mapped version, with the mapped scope', () => {
  const repo = execFileSync('git', ['rev-parse', '--show-toplevel'], { encoding: 'utf8' }).trim();
  const mapPath = path.join(repo, 'scripts', 'license-map-native.json');
  const map = JSON.parse(fs.readFileSync(mapPath, 'utf8'));
  const clean = collectAndroid(repo, map);
  assert.deepEqual(clean.problems, []);
  assert.ok(clean.entries.length >= 14, `expected the declared coordinates, got ${clean.entries.length}`);
  assert.ok(clean.entries.some((e) => e.name === 'com.squareup.okhttp3:okhttp' && e.redistributed));
  const junit = clean.entries.find((e) => e.name === 'junit:junit');
  assert.equal(junit.redistributed, false, 'junit is test-only');

  const unmapped = structuredClone(map);
  delete unmapped.maven['com.squareup.okhttp3:okhttp'];
  assert.match(
    collectAndroid(repo, unmapped).problems.join('\n'),
    /com\.squareup\.okhttp3:okhttp is not in scripts\/license-map-native\.json/,
  );

  const rebumped = structuredClone(map);
  rebumped.maven['com.squareup.okhttp3:okhttp'].version = '4.12.0';
  assert.match(
    collectAndroid(repo, rebumped).problems.join('\n'),
    /records v4\.12\.0/,
  );

  const rescoped = structuredClone(map);
  rescoped.maven['junit:junit'].scope = 'runtime';
  assert.match(
    collectAndroid(repo, rescoped).problems.join('\n'),
    /declared with scope test but the map records runtime/,
  );

  const unplugged = structuredClone(map);
  delete unplugged.gradlePluginIds['com.android.application'];
  assert.match(
    collectAndroid(repo, unplugged).problems.join('\n'),
    /Gradle plugin id "com\.android\.application" has no Maven coordinate/,
  );
});

test('NOTICE generated section renders and splices idempotently', () => {
  const rep = {
    all: [
      { manager: 'go', name: 'example.com/a', version: '1.0.0', versionRaw: 'v1.0.0', license: 'MIT', direct: true, declared: true, redistributed: true, verdict: 'allowed' },
      { manager: 'go', name: 'example.com/b', version: '1.0.0', versionRaw: 'v1.0.0', license: 'ISC', direct: false, declared: true, redistributed: true, verdict: 'allowed' },
      { manager: 'gradle', name: 'com.example:c', version: '2.0', license: 'Apache-2.0', scope: 'runtime', redistributed: true, verdict: 'allowed', source: 'https://example.test/c.pom' },
      { manager: 'gradle', name: 'com.example:testonly', version: '2.0', license: 'EPL-1.0', scope: 'test', redistributed: false, verdict: 'recorded' },
      { manager: 'apple', name: 'framework:Foundation', version: 'os-provided', license: 'NOASSERTION', scope: 'platform', redistributed: false, verdict: 'recorded' },
      { manager: 'source', name: 'fake-engine', version: '9.9.9', license: 'MIT', direct: true, redistributed: true, verdict: 'allowed' },
    ],
  };
  const block = renderNotice(rep);
  assert.ok(block.startsWith(NOTICE_BEGIN));
  assert.match(block, /example\.com\/a v1\.0\.0 — MIT/);
  assert.match(block, /com\.example:c 2\.0 — Apache-2\.0/);
  assert.match(block, /framework:Foundation/);
  assert.doesNotMatch(block, /com\.example:testonly/);

  const original = 'Smush\nCopyright 2026\n\nProse that must survive.\n';
  const once = spliceNotice(original, block);
  const twice = spliceNotice(once, block);
  assert.equal(once.indexOf('Prose that must survive.') >= 0, true);
  assert.ok(once.indexOf(NOTICE_BEGIN) < once.indexOf(NOTICE_END));
  assert.equal(twice, once, 'rewriting the section must be idempotent');
  assert.equal((once.match(/BEGIN generated section/g) || []).length, 1);
});

test('audit against this repository is clean and covers the native surfaces', () => {
  const repo = execFileSync('git', ['rev-parse', '--show-toplevel'], { encoding: 'utf8' }).trim();
  const out = execFileSync(process.execPath, ['scripts/license-audit.mjs', '--json'], { cwd: repo, encoding: 'utf8', maxBuffer: 128 * 1024 * 1024 });
  const rep = JSON.parse(out);
  assert.deepEqual(rep.problems, [], 'audit reported findings');
  assert.equal(rep.violations.length, 0);

  const by = (pred) => rep.components.filter(pred);
  assert.ok(by((c) => c.manager === 'gradle').length >= 14);
  assert.ok(by((c) => c.manager === 'gradle' && c.scope === 'runtime').every((c) => c.redistributed));
  assert.ok(by((c) => c.manager === 'apple').length >= 10, 'apple system frameworks recorded');
  assert.ok(by((c) => c.manager === 'toolchain').some((c) => c.name === 'XcodeGen'));
  assert.ok(by((c) => c.manager === 'go' && c.indirect).length > 0, 'expected // indirect go requires');
  assert.ok(by((c) => c.manager === 'go' && c.indirect).every((c) => c.direct === false), 'indirect requires must not be direct');
  const engine = by((c) => c.manager === 'source');
  assert.equal(engine.length, 1);
  assert.equal(engine[0].license, 'MIT');
  assert.equal(engine[0].licenseVerified, true, 'engine MIT text must be verified in the fetched source');
  assert.equal(engine[0].extraNotices.filter((n) => n.license === 'Unicode-3.0').length, 1, 'engine must declare its Unicode-3.0 secondary notice');

  // The shipped markdown and NOTICE must carry the native rows too.
  const md = fs.readFileSync(path.join(repo, 'docs/THIRD-PARTY.md'), 'utf8');
  assert.match(md, /Android Gradle dependencies/);
  assert.match(md, /Apple Swift package and platform dependencies/);
  assert.match(md, /com\.squareup\.okhttp3:okhttp/);
  assert.match(md, /Indirect Go requires/);
  const notice = fs.readFileSync(path.join(repo, 'NOTICE'), 'utf8');
  assert.match(notice, /com\.squareup\.okhttp3:okhttp/);
  assert.match(notice, /quickjs-ng/);
  assert.match(md, /Unicode-3\.0/);
  assert.match(notice, /Unicode-3\.0/);
  assert.match(notice, /UNICODE LICENSE V3/);
});
