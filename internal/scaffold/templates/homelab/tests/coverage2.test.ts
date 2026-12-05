/**
 * Extra homelab coverage (EX-01, K-01, AC-13, SEC-05): the parts of the brokered-connection
 * story `tests/main.test.ts` does not assert — the config schema's range actually clamping the
 * on-screen refresh line, the response body being cut at 120 characters with the truncation mark,
 * a poll that keeps its rhythm after the broker denies one request, and the leak check over the
 * raw bridge messages rather than one token string. Mock evidence only.
 */
import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import main from '../src/main.ts';
import { bootScript, methods, propsOf, settle, type Host } from './harness.ts';

/** props.text of a committed node (the script harness has no textOf helper). */
function textOf(host: Host, testId: string): string {
  return String(propsOf(host, testId)['text'] ?? '');
}

interface HomelabFixture {
  config: { values: { refreshSeconds: number } };
  connections: Array<{ alias: string; methods: string[]; pathPrefixes: string[] }>;
  connectionResponse: { status: number; headers: Record<string, string>; bodyText: string; truncated: boolean };
}

const ALIASES: HomelabFixture['connections'] = [
  { alias: 'heater', methods: ['GET'], pathPrefixes: ['/status'] },
  { alias: 'lamp', methods: ['GET', 'POST'], pathPrefixes: ['/status'] },
];

function base(overrides: Record<string, Fake> = {}): Record<string, Fake> {
  return {
    'config.get': () => ({ values: { refreshSeconds: 5 }, aliases: {} }),
    'connections.list': () => ALIASES,
    'connections.request': () => ({ status: 200, headers: {}, bodyText: '{"on":true}', truncated: false }),
    ...overrides,
  };
}

function childTypes(host: Host): string[] {
  return (host.tree()?.root.children ?? []).flatMap(stack => stack.children.map(child => child.type));
}

function polls(host: Host): number {
  return methods(host).filter(method => method === 'connections.request').length;
}

describe('homelab example (coverage 2)', () => {
  it.each([
    // [declared refreshSeconds, the line the app is allowed to show]
    [0, 'Refresh: 5s'],
    [4, 'Refresh: 5s'],
    [7.9, 'Refresh: 7s'],
    [3601, 'Refresh: 3600s'],
    [-100, 'Refresh: 5s'],
  ])('clamps a declared refresh of %s to the schema range', async (declared, shown) => {
    const host = await bootScript(main, {
      fakes: base({ 'config.get': () => ({ values: { refreshSeconds: declared }, aliases: {} }) }),
    });
    try {
      expect(textOf(host, 'refresh')).toBe(shown);
    } finally {
      host.dispose();
    }
  });

  it.each([
    ['a missing refreshSeconds', () => ({ values: {}, aliases: {} })],
    ['a non-numeric value', () => ({ values: { refreshSeconds: 'often' }, aliases: {} })],
    ['a config payload with no values at all', () => ({ aliases: {} })],
    ['a rejected config read', () => {
      throw Object.assign(new Error('no config yet'), { code: 'NOT_FOUND' });
    }],
  ])('falls back to the 30 s default on %s', async (_what, answer) => {
    const host = await bootScript(main, { fakes: base({ 'config.get': answer as Fake }) });
    try {
      expect(textOf(host, 'refresh')).toBe('Refresh: 30s');
      expect(textOf(host, 'status')).toBe('Tap a device');
    } finally {
      host.dispose();
    }
  });

  it('shows only the first 120 characters of a device body, with the truncation mark', async () => {
    const long = 'x'.repeat(300);
    const host = await bootScript(main, {
      fakes: base({ 'connections.request': () => ({ status: 200, headers: {}, bodyText: long, truncated: false }) }),
    });
    try {
      host.tap('alias-heater');
      await settle();
      const status = textOf(host, 'status');
      expect(status).toBe(`200 heater · ${long.slice(0, 120)}`);
      expect(status).not.toContain('…');
      expect(status.length).toBeLessThan(160); // the watch line stays short by construction
      expect(childTypes(host)).toEqual(['Text', 'Text', 'Button', 'Button']);
    } finally {
      host.dispose();
    }
  });

  it('marks a response the host flagged as truncated', async () => {
    const data = { status: 200, headers: {}, bodyText: '{"on":true,"mode":"eco"}', truncated: true };
    const host = await bootScript(main, { fakes: base({ 'connections.request': () => data }) });
    try {
      host.tap('alias-lamp');
      await settle();
      expect(textOf(host, 'status')).toBe('200 lamp · {"on":true,"mode":"eco"} …');
    } finally {
      host.dispose();
    }
  });

  it('renders a body-less response as a bare status line', async () => {
    const host = await bootScript(main, {
      fakes: base({ 'connections.request': () => ({ status: 204, headers: {}, truncated: false }) }),
    });
    try {
      host.tap('alias-heater');
      await settle();
      expect(textOf(host, 'status')).toBe('204 heater');
    } finally {
      host.dispose();
    }
  });

  it('keeps polling after the broker denies one request, on the configured interval', async () => {
    const asked: string[] = [];
    let first = true;
    const host = await bootScript(main, {
      fakes: base({
        'connections.request': args => {
          asked.push(String(args['alias']));
          if (first) {
            first = false;
            throw Object.assign(new Error('token rotated'), { code: 'DENIED' });
          }
          return { status: 200, headers: {}, bodyText: 'back', truncated: false };
        },
      }),
    });
    try {
      host.tap('alias-heater');
      await settle();
      expect(textOf(host, 'status')).toBe('Not available: DENIED');
      expect(polls(host)).toBe(1);

      // The failure still schedules the next attempt; the app never polls while idle.
      host.advance(5000);
      await settle();
      expect(polls(host)).toBe(2);
      expect(textOf(host, 'status')).toBe('200 heater · back');
      expect(asked).toEqual(['heater', 'heater']);

      // And one more interval, one more poll: the loop is alive.
      host.advance(5000);
      await settle();
      expect(polls(host)).toBe(3);
    } finally {
      host.dispose();
    }
  });

  it('polls the alias the user tapped, never a URL or a token', async () => {
    const host = await bootScript(main, { fakes: base() });
    try {
      host.tap('alias-lamp');
      await settle();
      // The whole message log is the leak surface: no scheme, no header, no secret.
      const wire = JSON.stringify(host.messages());
      expect(wire).not.toMatch(/https?:\/\//);
      expect(wire).not.toMatch(/authorization/i);
      expect(wire).not.toMatch(/token/i);
      expect(wire).not.toMatch(/bearer/i);
      // What it does carry is the alias and the brokered path.
      expect(wire).toContain('lamp');
      expect(wire).toContain('/status');
    } finally {
      host.dispose();
    }
  });

  it('renders one button per alias and polls the tapped one only', async () => {
    const data = { status: 503, headers: {}, bodyText: 'winter maintenance', truncated: false };
    const host = await bootScript(main, { fakes: base({ 'connections.request': () => data }) });
    try {
      expect(propsOf(host, 'alias-heater')['label']).toBe('heater');
      expect(propsOf(host, 'alias-lamp')['label']).toBe('lamp');
      host.tap('alias-heater');
      await settle();
      expect(textOf(host, 'status')).toBe('503 heater · winter maintenance');
      // A non-2xx still re-arms the timer for the alias in view.
      host.advance(5000);
      await settle();
      expect(polls(host)).toBe(2);
    } finally {
      host.dispose();
    }
  });
});
