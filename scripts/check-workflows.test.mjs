#!/usr/bin/env node
// P-18: node:test for scripts/check-workflows.mjs. Small inline YAML fixtures for the
// good case and one per rule (rules 1-13), plus an assertion that the repo's real workflows
// pass. Rule fixtures mutate the shared `withJob` fixture, which is compliant by construction
// (it uses the pinned `runs-on: ubuntu-24.04` the real workflows use, never a `-latest` label).
// Run: node --test scripts/check-workflows.test.mjs

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

import { WRITE_ALLOWLIST, checkWorkflow, contextsIn, lintFiles, parseWorkflow } from './check-workflows.mjs';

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
    runs-on: ubuntu-24.04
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
/** The pinned runner block used by `withJob`; the runs-on rule fixtures replace this line. */
const RUNS_ON = '    runs-on: ubuntu-24.04\n';
/** The same block in flat form, for the tests that build a whole workflow by hand. */
const CONC_FLAT = 'concurrency:\n  group: fix-\${{ github.ref }}\n  cancel-in-progress: false\n';

function withJob(stepsYaml, permissionsYaml = 'permissions:\n  contents: read\n') {
  return `name: Fixture
on: push
${permissionsYaml}${CONCURRENCY}jobs:
  build:
${RUNS_ON}${TIMEOUT}    steps:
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

// --- rule 12: pinned runner images -------------------------------------------------------

/** One-job workflow whose `runs-on` is `${{ matrix.os }}` with the given declared values. */
function matrixJob(osValues) {
  return `name: M
on: push
permissions:
  contents: read
${CONC_FLAT}jobs:
  build:
    runs-on: \${{ matrix.os }}
${TIMEOUT}    strategy:
      matrix:
        os: [${osValues}]
    steps:
      - run: echo hi
`;
}

function runsOn(label) {
  return findings(withJob('      - run: echo hi').replace(RUNS_ON, `    runs-on: ${label}\n`));
}

/** Rule 12's exact rolling-label wording, so the assertions below stay readable. */
function rolling(label) {
  return (
    'runs-on is a rolling label, not a pinned image version (pin e.g. ubuntu-24.04 / macos-26 / ' +
    `windows-2025; docs/research/runner-images-2026-12.md R-1): ${label}`
  );
}

/** Rule 13's exact wording for one offending context at one workflow key. */function badContext(context, key, allowed) {
  return (
    `expression context "${context}" is not available in ${key} (GitHub allows: ${allowed}; see ` +
    'https://docs.github.com/en/actions/reference/workflows-and-actions/contexts#context-availability)'
  );
}

/** A `${{ … }}` expression, spelled without a template-literal escape in the fixtures. */
function E(body) {
  return '$' + '{{ ' + body + ' }}';
}

/** Sorted allow-lists as they appear in rule 13 findings. */
const JOB_ALLOWED = 'github, inputs, matrix, needs, strategy, vars';
const TOP_ALLOWED = 'github, inputs, vars';

test('rule 12: explicit image version labels pass', () => {
  assert.deepEqual(runsOn('ubuntu-24.04'), []);
  for (const label of [
    'ubuntu-22.04',
    'ubuntu-24.04',
    'ubuntu-26.04',
    'ubuntu-24.04-arm',
    'ubuntu-24.04-xlarge',
    'macos-15',
    'macos-26',
    'macos-26-arm64',
    'macos-26-xlarge',
    'windows-2022',
    'windows-2025-arm64',
    'xcode-27-xlarge',
  ]) {
    assert.deepEqual(runsOn(label), [], label);
  }
  // self-hosted runners carry no GitHub image label to pin
  assert.deepEqual(runsOn('self-hosted'), []);
  assert.deepEqual(runsOn('[self-hosted, linux, x64]'), []);
});

test('rule 12: rolling -latest labels are rejected (ubuntu-latest is Ubuntu 26.04 since 2026-11)', () => {
  for (const label of [
    'ubuntu-latest',
    'macos-latest',
    'windows-latest',
    'macos-latest-xlarge',
    'ubuntu-24.04-latest',
  ]) {
    const out = runsOn(label);
    assert.equal(out.length, 1, label);
    assert.deepEqual(out, [`fix.yml:build:runs-on: ${rolling(label)}`]);
  }
});

test('rule 12: ubuntu-slim and labels with no version are rejected', () => {
  for (const label of ['ubuntu-slim', 'ubuntu-slim-24.04', 'ubuntu', 'namespace-runner', 'Linux']) {
    const out = runsOn(label);
    assert.equal(out.length, 1, label);
    assert.match(out[0], /^fix\.yml:build:runs-on: runs-on is not (a general-purpose|a pinned GitHub-hosted)/);
  }
});

test('rule 12: missing runs-on, empty lists and non-label items are findings', () => {
  assert.deepEqual(findings(withJob('      - run: echo hi').replace(RUNS_ON, '')), [
    'fix.yml:build:runs-on: job has no runs-on',
  ]);
  assert.deepEqual(runsOn('[]'), ['fix.yml:build:runs-on: runs-on list is empty']);
  assert.deepEqual(runsOn('["", ubuntu-24.04]'), [
    'fix.yml:build:runs-on[1]: runs-on item is not a label string ("")',
  ]);
  // a list may not open with a rolling label, but extra labels after a pinned one are fine
  assert.deepEqual(runsOn('[windows-latest, x64]'), [
    `fix.yml:build:runs-on[1]: ${rolling('windows-latest')}`,
  ]);
  assert.deepEqual(runsOn('[ubuntu-24.04, x64]'), []);
});

test('rule 12: a matrix runs-on is checked against the values it can take', () => {
  assert.deepEqual(findings(matrixJob('ubuntu-24.04, macos-26')), []);
  const out = findings(matrixJob('ubuntu-24.04, ubuntu-latest'));
  assert.equal(out.length, 1, out.join('\n'));
  assert.match(out[0], /^fix\.yml:build:runs-on: runs-on matrix\.os value is a rolling label/);

  // `include:` rows are matrix values too
  const included = matrixJob('ubuntu-24.04').replace(
    '        os: [ubuntu-24.04]',
    '        include:\n          - os: ubuntu-24.04\n            goarch: amd64\n          - os: macos-26\n            goarch: arm64',
  );
  assert.deepEqual(findings(included), []);
  const badInclude = included.replace('- os: macos-26', '- os: macos-latest');
  assert.match(findings(badInclude).join('\n'), /matrix\.os value is a rolling label/);
});

test('rule 12: runs-on expressions that are not a resolvable whole matrix reference are rejected', () => {
  assert.deepEqual(runsOn('${{ matrix.os }}'), [
    "fix.yml:build:runs-on: runs-on references matrix.os, which has no values in this job's strategy",
  ]);
  // vars/inputs are GitHub-legal there but decided outside this file, so they are rejected too
  assert.deepEqual(runsOn('${{ vars.RUNNER }}'), [
    'fix.yml:build:runs-on: runs-on must be a pinned label or a whole ${{ matrix.<key> }} reference (${{ vars.RUNNER }})',
  ]);
  assert.deepEqual(runsOn('ubuntu-${{ matrix.os }}').length, 1);
});

// --- rule 13: context availability -------------------------------------------------------

/** `withJob` with the job-level key/value pair `key: value` inserted. */
function withKey(key, value) {
  return withJob('      - run: echo hi').replace(RUNS_ON, `    ${key}: ${value}\n${RUNS_ON}`);
}

test('rule 13: contextsIn lists dereferenced contexts, not properties or functions', () => {
  assert.deepEqual(
    contextsIn("${{ needs.build.outputs.env && env.TOKEN && fromJSON(steps.a.outputs.x) && vars['V'] }}"),
    ['env', 'needs', 'steps', 'vars'],
  );
  assert.deepEqual(contextsIn('group: linux-core-${{ github.workflow }}-${{ github.ref }}'), ['github']);
  assert.deepEqual(contextsIn('no expression here'), []);
});

test('rule 13: jobs.<id>.name may not use env (the preview-engine-build 422)', () => {
  const out = findings(withKey('name', 'build ${{ env.VARIANT }}'));
  assert.deepEqual(out, [`fix.yml:build:name: ${badContext('env', 'jobs.<job_id>.name', JOB_ALLOWED)}`]);

  // github/needs/matrix/vars/inputs are all listed for jobs.<job_id>.name
  assert.deepEqual(
    findings(
      withKey('name', 'b ${{ github.ref_name }} ${{ needs.setup.out }} ${{ matrix.os }} ${{ vars.CH }} ${{ inputs.flav }}'),
    ),
    [],
  );
  // step names keep the wide set: the rule is about the job title, not every `name:`
  assert.deepEqual(findings(withJob('      - name: ship ${{ env.VARIANT }}\n        run: echo hi')), []);
});

test('rule 13: runs-on and concurrency reject contexts GitHub does not resolve there', () => {
  const runs = runsOn('${{ env.RUNNER }}');
  assert.equal(runs.length, 2, runs.join('\n')); // rule 12 cannot verify it either
  assert.match(runs.join('\n'), /context "env" is not available in jobs\.<job_id>\.runs-on/);
  assert.match(runs.join('\n'), /must be a pinned label or a whole/);

  const jobConcurrency = findings(
    withJob('      - run: echo hi').replace(
      TIMEOUT,
      `    concurrency:\n      group: j-${E('steps.a.out')}-${E('github.ref')}\n      cancel-in-progress: true\n` + TIMEOUT,
    ),
  );
  assert.deepEqual(jobConcurrency, [
    `fix.yml:build:concurrency: ${badContext('steps', 'jobs.<job_id>.concurrency', JOB_ALLOWED)}`,
  ]);
  // needs/matrix are allowed at job level
  assert.deepEqual(
    findings(
      withJob('      - run: echo hi').replace(
        TIMEOUT,
        `    concurrency:\n      group: j-${E('needs.a.out')}-${E('github.ref')}\n      cancel-in-progress: true\n` + TIMEOUT,
      ),
    ),
    [],
  );
});

test('rule 13: workflow-level concurrency and run-name allow github/inputs/vars only', () => {
  const badGroup = withJob('      - run: echo hi').replace(
    CONCURRENCY,
    `concurrency:\n  group: g-${E('env.WORKFLOW')}-${E('github.ref')}\n  cancel-in-progress: true\n`,
  );
  assert.deepEqual(findings(badGroup), [
    `fix.yml:-:concurrency: ${badContext('env', 'concurrency', TOP_ALLOWED)}`,
  ]);

  const base = withJob('      - run: echo hi');
  const good = `run-name: r ${E('github.ref_name')} ${E('inputs.x')} ${E('vars.Y')}\n${base}`;
  assert.deepEqual(findings(good), []);
  const out = findings(`run-name: r ${E('env.X')}\n${base}`);
  assert.equal(out.length, 1, out.join('\n'));
  assert.deepEqual(out, [`fix.yml:-:run-name: ${badContext('env', 'run-name', TOP_ALLOWED)}`]);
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

test('a mutated copy of a real workflow trips the runner-label and context rules (red check)', () => {
  const linux = readFileSync(new URL('../.github/workflows/linux-core.yml', import.meta.url), 'utf8');
  const rolling = checkWorkflow(linux.replace('runs-on: ubuntu-24.04', 'runs-on: ubuntu-latest'), 'linux-core.yml');
  assert.equal(rolling.length, 1, rolling.join('\n'));
  assert.match(rolling[0], /^linux-core\.yml:verify:runs-on: runs-on is a rolling label/);

  // the exact line GitHub rejected with a 422 before commit 123d7e7
  const preview = readFileSync(new URL('../.github/workflows/preview-engine-build.yml', import.meta.url), 'utf8');
  const reversion = preview.replace(/^ {4}name: .*$/m, `    name: build ${E('env.VARIANT')}`);
  assert.notEqual(reversion, preview, 'expected a job-level name: line to mutate');
  const reverted = checkWorkflow(reversion, 'preview-engine-build.yml');
  assert.equal(reverted.length, 1, reverted.join('\n'));
  assert.match(reverted[0], /^preview-engine-build\.yml:build:name: expression context "env" is not available in jobs\.<job_id>\.name/);
});

test('the repo\'s real workflows pass the lint', () => {
  assert.deepEqual(lintFiles([]), []);
  assert.throws(() => lintFiles(['no-such-workflow-dir']), /no such file/);
});
