#!/usr/bin/env node
// Unified cross-platform engine conformance report (AC-30).
//
//   node scripts/conformance-report.mjs \
//     --cases fixtures/conformance/cases.json \
//     --mock  .work-ac30/mock.xml \
//     --preview .work-ac30/preview.json \
//     --go    .work-ac30/go.json \
//     --android 'clients/android/**/build/test-results/**/*.xml' \
//     --apple build/SmushCoreTests.junit.xml \
//     --require mock,go,android,apple --out docs/CONFORMANCE.md
//
// One shared case list (fixtures/conformance/cases.json) is crossed with the test results of each
// runtime and printed as a markdown table: case × runtime → pass | fail | skip | missing | not-run | n/a.
//
//   --mock    Vitest `--reporter=junit` XML (the @smush/testing mock runtime).
//   --preview Vitest `--reporter=json --outputFile=…` output from
//             `pnpm --filter @smush/preview exec vitest run --reporter=json --outputFile=<file>`
//             (the browser preview runtime). Preview evidence is preview evidence only, never native.
//   --android Gradle JUnit XML; the value is a glob, several files are merged (JVM + instrumentation).
//   --apple   a JUnit XML converted out of the .xcresult bundle, or `xcrun xcresulttool get
//             test-results tests --format json` output (a .json file).
//   --go      `go test -json` output (NDJSON).
//
// Rules the report is opinionated about (AC-30: "mocks are distinguished from native evidence"):
//   * A runtime with no input file is `not-run`. It is never `pass`, and it never cancels a case.
//   * An identifier listed for a runtime whose results were supplied but not found is `missing`.
//   * A case with no identifier for a runtime is `n/a` (that runtime simply does not cover it).
//   * `mock` and `preview` are non-native evidence classes: they never stand in for a device run.
//   * Exit code: 0 fine, 1 something wrong (a test failed, a listed test was missing, or a required
//     runtime column is missing/not-run), 2 usage/IO error. `--allow-missing` downgrades `missing`.
import fs from 'node:fs';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

export const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const RUNTIME_ORDER = ['mock', 'preview', 'android', 'apple', 'go'];
// Evidence classes that are produced off-device: they are labelled as such in the report (AC-30).
const NON_NATIVE_EVIDENCE = new Set(['mock', 'preview']);
// Worst first: the cell reports the worst result among a case's identifiers for that runtime.
const SEVERITY = ['fail', 'missing', 'skip', 'not-run', 'pass', 'n/a'];

// ------------------------------------------------------------------ argument parsing

function usage() {
  return `usage: node scripts/conformance-report.mjs [options]
  --cases <file>        case list (default fixtures/conformance/cases.json)
  --mock <file>         Vitest JUnit XML for the mock runtime
  --preview <file...>   Vitest JSON reporter output for the browser preview runtime (glob/multi)
  --android <glob>      Gradle JUnit XML file(s) for Android (glob allowed, merged)
  --apple <file...>     Apple results: converted JUnit XML, or xcresulttool test-results JSON (glob/multi)
  --go <file>           go test -json output (NDJSON)
  --require <list>      comma-separated runtimes that must be present (default: cases.json "required")
  --allow-missing       do not fail on a listed test that is absent from a supplied results file
  --partial             absent tests in supplied results are not-run (for split CI jobs)
  --json-out <file>     write the matrix and input metadata as JSON
  --title <text>        report title (default "Cross-platform engine conformance (AC-30)")
  --note <text>         extra line under the header (repeatable)
  --out <file>          write the markdown to this file as well as stdout
  -h, --help            this text`;
}

