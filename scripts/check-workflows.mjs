#!/usr/bin/env node
// P-18: CI workflow lint. Rejects unapproved publish/push steps, unpinned third-party
// actions, missing/over-broad permissions and unexpected secret access in every
// .github/workflows/*.yml file.
//
// Policy (P-18 "do not publish packages, images, source, apps or release artifacts
// externally without separate authorization", SMUSH_IMPLEMENTATION_SPEC.md:43; SHA pinning
// per the note in .github/workflows/linux-core.yml; docs/STATUS.md P-18; rules 6-11 are the
// gaps found by docs/research/workflow-perms-2026-12-04.md, finding WF-05):
//   1. every `uses:` is pinned to a full 40-hex commit SHA (local `./` actions and
//      digest-pinned `docker://` images are accepted);
//   2. a top-level `permissions:` block exists and no permission grants `write`
//      unless it is listed in WRITE_ALLOWLIST below;
//   3. no `run:` step executes a publish/push command;
//   4. no `uses:` refers to a known publishing action;
//   5. the only secret referenced is `secrets.GITHUB_TOKEN`;
//   6. a top-level `concurrency:` block sets `group` and an explicit `cancel-in-progress`;
//   7. every `actions/checkout` step sets `persist-credentials: false`;
//   8. no `pull_request_target` / `workflow_run` / `issue_comment` trigger;
//   9. no `${{ }}` expression is interpolated inside a `run:` body;
//   10. a job-level `permissions:` block may not mention a scope the top-level block
//       does not already list (job blocks may narrow, never widen);
//   11. every job that declares `steps:` sets a positive `timeout-minutes`;
//   12. every `runs-on` names a pinned image label (no `*-latest`, no `ubuntu-slim`), and a
//       `${{ matrix.* }}` runner is checked against the matrix values it can take;
//   13. `run-name`, `concurrency`, `jobs.<id>.name`, `jobs.<id>.concurrency` and
//       `jobs.<id>.runs-on` may only reference contexts GitHub allows in that position
//       (see CONTEXT_AVAILABILITY below; `env.*` in a job name is a hard 422 at dispatch).
//
// The workflows themselves are read-only here: when one legitimately needs a write
// permission, add it to the allowlist with a comment naming the reason instead of
// editing the workflow from this script.
//
// Usage: node scripts/check-workflows.mjs [file-or-dir ...]   (--quiet hides the ok line)
// Exit: 0 = clean, 1 = violations printed as `file:job:step: reason`.
//
// No third-party dependencies: workflows are YAML, but the repo has no YAML parser in
// its root dependencies, so parseWorkflow() below implements the documented subset
// (block mappings/sequences, quoted + plain scalars, flow collections, block scalars,
// `&anchor`/`*alias`/`<<:` merging and `#` comments) that GitHub workflow files are
// written in. Anything outside that subset is reported as a finding, never skipped.

