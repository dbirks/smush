#!/usr/bin/env node
// Pure license helpers for scripts/license-audit.mjs (T-02, AC-20, P-02, M0-004).
// No I/O beyond reading files the caller names; safe to import from tests.

// Licenses we distribute against. MPL-2.0 and BlueOak-1.0.0 are copyleft-weak/permissive
// hybrids that are file-level or public-domain-like; they pass but are always annotated.
// Copyleft families (GPL/AGPL/LGPL/SSPL) are always rejected for anything we ship; for
// components we do not redistribute (build tooling, test-only code, OS-provided libraries)
// they are recorded with an annotation instead of gating — see scripts/license-audit.mjs.
export const ALLOWED = new Set([
  'MIT', 'Apache-2.0', 'BSD-2-Clause', 'BSD-3-Clause', 'BSD-1-Clause', 'ISC', '0BSD',
  'Unlicense', 'MPL-2.0', 'BlueOak-1.0.0', 'Zlib', 'Python-2.0', 'PSF-2.0',
  'Apache-2.0 WITH LLVM-exception', 'blessing',
]);
export const NOTE = new Set([
  'MPL-2.0', 'BlueOak-1.0.0', 'Unlicense', 'Python-2.0', 'PSF-2.0', 'Zlib',
  'blessing', 'Apache-2.0 WITH LLVM-exception', 'EPL-1.0', 'EPL-2.0',
  'GPL-2.0-with-classpath-exception', 'NOASSERTION',
]);
export const BANNED_HINTS = ['AGPL', 'SSPL', 'LGPL', 'GPL'];

// Purpose strings for the notices file; unknown entries fall back to their role in the build list.
export const GO_PURPOSES = {
  'github.com/BurntSushi/toml': 'smush.toml parsing',
  'github.com/evanw/esbuild': 'Go-API bundler for app builds (ARCHITECTURE §8)',
  'github.com/fastschema/qjs': 'QuickJS-NG Go binding (backend engine spike, ADR-0002)',
  'github.com/go-jose/go-jose/v4': 'JWK thumbprints and DPoP JWS verification',
  'github.com/google/uuid': 'UUIDv7 identifiers',
  'github.com/gowebpki/jcs': 'RFC 8785 canonical manifest bytes',
  'github.com/santhosh-tekuri/jsonschema/v6': 'wire-schema validation',
  'github.com/spf13/cobra': 'CLI command tree',
  'github.com/spf13/pflag': 'CLI flags (cobra dependency)',
  'github.com/tetratelabs/wazero': 'WASM backend sandbox',
  'golang.org/x/crypto': 'Argon2id password hashing',
  'golang.org/x/sys': 'platform syscalls (pure Go)',
  'golang.org/x/text': 'text/Unicode support (transitive)',
  'modernc.org/sqlite': 'pure-Go SQLite driver (driver name "sqlite")',
  'github.com/mattn/go-isatty': 'TTY detection for CLI output (internal/cli)',
  'github.com/dustin/go-humanize': 'size formatting (dependency of modernc.org/sqlite)',
  'github.com/ncruces/go-strftime': 'strftime support (dependency of modernc.org/sqlite)',
  'github.com/remyoudompheng/bigfft': 'big-integer FFT (dependency of modernc.org/mathutil)',
  'github.com/inconshreveable/mousetrap': 'cobra Windows helper (transitive)',
};

const LICENSE_FILE_ORDER = [
  /^license$/i, /^license\.(txt|md|rst)$/i, /^copying$/i, /^copying\.txt$/i, /^licence$/i,
  /^licen[cs]e\..*$/i, /^copying\..*$/i, /^unlicen[cs]e$/i, /^copying left$/i,
];

export function licenseCandidates(dir, fs, path) {
  let entries = [];
  try { entries = fs.readdirSync(dir); } catch { return []; }
  const found = [];
  for (const re of LICENSE_FILE_ORDER) {
    for (const e of entries) {
      if (re.test(e) && fs.statSync(path.join(dir, e)).isFile()) found.push(path.join(dir, e));
    }
    if (found.length) return found; // most canonical name wins
  }
  return [];
}

export function detectLicenseText(full) {
  // The title block is decisive; whole-text scans false-positive because e.g. the MPL-2.0
  // "Copyleft Compatibility" definition name-drops the GNU Affero GPL.
  const header = detect(full.slice(0, 600), true);
  return header === 'UNKNOWN' ? detect(full) : header;
}

