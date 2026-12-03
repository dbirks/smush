import { device, log } from '@smush/sdk';
import { node, ui } from '@smush/ui';

/**
 * Hello (EX-01): the smallest useful app. It reads `device.info` (no grant
 * needed) and logs one info line (also grant-free), so `capabilities = []` in
 * smush.toml is exactly what this app uses.
 */
export default async function main(): Promise<void> {
  const info = await device.info();
  const root = ui.createRoot();
  root.render(
    node('Screen', { title: 'Hello' }, [
      node('VStack', { spacing: 16, alignment: 'center' }, [
        node('Text', { text: 'Hello from Smush', testId: 'greeting', style: { fontSize: 'headline', textAlign: 'center' } }),
        node('Text', { text: `Platform: ${info.platform}`, testId: 'platform', style: { fontSize: 'caption', color: 'textSecondary' } }),
      ]),
    ]),
  );
  await log.info(`hello ready on ${info.platform} (${info.screenClass})`);
}
