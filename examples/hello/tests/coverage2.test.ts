/**
 * Extra hello coverage (EX-01): the smallest app's contract with the host.
 * `tests/main.test.ts` shows the happy path on watchOS; the untested parts are what the
 * app does with a device it cannot read, the exact capability footprint it is allowed to
 * use, and the shape of the one line it logs. Asserted from the committed UI tree and the
 * raw bridge messages. Mock evidence only.
 */
import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import main from '../src/main.ts';
import { bootScript, fixture, methods, propsOf, settle, type Host } from './harness.ts';

/** props.text of a committed node (the script harness has no textOf helper). */
function textOf(host: Host, testId: string): string {
  return String(propsOf(host, testId)['text'] ?? '');
}

interface HelloFixture {
  deviceInfo: { platform: string; screenClass: string; runtimeVersion: string; sdkVersion: string; locale: string };
  greeting: string;
}

function bridgeRequests(host: Host): Array<{ method: string; args: Record<string, unknown> }> {
  return host
    .messages()
    .filter(message => message['type'] === 'bridge.request')
    .map(message => message['request'] as unknown as { method: string; args: Record<string, unknown> });
}

/** Response status of every bridge reply the host sent, in reply order. */
function statuses(host: Host): string[] {
  return host.responses().map(response => (response.ok === true ? 'ok' : String(response.error?.code ?? 'ERROR')));
}

function childTypes(host: Host): string[] {
  return (host.tree()?.root.children ?? []).flatMap(stack => stack.children.map(child => child.type));
}

describe('hello example (coverage 2)', () => {
  it.each([
    ['watchos', 'compact'],
    ['ios', 'regular'],
    ['android', 'compact'],
    ['preview', 'regular'],
  ])('names the %s platform it was given', async (platform, screenClass) => {
    const host = await bootScript(main, {
      fakes: { 'device.info': () => ({ platform, screenClass, runtimeVersion: '1.2.3', sdkVersion: '1.2.3', locale: 'en-GB' }) },
    });
    try {
      expect(textOf(host, 'platform')).toBe(`Platform: ${platform}`);
      expect(textOf(host, 'greeting')).toBe('Hello from Smush');
      expect(host.tree()?.root.props['title']).toBe('Hello');
    } finally {
      host.dispose();
    }
  });

  it('renders exactly two text lines in one centred stack', async () => {
    const data = fixture<HelloFixture>();
    const host = await bootScript(main, { fakes: { 'device.info': () => data.deviceInfo } });
    try {
      expect(childTypes(host)).toEqual(['Text', 'Text']);
      const stack = host.tree()?.root.children[0];
      expect(stack?.children.map(child => child.props['text'])).toEqual([data.greeting, `Platform: ${data.deviceInfo.platform}`]);
      expect(propsOf(host, 'greeting')['style']).toMatchObject({ fontSize: 'headline', textAlign: 'center' });
      expect(propsOf(host, 'platform')['style']).toMatchObject({ fontSize: 'caption' });
    } finally {
      host.dispose();
    }
  });

  it('asks the host for exactly two things, both grant-free', async () => {
    const data = fixture<HelloFixture>();
    const host = await bootScript(main, { fakes: { 'device.info': () => data.deviceInfo } });
    try {
      const calls = bridgeRequests(host);
      expect(calls.map(call => call.method)).toEqual(['device.info', 'log.info']);
      // The log line is the app's only side effect and it carries the device it is running on.
      expect(String(calls[1]?.args['message'])).toBe(`hello ready on ${data.deviceInfo.platform} (${data.deviceInfo.screenClass})`);
      expect(JSON.stringify(calls)).not.toMatch(/(api[_-]?key|secret|token)/i);
      // Every call, the log line included, is answered ok: the memory fakes reply with the
      // registry output schema `{accepted: true}` (protocol/capabilities/log.json), so the
      // host does not reject its own answer with INTERNAL.
      expect(statuses(host)).toEqual(['ok', 'ok']);
      expect(host.messages().filter(message => message['type'] === 'fatal')).toHaveLength(0);
    } finally {
      host.dispose();
    }
  });

  it('renders nothing at all when the host will not describe the device', async () => {
    const refused: Fake = () => {
      throw Object.assign(new Error('device info is off'), { code: 'INTERNAL' });
    };
    const host = await bootScript(main, { fakes: { 'device.info': refused } });
    try {
      // No half-screen: either the platform line is true or there is no screen.
      expect(host.tree()).toBeUndefined();
      const fatal = host.messages().filter(message => message['type'] === 'fatal');
      expect(fatal).toHaveLength(1);
      expect(String(fatal[0]?.['message'])).toContain('device info is off');
      expect(methods(host)).toEqual(['device.info']); // nothing is logged after a failed read
    } finally {
      host.dispose();
    }
  });

  it('still shows the greeting when the log line is refused after the commit', async () => {
    const data = fixture<HelloFixture>();
    const host = await bootScript(main, {
      fakes: {
        'device.info': () => data.deviceInfo,
        'log.info': () => {
          throw Object.assign(new Error('log budget spent'), { code: 'QUOTA' });
        },
      },
    });
    try {
      await settle();
      // The screen was committed before the log call, so the user still sees the greeting.
      expect(textOf(host, 'greeting')).toBe(data.greeting);
      expect(textOf(host, 'platform')).toBe(`Platform: ${data.deviceInfo.platform}`);
    } finally {
      host.dispose();
    }
  });
});
