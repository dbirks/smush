#!/usr/bin/env node
/**
 * e2e-redact.mjs — the JS mirror of REDACT_SED in scripts/e2e-preview.sh (RR15-005).
 *
 * KEEP IN SYNC: every rule here has the same meaning as the corresponding `s///` in the
 * single-quoted REDACT_SED one-liner in scripts/e2e-preview.sh; scripts/test-e2e-redact.sh
 * feeds fake sentinels through BOTH implementations and scripts/e2e-redact.test.mjs asserts
 * the JS one. Change one, change the other, add a vector to both.
 *
 * Why a second implementation: the Playwright driver prints page text, browser console
 * messages, URLs and Playwright call diagnostics itself. Those lines must already be clean
 * where they are produced, because (a) the driver writes failure screenshots next to them
 * and screenshots are separate artifacts that cannot be redacted after the fact, and (b) the
 * driver's own stdout/stderr only meet the shell filter downstream. The shell still pipes the
 * whole driver run through `redact` as the belt; this module is the braces.
 */

const SP = '[ \\t\\r\\n\\f\\v]'; // sed's [[:space:]]

/** Same order as REDACT_SED: JSON credential values, header form, tokens, free-text token. */
export const REDACT_RULES = [
  // s/"(csrf[Tt]oken|cookie|authorization)"[[:space:]]*:[[:space:]]*"[^"]*"/"\1":"[redacted]"/g
  { re: new RegExp(`"(csrf[Tt]oken|cookie|authorization)"${SP}*:${SP}*"[^"]*"`, 'g'), to: '"$1":"[redacted]"' },
  // s/(Set-Cookie|Cookie|Authorization)[[:space:]]*[:=][[:space:]]*.*/\1: [redacted]/Ig
  { re: new RegExp(`(Set-Cookie|Cookie|Authorization)${SP}*[:=]${SP}*.*`, 'gi'), to: '$1: [redacted]' },
  // s/smush_[A-Za-z0-9_-]*/[redacted]/g
  { re: /smush_[A-Za-z0-9_-]*/g, to: '[redacted]' },
  // s/[Tt]oken:.*/Token: [redacted]/g  (literal replacement, so case folds to "Token")
  { re: /[Tt]oken:.*/g, to: 'Token: [redacted]' },
];

/** Escape a literal value for use inside a RegExp. */
function escapeRe(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

/**
 * redact(text, secrets?) — apply the REDACT_SED patterns line by line (sed is line-based,
 * so `.*` must never cross a newline), then scrub every known secret value.
 *
 * `secrets` is a list of literal values the caller knows are credentials in this run (for
 * the preview driver: the generated admin password, which appears in Playwright diagnostics
 * as the value it typed). Values shorter than 8 chars are ignored so a trivial secret cannot
 * eat ordinary output.
 */
export function redact(text, secrets = []) {
  const lines = String(text).split('\n').map((line) => {
    let out = line;
    for (const secret of secrets) {
      if (typeof secret !== 'string' || secret.length < 8) continue;
      out = out.replace(new RegExp(escapeRe(secret), 'g'), '[redacted]');
    }
    for (const rule of REDACT_RULES) out = out.replace(rule.re, rule.to);
    return out;
  });
  return lines.join('\n');
}
