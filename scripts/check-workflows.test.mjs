#!/usr/bin/env node
// P-18: node:test for scripts/check-workflows.mjs. Small inline YAML fixtures for the
// good case and one per rule (rules 1-11), plus an assertion that the repo's real workflows
// pass. Rule fixtures mutate the shared `withJob` fixture, which is compliant by construction.
// Run: node --test scripts/check-workflows.test.mjs

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

import { WRITE_ALLOWLIST, checkWorkflow, lintFiles, parseWorkflow } from './check-workflows.mjs';

// Full 40-hex pins copied verbatim from the repo workflows (a truncated pin is a finding).
const PIN = '3d3c42e5aac5ba805825da76410c181273ba90b1';
const ARTIFACT_PIN = 'cf430e030ddbb5b0abf93d22962f4752f3646cd9';
const DIGEST = 'sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef';

const GOOD = `name: Good
on:
  push:
    branches: [main]
permissions:
  contents: read
concurrency:
  group: good-\${{ github.workflow }}-\${{ github.ref }}
  cancel-in-progress: true
jobs:
  build:
    runs-on: ubuntu-latest
    timeout-minutes: 15
    steps:
      - uses: actions/checkout@${PIN} # v7.0.1
        with:
          persist-credentials: false
      - name: Install deps
        run: pnpm install --frozen-lockfile
      - name: Test
        run: |
          set -euo pipefail
          go test ./...
          echo 'docker-compose config looks fine'
      - uses: ./local-action
      - uses: alpine@${DIGEST}
        with:
          token: \${{ secrets.GITHUB_TOKEN }}
`;

/** Findings for `text`, all filtered to one file name for easy prefix assertions. */
function findings(text, name = 'fix.yml') {
  return checkWorkflow(text, name);
}

/** The compliant concurrency block used by `withJob`; rule fixtures delete or edit it. */
const CONCURRENCY =
  'concurrency:\n  group: fixture-\${{ github.workflow }}-\${{ github.ref }}\n  cancel-in-progress: true\n';
const TIMEOUT = '    timeout-minutes: 10\n';
/** The same block in flat form, for the tests that build a whole workflow by hand. */
const CONC_FLAT = 'concurrency:\n  group: fix-\${{ github.ref }}\n  cancel-in-progress: false\n';

function withJob(stepsYaml, permissionsYaml = 'permissions:\n  contents: read\n') {
  return `name: Fixture
on: push
${permissionsYaml}${CONCURRENCY}jobs:
  build:
    runs-on: ubuntu-latest
${TIMEOUT}    steps:
${stepsYaml}
`;
}

test('clean workflow produces no findings', () => {
  assert.deepEqual(findings(GOOD), []);
});

test('parser keeps `on:` as a string key and reads block scalars', () => {
  const doc = parseWorkflow(GOOD);
  assert.equal(doc.permissions.contents, 'read');
  assert.deepEqual(doc.on.push.branches, ['main']);
  const steps = doc.jobs.build.steps;
  assert.equal(steps[0].uses, `actions/checkout@${PIN}`);
  assert.match(steps[2].run, /^set -euo pipefail\n/);
  // Block scalars keep their relative indentation; trailing newlines are normalised away.
  assert.equal(steps[2].run.split('\n').length, 3);
});

test('parser handles anchors, merge keys, flow items and folded blocks', () => {
  const text = `---
name: "Colon: test"
defaults: &def
  shell: bash
permissions: {contents: read, id-token: none}
concurrency:
  group: robust-\${{ github.ref }}
  cancel-in-progress: false
jobs:
  a:
    <<: *def
    runs-on: [self-hosted, linux]
    timeout-minutes: 5
    steps:
      - { uses: actions/checkout@${PIN}, with: { persist-credentials: false } }
      - run: >-
          echo one
          echo two
`;
  const doc = parseWorkflow(text);
  assert.deepEqual(doc.defaults, { shell: 'bash' });
  assert.equal(doc.jobs.a.shell, 'bash');
  assert.deepEqual(doc.permissions, { contents: 'read', 'id-token': 'none' });
  assert.equal(doc.jobs.a.steps[0].uses, `actions/checkout@${PIN}`);
  assert.equal(doc.jobs.a.steps[1].run, 'echo one echo two');
  assert.deepEqual(findings(text, 'robust.yml'), []);
});

test('rule 1: uses: must be pinned to a 40-hex SHA', () => {
  const out = findings(withJob('      - uses: actions/setup-go@v7'));
  assert.equal(out.length, 1);
  assert.match(out[0], /^fix\.yml:build:1: uses not pinned to a 40-hex commit SHA: actions\/setup-go@v7$/);
});

