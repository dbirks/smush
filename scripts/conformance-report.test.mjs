// node:test over scripts/conformance-report.mjs with synthetic JUnit/go-test-json fixtures (AC-30).
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { buildMatrix, loadResults, parseArgs, parseGoTestJSON, parseJUnit, parseXcresulttool, render, report } from './conformance-report.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const DATA = path.join(HERE, 'testdata', 'conformance');
const read = (name) => fs.readFileSync(path.join(DATA, name), 'utf8');

const CASES = {
  ac: 'AC-30',
  runtimes: [
    { id: 'mock', label: 'Mock runtime', evidence: 'mock' },
    { id: 'android', label: 'Android', evidence: 'native' },
    { id: 'apple', label: 'Apple', evidence: 'native' },
    { id: 'go', label: 'Go server wasm', evidence: 'native' },
  ],
  required: ['mock'],
  cases: [
    {
      id: 'timeout-interrupts-runaway-script',
      title: 'An infinite loop is interrupted',
      tests: {
        mock: ['packages/testing/test/host.test.ts > host event dispatch and staleness (AC-30) > ignores events addressed to another instance'],
        android: ['com.smush.quickjs.QuickJsEngineTest#interruptsInfiniteLoop'],
        apple: ['EngineTests/testInfiniteLoopIsInterrupted'],
        go: ['internal/backend/wasm.TestLoopTerminates'],
      },
    },
    {
      id: 'storage-quota-budget',
      title: 'Storage quota',
      tests: {
        mock: ['packages/testing/test/fakes.test.ts > storage fakes > answers QUOTA when a write would pass the app byte quota, changing nothing'],
        apple: ['EngineTests/testWatchMemoryLimitTriggersOutOfMemoryAndDisposesEngine'],
      },
    },
    {
      id: 'queued-work-cancel',
      title: 'Queued work cancels',
      tests: {
        mock: ['packages/testing/test/host.test.ts > registry-driven defaults (SDK-03) > answers a method that is not in the registry with UNAVAILABLE'],
        android: ['com.smush.quickjs.QuickJsEngineTest#commitsCounterAndHandlesEvent'],
        apple: ['ReleaseCacheTests/testBootWatchdogCancellationResolvesWithoutHanging'],
        go: ['internal/backend/wasm.TestMemBombContained'],
      },
    },
    {
      id: 'envelope-contract',
      title: 'Bridge responses carry the contract envelope',
      tests: {
        android: ['com.smush.app.HostBridgeMethodsTest#responsesAlwaysCarryRequestIdAndContractEnvelope'],
        apple: ['EngineTests/testTimerInterruptReportsFatal'],
      },
    },
    { id: 'no-coverage-here', title: 'Only the mock runtime covers this', tests: {} },
    {
      id: 'renamed-away',
      title: 'A test that no longer exists',
      tests: { android: ['com.smush.core.DeletedTest#gone'], go: ['internal/backend/wasm.TestNeverWritten'] },
    },
  ],
};

function matrix(results) {
  return buildMatrix(CASES, results);
}

test('parseJUnit reads pass, failure and skipped cases from Gradle/Vitest XML', () => {
  const android = parseJUnit(read('android.xml'));
  assert.equal(android.length, 4);
  const byName = Object.fromEntries(android.map((c) => [c.name, c]));
  assert.equal(byName.commitsAndDeliversEvents.status, 'pass');
  assert.equal(byName.interruptsInfiniteLoop.status, 'fail');
  assert.match(byName.interruptsInfiniteLoop.detail, /expected an interrupt/);
  assert.equal(byName.containsOutOfMemory.status, 'pass');
  assert.equal(byName.commitsCounterAndHandlesEvent.status, 'skip');
  assert.equal(byName.commitsCounterAndHandlesEvent.classname, 'com.smush.quickjs.QuickJsEngineTest');

  const mock = parseJUnit(read('mock-pass.xml'));
  assert.equal(mock.length, 3);
  // A Vitest suite name carries the describe path inside the test name, entities decoded.
  assert.ok(mock.some((c) => c.name === 'host event dispatch and staleness (AC-30) > ignores events addressed to another instance'));
  assert.equal(mock.find((c) => c.name.includes('QUOTA')).status, 'fail');
});

