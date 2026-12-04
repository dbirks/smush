import { readFileSync, writeFileSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { basename, join } from 'node:path';

const [tarball, inspection, output] = process.argv.slice(2);
if (!output) throw new Error('usage: node manifest.mjs <tarball> <inspection> <output>');
const env = process.env;
const facts = Object.fromEntries(readFileSync(inspection, 'utf8').trim().split('\n').map((line) => {
  const index = line.indexOf('=');
  return [line.slice(0, index), line.slice(index + 1)];
}));
const doc = {
  kind: 'preview-engine-build',
  upstreamRepo: env.UPSTREAM_REPO, upstreamBranch: env.UPSTREAM_BRANCH,
  upstreamCommit: env.UPSTREAM_COMMIT, upstreamPr: 287,
  emscriptenImage: env.IMAGE_REF, engineTag: env.QJS_TAG,
  engineAmalgamZipSha256: env.QJS_ZIP_SHA256, variant: env.VARIANT,
  node: process.version, pnpm: env.PNPM_VERSION,
  tarball: basename(tarball), tarballSha256: createHash('sha256').update(readFileSync(tarball)).digest('hex'),
  inspection: facts,
};
writeFileSync(output, JSON.stringify(doc, null, 2) + '\n');