test('rule 1: a 39-hex or 41-hex ref is not a pin', () => {
  for (const ref of [`${PIN.slice(0, 39)}`, `${PIN}0`, 'main']) {
    const out = findings(withJob(`      - uses: actions/setup-go@${ref}`));
    assert.equal(out.length, 1, `ref ${ref}`);
    assert.match(out[0], /not pinned/);
  }
});

test('rule 1: local actions are allowed, container images need a digest', () => {
  assert.deepEqual(findings(withJob('      - uses: ./ci/action')), []);
  assert.deepEqual(findings(withJob(`      - uses: alpine@${DIGEST}`)), []);
  const tagged = findings(withJob('      - uses: docker://alpine:3.20'));
  assert.equal(tagged.length, 1);
  assert.match(tagged[0], /not pinned by sha256 digest/);
});

test('rule 1: job-level reusable workflow calls are pinned too', () => {
  const out = findings(`name: Re\non: push\npermissions:\n  contents: read\n${CONC_FLAT}jobs:\n  call:\n    uses: org/repo/.github/workflows/shared.yml@main\n`);
  assert.equal(out.length, 1);
  assert.match(out[0], /^fix\.yml:call:job: uses not pinned .*job-level reusable workflow call/);
});

test('rule 2: missing top-level permissions block', () => {
  const out = findings(withJob('      - run: echo hi', ''));
  assert.deepEqual(out, ['fix.yml:-:-: missing top-level permissions block']);
});

test('rule 2: write permission is rejected unless allowlisted', () => {
  const text = withJob('      - run: echo hi', 'permissions:\n  contents: write\n  issues: read\n');
  const out = findings(text);
  assert.deepEqual(out, ['fix.yml:-:-: permission "contents" is write and is not allowlisted (fix.yml:-:contents)']);

  WRITE_ALLOWLIST.add('fix.yml:-:contents');
  try {
    assert.deepEqual(findings(text), []);
  } finally {
    WRITE_ALLOWLIST.delete('fix.yml:-:contents');
  }
});

test('rule 2: allowlist keys are workflow file names, not paths', () => {
  const text = `name: X\non: push\npermissions:\n  contents: write\n${CONC_FLAT}jobs: {}\n`;
  const out = findings(text, 'repo/workflows/x.yml');
  assert.deepEqual(out, ['repo/workflows/x.yml:-:-: permission "contents" is write and is not allowlisted (x.yml:-:contents)']);
  WRITE_ALLOWLIST.add('x.yml:-:contents');
  try {
    assert.deepEqual(findings(text, 'repo/workflows/x.yml'), []);
  } finally {
    WRITE_ALLOWLIST.delete('x.yml:-:contents');
  }
});

test('rule 2: job-level permissions and write-all are checked', () => {
  const scoped = findings(withJob('      - run: echo hi').replace(TIMEOUT, `    permissions:
      pull-requests: write
${TIMEOUT}`));
  assert.equal(scoped.length, 2, scoped.join('\n'));
  assert.match(scoped[0], /^fix\.yml:build:-: permission "pull-requests" is write/);
  assert.match(scoped[1], /^fix\.yml:build:-: job-level permission "pull-requests" widens/);

  const all = findings(`name: A\non: push\npermissions: write-all\n${CONC_FLAT}jobs: {}\n`);
  assert.deepEqual(all, ['fix.yml:-:-: permission "write-all" is write and is not allowlisted (fix.yml:-:write-all)']);

  assert.deepEqual(findings(`name: A\non: push\npermissions: read-all\n${CONC_FLAT}jobs: {}\n`), []);
});

test('rule 3: publish/push commands in run: are rejected', () => {
  const cases = [
    ['npm publish', 'npm publish'],
    ['pnpm publish --no-git-checks', 'pnpm publish'],
    ['yarn publish', 'yarn publish'],
    ['docker push registry.example.com/smush:latest', 'docker push'],
    ['podman push quay.io/smush/app', 'podman push'],
    ['gh release create v1.0.0', 'gh release'],
    ['twine upload dist/*', 'twine upload'],
    ['cargo publish --crate smush', 'cargo publish'],
    ['goreleaser release --clean', 'goreleaser'],
    ['git push --follow-tags', 'git push'],
    ['xcrun altool --upload-app', 'xcrun altool'],
    ['fastlane release', 'fastlane'],
    ['./gradlew publish', 'gradlew publish'],
  ];
  for (const [command, reason] of cases) {
    const out = findings(withJob(`      - name: Publish\n        run: ${command}`));
    assert.equal(out.length, 1, command);
    assert.equal(out[0], `fix.yml:build:1 Publish: ${reason} is not an approved step`);
  }
});

