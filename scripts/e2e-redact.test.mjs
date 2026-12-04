import assert from 'node:assert/strict';
import test from 'node:test';

import { redact } from './e2e-redact.mjs';

// Same fake sentinels as scripts/test-e2e-redact.sh, which checks the sed filter that
// scripts/e2e-preview.sh applies; this file checks the JS mirror in e2e-redact.mjs.
const session = 'FAKESESSIONVALUE-tx_yZ0123456789abcdefghijklmnop';
const cookie = 'FAKECOOKIEVALUEdeadbeef';
const csrf = 'FAKECSRFVALUE-x';
const bearer = 'FAKEBEARERTOKENVALUE';
const bootstrap = 'smush_adm_FAKESENTINELnotarealtoken-_0';
const password = 'FAKEPASSWORDVALUE20ch';

/** The JS filter must agree with the sed filter on the forms both are meant to catch. */
function assertHidden(needle, input, secrets = []) {
  const out = redact(input, secrets);
  assert.ok(!out.includes(needle), `sentinel ${needle} survived redaction: ${out}`);
  assert.ok(out.includes('[redacted]'), `no [redacted] marker in: ${out}`);
}

test('Set-Cookie session value is hidden', () => {
  assertHidden(session, `Set-Cookie: smush_session=${session}; Path=/; HttpOnly`);
});

test('Cookie request header is hidden', () => {
  assertHidden(cookie, `Cookie: smush_session=${cookie}`);
});

test('Authorization header is hidden', () => {
  assertHidden(bearer, `Authorization: Bearer ${bearer}`);
});

test('JSON credential values are hidden, sibling fields survive', () => {
  assertHidden(cookie, `{"cookie":"smush_session=${cookie}","csrfToken":"${csrf}"}`);
  assertHidden(csrf, `{"csrfToken":"${csrf}","username":"admin","scopes":["admin"]}`);
  assertHidden(bearer, `{"authorization":"${bearer}","requestId":"dead-beef"}`);
  const out = redact(`{"csrfToken":"${csrf}","username":"admin"}`);
  assert.ok(out.includes('"username":"admin"'), `username dropped: ${out}`);
  assert.ok(out.includes('"csrfToken":"[redacted]"'), `unexpected shape: ${out}`);
});

test('bootstrap token line is hidden', () => {
  const out = redact(`First run: redeem this one-time token within 15 minutes:\nToken: ${bootstrap}`);
  assertHidden(bootstrap, out);
  assert.ok(out.includes('First run: redeem this one-time token within 15 minutes:'), out);
});

test('short token line matches the sed filter exactly', () => {
  assert.equal(redact('Token: x'), 'Token: [redacted]');
});

test('Playwright diagnostics with entered values and headers are hidden', () => {
  const line = `locator.click: Timeout 45000ms exceeded; waiting for getByLabel('Password'); ` +
    `value "${password}"; Cookie: smush_session=${session}`;
  assertHidden(password, line, [password]);
  assertHidden(session, line, [password]);
});

test('known secrets passed by the caller are hidden in page text and console lines', () => {
  const pageText = `Sign in Username admin Password ${password} Sign in`;
  assert.equal(redact(pageText, [password, '']), 'Sign in Username admin Password [redacted] Sign in');
  assertHidden(password, redact(`page text: ${pageText}`, [password]));
  // Short values are ignored so ordinary output cannot be eaten by a trivial secret.
  assert.equal(redact('ab cd ef', ['ab']), 'ab cd ef');
});

test('ordinary diagnostics are preserved', () => {
  const keep = [
    '{"time":"2026-01-01T00:00:00Z","level":"ERROR","msg":"preview purge failed","count":3}',
    'startup failed: bind 127.0.0.1:9999: address already in use',
    'PASS hello/watch: preview iframe loads',
  ];
  for (const line of keep) assert.equal(redact(line, [password]), line);
});

test('multiline text is redacted line by line and keeps its shape', () => {
  const input = `FAIL counter/watch: click Increment -> 1\nTimeout: Cookie: ${cookie}\nnext line`;
  const out = redact(input);
  assert.ok(!out.includes(cookie), out);
  assert.deepEqual(out.split('\n').length, 3);
  assert.equal(out.split('\n')[0], 'FAIL counter/watch: click Increment -> 1');
  assert.equal(out.split('\n')[2], 'next line');
});
