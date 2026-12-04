#!/usr/bin/env node
// P-18: CI workflow lint. Rejects unapproved publish/push steps, unpinned third-party
// actions, missing/over-broad permissions and unexpected secret access in every
// .github/workflows/*.yml file.
//
// Policy (P-18 "do not publish packages, images, source, apps or release artifacts
// externally without separate authorization", SMUSH_IMPLEMENTATION_SPEC.md:43; SHA pinning
// per the note in .github/workflows/linux-core.yml; docs/STATUS.md P-18):
//   1. every `uses:` is pinned to a full 40-hex commit SHA (local `./` actions and
//      digest-pinned `docker://` images are accepted);
//   2. a top-level `permissions:` block exists and no permission grants `write`
//      unless it is listed in WRITE_ALLOWLIST below;
//   3. no `run:` step executes a publish/push command;
//   4. no `uses:` refers to a known publishing action;
//   5. the only secret referenced is `secrets.GITHUB_TOKEN`.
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
    if (job.permissions !== undefined) checkPermissions(job.permissions, jobId, name, emit);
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
      if (typeof step.uses === 'string') checkUses(step.uses, (reason) => emit(jobId, label, reason));
      else if (typeof step.run === 'string') {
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