test('parseGoTestJSON aggregates subtests and keeps the package as the classname', () => {
  const go = parseGoTestJSON(read('go.json'));
  assert.deepEqual(go.map((c) => c.name).sort(), ['TestFSWriteMutationsFailHonestly', 'TestLoopTerminates', 'TestMemBombContained']);
  const loop = go.find((c) => c.name === 'TestLoopTerminates');
  assert.equal(loop.status, 'fail');
  assert.match(loop.detail, /driver_test\.go:42/);
  assert.equal(loop.classname, 'github.com/dbirks/smush/internal/backend/wasm');
  // The subtest only rolled up; it is not a case of its own.
  assert.ok(!go.some((c) => c.name.includes('/')));
  assert.equal(go.find((c) => c.name === 'TestMemBombContained').status, 'pass');
});

test('parseXcresulttool finds Test Case nodes at any depth', () => {
  const apple = parseXcresulttool(read('apple-xcresult.json'));
  assert.equal(apple.length, 3);
  assert.deepEqual(
    apple.map((c) => `${c.classname}/${c.name}`).sort(),
    ['SmushCoreTests.EngineTests/testInfiniteLoopIsInterrupted', 'SmushCoreTests.EngineTests/testTimerInterruptReportsFatal', 'SmushCoreTests.ReleaseCacheTests/testBootWatchdogCancellationResolvesWithoutHanging'],
  );
  assert.equal(apple.find((c) => c.name === 'testTimerInterruptReportsFatal').status, 'fail');
  assert.equal(apple.find((c) => c.name === 'testBootWatchdogCancellationResolvesWithoutHanging').status, 'skip');
});

test('loadResults returns null when the file is absent, never an empty pass', () => {
  assert.equal(loadResults('mock', path.join(DATA, 'no-such-file.xml')), null);
  assert.equal(loadResults('apple', 'definitely/missing.json'), null);
  const mock = loadResults('mock', path.join(DATA, 'mock-pass.xml'));
  assert.equal(mock.cases.length, 3);
  assert.equal(mock.source, path.join(DATA, 'mock-pass.xml'));
});

test('the matrix crosses every case with every runtime', () => {
  const results = {
    mock: loadResults('mock', path.join(DATA, 'mock-pass.xml')),
    android: loadResults('android', path.join(DATA, 'android*.xml')),
    apple: loadResults('apple', path.join(DATA, 'apple-junit.xml')),
    go: loadResults('go', path.join(DATA, 'go.json')),
  };
  const built = matrix(results);
  const cells = Object.fromEntries(built.rows.map((row) => [row.id, row.cells]));

  assert.equal(cells['timeout-interrupts-runaway-script'].mock.status, 'pass'); // long mock identifier matched by suffix
  assert.equal(cells['timeout-interrupts-runaway-script'].android.status, 'fail');
  assert.equal(cells['timeout-interrupts-runaway-script'].apple.status, 'pass'); // Suite/method matched inside SmushCoreTests.EngineTests
  assert.equal(cells['timeout-interrupts-runaway-script'].go.status, 'fail');
  assert.equal(cells['storage-quota-budget'].mock.status, 'fail');
  assert.equal(cells['storage-quota-budget'].apple.status, 'fail');
  assert.equal(cells['queued-work-cancel'].android.status, 'skip'); // an assumption-skip is not a pass
  assert.equal(cells['queued-work-cancel'].go.status, 'pass');
  assert.equal(cells['envelope-contract'].mock.status, 'n/a'); // the case names no mock test
  assert.equal(cells['envelope-contract'].android.status, 'pass'); // merged from the second Gradle file
  assert.equal(cells['envelope-contract'].apple.status, 'missing'); // JUnit conversion never reported it
  assert.equal(cells['no-coverage-here'].go.status, 'n/a');
  assert.equal(cells['renamed-away'].android.status, 'missing');
  assert.equal(cells['renamed-away'].go.status, 'missing');
  assert.equal(cells['renamed-away'].mock.status, 'n/a');
});

test('a runtime with no results file is not-run, not pass', () => {
  const built = matrix({ mock: loadResults('mock', path.join(DATA, 'mock-pass.xml')) });
  const row = built.rows.find((r) => r.id === 'timeout-interrupts-runaway-script');
  assert.equal(row.cells.mock.status, 'pass');
  for (const runtime of ['android', 'apple', 'go']) assert.equal(row.cells[runtime].status, 'not-run', runtime);
});