export function parseArgs(argv) {
  const opts = { cases: 'fixtures/conformance/cases.json', inputs: {}, require: null, notes: [], allowMissing: false, title: null, out: null, help: false };
  let i = 0;
  const next = () => {
    i += 1;
    if (i >= argv.length) throw new Error(`${argv[i - 1]} needs a value`);
    return argv[i];
  };
  const nextValues = () => {
    const values = [next()];
    while (i + 1 < argv.length && !argv[i + 1].startsWith('-')) {
      i += 1;
      values.push(argv[i]);
    }
    return values;
  };
  const addInput = (runtime) => {
    const values = nextValues();
    const prev = opts.inputs[runtime];
    if (!prev) opts.inputs[runtime] = values.length === 1 ? values[0] : values;
    else opts.inputs[runtime] = [...(Array.isArray(prev) ? prev : [prev]), ...values];
  };
  for (; i < argv.length; i += 1) {
    const arg = argv[i];
    switch (arg) {
      case '--cases': opts.cases = next(); break;
      case '--mock': addInput('mock'); break;
      case '--preview': addInput('preview'); break;
      case '--android': addInput('android'); break;
      case '--apple': addInput('apple'); break;
      case '--go': addInput('go'); break;
      case '--require': opts.require = next().split(',').map((s) => s.trim()).filter(Boolean); break;
      case '--allow-missing': opts.allowMissing = true; break;
      case '--partial': opts.partial = true; break;
      case '--json-out': opts.jsonOut = next(); break;
      case '--title': opts.title = next(); break;
      case '--note': opts.notes.push(next()); break;
      case '--out': opts.out = next(); break;
      case '-h': case '--help': opts.help = true; break;
      default: throw new Error(`unknown argument ${arg}`);
    }
  }
  for (const runtime of Object.keys(opts.inputs)) {
    if (!RUNTIME_ORDER.includes(runtime)) throw new Error(`unknown runtime --${runtime}`);
  }
  return opts;
}

// ------------------------------------------------------------------ small XML helpers