import { existsSync, readFileSync, readdirSync, statSync } from 'node:fs';
import { dirname, isAbsolute, join, relative, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const SHA_PIN_RE = /^[0-9a-f]{40}$/i;
const IMAGE_DIGEST_RE = /^sha256:[0-9a-f]{64}$/i;

/** `uses:` repositories that publish releases/artifacts on our behalf. */
export const PUBLISHING_ACTIONS = [
  'softprops/action-gh-release',
  'actions/create-release',
  'actions/upload-release-asset',
  'docker/build-push-action',
  'pypa/gh-action-pypi-publish',
  'ncipollo/release-action',
];

/**
 * Approved `<workflow-file>:<job>:<permission>` write grants, keyed by the workflow file
 * name (`release.yml`, not its path). Empty by design: nothing in this repo needs write
 * access today (all five workflows are `permissions: contents: read`). Use
 * `<file>:-:<permission>` for a top-level grant, e.g.
 *   'release.yml:-:contents', // P-18 exception: signed release job pushes the tag
 */
export const WRITE_ALLOWLIST = new Set([]);

/** The only `secrets.<NAME>` reference CI may make. */
export const SECRET_ALLOWLIST = new Set(['GITHUB_TOKEN']);

/**
 * Rule 8: triggers whose jobs check out / execute code that the base repository never
 * reviewed, while still holding a token scoped to it. None of these may appear; adding one
 * needs a security re-read (see WF-10 in docs/research/workflow-perms-2026-12-04.md).
 */
export const DENIED_TRIGGERS = new Set(['pull_request_target', 'workflow_run', 'issue_comment']);

/** Rule 9: GitHub expression start. Expressions belong in `with:`/`env:`/`if:`, not in `run:`. */
const INTERPOLATION_RE = /\$\{\{/;

/**
 * Rule 12: accepted runner labels. An image label must name its OS/major version explicitly:
 * `ubuntu-latest` moved from 24.04 to 26.04 during 2026-11 without a single line of this repo
 * changing, and that swap alone moves `/tmp` onto a quota'd tmpfs, Podman 4.9.3 → 5.7.0 and
 * host CMake 3.31.6 → 4.5.1 — see docs/research/runner-images-2026-12.md (R-1, R-7, R-11).
 * `ubuntu-slim` is rejected for a different reason: it is an unprivileged container runner with
 * a 1 vCPU / 5 GB shape and a hard 15-minute job ceiling, not a build image.
 */
export const PINNED_IMAGE_LABEL_RES = [
  /^ubuntu-\d{2}\.\d{2}(-\d+)?(-(arm|arm64|x64|large|xlarge))*$/,
  /^macos-\d{2}(-(arm64|intel|large|xlarge))*$/,
  /^windows-(?:\d{4}|\d{2})(-(arm64|large|xlarge))*$/,
  /^xcode-\d{2}(-(arm64|large|xlarge))*$/,
];

/**
 * A self-hosted runner list (`[self-hosted, linux, x64]`) carries no GitHub image label to pin:
 * the image is whatever the operator maintains, so the label rule does not apply to it.
 */
export const SELF_HOSTED_LABEL = 'self-hosted';

/**
 * Rule 13: which contexts GitHub resolves for each expression-bearing key. Transcribed from
 * the "Context availability" table of the workflow-syntax/contexts reference:
 * https://docs.github.com/en/actions/reference/workflows-and-actions/contexts#context-availability
 * (read 2026-12-05). The table is exhaustive for the keys below — a context that is not listed
 * is not resolved there, and GitHub rejects the whole workflow run at parse/dispatch time with
 * an "Unrecognized named-value" 422 rather than evaluating it to empty. That is exactly how
 * `name: build ${{ env.VARIANT }}` broke `preview-engine-build.yml`: `env` is available in
 * step-level keys, not in `jobs.<job_id>.name`.
 */
export const CONTEXT_AVAILABILITY_URL =
  'https://docs.github.com/en/actions/reference/workflows-and-actions/contexts#context-availability';

export const CONTEXT_AVAILABILITY = new Map([
  // key in this map -> contexts GitHub allows in that position (from the table above)
  ['run-name', ['github', 'inputs', 'vars']],
  ['concurrency', ['github', 'inputs', 'vars']],
  ['jobs.<job_id>.concurrency', ['github', 'needs', 'strategy', 'matrix', 'inputs', 'vars']],
  ['jobs.<job_id>.name', ['github', 'needs', 'strategy', 'matrix', 'vars', 'inputs']],
  ['jobs.<job_id>.runs-on', ['github', 'needs', 'strategy', 'matrix', 'vars', 'inputs']],
]);

/** `run:` bodies matching any of these are treated as publish/push steps. */
export const RUN_BLOCKLIST = [
  { reason: 'npm publish', re: /(^|[\s;&|(])npm\s+publish\b/ },
  { reason: 'pnpm publish', re: /(^|[\s;&|(])pnpm\s+publish\b/ },
  { reason: 'yarn publish', re: /(^|[\s;&|(])yarn\s+publish\b/ },
  { reason: 'docker push', re: /(^|[\s;&|(])docker\s+push\b/ },
  { reason: 'podman push', re: /(^|[\s;&|(])podman\s+push\b/ },
  { reason: 'gh release', re: /(^|[\s;&|(])gh\s+release\b/ },
  { reason: 'twine upload', re: /(^|[\s;&|(])twine\s+upload\b/ },
  { reason: 'cargo publish', re: /(^|[\s;&|(])cargo\s+publish\b/ },
  { reason: 'goreleaser', re: /(^|[\s;&|(])[\w./-]*goreleaser\b/ },
  { reason: 'git push', re: /(^|[\s;&|(])git\s+push\b/ },
  { reason: 'xcrun altool', re: /(^|[\s;&|(])xcrun\s+altool\b/ },
  { reason: 'fastlane', re: /(^|[\s;&|(])[\w./-]*fastlane\b/ },
  { reason: 'gradlew publish', re: /(^|[\s;&|(])[\w./-]*gradlew\b[^\n]*\bpublish\b/ },
];

// ---------------------------------------------------------------------------
// Minimal YAML subset reader
// ---------------------------------------------------------------------------

class YamlError extends Error {}

/** Strip a trailing `#` comment that starts outside quotes. */
function stripComment(line) {
  let quote = null;
  let out = '';
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (quote) {
      out += ch;
      if (quote === '"' && ch === '\\') {
        out += line[++i] ?? '';
        continue;
      }
      if (ch === quote) {
        if (quote === "'" && line[i + 1] === "'") out += line[++i];
        else quote = null;
      }
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      out += ch;
      continue;
    }
    if (ch === '#' && (i === 0 || /\s/.test(line[i - 1]))) break;
    out += ch;
  }
  return out.replace(/\s+$/, '');
}

function toLines(text) {
  const out = [];
  const rows = text.replace(/\r\n?/g, '\n').split('\n');
  for (let idx = 0; idx < rows.length; idx++) {
    const raw = rows[idx];
    const lead = /^[ \t]*/.exec(raw)[0];
    if (lead.includes('\t')) throw new YamlError(`tab used for indentation (line ${idx + 1})`);
    const indent = lead.length;
    const stripped = raw.slice(indent);
    const content = stripComment(stripped).replace(/^ +/, '');
    out.push({
      n: idx + 1,
      indent,
      raw,
      content,
      blank: content === '' && stripped.trim() === '',
      seq: /^-(?:\s|$)/.test(content),
      docMarker: indent === 0 && /^(-{3}|\.{3})\s*$/.test(content),
    });
  }
  return out;
}

const KEY_RE = /^("(?:[^"\\]|\\.)*"|'(?:[^']|'')*'|[^:]+?)\s*:(?:\s+([\s\S]*))?$/;

function parseKey(content) {
  const m = KEY_RE.exec(content);
  if (!m) return null;
  // Keys stay strings: YAML 1.1 would turn `on:`/`yes:` into booleans, and GitHub
  // Actions keys (`on:`, `if:`) must survive verbatim.
  return { key: decodeKey(m[1]), rest: (m[2] ?? '').trim() };
}

function decodeKey(tok) {
  const t = tok.trim();
  if (t.startsWith('"') && t.endsWith('"') && t.length > 1) {
    try {
      return JSON.parse(t);
    } catch {
      return t.slice(1, -1);
    }
  }
  if (t.startsWith("'") && t.endsWith("'") && t.length > 1) return t.slice(1, -1).replace(/''/g, "'");
  return t;
}

function decodeScalar(tok) {
  const t = tok.trim();
  if (t === '') return '';
  if (t.startsWith('"') && t.endsWith('"') && t.length > 1) {
    try {
      return JSON.parse(t);
    } catch {
      return t.slice(1, -1);
    }
  }
  if (t.startsWith("'") && t.endsWith("'") && t.length > 1) return t.slice(1, -1).replace(/''/g, "'");
  if (/^(null|Null|NULL|~)$/.test(t)) return null;
  if (t === 'true' || t === 'True' || t === 'TRUE') return true;
  if (t === 'false' || t === 'False' || t === 'FALSE') return false;
  return t;
}

function splitTopLevel(body, sep) {
  const parts = [];
  let quote = null;
  let depth = 0;
  let cur = '';
  for (let i = 0; i < body.length; i++) {
    const ch = body[i];
    if (quote) {
      cur += ch;
      if (quote === '"' && ch === '\\') cur += body[++i] ?? '';
      else if (ch === quote) {
        if (quote === "'" && body[i + 1] === "'") cur += body[++i];
        else quote = null;
      }
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      cur += ch;
      continue;
    }
    if (ch === '[' || ch === '{') depth++;
    if (ch === ']' || ch === '}') depth--;
    if (ch === sep && depth === 0) {
      parts.push(cur);
      cur = '';
      continue;
    }
    cur += ch;
  }
  parts.push(cur);
  return parts;
}

function parseFlow(text) {
  const t = text.trim();
  if (t.startsWith('[') && t.endsWith(']')) {
    const inner = t.slice(1, -1).trim();
    return inner === '' ? [] : splitTopLevel(inner, ',').map((p) => parseFlow(p));
  }
  if (t.startsWith('{') && t.endsWith('}')) {
    const inner = t.slice(1, -1).trim();
    const out = {};
    if (inner === '') return out;
    for (const part of splitTopLevel(inner, ',')) {
      const m = /^\s*("(?:[^"\\]|\\.)*"|'(?:[^']|'')*'|[^:]+?)\s*:\s*([\s\S]*)$/.exec(part);
      if (!m) throw new YamlError(`invalid flow mapping entry: ${part.trim()}`);
      out[decodeKey(m[1])] = parseFlow(m[2]);
    }
    return out;
  }
  return decodeScalar(t);
}

const BLOCK_HEADER_RE = /^([|>])([+-]?)(\d*)([+-]?)$/;

function isBlockHeader(rest) {
  return BLOCK_HEADER_RE.test(rest.trim());
}

function readBlockScalar(lines, pos, parentIndent, header) {
  const m = BLOCK_HEADER_RE.exec(header.trim());
  const style = m[1];
  const chomp = m[2] || m[4] || '';
  const explicit = m[3] ? Number(m[3]) : 0;
  const collected = [];
  let i = pos;
  let contentIndent = explicit ? parentIndent + explicit : -1;
  for (; i < lines.length; i++) {
    const l = lines[i];
    if (l.blank) {
      // A blank line belongs to the scalar only while more indented content follows.
      let next = i + 1;
      while (next < lines.length && lines[next].blank) next++;
      if (next >= lines.length || lines[next].indent <= parentIndent) break;
      collected.push('');
      i = next - 1;
      continue;
    }
    if (l.indent <= parentIndent) break;
    if (contentIndent < 0) contentIndent = l.indent;
    collected.push(l.raw.slice(Math.min(l.indent, contentIndent)));
  }
  let text = '';
  if (style === '|') {
    text = collected.join('\n');
  } else {
    // Folded: join continuation lines with a space, keep blank-line paragraphs.
    const paras = [];
    let cur = null;
    for (const line of collected) {
      if (line.trim() === '') {
        cur = null;
        continue;
      }
      if (cur === null) {
        cur = line.trim();
        paras.push(cur);
      } else paras[paras.length - 1] = `${cur} ${line.trim()}`;
    }
    text = paras.join('\n\n');
  }
  if (chomp === '-') text = text.replace(/\n+$/, '');
  else if (chomp !== '+') text = text.replace(/\n*$/, '');
  return { value: text, next: i };
}

/** Parse a YAML-subset document into plain JS values. Throws YamlError on anything odd. */
export function parseWorkflow(text) {
  const lines = toLines(text);
  const anchors = new Map();
  const significant = (i) => {
    let j = i;
    while (j < lines.length && (lines[j].blank || lines[j].content === '' || lines[j].docMarker)) j++;
    return j;
  };

  function parseNode(i, indent) {
    const j = significant(i);
    if (j >= lines.length || lines[j].indent < indent) return [null, i];
    const line = lines[j];
    if (line.seq) return parseSeq(j, line.indent);
    return parseMap(j, line.indent);
  }

  function parseMap(i, indent) {
    const out = {};
    let pos = i;
    for (;;) {
      pos = significant(pos);
      if (pos >= lines.length) break;
      const line = lines[pos];
      if (line.indent < indent) break;
      if (line.indent > indent) {
        throw new YamlError(`unexpected indentation at line ${line.n}`);
      }
      if (line.seq) throw new YamlError(`sequence item where a mapping key was expected (line ${line.n})`);
      const kv = parseKey(line.content);
      if (!kv) throw new YamlError(`expected "key: value" at line ${line.n} (${line.content})`);
      // Minimal anchor / alias / merge-key support (`base: &a`, `<<: *a`, `key: *a`).
      let rest = kv.rest;
      let anchorName = null;
      const am = /^&([A-Za-z_][\w-]*)\s*([\s\S]*)$/.exec(rest);
      if (am) {
        anchorName = am[1];
        rest = am[2].trim();
      }
      const alias = /^\*([A-Za-z_][\w-]*)$/.exec(rest);
      pos++;
      let value;
      if (alias) {
        value = structuredClone(anchors.get(alias[1]) ?? null);
      } else if (rest !== '') {
        if (isBlockHeader(rest)) {
          const r = readBlockScalar(lines, pos, indent, rest);
          value = r.value;
          pos = r.next;
        } else {
          value = parseFlow(rest);
        }
      } else {
        const nxt = significant(pos);
        if (nxt < lines.length && lines[nxt].indent > indent) {
          [value, pos] = parseNode(pos, lines[nxt].indent);
        } else if (nxt < lines.length && lines[nxt].indent === indent && lines[nxt].seq) {
          [value, pos] = parseSeq(nxt, indent);
        } else {
          value = null; // explicit-empty (`pull_request:`) or comment-only block
        }
      }
      if (anchorName) anchors.set(anchorName, value);
      if (kv.key === '<<' && value && typeof value === 'object' && !Array.isArray(value)) {
        for (const [k, v] of Object.entries(value)) if (!(k in out)) out[k] = v;
      } else {
        out[kv.key] = value;
      }
    }
    return [out, pos];
  }

  function parseSeq(i, indent) {
    const out = [];
    let pos = i;
    for (;;) {
      pos = significant(pos);
      if (pos >= lines.length) break;
      const line = lines[pos];
      if (line.indent < indent) break;
      if (line.indent > indent) throw new YamlError(`unexpected indentation at line ${line.n}`);
      if (!line.seq) throw new YamlError(`mapping key where a sequence item was expected (line ${line.n})`);
      const dash = /^-(\s*)/.exec(line.content)[0];
      const inner = line.content.slice(dash.length);
      const itemIndent = indent + dash.length;
      pos++;
      if (inner === '') {
        const nxt = significant(pos);
        if (nxt < lines.length && lines[nxt].indent > indent) {
          let value;
          [value, pos] = parseNode(pos, lines[nxt].indent);
          out.push(value);
        } else {
          out.push(null);
        }
        continue;
      }
      if (isBlockHeader(inner)) {
        const r = readBlockScalar(lines, pos, indent, inner);
        out.push(r.value);
        pos = r.next;
        continue;
      }
      if (inner.startsWith('{') || inner.startsWith('[')) {
        out.push(parseFlow(inner));
        continue;
      }
      const kv = parseKey(inner);
      if (kv) {
        // Compact block mapping: the first key sits on the dash line, the rest align
        // with it. Rewrite the dash line as a plain key line and parse a mapping.
        lines[pos - 1] = { ...line, content: inner, indent: itemIndent, seq: false };
        const [value, after] = parseMap(pos - 1, itemIndent);
        out.push(value);
        pos = after;
      } else {
        out.push(parseFlow(inner));
      }
    }
    return [out, pos];
  }

  return parseNode(0, 0)[0] ?? {};
}

// ---------------------------------------------------------------------------
// Checks
// ---------------------------------------------------------------------------

function stepLabel(step, index) {
  if (step && typeof step === 'object' && typeof step.name === 'string' && step.name !== '') {
    return `${index} ${step.name}`;
  }
  return String(index);
}

function collectStrings(node, acc, path) {
  if (typeof node === 'string') acc.push({ text: node, key: path.slice(-2).join('.') });
  else if (Array.isArray(node)) for (const item of node) collectStrings(item, acc, path);
  else if (node && typeof node === 'object') {
    for (const [k, v] of Object.entries(node)) collectStrings(v, acc, [...path, k]);
  }
  return acc;
}

function checkUses(uses, out) {
  const value = String(uses ?? '').trim();
  if (value === '') {
    out('empty uses');
    return;
  }
  if (value.startsWith('./') || value.startsWith('.\\')) return; // local action
  if (value.startsWith('docker://')) {
    const digest = value.slice('docker://'.length).split('@')[1];
    if (digest && IMAGE_DIGEST_RE.test(digest)) return;
    out(`container image is not pinned by sha256 digest: ${value}`);
    return;
  }
  const repo = value.split('@')[0];
  const ref = value.slice(repo.length + 1);
  if (IMAGE_DIGEST_RE.test(ref)) return; // registry image pinned by digest
  if (value.indexOf('@') < 1 || !SHA_PIN_RE.test(ref)) {
    out(`uses not pinned to a 40-hex commit SHA: ${value}`);
    return;
  }
  const name = repo.replace(/^([^/]+\/[^/]+)\/.*$/, '$1');
  if (PUBLISHING_ACTIONS.includes(name)) out(`publishing action is not approved: ${value}`);
}

/**
 * Lint one workflow document.
 * @param {string} text workflow YAML
 * @param {string} name display name (path) used in every finding
 * @param {{reason?: string}} [meta] optional wording override for the parse-error finding
 * @returns {string[]} `name:job:step: reason` findings, empty when the file is clean
 */
export function checkWorkflow(text, name, meta = {}) {
  const findings = [];
  const emit = (job, step, reason) => findings.push(`${name}:${job}:${step}: ${reason}`);

  let doc;
  try {
    doc = parseWorkflow(text);
  } catch (err) {
    // A workflow we cannot read is a policy failure, not a pass.
    emit('-', '-', `${meta.reason ?? 'YAML parse error'}: ${err.message}`);
    return findings;
  }
  if (doc === null || typeof doc !== 'object' || Array.isArray(doc)) {
    emit('-', '-', 'workflow is not a mapping');
    return findings;
  }

  checkPermissions(doc.permissions ?? null, '-', name, emit);
  checkConcurrency(doc.concurrency, emit);
  checkContextUse(doc.concurrency, 'concurrency', '-', 'concurrency', emit);
  checkContextUse(doc['run-name'], 'run-name', '-', 'run-name', emit);
  checkTriggers(doc.on, emit);

  const jobs = doc.jobs;
  if (jobs === null || typeof jobs !== 'object' || Array.isArray(jobs)) {
    emit('-', '-', 'no jobs: mapping');
    return;
  }
  for (const [jobId, job] of Object.entries(jobs)) {
    if (job === null || typeof job !== 'object' || Array.isArray(job)) {
      emit(jobId, '-', 'job is not a mapping');
      continue;
    }
    if (job.permissions !== undefined) {
      checkPermissions(job.permissions, jobId, name, emit);
      checkPermissionScope(job.permissions, doc.permissions, jobId, emit);
    }
    checkTimeout(job, jobId, emit);
    checkRunsOn(job, jobId, emit);
    checkContextUse(job.name, 'jobs.<job_id>.name', jobId, 'name', emit);
    checkContextUse(job['runs-on'], 'jobs.<job_id>.runs-on', jobId, 'runs-on', emit);
    checkContextUse(job.concurrency, 'jobs.<job_id>.concurrency', jobId, 'concurrency', emit);
    if (typeof job.uses === 'string') {
      checkUses(job.uses, (reason) => emit(jobId, 'job', `${reason} (job-level reusable workflow call)`));
    }
    const steps = Array.isArray(job.steps) ? job.steps : [];
    if (job.uses === undefined && !Array.isArray(job.steps)) emit(jobId, '-', 'job has no steps: list');
    steps.forEach((step, idx) => {
      const label = stepLabel(step, idx + 1);
      if (step === null || typeof step !== 'object' || Array.isArray(step)) {
        emit(jobId, label, 'step is not a mapping');
        return;
      }
      if (typeof step.uses === 'string') {
        checkUses(step.uses, (reason) => emit(jobId, label, reason));
        checkPersistCredentials(step.uses, step, (reason) => emit(jobId, label, reason));
      } else if (typeof step.run === 'string') {
        if (INTERPOLATION_RE.test(step.run)) {
          emit(jobId, label, 'run: body interpolates a ${{ … }} expression');
        }
        for (const { reason, re } of RUN_BLOCKLIST) {
          if (re.test(step.run)) emit(jobId, label, `${reason} is not an approved step`);
        }
      }
    });
  }

  for (const { text: str, key } of collectStrings(doc, [], [])) {
    const re = /\bsecrets\.([A-Za-z_][A-Za-z0-9_]*)/g;
    let m;
    while ((m = re.exec(str)) !== null) {
      if (!SECRET_ALLOWLIST.has(m[1])) emit('-', key || '-', `secret reference is not allowlisted: secrets.${m[1]}`);
    }
  }
  return findings;
}

/** The rolling-label half of rule 12, applied to runner list items after the image label. */
function rollingLabelProblem(label) {
  if (!/(^|[.-])latest([.-]|$)/i.test(label)) return '';
  return (
    'is a rolling label, not a pinned image version (pin e.g. ubuntu-24.04 / macos-26 / ' +
    `windows-2025; docs/research/runner-images-2026-12.md R-1): ${label}`
  );
}

/**
 * Rule 12 helper: the reason one runner label is unacceptable, or '' when it names a pinned
 * GitHub-hosted image.
 */
function imageLabelProblem(label) {
  const rolling = rollingLabelProblem(label);
  if (rolling) return rolling;
  if (/^ubuntu-slim([.-]|$)/i.test(label)) {
    return `is not a general-purpose image (ubuntu-slim is an unprivileged container runner capped at 15 minutes): ${label}`;
  }
  for (const re of PINNED_IMAGE_LABEL_RES) {
    if (re.test(label)) return '';
  }
  return (
    'is not a pinned GitHub-hosted image label (expected ubuntu-<MAJOR.MINOR>, macos-<MAJOR>, ' +
    `windows-<YYYY> or xcode-<MAJOR>, or a self-hosted runner): ${label}`
  );
}

/** Whole-expression matrix reference: `${{ matrix.os }}` / `${{ matrix['os'] }}`. */
const MATRIX_REF_RE = /^\$\{\{\s*matrix\s*(?:\.\s*([A-Za-z_][\w-]*)|\[\s*'([A-Za-z_][\w-]*)'\s*\])\s*\}\}$/;
/**
 * Every value `matrix.<key>` can take in this job (declared list plus `include:` rows).
 * `exclude:` rows are not subtracted: a rolling label that only disappears because of an
 * `exclude:` still trips the rule, which keeps the check honest about what the file declares.
 */
function matrixValuesFor(job, key) {
  const strategy = job.strategy;
  const matrix =
    strategy && typeof strategy === 'object' && !Array.isArray(strategy) ? strategy.matrix : null;
  if (!matrix || typeof matrix !== 'object' || Array.isArray(matrix)) return [];
  const out = [];
  const declared = matrix[key];
  if (Array.isArray(declared)) out.push(...declared);
  else if (typeof declared === 'string' || typeof declared === 'number') out.push(declared);
  const include = matrix.include;
  if (Array.isArray(include)) {
    for (const row of include) {
      if (row && typeof row === 'object' && !Array.isArray(row) && row[key] !== undefined) out.push(row[key]);
    }
  }
  return out.filter((v) => typeof v === 'string' || typeof v === 'number');
}

/**
 * Rule 12: every `runs-on` is a pinned image label. Labels are checked wherever they appear,
 * including the matrix values a `${{ matrix.* }}` runner can expand to, and a `runs-on:` list
 * must open with either a pinned label or `self-hosted`.
 */
function checkRunsOn(job, jobLabel, emit) {
  if (typeof job.uses === 'string') {
    if (job['runs-on'] !== undefined) {
      emit(jobLabel, 'runs-on', 'runs-on is not allowed on a job that calls a reusable workflow');
    }
    return;
  }
  const value = job['runs-on'];
  if (value === undefined || value === null || value === '') {
    emit(jobLabel, 'runs-on', 'job has no runs-on');
    return;
  }
  const items = Array.isArray(value) ? value : [value];
  if (items.length === 0) {
    emit(jobLabel, 'runs-on', 'runs-on list is empty');
    return;
  }
  const first = String(items[0] ?? '').trim();
  if (first === SELF_HOSTED_LABEL || first.startsWith(`${SELF_HOSTED_LABEL},`) || first.startsWith(`${SELF_HOSTED_LABEL} `)) {
    return; // operator-maintained image: the labels after it are free-form
  }
  items.forEach((raw, idx) => {
    const where = items.length > 1 ? `runs-on[${idx + 1}]` : 'runs-on';
    if (typeof raw !== 'string' || raw.trim() === '') {
      emit(jobLabel, where, `runs-on item is not a label string (${JSON.stringify(raw) ?? String(raw)})`);
      return;
    }
    const label = raw.trim();
    if (!label.includes('${{')) {
      // Only the first item selects the image; later items are additional labels, so there we
      // reject just the rolling `-latest` form (never a legitimate extra label like `x64`).
      const problem = idx === 0 ? imageLabelProblem(label) : rollingLabelProblem(label);
      if (problem) emit(jobLabel, where, `runs-on ${problem}`);
      return;
    }
    const m = MATRIX_REF_RE.exec(label);
    if (!m) {
      // Anything else (`${{ vars.RUNNER }}`, `ubuntu-${{ matrix.v }}`) is decided outside this file.
      emit(jobLabel, where, `runs-on must be a pinned label or a whole \${{ matrix.<key> }} reference (${label})`);
      return;
    }
    const key = m[1] ?? m[2];
    const values = matrixValuesFor(job, key);
    if (values.length === 0) {
      emit(jobLabel, where, `runs-on references matrix.${key}, which has no values in this job's strategy`);
      return;
    }
    for (const candidate of values) {
      const problem = imageLabelProblem(String(candidate));
      if (problem) emit(jobLabel, where, `runs-on matrix.${key} value ${problem}`);
    }
  });
}

/** Collect every string inside a workflow value (scalars, lists, nested mappings). */
function stringsIn(node, acc = []) {
  if (typeof node === 'string') acc.push(node);
  else if (Array.isArray(node)) for (const item of node) stringsIn(item, acc);
  else if (node && typeof node === 'object') for (const child of Object.values(node)) stringsIn(child, acc);
  return acc;
}

/** Context names a single `${{ … }}` expression body dereferences (`github.ref`, `matrix['os']`, …). */
function contextsInExpression(body) {
  const names = new Set();
  let i = 0;
  let member = false; // previous token was `.` / `[` / `]`, so the next identifier is a property, not a context
  while (i < body.length) {
    const ch = body[i];
    if (/\s/.test(ch)) {
      i++;
      continue;
    }
    if (ch === "'") {
      i++;
      while (i < body.length) {
        if (body[i] !== "'") {
          i++;
          continue;
        }
        if (body[i + 1] === "'") {
          i += 2;
          continue;
        }
        i++;
        break;
      }
      member = false;
      continue;
    }
    if (ch === '.' || ch === '[') {
      member = true;
      i++;
      continue;
    }
    if (ch === ')' || ch === ']') {
      member = true;
      i++;
      continue;
    }
    const m = /^[A-Za-z_][A-Za-z0-9_]*/.exec(body.slice(i));
    if (!m) {
      member = false;
      i++;
      continue;
    }
    let next = i + m[0].length;
    while (next < body.length && /\s/.test(body[next])) next++;
    const after = body[next];
    if (!member && (after === '.' || after === '[')) names.add(m[0]);
    member = false;
    i = next;
  }
  return names;
}

/** Every context name referenced by `${{ … }}` expressions anywhere inside `value`. */
export function contextsIn(value) {
  const names = new Set();
  for (const text of stringsIn(value)) {
    for (const expr of text.matchAll(/\$\{\{([\s\S]*?)\}\}/g)) {
      for (const name of contextsInExpression(expr[1])) names.add(name);
    }
  }
  return [...names].sort();
}

/**
 * Rule 13: `value` sits at workflow key `keyName`; reject any context GitHub does not resolve
 * there. An unresolvable context is not a runtime surprise but a rejected run, so the message
 * names the allowed set instead of just the offender.
 */
function checkContextUse(value, keyName, jobLabel, stepLabel, emit) {
  if (value === undefined || value === null) return;
  const allowed = CONTEXT_AVAILABILITY.get(keyName);
  for (const context of contextsIn(value)) {
    if (!allowed.includes(context)) {
      emit(
        jobLabel,
        stepLabel,
        `expression context "${context}" is not available in ${keyName} (GitHub allows: ` +
          `${[...allowed].sort().join(', ')}; see ${CONTEXT_AVAILABILITY_URL})`,
      );
    }
  }
}

/** Rule 6: every workflow bounds its own concurrency; the group must be per-ref. */
function checkConcurrency(concurrency, emit) {
  if (concurrency === undefined || concurrency === null) {
    emit('-', '-', 'missing concurrency block');
    return;
  }
  if (typeof concurrency !== 'object' || Array.isArray(concurrency)) {
    emit('-', '-', 'concurrency must be a mapping with group and cancel-in-progress');
    return;
  }
  const group = concurrency.group;
  if (typeof group !== 'string' || group.trim() === '') {
    emit('-', '-', 'concurrency.group is missing or empty');
  } else if (!group.includes('github.ref') && !group.includes('github.run_id')) {
    // A constant group serialises unrelated refs; a run-id group cancels nothing.
    emit('-', '-', `concurrency.group must key on github.ref (or github.run_id): ${group}`);
  }
  const cancel = concurrency['cancel-in-progress'];
  if (cancel !== true && cancel !== false && cancel !== 'true' && cancel !== 'false') {
    emit('-', '-', 'concurrency.cancel-in-progress must be an explicit true or false');
  }
}

/** Rule 8: `on:` in any of its three shapes (string, list, mapping). */
function checkTriggers(on, emit) {
  const names =
    typeof on === 'string' ? [on] : Array.isArray(on) ? on : on && typeof on === 'object' ? Object.keys(on) : [];
  for (const trigger of names) {
    if (DENIED_TRIGGERS.has(String(trigger).trim())) {
      emit('-', '-', `trigger "${String(trigger).trim()}" is not approved (runs unreviewed code with a repo token)`);
    }
  }
}

/** Rule 7: an unpersisted credential cannot be replayed from a compromised checkout. */
function checkPersistCredentials(uses, step, emit) {
  const repo = String(uses).split('@')[0].trim();
  if (repo !== 'actions/checkout') return;
  const withBlock = step.with;
  const value =
    withBlock && typeof withBlock === 'object' && !Array.isArray(withBlock)
      ? withBlock['persist-credentials']
      : undefined;
  if (value !== false && value !== 'false') {
    emit('actions/checkout must set with.persist-credentials: false (an expression is not an explicit false)');
  }
}

/** Rule 10: job-level permission blocks may only narrow the top-level grant. */
function checkPermissionScope(jobPermissions, topLevel, jobLabel, emit) {
  if (!topLevel || typeof topLevel !== 'object' || Array.isArray(topLevel)) return; // read-all/write-all: nothing to compare
  const allowed = new Set(Object.keys(topLevel));
  const names =
    typeof jobPermissions === 'string'
      ? [jobPermissions]
      : Array.isArray(jobPermissions)
        ? jobPermissions
        : jobPermissions && typeof jobPermissions === 'object'
          ? Object.keys(jobPermissions)
          : [];
  for (const scope of names) {
    if (!allowed.has(String(scope))) {
      emit(jobLabel, '-', `job-level permission "${String(scope)}" widens the top-level permissions block`);
    }
  }
}

/** Rule 11: bind the runner; GitHub's default job ceiling is 6 h. */
function checkTimeout(job, jobLabel, emit) {
  if (typeof job.uses === 'string') return; // reusable-workflow call: GitHub forbids the key there
  const value = job['timeout-minutes'];
  if (value === undefined || value === null) {
    emit(jobLabel, '-', 'job has no timeout-minutes');
    return;
  }
  const minutes = typeof value === 'number' ? value : Number(String(value).trim());
  if (!Number.isFinite(minutes) || minutes <= 0 || !/^\d+$/.test(String(value).trim())) {
    emit(jobLabel, '-', `timeout-minutes must be a whole number of minutes (${String(value)})`);
  }
}

function checkPermissions(permissions, jobLabel, file, emit) {
  const entries = [];
  if (typeof permissions === 'string') {
    entries.push([permissions, permissions === 'write-all' ? 'write' : 'read']);
  } else if (Array.isArray(permissions)) {
    for (const p of permissions) entries.push([String(p), 'read']);
  } else if (permissions && typeof permissions === 'object') {
    for (const [k, v] of Object.entries(permissions)) entries.push([k, String(v)]);
  } else if (jobLabel === '-') {
    emit('-', '-', 'missing top-level permissions block');
    return;
  } else {
    return;
  }
  const base = file.split(/[\\/]/).pop();
  for (const [perm, level] of entries) {
    if (level === 'write') {
      const grant = `${base}:${jobLabel}:${perm}`;
      const topGrant = `${base}:-:${perm}`;
      if (!WRITE_ALLOWLIST.has(grant) && !WRITE_ALLOWLIST.has(topGrant)) {
        emit(jobLabel, '-', `permission "${perm}" is write and is not allowlisted (${grant})`);
      }
    }
  }
}

// ---------------------------------------------------------------------------
// CLI
// ---------------------------------------------------------------------------

function workflowFiles(paths) {
  const dir = resolve(dirname(fileURLToPath(import.meta.url)), '..', '.github', 'workflows');
  const targets = paths.length ? paths : [dir];
  const files = [];
  for (const target of targets) {
    const abs = isAbsolute(target) ? target : resolve(process.cwd(), target);
    if (!existsSync(abs)) throw new Error(`no such file or directory: ${target}`);
    if (statSync(abs).isDirectory()) {
      for (const entry of readdirSync(abs).sort()) {
        if (/\.(ya?ml)$/.test(entry)) files.push(join(abs, entry));
      }
    } else {
      files.push(abs);
    }
  }
  return files;
}

export function lintFiles(paths) {
  const all = [];
  for (const abs of workflowFiles(paths)) {
    const display = relative(process.cwd(), abs) || abs;
    let text;
    try {
      text = readFileSync(abs, 'utf8');
    } catch (err) {
      all.push(`${display}:-:-: unreadable: ${err.message}`);
      continue;
    }
    all.push(...checkWorkflow(text, display, { reason: 'YAML parse error' }));
  }
  return all;
}

function main(argv) {
  const paths = argv.filter((a) => !a.startsWith('-'));
  let findings;
  try {
    findings = lintFiles(paths);
  } catch (err) {
    process.stderr.write(`check-workflows: ${err.message}\n`);
    return 1;
  }
  if (findings.length === 0) {
    if (!argv.includes('--quiet')) process.stdout.write('check-workflows: ok\n');
    return 0;
  }
  process.stdout.write(`${findings.join('\n')}\n`);
  process.stderr.write(`check-workflows: ${findings.length} workflow policy violation(s)\n`);
  return 1;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  process.exit(main(process.argv.slice(2)));
}