test('rule 3: matching happens on the whole run: body, comments included', () => {
  const out = findings(withJob('      - name: Ship\n        run: |\n          # we deliberately do not git push from CI\n          echo ok'));
  assert.equal(out.length, 1);
  assert.match(out[0], /git push is not an approved step/);
});

test('rule 3: nearby commands that are not publishes still pass', () => {
  const out = findings(withJob(`      - uses: actions/upload-artifact@${ARTIFACT_PIN}
        with:
          name: reports
          path: dist
      - run: podman info --format json
      - run: ./gradlew :core:test :app:assembleDebug
      - run: go build -o bin/smush ./cmd/smush`));
  assert.deepEqual(out, []);
});

test('rule 4: known publishing actions are rejected even when pinned', () => {
  const out = findings(withJob(`      - uses: softprops/action-gh-release@${PIN}`));
  assert.equal(out.length, 1);
  assert.match(out[0], /publishing action is not approved/);
  // the path form of a publishing action is matched on the owner/repo prefix
  assert.equal(findings(withJob(`      - uses: docker/build-push-action/sub@${PIN}`)).length, 1);
});

test('rule 5: only secrets.GITHUB_TOKEN may be referenced', () => {
  assert.deepEqual(findings(withJob(`      - run: echo hi\n        env:\n          T: \${{ secrets.GITHUB_TOKEN }}`)), []);
  const out = findings(withJob('      - name: Ship\n        run: echo hi\n        env:\n          T: ${{ secrets.NPM_TOKEN }}'));
  assert.deepEqual(out, ['fix.yml:-:env.T: secret reference is not allowlisted: secrets.NPM_TOKEN']);
  const inRun = findings(withJob('      - run: echo ${{ secrets.OTHER }}'));
  assert.deepEqual(inRun, [
    'fix.yml:build:1: run: body interpolates a ${{ … }} expression',
    'fix.yml:-:steps.run: secret reference is not allowlisted: secrets.OTHER',
  ]);
});

test('rule 6: concurrency is required, keyed on the ref, with an explicit cancel-in-progress', () => {
  assert.deepEqual(findings(withJob('      - run: echo hi')), []);
  assert.deepEqual(findings(withJob('      - run: echo hi').replace(CONCURRENCY, '')), [
    'fix.yml:-:-: missing concurrency block',
  ]);
  assert.deepEqual(
    findings(withJob('      - run: echo hi').replace('  group: fixture-\${{ github.workflow }}-\${{ github.ref }}\n', '  group: everything\n')),
    ['fix.yml:-:-: concurrency.group must key on github.ref (or github.run_id): everything'],
  );
  assert.deepEqual(
    findings(withJob('      - run: echo hi').replace('  cancel-in-progress: true\n', '  cancel-in-progress: \n')),
    ['fix.yml:-:-: concurrency.cancel-in-progress must be an explicit true or false'],
  );
  // `false` is a legitimate choice (evidence-preserving workflows keep runs alive).
  assert.deepEqual(
    findings(withJob('      - run: echo hi').replace('  cancel-in-progress: true\n', '  cancel-in-progress: false\n')),
    [],
  );
});

test('rule 7: actions/checkout must not persist credentials', () => {
  assert.deepEqual(findings(withJob(`      - uses: actions/checkout@${PIN}`)), [
    'fix.yml:build:1: actions/checkout must set with.persist-credentials: false (an expression is not an explicit false)',
  ]);
  assert.deepEqual(findings(withJob(`      - uses: actions/checkout@${PIN}
        with:
          persist-credentials: true`)), [
    'fix.yml:build:1: actions/checkout must set with.persist-credentials: false (an expression is not an explicit false)',
  ]);
  assert.deepEqual(findings(withJob(`      - uses: actions/checkout@${PIN}
        with:
          persist-credentials: \${{ github.event_name != 'pull_request' }}`)), [
    'fix.yml:build:1: actions/checkout must set with.persist-credentials: false (an expression is not an explicit false)',
  ]);
  // a non-checkout action needs no such block
  assert.deepEqual(findings(withJob(`      - uses: actions/setup-go@${PIN}`)), []);
});

