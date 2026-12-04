// node:test for the parsers in scripts/check-engine-versions.mjs (R-01). Inline strings only:
// no repository files, no network, so the parsers are exercised independently of the current pins.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import {
  checkPreviewPin,
  compare,
  engineVersionFromBinary,
  findQuickjsWasmDependency,
  parseFixture,
  parseGoStringConst,
  parseArgs,
  parsePackageJsonDeps,
  parsePreviewBuildManifest,
  parsePnpmLockDependency,
  parseSha256Sums,
  parseVersionPinFile,
  readQuickjsWasmBinary,
  sha256Hex,
  vendoredTarballPath,
  verifyVendoredEngine,
  versionFromTag,
} from './check-engine-versions.mjs';

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

const VERSION_FILE = [
  'name=quickjs-ng',
  'tag=v0.18.0',
  'url=https://github.com/quickjs-ng/quickjs/releases/download/v0.18.0/quickjs-amalgam.zip',
  'sha256=6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e',
  'license=MIT',
  '',
].join('\n');

const ENGINE_GO = `package wasm

const (
	engineName = "quickjs-ng"

	engineDepModule = "github.com/example/qjs"

	engineDepVersionPinned = "v0.0.6"

	enginePinnedVersion = "0.10.1"

	enginePinnedSHA256 = "aa"
)
`;

const LOCK = `lockfileVersion: '9.0'

settings:
  autoInstallPeers: true

importers:

  packages/sdk:
    dependencies:
      some-lib:
        specifier: 1.2.3
        version: 1.2.3

  packages/preview:
    dependencies:
      '@jitl/quickjs-ng-wasmfile-release-sync':
        specifier: 0.32.0
        version: 0.32.0
      quickjs-emscripten-core:
        specifier: 0.32.0
        version: 0.32.0
    devDependencies:
      jsdom:
        specifier: 31.0.1
        version: 31.0.1

  packages/web:
    dependencies: {}
`;

test('parseVersionPinFile reads key=value pins and skips comments', () => {
  const pin = parseVersionPinFile(`# comment\n\n${VERSION_FILE}`);
  assert.equal(pin.name, 'quickjs-ng');
  assert.equal(pin.tag, 'v0.18.0');
  assert.equal(pin.license, 'MIT');
  assert.equal(pin.sha256.length, 64);
});

test('versionFromTag accepts upstream tags and rejects junk', () => {
  assert.equal(versionFromTag('v0.18.0'), '0.18.0');
  assert.equal(versionFromTag('  0.9.9  '), '0.9.9');
  assert.throws(() => versionFromTag('v0.18'), /not a QuickJS-NG release tag/);
  assert.throws(() => versionFromTag('master'), /not a QuickJS-NG release tag/);
});

test('parseVersionPinFile + versionFromTag yield the native version', () => {
  assert.equal(versionFromTag(parseVersionPinFile(VERSION_FILE).tag), '0.18.0');
});

test('parseGoStringConst reads a const from a Go source text', () => {
  assert.equal(parseGoStringConst(ENGINE_GO, 'enginePinnedVersion'), '0.10.1');
  assert.equal(parseGoStringConst(ENGINE_GO, 'engineDepModule'), 'github.com/example/qjs');
  assert.equal(parseGoStringConst('var x = "a\\tb"', 'x'), 'a\tb');
  assert.throws(() => parseGoStringConst(ENGINE_GO, 'engineMissing'), /not found/);
  // A same-suffixed constant must not satisfy the lookup.
  assert.throws(() => parseGoStringConst(ENGINE_GO, 'PinnedVersion'), /not found/);
});

test('parsePackageJsonDeps merges dependencies and prefers runtime deps', () => {
  const deps = parsePackageJsonDeps(JSON.stringify({
    dependencies: { a: '1.0.0', b: '2.0.0' },
    devDependencies: { b: '9.9.9', c: '3.0.0' },
  }));
  assert.deepEqual(deps, { a: '1.0.0', b: '2.0.0', c: '3.0.0' });
  assert.throws(() => parsePackageJsonDeps('{'), /not valid JSON/);
});

