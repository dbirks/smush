import { describe, expect, it } from 'vitest';
import main from '../src/main.ts';
import { bootScript, fixture, methods, propsOf } from './harness.ts';

interface HelloFixture {
  deviceInfo: { platform: string; screenClass: string; runtimeVersion: string; sdkVersion: string; locale: string };
  greeting: string;
}

describe('hello example', () => {
  it('renders the greeting and the device platform from the host', async () => {
    const data = fixture<HelloFixture>();
    const host = await bootScript(main, { fakes: { 'device.info': () => data.deviceInfo } });
    try {
      const tree = host.tree();
      expect(tree?.root.type).toBe('Screen');
      expect(tree?.root.props['title']).toBe('Hello');
      expect(propsOf(host, 'greeting')['text']).toBe(data.greeting);
      expect(propsOf(host, 'platform')['text']).toBe(`Platform: ${data.deviceInfo.platform}`);
      expect(methods(host)).toContain('device.info');
      expect(methods(host)).toContain('log.info');
      // Watch-friendly: greeting + platform lines only, under the node budget.
      expect(tree ? JSON.stringify(tree).length : 0).toBeLessThan(2048);
    } finally {
      host.dispose();
    }
  });

  it('still names the platform when the host reports another one', async () => {
    const data = fixture<HelloFixture>();
    const host = await bootScript(main, { fakes: { 'device.info': () => ({ ...data.deviceInfo, platform: 'ios', screenClass: 'regular' }) } });
    try {
      expect(propsOf(host, 'platform')['text']).toBe('Platform: ios');
    } finally {
      host.dispose();
    }
  });
});