test('the rendered markdown shows the status, the inputs and the problems', () => {
  const results = {
    mock: loadResults('mock', path.join(DATA, 'mock-pass.xml')),
    android: loadResults('android', path.join(DATA, 'android*.xml')),
    apple: loadResults('apple', path.join(DATA, 'apple-junit.xml')),
    go: loadResults('go', path.join(DATA, 'go.json')),
  };
  const built = matrix(results);
  const markdown = render(CASES, built, {
    title: 'Conformance Test',
    notes: ['built from synthetic fixtures'],
    casesPath: path.join(DATA, 'cases.json'),
    sources: { mock: 'mock-pass.xml', android: 'android*.xml' },
    counts: { mock: 3, android: 5 },
    require: ['apple'],
    missingRequired: ['apple'],
  });
  assert.match(markdown, /^# Conformance Test$/m);
  assert.ok(markdown.includes('| `timeout-interrupts-runaway-script`'));
  assert.ok(markdown.includes('**fail**'));
  assert.ok(markdown.includes('not-run'));
  assert.ok(markdown.includes('n/a'));
  assert.ok(markdown.includes('missing'));
  assert.ok(markdown.includes('## Problems'));
  assert.ok(markdown.includes('Apple is a required column'));
  assert.ok(markdown.includes('*not-run: no artefact supplied*'));
});

test('report() decides the exit code: failures and missing required columns are fatal', () => {
  const base = { cases: path.join(DATA, 'cases.json'), require: [], allowMissing: false, notes: [], inputs: {} };
  const notRun = report({ ...base, require: ['mock'] });
  assert.equal(notRun.exitCode, 1); // required mock column absent
  assert.ok(notRun.markdown.includes('not-run'));

  const failing = report({ ...base, inputs: { mock: path.join(DATA, 'mock-pass.xml'), go: path.join(DATA, 'go.json'), android: path.join(DATA, 'android*.xml'), apple: path.join(DATA, 'apple-junit.xml') } });
  assert.equal(failing.exitCode, 1); // a failing test is fatal even with all columns present
  assert.ok(failing.markdown.includes('**fail**'));

  const partial = report({ ...base, inputs: { mock: path.join(DATA, 'mock-pass.xml') } });
  assert.equal(partial.exitCode, 1); // the fixture has a deliberately failing mock case

  const clean = report({ ...base, inputs: { mock: path.join(DATA, 'mock-clean.xml') }, require: ['mock'] });
  assert.equal(clean.exitCode, 0);
  assert.ok(clean.markdown.includes('not-run')); // the other runtimes were never supplied
  assert.ok(clean.markdown.includes('| pass |'));

  // A test that vanished from a supplied artefact is fatal, unless --allow-missing says otherwise.
  const vanishing = { ...base, inputs: { mock: path.join(DATA, 'mock-clean.xml'), android: path.join(DATA, 'android-app.xml') }, require: ['mock'] };
  assert.equal(report(vanishing).exitCode, 1);
  assert.match(report(vanishing).markdown, /missing —/);
  assert.equal(report({ ...vanishing, allowMissing: true }).exitCode, 0);
});

test('parseArgs accepts the documented flags', () => {
  const opts = parseArgs(['--android', 'a/*.xml', '--apple', 'x.json', '--go', 'g.json', '--mock', 'm.xml', '--require', 'go,mock', '--allow-missing', '--out', 'docs/CONFORMANCE.md', '--note', 'hello']);
  assert.deepEqual(opts.inputs, { android: 'a/*.xml', apple: 'x.json', go: 'g.json', mock: 'm.xml' });
  assert.deepEqual(opts.require, ['go', 'mock']);
  assert.equal(opts.allowMissing, true);
  assert.equal(opts.out, 'docs/CONFORMANCE.md');
  assert.deepEqual(opts.notes, ['hello']);
  assert.throws(() => parseArgs(['--nope', 'x']), /unknown argument/);
  assert.throws(() => parseArgs(['--mock']), /needs a value/);
});

test('partial native results never claim an absent test passed', () => {
  const results = { android: loadResults('android', path.join(DATA, 'android-app.xml')) };
  const built = buildMatrix(CASES, results, { partial: true });
  assert.equal(built.rows.find((r) => r.id === 'envelope-contract').cells.android.status, 'pass');
  assert.equal(built.rows.find((r) => r.id === 'renamed-away').cells.android.status, 'not-run');
  const mixed = { ...CASES, cases: [{ id: 'mixed', title: 'mixed', tests: { android: ['com.smush.app.HostBridgeMethodsTest#responsesAlwaysCarryRequestIdAndContractEnvelope', 'com.smush.core.DeletedTest#gone'] } }] };
  assert.equal(buildMatrix(mixed, results, { partial: true }).rows[0].cells.android.status, 'not-run');
});

test('JSON output contains the same matrix as markdown', async () => {
  const { execFileSync } = await import('node:child_process');
  const os = await import('node:os');
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'smush-conformance-'));
  try {
    const out = path.join(dir, 'report.json');
    execFileSync(process.execPath, [path.join(HERE, 'conformance-report.mjs'), '--cases', path.join(DATA, 'cases.json'), '--android', path.join(DATA, 'android-app.xml'), '--partial', '--require', '', '--json-out', out]);
    const doc = JSON.parse(fs.readFileSync(out, 'utf8'));
    assert.equal(doc.rows.find((r) => r.id === 'envelope-contract').cells.android.status, 'pass');
    assert.ok(doc.rows.some((r) => r.cells.android.status === 'not-run'));
    assert.equal(doc.exitCode, 0);
  } finally { fs.rmSync(dir, { recursive: true, force: true }); }
});