test('findQuickjsWasmDependency finds the wasm variant without naming versions', () => {
  const deps = parsePackageJsonDeps(JSON.stringify({
    dependencies: {
      '@jitl/quickjs-ng-wasmfile-release-sync': '0.32.0',
      'quickjs-emscripten-core': '0.32.0',
      jsdom: '31.0.1',
    },
  }));
  assert.deepEqual(findQuickjsWasmDependency(deps), {
    name: '@jitl/quickjs-ng-wasmfile-release-sync',
    specifier: '0.32.0',
  });
  assert.throws(
    () => findQuickjsWasmDependency({ 'quickjs-emscripten-core': '0.32.0' }),
    /expected exactly one quickjs WASM dependency, found 0/,
  );
  assert.throws(
    () => findQuickjsWasmDependency({
      '@jitl/quickjs-ng-wasmfile-release-sync': '1',
      '@jitl/quickjs-ng-wasmfile-release-async': '1',
    }),
    /found 2/,
  );
});

test('parsePnpmLockDependency reads specifier and resolved version of one importer', () => {
  assert.deepEqual(
    parsePnpmLockDependency(LOCK, 'packages/preview', '@jitl/quickjs-ng-wasmfile-release-sync'),
    { specifier: '0.32.0', version: '0.32.0' },
  );
  assert.deepEqual(
    parsePnpmLockDependency(LOCK, 'packages/sdk', 'some-lib'),
    { specifier: '1.2.3', version: '1.2.3' },
  );
  assert.deepEqual(
    parsePnpmLockDependency(LOCK, 'packages/preview', 'jsdom'),
    { specifier: '31.0.1', version: '31.0.1' },
  );
  assert.throws(() => parsePnpmLockDependency(LOCK, 'packages/web', 'jsdom'), /does not depend on/);
  assert.throws(() => parsePnpmLockDependency(LOCK, 'packages/nope', 'jsdom'), /no importer/);
});

test('engineVersionFromBinary reads the lone version string out of engine bytes', () => {
  const NUL = '\x00';
  const bytes = Buffer.from(`push_1${NUL}0.12.1${NUL}ls->addr == -1${NUL}`, 'latin1');
  assert.equal(engineVersionFromBinary(bytes), '0.12.1');
  assert.equal(engineVersionFromBinary(`${NUL}1.2.3${NUL}`), '1.2.3');
  assert.throws(() => engineVersionFromBinary(Buffer.from('no version here')), /no NUL-delimited version/);
  assert.throws(
    () => engineVersionFromBinary(Buffer.from(`${NUL}1.2.3${NUL}and${NUL}4.5.6${NUL}`, 'latin1')),
    /2 candidate versions: 1\.2\.3, 4\.5\.6/,
  );
});

test('parseFixture requires the three versions and a drift sentence', () => {
  const good = {
    native: '0.18.0',
    preview: '0.12.1',
    wasm: '0.10.1',
    acceptedDrift: 'The preview and backend engines are prebuilt artifacts we do not publish ourselves.',
  };
  assert.deepEqual(parseFixture(JSON.stringify(good)), good);
  assert.throws(() => parseFixture(JSON.stringify({ ...good, extra: 1 })), /unknown keys extra/);
  assert.throws(() => parseFixture(JSON.stringify({ preview: good.preview, wasm: good.wasm, acceptedDrift: good.acceptedDrift })), /missing native/);
  assert.throws(() => parseFixture(JSON.stringify({ ...good, native: 'v0.18.0' })), /must be "X\.Y\.Z"/);
  assert.throws(() => parseFixture(JSON.stringify({ ...good, acceptedDrift: 'too short' })), /must be a sentence/);
  assert.throws(() => parseFixture('{'), /not valid JSON/);
});

