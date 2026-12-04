// node:test for the parsers in scripts/check-engine-versions.mjs (R-01). Inline strings only:
// no repository files, no network, so the parsers are exercised independently of the current pins.
import assert from 'node:assert/strict';
import test from 'node:test';
import {
  compare,
  engineVersionFromBinary,
  findQuickjsWasmDependency,
  parseFixture,
  parseGoStringConst,
  parseArgs,
  parsePackageJsonDeps,
  parsePnpmLockDependency,
  parseVersionPinFile,
  versionFromTag,
} from './check-engine-versions.mjs';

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