test('rule 8: fork/secrets-bearing triggers are rejected in every on: shape', () => {
  const base = withJob('      - run: echo hi');
  const cases = [
    ['pull_request_target', 'on: pull_request_target'],
    ['workflow_run', 'on: [push, workflow_run]'],
    ['issue_comment', 'on:\n  pull_request:\n  issue_comment:\n    types: [created]'],
  ];
  for (const [trigger, onYaml] of cases) {
    const out = findings(base.replace('on: push\n', `${onYaml}\n`));
    assert.deepEqual(out, [`fix.yml:-:-: trigger "${trigger}" is not approved (runs unreviewed code with a repo token)`]);
  }
  // the plain pull_request trigger stays allowed
  assert.deepEqual(findings(base.replace('on: push\n', 'on:\n  push:\n    branches: [main]\n  pull_request:\n')), []);
});

test('rule 9: run: bodies may not interpolate expressions', () => {
  assert.deepEqual(findings(withJob('      - name: Greet\n        run: echo "${{ matrix.os }}"')), [
    'fix.yml:build:1 Greet: run: body interpolates a ${{ … }} expression',
  ]);
  assert.deepEqual(findings(withJob('      - run: |\n          echo "$TITLE"\n          curl "$URL"\n        env:\n          URL: \${{ github.serverURL }}\n          TITLE: \${{ job.title }}')), []);
});

test('rule 10: job-level permissions may narrow but never widen the top-level block', () => {
  assert.deepEqual(
    findings(withJob('      - run: echo hi').replace(TIMEOUT, `    permissions:
      contents: read
${TIMEOUT}`)),
    [],
  );
  assert.deepEqual(
    findings(withJob('      - run: echo hi').replace(TIMEOUT, `    permissions:
      actions: read
${TIMEOUT}`)),
    ['fix.yml:build:-: job-level permission "actions" widens the top-level permissions block'],
  );
});

test('rule 11: every job with steps sets a whole-minute timeout', () => {
  assert.deepEqual(findings(withJob('      - run: echo hi').replace(TIMEOUT, '')), [
    'fix.yml:build:-: job has no timeout-minutes',
  ]);
  for (const bad of ['zero', '-5', '1.5', '6h']) {
    const out = findings(withJob('      - run: echo hi').replace(TIMEOUT, `    timeout-minutes: ${bad}\n`));
    assert.equal(out.length, 1, bad);
    assert.match(out[0], /timeout-minutes must be a whole number of minutes/);
  }
  // a reusable-workflow call cannot carry the key and is exempt
  assert.deepEqual(
    findings(
      'name: Call\non: push\npermissions:\n  contents: read\nconcurrency:\n  group: call-${{ github.ref }}\n  cancel-in-progress: false\njobs:\n  call:\n    uses: org/repo/.github/workflows/shared.yml@' +
        PIN +
        '\n',
    ),
    [],
  );
});

test('every finding is a file:job:step: reason line', () => {
  const text = withJob(`      - uses: actions/setup-go@v7
      - name: Publish
        run: npm publish
      - run: echo \${{ secrets.TOKEN }}
`);
  const out = findings(text, 'bad.yml');
  assert.ok(out.length >= 4, out.join('\n'));
  for (const line of out) assert.match(line, /^bad\.yml:[^:]*:[^:]*: \S/);
});

test('unparseable YAML is reported instead of throwing', () => {
  const out = findings('name: Tabs\non:\n\t- push\npermissions:\n  contents: read\njobs: {}\n');
  assert.equal(out.length, 1);
  assert.match(out[0], /^fix\.yml:-:-: YAML parse error: /);
});

test('a mutated copy of a real workflow is rejected (red check)', () => {
  const url = new URL('../.github/workflows/linux-core.yml', import.meta.url);
  const text = readFileSync(url, 'utf8');
  const mutated = text
    .replace('permissions:\n  contents: read\n', 'permissions:\n  contents: write\n')
    .replace(/actions\/checkout@[0-9a-f]{40}/, 'actions/checkout@v7')
    .replace('run: pnpm install --frozen-lockfile', 'run: npm publish')
    .replace('run: scripts/fetch-quickjs.sh', 'run: git push --follow-tags');
  const out = checkWorkflow(mutated, 'linux-core.yml');
  assert.match(out.join('\n'), /permission "contents" is write/);
  assert.match(out.join('\n'), /uses not pinned/);
  assert.match(out.join('\n'), /npm publish is not an approved step/);
  assert.match(out.join('\n'), /git push is not an approved step/);
  for (const line of out) assert.match(line, /^linux-core\.yml:[^:]*:[^:]*: \S/);
});

test('the repo\'s real workflows pass the lint', () => {
  assert.deepEqual(lintFiles([]), []);
  assert.throws(() => lintFiles(['no-such-workflow-dir']), /no such file/);
});