test('compare reports per-engine mismatches with a fix hint and passes when aligned', () => {
  const fixture = {
    native: '0.18.0',
    preview: '0.12.1',
    wasm: '0.10.1',
    acceptedDrift: 'upstream artifacts lag',
  };
  const ok = {
    native: { version: '0.18.0', source: 'engines/quickjs/VERSION tag' },
    preview: { version: '0.12.1', source: 'node_modules/x/dist/emscripten-module.wasm' },
    wasm: { version: '0.10.1', source: 'engine.go enginePinnedVersion' },
  };
  assert.deepEqual(compare(ok, fixture), { ok: true, problems: [] });

  const moved = compare({ ...ok, wasm: { version: '0.11.0', source: 'engine.go enginePinnedVersion' } }, fixture);
  assert.equal(moved.ok, false);
  assert.match(moved.problems[0], /^wasm: engine\.go enginePinnedVersion says 0\.11\.0 but fixtures\/engine-versions\.json says 0\.10\.1/);
  assert.match(moved.problems[0], /update fixtures\/engine-versions\.json/);

  const unreadable = compare({ ...ok, native: { error: 'file missing', source: 'engines/quickjs/VERSION' } }, fixture);
  assert.equal(unreadable.ok, false);
  assert.match(unreadable.problems[0], /native: cannot read its pin/);

  const crossCheck = compare(
    { ...ok, native: { version: '0.18.0', source: 's', crossChecks: [{ ok: false, message: 'go.mod says 0.0.7' }] } },
    fixture,
  );
  assert.equal(crossCheck.ok, false);
  assert.deepEqual(crossCheck.problems, ['native: go.mod says 0.0.7']);

  assert.deepEqual(compare({}, fixture).problems, ['native: no source was read', 'preview: no source was read', 'wasm: no source was read']);
});

test('parseArgs accepts only --repo', () => {
  assert.equal(typeof parseArgs([]).repo, 'string');
  assert.equal(parseArgs(['--repo=/tmp/other']).repo, '/tmp/other');
  assert.throws(() => parseArgs(['--verbose']), /unknown argument/);
});

// --- QJS-PV-06: the `file:` pin acceptance branch --------------------------------------------

const VENDOR_TGZ = 'file:./vendor/quickjs-emscripten/jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz';
const VENDOR_LOCK = 'file:packages/preview/vendor/quickjs-emscripten/jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz';
const DEP = { name: '@jitl/quickjs-ng-wasmfile-release-sync', specifier: VENDOR_TGZ };

test('checkPreviewPin accepts a vendored file: pin locked to the same tarball', () => {
  const check = checkPreviewPin(DEP, { specifier: VENDOR_TGZ, version: VENDOR_LOCK });
  assert.equal(check.ok, true);
});

test('checkPreviewPin rejects a file: pin locked to a different tarball name', () => {
  const check = checkPreviewPin(DEP, { specifier: VENDOR_TGZ, version: 'file:packages/preview/vendor/quickjs-emscripten/other-0.32.0.tgz' });
  assert.equal(check.ok, false);
  assert.match(check.message, /pnpm-lock\.yaml resolves/);
});

test('checkPreviewPin rejects a file: pin whose lock version is a registry version', () => {
  assert.equal(checkPreviewPin(DEP, { specifier: VENDOR_TGZ, version: '0.32.0' }).ok, false);
});

test('checkPreviewPin rejects a registry pin that diverges from package.json', () => {
  const dep = { name: DEP.name, specifier: '0.32.0' };
  assert.equal(checkPreviewPin(dep, { specifier: '0.32.0', version: '0.32.0' }).ok, true);
  assert.equal(checkPreviewPin(dep, { specifier: '0.32.0', version: '0.33.0' }).ok, false);
  assert.equal(checkPreviewPin(dep, { specifier: '0.32.0', version: VENDOR_LOCK }).ok, false);
  assert.equal(checkPreviewPin(dep, { specifier: '0.33.0', version: '0.32.0' }).ok, false);
});