export function detect(text) {
  const t = text.replace(/\s+/g, ' ');
  const has = (re) => re.test(t);
  if (has(/GNU AFFERO GENERAL PUBLIC LICENSE/i)) return 'AGPL-3.0-or-later';
  if (has(/GNU LESSER GENERAL PUBLIC LICENSE|GNU LESSER\/LIBRARY GENERAL PUBLIC LICENSE/i)) return 'LGPL-2.1-or-later';
  if (has(/GNU GENERAL PUBLIC LICENSE/i)) return has(/version 3/i) ? 'GPL-3.0-or-later' : 'GPL-2.0-or-later';
  if (has(/SERVER SIDE PUBLIC LICENSE/i)) return 'SSPL-1.0';
  if (has(/ECLIPSE PUBLIC LICENSE[, ]+2\.0|Eclipse Public License - v 2\.0/i)) return 'EPL-2.0';
  if (has(/ECLIPSE PUBLIC LICENSE[^-]|Eclipse Public License 1\.0|epl-v10/i)) return 'EPL-1.0';
  if (has(/Classpath Exception/i)) return 'GPL-2.0-with-classpath-exception';
  if (has(/MOZILLA PUBLIC LICENSE[^.]{0,40}version 2\.0/i)) return 'MPL-2.0';
  if (has(/MOZILLA PUBLIC LICENSE,? Version 1\.1/i)) return 'MPL-1.1';
  if (has(/APACHE LICENSE[, ]+VERSION 2\.0|VERSION 2\.0, JANUARY 2004/i)) return 'Apache-2.0';
  if (has(/free and unencumbered software released into the public domain/i)) return 'Unlicense';
  if (has(/CC0 1\.0 UNIVERSAL|Creative Commons CC0 1\.0/i)) return 'CC0-1.0';
  if (has(/BOOST SOFTWARE LICENSE/i)) return 'BSL-1.0';
  if (has(/zlib\.org\/license|This software is provided .?as-is.? and any/i)) return 'Zlib';
  if (has(/SQLite is in the public domain|copyright = public domain/i)) return 'blessing';
  if (has(/permission is hereby granted, free of charge/i)) return 'MIT';
  if (has(/with or without fee is hereby granted/i)) {
    return has(/provided that the above copyright notice/i) ? 'ISC' : '0BSD';
  }
  if (has(/neither the name of.{0,160}nor the names of|may not be used to endorse/i)) return 'BSD-3-Clause';
  if (has(/redistributions? (of source code )?must (retain|reproduce)/i)) {
    return has(/either the name of the copyright holders|redistributions of source code must retain/i) ? 'BSD-3-Clause' : 'BSD-2-Clause';
  }
  if (has(/MIT license|SPDX-License-Identifier: MIT/i)) return 'MIT';
  if (has(/SPDX-License-Identifier: Apache-2\.0/i)) return 'Apache-2.0';
  if (has(/SPDX-License-Identifier: BSD-3-Clause/i)) return 'BSD-3-Clause';
  if (has(/SPDX-License-Identifier: BSD-2-Clause/i)) return 'BSD-2-Clause';
  if (has(/SPDX-License-Identifier: ISC/i)) return 'ISC';
  return 'UNKNOWN';
}

export function normalize(expr) {
  // "(MIT OR Apache-2.0)" / "ISC" / "BSD-3-Clause OR GPL-2.0" -> alternatives
  return String(expr || 'UNKNOWN').replace(/^\(|\)$/g, '').split(/\s+OR\s+/i).map((s) => s.trim()).filter(Boolean);
}

/** Copyleft-family detector, used for both shipped and recorded-only components. */
export function copyleftIn(expr) {
  return normalize(expr).filter((a) => BANNED_HINTS.some((b) => a.toUpperCase().includes(b)));
}

/**
 * Gate decision. Shipped components must be on the approved list. Components we do not
 * redistribute (test-only, build-time, OS-provided) are recorded with their license and
 * annotated, so the inventory stays honest without pretending a test jar is MIT.
 */
export function classifyEntry(e) {
  const alts = normalize(e.license || 'UNKNOWN');
  const banned = copyleftIn(e.license);
  if (!e.redistributed) {
    const note = `not redistributed (${e.scopeLabel || e.scope})`;
    const extra = banned.length ? `; copyleft-family license ${banned.join(', ')} is acceptable only because it never ships` : '';
    const annot = NOTE.has(e.license) ? `; annotated: ${e.license}` : '';
    return { verdict: 'recorded', reason: `${note}${annot}${extra}`, alts };
  }
  if (banned.length) return { verdict: 'disallowed', reason: `copyleft/strong-copyleft license: ${banned.join(', ')}`, alts };
  const allowed = alts.filter((a) => ALLOWED.has(a));
  if (!allowed.length) return { verdict: 'disallowed', reason: `license not on the approved list: ${alts.join(', ') || 'UNKNOWN'}`, alts };
  const note = allowed.some((a) => NOTE.has(a)) ? `reviewed exception: ${allowed.filter((a) => NOTE.has(a)).join(', ')}` : '';
  return { verdict: 'allowed', reason: note, alts };
}

/** Parse the go.mod require blocks, keeping the `// indirect` marker (M0-004). */
export function parseGoModRequires(src) {
  const req = new Map();
  for (const m of src.matchAll(/^require\s*\(([\s\S]*?)^\)/gm)) {
    for (const line of m[1].split('\n')) {
      const t = line.trim();
      if (!t || t.startsWith('//')) continue;
      const [modPath, version, ...rest] = t.split(/\s+/);
      if (!version) continue;
      const indirect = rest.join(' ').includes('indirect');
      if (!req.has(modPath)) req.set(modPath, { version, indirect });
    }
  }
  for (const one of src.matchAll(/^require\s+(\S+)\s+(\S+)(.*)$/gm)) {
    if (!req.has(one[1])) req.set(one[1], { version: one[2], indirect: /\/\/\s*indirect/.test(one[3] || '') });
  }
  return req;
}

/** Split concatenated JSON objects (the `go list -json` stream form) without a streaming parser. */
export function jsonObjects(raw) {
  const out = [];
  let depth = 0, start = -1, inStr = false, esc = false;
  for (let i = 0; i < raw.length; i++) {
    const c = raw[i];
    if (inStr) {
      if (esc) esc = false;
      else if (c === '\\') esc = true;
      else if (c === '"') inStr = false;
      continue;
    }
    if (c === '"') { inStr = true; continue; }
    if (c === '{') { if (depth === 0) start = i; depth++; continue; }
    if (c === '}') {
      depth--;
      if (depth === 0 && start >= 0) { out.push(JSON.parse(raw.slice(start, i + 1))); start = -1; }
      continue;
    }
  }
  return out;
}
