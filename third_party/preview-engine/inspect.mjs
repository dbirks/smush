import { readFileSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { join } from 'node:path';
import { engineVersionFromBinary } from '../../scripts/check-engine-versions.mjs';

const [dir, expectedVersion] = process.argv.slice(2);
if (!dir) throw new Error('usage: node inspect.mjs <package directory> [expected engine version]');
const hash = (data) => createHash('sha256').update(data).digest('hex');
const wasm = readFileSync(join(dir, 'dist/emscripten-module.wasm'));
const version = engineVersionFromBinary(wasm);
const loader = readFileSync(join(dir, 'dist/emscripten-module.browser.mjs'), 'utf8');
const names = [...loader.matchAll(/_([A-Za-z0-9_]+)=b\.[A-Za-z0-9_]+/g)].map((m) => m[1]).sort();
const symbolsHash = hash(names.join('\n'));
console.log(`wasm_engine_version=${version}`);
console.log(`wasm_size_bytes=${wasm.length}`);
console.log(`wasm_sha256=${hash(wasm)}`);
console.log(`loader_ffi_symbols=${names.length}`);
console.log(`loader_ffi_sha256=${symbolsHash}`);
if (expectedVersion && version !== expectedVersion) throw new Error(`expected engine ${expectedVersion}, got ${version}`);
if (names.length !== 67 || new Set(names).size !== 67 || symbolsHash !== 'd55c2a49a2d924192d9821b59ecd163a74ec687b440bfc2074a6378aec0cf2be') {
  throw new Error('loader FFI symbols differ from the installed 0.32.0 baseline');
}