test('checkPreviewPin rejects other file: spellings and escapes', () => {
  for (const specifier of ['file:../outside/x.tgz', 'file:/abs/x.tgz', 'file:x.tgz', 'link:./x']) {
    const dep = { name: DEP.name, specifier };
    assert.equal(checkPreviewPin(dep, { specifier, version: VENDOR_LOCK }).ok, false, specifier);
    assert.equal(vendoredTarballPath(specifier), null, specifier);
  }
  assert.deepEqual(vendoredTarballPath(VENDOR_TGZ), {
    tarballRel: 'packages/preview/vendor/quickjs-emscripten/jitl-quickjs-ng-wasmfile-release-sync-0.32.0.tgz',
    manifestRel: 'packages/preview/vendor/quickjs-emscripten/PREVIEW-BUILD.json',
    sumsRel: 'packages/preview/vendor/quickjs-emscripten/SHA256SUMS',
    lockVersion: VENDOR_LOCK,
  });
});

// --- QJS-PV-01: hash gate on the vendored tarball and the installed wasm ---------------------

test('parseSha256Sums reads sha256sum output and rejects junk', () => {
  assert.deepEqual(parseSha256Sums(`${'a'.repeat(64)}  x.tgz\n`), { 'x.tgz': 'a'.repeat(64) });
  assert.deepEqual(parseSha256Sums(`${'b'.repeat(64)} *y.tgz`), { 'y.tgz': 'b'.repeat(64) });
  assert.deepEqual(parseSha256Sums(`# comment\n\n${'c'.repeat(64)} sub/dir/z.tgz\n`), { 'sub/dir/z.tgz': 'c'.repeat(64) });
  assert.throws(() => parseSha256Sums('aa  x.tgz'), /not a SHA256SUMS line/);
  assert.throws(() => parseSha256Sums('not a sums line'), /not a SHA256SUMS line/);
  assert.throws(() => parseSha256Sums(`${'c'.repeat(64)}  *`), /no file name/);
  assert.throws(() => parseSha256Sums(`${'c'.repeat(64)}`), /not a SHA256SUMS line/);
});

test('parsePreviewBuildManifest requires the fields the hash gate depends on', () => {
  const good = { kind: 'preview-engine-build', tarball: 'x.tgz', tarballSha256: 'a'.repeat(64), inspection: { wasm_sha256: 'b'.repeat(64) } };
  assert.deepEqual(parsePreviewBuildManifest(JSON.stringify(good)), good);
  assert.throws(() => parsePreviewBuildManifest(JSON.stringify({ ...good, kind: 'other' })), /has kind "other"/);
  assert.throws(() => parsePreviewBuildManifest(JSON.stringify({ ...good, tarball: '' })), /no tarball file name/);
  assert.throws(() => parsePreviewBuildManifest(JSON.stringify({ ...good, tarballSha256: 'nope' })), /tarballSha256 is not 64 hex digits/);
  assert.throws(() => parsePreviewBuildManifest(JSON.stringify({ ...good, inspection: {} })), /inspection\.wasm_sha256 is not 64 hex digits/);
  assert.throws(() => parsePreviewBuildManifest('{'), /not valid JSON/);
});