function decodeEntities(text) {
  return text
    .replace(/&#x([0-9a-fA-F]+);/g, (_, h) => String.fromCodePoint(parseInt(h, 16)))
    .replace(/&#(\d+);/g, (_, d) => String.fromCodePoint(Number(d)))
    .replace(/&quot;/g, '"')
    .replace(/&apos;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

function attributes(tag) {
  const attrs = {};
  for (const match of tag.matchAll(/([A-Za-z_:][-\w:]*)\s*=\s*"([^"]*)"/g)) {
    attrs[match[1]] = decodeEntities(match[2]);
  }
  return attrs;
}

/**
 * Pull every `<testcase>` out of a JUnit XML document, without a DOM.
 * Returns {classname, name, status, detail} with status pass | fail | skip.
 */
export function parseJUnit(xml) {
  const cases = [];
  const suites = [];
  for (const match of xml.matchAll(/<testsuite\b[^>]*\bname="([^"]*)"[^>]*>/g)) {
    suites.push({ at: match.index, name: decodeEntities(match[1]) });
  }
  let cursor = 0;
  for (;;) {
    const start = xml.indexOf('<testcase', cursor);
    if (start === -1) break;
    const tagEnd = xml.indexOf('>', start);
    if (tagEnd === -1) break;
    const startTag = xml.slice(start, tagEnd + 1);
    const selfClosing = /\/>\s*$/.test(startTag);
    let body = '';
    let next = tagEnd + 1;
    if (!selfClosing) {
      const close = xml.indexOf('</testcase>', tagEnd);
      const following = xml.indexOf('<testcase', tagEnd);
      const stop = close === -1 || (following !== -1 && following < close) ? tagEnd + 1 : close;
      body = xml.slice(tagEnd + 1, stop);
      next = close === -1 || (following !== -1 && following < close) ? tagEnd + 1 : close + '</testcase>'.length;
    }
    cursor = next;
    const attrs = attributes(startTag);
    const failed = /<(failure|error)\b/.test(body);
    const skipped = /<skipped\b/.test(body);
    const suite = suites.filter((s) => s.at < start).pop()?.name ?? 'unknown';
    cases.push({
      classname: attrs.classname || suite,
      name: attrs.name ?? '(unnamed)',
      status: failed ? 'fail' : skipped ? 'skip' : 'pass',
      detail: failed
        ? firstLine(decodeEntities(body.match(/<(?:failure|error)\b[^>]*\bmessage="([^"]*)"/)?.[1] ?? body.replace(/<[^>]*>/g, ' ')))
        : skipped
          ? firstLine(decodeEntities(body.match(/<skipped\b[^>]*\bmessage="([^"]*)"/)?.[1] ?? 'skipped'))
          : '',
    });
  }
  return cases;
}

function firstLine(text) {
  return String(text).trim().split('\n').find((line) => line.trim())?.trim() ?? '';
}

/** `go test -json` NDJSON → JUnit-shaped cases, subtests aggregated into their parent test. */
export function parseGoTestJSON(text) {
  const status = new Map(); // `${package}\0${top-level test}` → rank (0 fail, 1 skip, 2 pass)
  const firstOutput = new Map();
  const apply = (key, rank, output) => {
    if (output && rank === 0 && !firstOutput.has(key)) firstOutput.set(key, firstLine(output));
    const seen = status.get(key);
    if (seen === undefined || rank < seen) status.set(key, rank);
  };
  for (const line of text.split('\n')) {
    if (!line.trim()) continue;
    let event;
    try {
      event = JSON.parse(line);
    } catch {
      continue; // build output or a partial line: never a test result
    }
    if (!event.Test) continue;
    const pkg = event.Package ?? '';
    const top = event.Test.split('/')[0];
    const key = `${pkg}\u0000${top}`;
    if (event.Action === 'output') {
      if (event.Output && /(?:^\s*(?:--- )?FAIL|\.go:\d+:)/.test(event.Output) && !firstOutput.has(key)) firstOutput.set(key, firstLine(event.Output));
      continue;
    }
    if (!['pass', 'fail', 'skip'].includes(event.Action)) continue;
    apply(key, event.Action === 'fail' ? 0 : event.Action === 'skip' ? 1 : 2, event.Output);
  }
  const out = [];
  for (const [key, rank] of status) {
    const [pkg, name] = key.split('\u0000');
    out.push({
      classname: pkg,
      name,
      status: rank === 0 ? 'fail' : rank === 1 ? 'skip' : 'pass',
      detail: firstOutput.get(key) ?? '',
    });
  }
  return out;
}

/**
 * Vitest `--reporter=json` output (`{testResults: [{name, assertionResults: [...]}]}`) →
 * JUnit-shaped cases for the browser preview runtime. A case is addressed
 * `<file> > <describe…> > <test>`, exactly like the mock runtime's JUnit names, so the same
 * case-list identifier style matches. Anything vitest did not report as passed is never a pass.
 */
export function parseVitestJSON(text, source = 'vitest json') {
  let doc;
  try {
    doc = JSON.parse(text);
  } catch (err) {
    throw new Error(`${source}: not vitest json (${err.message})`);
  }
  const suites = doc?.testResults;
  if (!Array.isArray(suites)) throw new Error(`${source}: vitest json has no testResults array`);
  const cases = [];
  for (const suite of suites) {
    if (!suite || typeof suite !== 'object') continue;
    const classname = vitestFile(suite);
    for (const assertion of suite.assertionResults ?? []) {
      if (!assertion || typeof assertion !== 'object') continue;
      const titles = Array.isArray(assertion.ancestorTitles) ? assertion.ancestorTitles.filter((t) => typeof t === 'string' && t !== '') : [];
      const name = [...titles, String(assertion.title ?? '(unnamed)')].join(' > ');
      const raw = String(assertion.status ?? '');
      const status = raw === 'passed' ? 'pass' : raw === 'failed' ? 'fail' : 'skip';
      const failures = Array.isArray(assertion.failureMessages) ? assertion.failureMessages.filter((m) => typeof m === 'string') : [];
      cases.push({
        classname,
        name,
        status,
        detail: status === 'fail' ? failures.map(firstLine).find((line) => line) ?? '' : '',
      });
    }
  }
  return cases;
}

/** The test file a vitest json suite refers to, made repo-relative when it lives in this repo. */
function vitestFile(suite) {
  const raw = String(suite?.name ?? suite?.file ?? 'unknown');
  if (!path.isAbsolute(raw)) return raw;
  const rel = path.relative(REPO_ROOT, raw).split(path.sep).join('/');
  return rel && !rel.startsWith('..') ? rel : raw;
}

const RUN_NODE_TYPES = new Set(['Repetition', 'Test Case Run']);
const BRANCH_NODE_TYPES = new Set(['Arguments', 'Device']);
const SUITE_NODE_TYPES = new Set(['Unit test bundle', 'UI test bundle', 'Test Suite', 'Suite']);

function findFailureMessage(node) {
  for (const child of node.children ?? []) {
    if (!child || typeof child !== 'object') continue;
    if (child.nodeType === 'Failure Message') return child.name ?? child.details ?? '';
    const nested = findFailureMessage(child);
    if (nested) return nested;
  }
  return null;
}

function resolveXcresultCase(node) {
  const kids = Array.isArray(node.children) ? node.children : [];
  const branches = kids.filter((c) => c && typeof c === 'object' && BRANCH_NODE_TYPES.has(c.nodeType));
  if (branches.length > 0) {
    const outcomes = branches.map(resolveXcresultCase);
    outcomes.sort((a, b) => SEVERITY.indexOf(a.status) - SEVERITY.indexOf(b.status));
    return outcomes[0];
  }
  const runs = [];
  const collectRuns = (n) => {
    for (const c of n.children ?? []) {
      if (!c || typeof c !== 'object') continue;
      if (RUN_NODE_TYPES.has(c.nodeType)) runs.push(c);
      else collectRuns(c);
    }
  };
  collectRuns(node);
  const target = runs.length > 0 ? runs.at(-1) : node;
  const verdict = String(target.result ?? '').toLowerCase();
  const status = verdict.startsWith('fail')
    ? 'fail'
    : verdict.startsWith('pass') || verdict.startsWith('expected failure')
      ? 'pass'
      : 'skip';
  const detail = status === 'fail'
    ? firstLine(String(target.failReason ?? target.failureDetail?.message ?? node.failReason ?? node.failureDetail?.message ?? findFailureMessage(target) ?? findFailureMessage(node) ?? target.details ?? node.details ?? ''))
    : '';
  return { status, detail };
}

/** `xcrun xcresulttool get test-results tests [--format json]` → JUnit-shaped cases. */
export function parseXcresulttool(json) {
  const data = JSON.parse(json);
  const cases = [];
  const byKey = new Map();
  // The document nests suites under `testNodes` (Xcode 16+) or older wrappers, so walk
  // every object and pick up "Test Case" nodes wherever they live, resolving retries from
  // Repetition / Test Case Run children rather than the rolled-up Test Case result.
  const walk = (node, suiteTrail) => {
    if (Array.isArray(node)) {
      for (const item of node) walk(item, suiteTrail);
      return;
    }
    if (!node || typeof node !== 'object') return;
    if (node.nodeType === 'Test Case') {
      const identifier = String(node.nodeIdentifier ?? node.name ?? '');
      const parts = identifier.split('/').filter(Boolean);
      const method = (parts.length > 1 ? parts.at(-1) : parts[0] ?? '').replace(/\(\)$/, '');
      const suite = parts.length > 1 ? parts.slice(0, -1).join('.') : (suiteTrail.length > 0 ? suiteTrail.join('.') : String(node.name ?? 'unknown'));
      const { status, detail } = resolveXcresultCase(node);
      const key = `${suite}/${method}`;
      const existing = byKey.get(key);
      if (!existing) {
        const entry = { classname: suite, name: method, status, detail };
        byKey.set(key, entry);
        cases.push(entry);
      } else if (SEVERITY.indexOf(status) < SEVERITY.indexOf(existing.status)) {
        existing.status = status;
        if (detail) existing.detail = detail;
      }
      return;
    }
    const nextTrail = SUITE_NODE_TYPES.has(node.nodeType) && node.name ? [...suiteTrail, String(node.name)] : suiteTrail;
    for (const value of Object.values(node)) walk(value, nextTrail);
  };
  walk(data, []);
  return cases;
}

// ------------------------------------------------------------------ input loading

function readIf(file) {
  try {
    return fs.readFileSync(file, 'utf8');
  } catch (err) {
    if (err.code === 'ENOENT') return null;
    throw new Error(`${file}: ${err.message}`);
  }
}

function expandGlob(pattern) {
  if (!/[*?[{]/.test(pattern)) return [pattern];
  if (typeof fs.globSync !== 'function') throw new Error(`this Node build has no fs.globSync; cannot expand ${pattern}`);
  return fs.globSync(pattern, { cwd: REPO_ROOT }).map((found) => (path.isAbsolute(found) ? found : path.join(REPO_ROOT, found))).sort();
}

/** Parse the supplied results for one runtime. Returns {cases, source} or null when not supplied. */
export function loadResults(runtime, spec) {
  if (!spec || (Array.isArray(spec) && spec.length === 0)) return null;
  const specs = Array.isArray(spec) ? spec : [spec];
  const files = specs.flatMap((pattern) => expandGlob(pattern));
  const parsed = [];
  let found = false;
  for (const file of files) {
    const abs = path.isAbsolute(file) ? file : path.join(REPO_ROOT, file);
    const text = readIf(abs);
    if (text === null) continue;
    found = true;
    if (runtime === 'preview') {
      parsed.push(...parseVitestJSON(text, abs));
    } else if (runtime === 'apple' && abs.endsWith('.json')) {
      parsed.push(...parseXcresulttool(text));
    } else if (runtime === 'go' && abs.endsWith('.json')) {
      parsed.push(...parseGoTestJSON(text));
    } else {
      parsed.push(...parseJUnit(text));
    }
  }
  if (!found) return null; // a listed but absent file is "not-run", never a pass
  return { cases: parsed, source: specs.join(', ') };
}

// ------------------------------------------------------------------ matching

function stripParen(name) {
  return name.replace(/\(\)$/, '');
}

/** Split a case-list identifier into {prefix, name}, matching how each runtime reports tests. */
function splitIdentifier(id) {
  const text = id.trim();
  const arrow = text.indexOf(' > '); // vitest junit: "<file> > <suite> > <test>"
  if (arrow > 0) return { prefix: text.slice(0, arrow), name: text.slice(arrow + 3) };
  const hash = text.indexOf('#'); // JUnit for Kotlin/Java: "<class>#<method>"
  if (hash > 0) return { prefix: text.slice(0, hash), name: text.slice(hash + 1) };
  const slash = text.lastIndexOf('/');
  const dot = text.indexOf('.', slash + 1); // go "<package path>.<Test>", apple "<Suite>/<test>"
  if (dot > 0) return { prefix: text.slice(0, dot), name: text.slice(dot + 1) };
  if (slash > 0) return { prefix: text.slice(0, slash), name: text.slice(slash + 1) };
  return { prefix: '', name: text };
}

/** `a` and `b` name the same suite/package/file, allowing a longer module or path prefix. */
function samePrefix(a, b) {
  if (!a || !b || a === b) return true;
  return a.endsWith(`/${b}`) || b.endsWith(`/${a}`) || a.endsWith(`.${b}`) || b.endsWith(`.${a}`);
}

/**
 * Does the case-list identifier address this result?
 * Tolerated: a longer file/package/class prefix, and `go`/vitest subtests rolled up into the parent.
 */
function matches(identifier, entry) {
  const id = splitIdentifier(identifier);
  const want = stripParen(id.name);
  const names = [entry.name, stripParen(entry.name)];
  if (!names.includes(want) && !names.some((n) => n.startsWith(`${want}/`))) return false;
  return samePrefix(entry.classname, id.prefix);
}

function worst(statuses) {
  for (const status of SEVERITY) if (statuses.includes(status)) return status;
  return 'n/a';
}

/** Cross the case list with the parsed results. */
export function buildMatrix(casesDoc, results, { partial = false } = {}) {
  const runtimes = RUNTIME_ORDER.filter((id) => casesDoc.runtimes?.some((r) => r.id === id) || casesDoc.cases.some((c) => c.tests?.[id]));
  const rows = [];
  const unmatched = new Map(runtimes.map((id) => [id, new Set()]));
  for (const runtime of runtimes) {
    for (const entry of results[runtime]?.cases ?? []) unmatched.get(runtime).add(entry);
  }
  for (const testCase of casesDoc.cases) {
    const cells = {};
    for (const runtime of runtimes) {
      const identifiers = testCase.tests?.[runtime] ?? [];
      if (identifiers.length === 0) {
        cells[runtime] = { status: 'n/a', detail: '' };
        continue;
      }
      const available = results[runtime];
      if (!available) {
        cells[runtime] = { status: 'not-run', detail: `no ${runtime} results supplied` };
        continue;
      }
      const statuses = [];
      const details = [];
      for (const identifier of identifiers) {
        const hits = available.cases.filter((entry) => matches(identifier, entry));
        if (hits.length === 0) {
          statuses.push(partial ? 'not-run' : 'missing');
          details.push(`${identifier}: not in the ${runtime} results`);
          continue;
        }
        for (const hit of hits) {
          statuses.push(hit.status);
          unmatched.get(runtime).delete(hit);
          if (hit.status === 'fail') details.push(`${identifier}: ${hit.detail || hit.classname}`);
        }
      }
      cells[runtime] = { status: worst(statuses), detail: details[0] ?? '' };
    }
    rows.push({ id: testCase.id, title: testCase.title, cells });
  }
  return { runtimes, rows, unused: unmatched };
}

// ------------------------------------------------------------------ rendering

function statusLabel(status) {
  return { pass: 'pass', fail: '**fail**', skip: 'skip', missing: 'missing', 'not-run': 'not-run', 'n/a': 'n/a' }[status];
}

export function render(casesDoc, matrix, meta) {
  const label = (id) => casesDoc.runtimes?.find((r) => r.id === id)?.label ?? id;
  const lines = [];
  lines.push(`# ${meta.title}`);
  lines.push('');
  lines.push(`Generated by \`${path.relative(REPO_ROOT, fileURLToPath(import.meta.url))}\` against \`${path.relative(REPO_ROOT, meta.casesPath)}\` (${matrix.rows.length} cases).`);
  lines.push('');
  const soft = matrix.runtimes.filter((id) => NON_NATIVE_EVIDENCE.has(id));
  if (soft.length > 0) {
    const list = soft.map((id) => `**${label(id)}**`);
    const joined = list.length === 1 ? list[0] : `${list.slice(0, -1).join(', ')} and ${list.at(-1)}`;
    lines.push(`AC-30 requires mock and native evidence to be distinguishable: the ${joined} ${list.length === 1 ? 'column is' : 'columns are'}`);
    lines.push('non-native evidence only, never standing in for a device or simulator run; a column whose');
    lines.push('evidence class is `native` comes from a device or simulator test artefact.');
  } else {
    lines.push('AC-30 requires mock and native evidence to be distinguishable: every column of this report is');
    lines.push('native evidence from a device or simulator artefact.');
  }
  if (meta.notes.length) {
    lines.push('');
    for (const note of meta.notes) lines.push(`> ${note}`);
  }
  lines.push('');
  lines.push('## Results');
  lines.push('');
  lines.push(`| Case | ${matrix.runtimes.map(label).join(' | ')} |`);
  lines.push(`| --- | ${matrix.runtimes.map(() => '---').join(' | ')} |`);
  for (const row of matrix.rows) {
    const cells = matrix.runtimes.map((runtime) => {
      const cell = row.cells[runtime];
      return cell.status === 'fail' && cell.detail ? `**fail** (${escapeCell(cell.detail)})` : statusLabel(cell.status);
    });
    lines.push(`| \`${row.id}\` — ${escapeCell(row.title)} | ${cells.join(' | ')} |`);
  }
  lines.push('');
  lines.push('Legend: `pass` a listed test ran and passed · `fail` a listed test failed · `skip` it was skipped ·');
  lines.push('`missing` the case lists a test that is absent from the supplied results (renamed or deleted) ·');
  lines.push('`not-run` no results file for that runtime, or a test absent from partial results · `n/a` the case has no test on that runtime.');
  lines.push('');
  lines.push('## Inputs');
  lines.push('');
  lines.push('| Runtime | Evidence class | Results source | Tests read | Not claimed by any case |');
  lines.push('| --- | --- | --- | --- | --- |');
  for (const runtime of RUNTIME_ORDER) {
    const info = casesDoc.runtimes?.find((r) => r.id === runtime);
    const source = meta.sources[runtime];
    const unclaimed = matrix.unused?.get(runtime)?.size ?? 0;
    lines.push(`| ${info?.label ?? runtime} | ${info?.evidence ?? '?'} | ${source ? `\`${escapeCell(source)}\`` : '*not-run: no artefact supplied*'} | ${meta.counts[runtime] ?? 0} | ${source ? unclaimed : '-'} |`);
  }
  lines.push('');
  const problems = [];
  for (const row of matrix.rows) {
    for (const runtime of matrix.runtimes) {
      const cell = row.cells[runtime];
      if (cell.status === 'fail') problems.push(`fail — \`${row.id}\` on ${label(runtime)}: ${cell.detail}`);
      if (cell.status === 'missing') problems.push(`missing — \`${row.id}\` lists a ${label(runtime)} test that the results do not contain: ${cell.detail}`);
    }
  }
  for (const runtime of meta.missingRequired) problems.push(`not-run — ${label(runtime)} is a required column but no results were supplied`);
  if (problems.length) {
    lines.push('## Problems');
    lines.push('');
    for (const problem of problems) lines.push(`- ${problem}`);
    lines.push('');
  }
  if (meta.require.length) {
    const counts = matrix.runtimes.map((runtime) => `${label(runtime)} ${countOf(matrix, runtime)}`).join(', ');
    lines.push(`Required columns: ${meta.require.join(', ')}. Cells: ${counts}.`);
  }
  return `${lines.join('\n')}\n`;
}

function countOf(matrix, runtime) {
  const tally = {};
  for (const row of matrix.rows) tally[row.cells[runtime].status] = (tally[row.cells[runtime].status] ?? 0) + 1;
  return Object.entries(tally).map(([status, n]) => `${status} ${n}`).join('/') || 'none';
}

function escapeCell(text) {
  return String(text).replace(/\|/g, '\\|');
}

// ------------------------------------------------------------------ main

export function report(opts) {
  const casesPath = path.isAbsolute(opts.cases) ? opts.cases : path.join(REPO_ROOT, opts.cases);
  const casesDoc = JSON.parse(fs.readFileSync(casesPath, 'utf8'));
  const results = {};
  const sources = {};
  const counts = {};
  for (const runtime of RUNTIME_ORDER) {
    results[runtime] = loadResults(runtime, opts.inputs[runtime]);
    if (results[runtime]) {
      sources[runtime] = results[runtime].source;
      counts[runtime] = results[runtime].cases.length;
    }
  }
  const matrix = buildMatrix(casesDoc, results, { partial: opts.partial });
  const require = (opts.require ?? casesDoc.required ?? []).filter((id) => RUNTIME_ORDER.includes(id));
  const missingRequired = require.filter((runtime) => !results[runtime]);
  const markdown = render(casesDoc, matrix, {
    title: opts.title ?? `Cross-platform engine conformance (${casesDoc.ac ?? 'AC-30'})`,
    notes: opts.notes,
    casesPath,
    sources,
    counts,
    require,
    missingRequired,
  });
  let failed = false;
  for (const row of matrix.rows) {
    for (const runtime of matrix.runtimes) {
      const status = row.cells[runtime].status;
      if (status === 'fail') failed = true;
      if (status === 'missing' && !opts.allowMissing) failed = true;
    }
  }
  if (missingRequired.length) failed = true;
  return { markdown, exitCode: failed ? 1 : 0, matrix, missingRequired, sources, counts };
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  let opts;
  try {
    opts = parseArgs(process.argv.slice(2));
  } catch (err) {
    console.error(err.message);
    console.error(usage());
    process.exit(2);
  }
  if (opts.help) {
    console.log(usage());
  } else {
    const result = report(opts);
    if (opts.out) {
      const out = path.isAbsolute(opts.out) ? opts.out : path.join(REPO_ROOT, opts.out);
      fs.mkdirSync(path.dirname(out), { recursive: true });
      fs.writeFileSync(out, result.markdown);
    }
    if (opts.jsonOut) {
      const out = path.isAbsolute(opts.jsonOut) ? opts.jsonOut : path.join(REPO_ROOT, opts.jsonOut);
      fs.mkdirSync(path.dirname(out), { recursive: true });
      fs.writeFileSync(out, `${JSON.stringify({ runtimes: result.matrix.runtimes, rows: result.matrix.rows, sources: result.sources, counts: result.counts, missingRequired: result.missingRequired, exitCode: result.exitCode }, null, 2)}\n`);
    }
    process.stdout.write(result.markdown);
    process.exit(result.exitCode);
  }
}
