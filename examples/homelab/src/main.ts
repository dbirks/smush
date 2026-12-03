import { config, connections, log } from '@smush/sdk';
import { node, ui } from '@smush/ui';

// The guest realm provides controlled timers and no DOM lib (§6.1).
declare function setTimeout(handler: () => void, timeout?: number): number;

interface Alias {
  alias: string;
  methods: string[];
}

interface Settings {
  values?: { refreshSeconds?: number };
}

/**
 * Homelab (EX-01): scoped external connections. The app never sees a URL, a
 * header or a token — it names an alias from `connections.list()` and the host
 * broker does the request (K-01, AC-13, SEC-05). `apiToken` in the config
 * schema is a secret alias, injected by the host, never readable here.
 */
export default async function main(): Promise<void> {
  const refreshSeconds = await readRefreshSeconds();
  const aliases = (await connections.list()) as Alias[];
  const root = ui.createRoot();
  let status = aliases.length === 0 ? 'No connections configured' : 'Tap a device';
  let active: string | undefined;
  let timer: number | undefined;

  function render(): void {
    root.render(
      node('Screen', { title: 'Homelab' }, [
        node('VStack', { spacing: 12 }, [
          node('Text', { text: status, testId: 'status', lineLimit: 3 }),
          node('Text', { text: `Refresh: ${String(refreshSeconds)}s`, testId: 'refresh', style: { fontSize: 'caption', color: 'textSecondary' } }),
          ...aliases.map(alias =>
            node('Button', {
              label: alias.alias,
              key: alias.alias,
              testId: `alias-${alias.alias}`,
              onPress: () => {
                void poll(alias.alias);
              },
            }),
          ),
        ]),
      ]),
    );
  }

  async function poll(alias: string): Promise<void> {
    active = alias;
    try {
      const response = await connections.request(alias, { method: 'GET', path: '/status' });
      const body = typeof response.bodyText === 'string' ? response.bodyText.slice(0, 120) : '';
      status = `${String(response.status)} ${alias}${body === '' ? '' : ` · ${body}`}${response.truncated ? ' …' : ''}`;
    } catch (err: unknown) {
      status = `Not available: ${codeOf(err)}`;
    }
    render();
    schedule();
  }

  /** Controlled timer only: no polling while the app is not running. */
  function schedule(): void {
    if (timer !== undefined || active === undefined) return;
    timer = setTimeout(() => {
      timer = undefined;
      void poll(active as string);
    }, refreshSeconds * 1000);
  }

  render();
  await log.info(`homelab ready: ${String(aliases.length)} connections, refresh ${String(refreshSeconds)}s`);
}

/** `refreshSeconds` with the schema's default and range (config.schema.json). */
async function readRefreshSeconds(): Promise<number> {
  try {
    const settings = await config.get<Settings>();
    const declared = settings.values?.refreshSeconds;
    if (typeof declared !== 'number' || !Number.isFinite(declared)) return 30;
    return Math.min(3600, Math.max(5, Math.trunc(declared)));
  } catch {
    return 30;
  }
}

/** Registry error codes surface as `Not available: CODE` (SDK-04). */
function codeOf(err: unknown): string {
  return typeof err === 'object' && err !== null && 'code' in err ? String((err as { code: unknown }).code) : 'INTERNAL';
}