test('verifyVendoredEngine passes when tarball, SHA256SUMS and the installed wasm all match', (t) => {
  // A throwaway repo layout with a synthetic vendored engine (NOT the real vendor dir), so the
  // hash gate is exercised against bytes this test controls.
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'smush-pv01-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const tarballRel = 'packages/preview/vendor/quickjs-emscripten/engine.tgz';
  const tarballPath = path.join(dir, tarballRel);
  fs.mkdirSync(path.dirname(tarballPath), { recursive: true });
  const tarball = Buffer.from('synthetic vendored tarball bytes\n');
  fs.writeFileSync(tarballPath, tarball);
  const wasm = Buffer.from(`wasm\x000.18.0\x00`, 'latin1');
  const sumsRel = 'packages/preview/vendor/quickjs-emscripten/SHA256SUMS';
  const manifestRel = 'packages/preview/vendor/quickjs-emscripten/PREVIEW-BUILD.json';
  fs.writeFileSync(path.join(dir, sumsRel), `${sha256Hex(tarball)}  engine.tgz\n`);
  fs.writeFileSync(path.join(dir, manifestRel), JSON.stringify({
    kind: 'preview-engine-build',
    tarball: 'engine.tgz',
    tarballSha256: sha256Hex(tarball),
    inspection: { wasm_sha256: sha256Hex(wasm), wasm_engine_version: '0.18.0' },
  }));
  const args = {
    repo: dir,
    tarballRel,
    manifestRel,
    sumsRel,
    installedWasmBytes: wasm,
  };
  assert.deepEqual(verifyVendoredEngine(args).filter((c) => !c.ok), []);

  // One byte in the committed tarball must be caught, and it must be caught against BOTH records.
  fs.writeFileSync(tarballPath, Buffer.from('synthetic vendored tarball bytes\r'));
  const tampered = verifyVendoredEngine(args).filter((c) => !c.ok);
  assert.equal(tampered.length, 2, 'both the PREVIEW-BUILD.json gate and the SHA256SUMS gate must fail');
  assert.match(tampered[0].message, /sha256 is [0-9a-f]{64} but packages.*PREVIEW-BUILD\.json tarballSha256 says/);
  assert.match(tampered[1].message, /SHA256SUMS says/);

  // A swapped installed wasm (tarball untouched) fails only the wasm gate.
  fs.writeFileSync(tarballPath, tarball);
  const wasmSwap = verifyVendoredEngine({ ...args, installedWasmBytes: Buffer.from('other wasm') }).filter((c) => !c.ok);
  assert.equal(wasmSwap.length, 1);
  assert.match(wasmSwap[0].message, /inspection\.wasm_sha256 says/);

  // Missing provenance records fail closed.
  fs.rmSync(path.join(dir, manifestRel));
  assert.match(verifyVendoredEngine(args)[0].message, /cannot prove the provenance/);
  fs.writeFileSync(path.join(dir, manifestRel), JSON.stringify({
    kind: 'preview-engine-build',
    tarball: 'engine.tgz',
    tarballSha256: sha256Hex(tarball),
    inspection: { wasm_sha256: sha256Hex(wasm) },
  }));
  fs.rmSync(path.join(dir, sumsRel));
  assert.ok(verifyVendoredEngine(args).some((c) => !c.ok && /cannot read .*SHA256SUMS/.test(c.message)));

  // A manifest documenting a different tarball name than the pin cannot launder bytes.
  fs.writeFileSync(path.join(dir, sumsRel), `${sha256Hex(tarball)}  engine.tgz\n`);
  fs.writeFileSync(path.join(dir, manifestRel), JSON.stringify({
    kind: 'preview-engine-build',
    tarball: 'something-else.tgz',
    tarballSha256: sha256Hex(tarball),
    inspection: { wasm_sha256: sha256Hex(wasm) },
  }));
  assert.ok(verifyVendoredEngine(args).some((c) => !c.ok && /documents tarball "something-else\.tgz"/.test(c.message)));
});

test('the real vendored engine satisfies the QJS-PV-01 hash gate', (t) => {
  const vendored = vendoredTarballPath(VENDOR_TGZ);
  let binary;
  try {
    binary = readQuickjsWasmBinary(REPO, '@jitl/quickjs-ng-wasmfile-release-sync');
  } catch (err) {
    t.skip(`no installed preview engine to hash (${err.message})`);
    return;
  }
  const checks = verifyVendoredEngine({
    repo: REPO,
    ...vendored,
    installedWasmBytes: binary.bytes,
    installedWasmLabel: binary.path,
  });
  assert.deepEqual(checks.filter((c) => !c.ok), []);
  assert.ok(checks.length >= 4, 'expected tarball-name, tarball, sums, cross-record and wasm gates');
  assert.equal(
    sha256Hex(fs.readFileSync(path.join(REPO, vendored.tarballRel))),
    parsePreviewBuildManifest(fs.readFileSync(path.join(REPO, vendored.manifestRel), 'utf8')).tarballSha256,
  );
});
