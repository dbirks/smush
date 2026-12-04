import { test } from 'node:test';
import assert from 'node:assert/strict';
import { extractApple, extractAndroid, extractPreview, compare } from './check-target-matrix.mjs';

test('Apple extracts only outer dispatch cases, including multiline labels', () => {
  const source = `switch request.method {
        case "one.first",
             "one.second":
            switch x {
            case "bad.inner": break
            }
        default: break
        }
        case "bad.metadata": break`;
  assert.deepEqual([...extractApple(source)], ['one.first', 'one.second']);
  assert.throws(() => extractApple('switch request.method {\n        default: break\n}'), /no methods extracted/);
});

test('Android extracts SUPPORTED, including separately routed log methods', () => {
  assert.deepEqual([...extractAndroid('private val SUPPORTED = setOf(\n "log.info", "db.get",\n)')], ['log.info', 'db.get']);
  assert.throws(() => extractAndroid('val OTHER = setOf("db.get")'), /SUPPORTED set not found/);
});

test('preview resolves registrations and provider ID forms', () => {
  const index = `import { logMethods } from "./log.js";
import { createDbMethods } from "./db.js";
register(logMethods);
register(createDbMethods(db));`;
  const files = { log: 'id: `log.${level}`; makeLogMethod("info"); makeLogMethod("warn")', db: 'method("db.query", handler); id: "db.insert"' };
  assert.deepEqual([...extractPreview(index, (name) => files[name], 'if (msg.method === "ui.toast") {}')], ['log.info', 'log.warn', 'db.query', 'db.insert', 'ui.toast'].sort((a, b) => {
    // Provider IDs are read before helper calls.
    const order = ['log.info', 'log.warn', 'db.insert', 'db.query', 'ui.toast'];
    return order.indexOf(a) - order.indexOf(b);
  }));
  assert.throws(() => extractPreview(index, () => ''), /no methods extracted/);
  assert.throws(() => extractPreview('register(unknown);', () => ''), /cannot resolve/);
});

test('comparison rejects missing, stale and invalid gaps and warns on unclaimed support', () => {
  const methods = new Map([['a.one', ['ios']], ['a.two', []], ['a.three', ['ios']]]);
  const hosts = { ios: new Set(['a.two', 'a.three']) };
  const result = compare(methods, hosts, { 'a.three': { ios: 'pending (task)' }, 'a.unknown': { ios: 'pending (task)' } });
  assert.ok(result.errors.some((e) => e.includes('claimed but not implemented')));
  assert.ok(result.errors.some((e) => e.includes('remove the stale gap entry')));
  assert.ok(result.errors.some((e) => e.includes('does not match')));
  assert.ok(result.warnings.some((e) => e.includes('implemented but not claimed')));
  assert.deepEqual(compare(methods, hosts, { 'a.one': { ios: 'pending (task)' } }).errors, []);
});