test('parseArgs accepts multiple files after --apple', () => {
  const opts = parseArgs(['--apple', 'ios.json', 'watch.json', 'ui.json', '--partial', '--require', '']);
  assert.deepEqual(opts.inputs.apple, ['ios.json', 'watch.json', 'ui.json']);
  assert.equal(opts.partial, true);
  assert.deepEqual(opts.require, []);
});

test('parseXcresulttool reads Xcode testNodes JSON, retries, and multiple Apple bundles against cases.json', async () => {
  const { execFileSync } = await import('node:child_process');
  const os = await import('node:os');

  // Matches `xcrun xcresulttool get test-results tests --path <bundle>` schema (docs/research/xcresult-attempts.md §1).
  const iosBundle = {
    testPlanConfigurations: [{ configurationId: '1', configurationName: 'Test Scheme Action' }],
    devices: [{ deviceId: 'sim-ios', deviceName: 'iPhone 17', platform: 'iOS Simulator' }],
    testNodes: [
      {
        nodeType: 'Test Plan',
        name: 'SmushPhone',
        result: 'Failed',
        children: [
          {
            nodeType: 'Unit test bundle',
            name: 'SmushCoreTests',
            result: 'Failed',
            children: [
              {
                nodeType: 'Test Suite',
                name: 'EngineTests',
                result: 'Failed',
                children: [
                  {
                    nodeType: 'Test Case',
                    name: 'testInfiniteLoopIsInterrupted()',
                    nodeIdentifier: 'EngineTests/testInfiniteLoopIsInterrupted()',
                    result: 'Passed',
                  },
                  {
                    nodeType: 'Test Case',
                    name: 'testTimerInterruptReportsFatal()',
                    nodeIdentifier: 'EngineTests/testTimerInterruptReportsFatal()',
                    result: 'Failed',
                    children: [
                      {
                        nodeType: 'Failure Message',
                        name: 'EngineTests.swift:170: failed - expected fatal envelope',
                        result: 'Failed',
                      },
                    ],
                  },
                ],
              },
              {
                nodeType: 'Test Suite',
                name: 'CapabilityBrokerStorageTests',
                result: 'Passed',
                children: [
                  {
                    nodeType: 'Test Case',
                    name: 'testSQLiteStorageCRUDPaginationTransactionQuotaAndWipe()',
                    nodeIdentifier: 'CapabilityBrokerStorageTests/testSQLiteStorageCRUDPaginationTransactionQuotaAndWipe()',
                    result: 'Passed',
                  },
                ],
              },
            ],
          },
        ],
      },
    ],
  };

  const watchBundle = {
    testPlanConfigurations: [{ configurationId: '1', configurationName: 'Test Scheme Action' }],
    devices: [{ deviceId: 'sim-watch', deviceName: 'Apple Watch Series 11', platform: 'watchOS Simulator' }],
    testNodes: [
      {
        nodeType: 'Test Plan',
        name: 'SmushCore',
        result: 'Passed',
        children: [
          {
            nodeType: 'Unit test bundle',
            name: 'SmushCoreTests',
            result: 'Passed',
            children: [
              {
                nodeType: 'Test Suite',
                name: 'EngineTests',
                result: 'Passed',
                children: [
                  {
                    nodeType: 'Test Case',
                    name: 'testWatchMemoryLimitTriggersOutOfMemoryAndDisposesEngine()',
                    nodeIdentifier: 'EngineTests/testWatchMemoryLimitTriggersOutOfMemoryAndDisposesEngine()',
                    result: 'Passed',
                  },
                ],
              },
              {
                nodeType: 'Test Suite',
                name: 'OutboxTests',
                result: 'Passed',
                children: [
                  {
                    nodeType: 'Test Case',
                    name: 'testQuotasRowsAndBytesPerApp()',
                    nodeIdentifier: 'OutboxTests/testQuotasRowsAndBytesPerApp()',
                    result: 'Passed',
                  },
                ],
              },
              {
                nodeType: 'Test Suite',
                name: 'ReleaseCacheTests',
                result: 'Passed',
                children: [
                  {
                    // Aggregate result stays Failed on some Xcode bundles; last Repetition determines pass.
                    nodeType: 'Test Case',
                    name: 'testBootWatchdogCancellationResolvesWithoutHanging()',
                    nodeIdentifier: 'ReleaseCacheTests/testBootWatchdogCancellationResolvesWithoutHanging()',
                    result: 'Failed',
                    details: 'Passed after 1 retry',
                    children: [
                      {
                        nodeType: 'Repetition',
                        name: 'Retry 1',
                        nodeIdentifier: '1',
                        result: 'Failed',
                        children: [{ nodeType: 'Failure Message', name: 'transient timeout', result: 'Failed' }],
                      },
                      {
                        nodeType: 'Repetition',
                        name: 'Retry 2',
                        nodeIdentifier: '2',
                        result: 'Passed',
                      },
                    ],
                  },
                ],
              },
            ],
          },
        ],
      },
    ],
  };

  const parsedWatch = parseXcresulttool(JSON.stringify(watchBundle));
  assert.equal(parsedWatch.find((c) => c.name === 'testBootWatchdogCancellationResolvesWithoutHanging').status, 'pass');

  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'smush-apple-conformance-'));
  try {
    const iosPath = path.join(dir, 'SmushCoreTests.json');
    const watchPath = path.join(dir, 'SmushCoreWatchTests.json');
    const out = path.join(dir, 'conformance-apple.json');
    fs.writeFileSync(iosPath, JSON.stringify(iosBundle));
    fs.writeFileSync(watchPath, JSON.stringify(watchBundle));

    let exitCode = 0;
    try {
      execFileSync(process.execPath, [
        path.join(HERE, 'conformance-report.mjs'),
        '--apple', iosPath, watchPath,
        '--partial', '--require', '',
        '--json-out', out,
      ]);
    } catch (err) {
      exitCode = err.status;
    }
    assert.equal(exitCode, 1); // intentional failure in iosBundle triggers exit 1
    const doc = JSON.parse(fs.readFileSync(out, 'utf8'));
    const byId = Object.fromEntries(doc.rows.map((r) => [r.id, r.cells.apple]));
    assert.equal(byId['timeout-interrupts-runaway-script'].status, 'pass');
    assert.equal(byId['memory-budget-contained'].status, 'pass');
    assert.equal(byId['jobs-budget-quota'].status, 'pass');
    assert.equal(byId['storage-quota-budget'].status, 'pass');
    assert.equal(byId['cancellation-stops-inflight-work'].status, 'pass');
    assert.equal(byId['timer-fault-reports-fatal-and-disposes'].status, 'fail');
    assert.match(byId['timer-fault-reports-fatal-and-disposes'].detail, /EngineTests\.swift:170/);
    assert.equal(byId['stale-instance-event-dropped'].status, 'not-run');
    assert.equal(byId['stale-generation-rejected'].status, 'n/a');
  } finally { fs.rmSync(dir, { recursive: true, force: true }); }
});
