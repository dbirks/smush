import { useCallback, useState, type FormEvent } from 'react';
import { api, unwrapItems } from '../api/client';
import type { Connection, Page, ProbeResult, Provider, SecretMeta } from '../api/types';
import {
  Badge,
  Button,
  Card,
  ConfirmDialog,
  Content,
  ErrorBanner,
  Header,
  Table,
} from '../components';
import { useLoad } from '../hooks/useLoad';

interface ProbeState {
  loading?: boolean;
  result?: ProbeResult;
  error?: unknown;
}

export function Connections() {
  const loadConnections = useCallback(
    () =>
      api.get<Page<Connection> | Connection[]>('/admin/connections').then(unwrapItems),
    [],
  );
  const loadProviders = useCallback(
    () =>
      api.get<Page<Provider> | Provider[]>('/admin/providers').then(unwrapItems),
    [],
  );
  const loadSecrets = useCallback(
    () =>
      api
        .get<Page<SecretMeta> | SecretMeta[]>('/admin/secrets')
        .then(unwrapItems)
        .catch(() => [] as SecretMeta[]),
    [],
  );

  const connections = useLoad(loadConnections);
  const providers = useLoad(loadProviders);
  const secrets = useLoad(loadSecrets);

  const [actionError, setActionError] = useState<unknown>();
  const [busy, setBusy] = useState(false);

  // Connection form
  const [connAlias, setConnAlias] = useState('');
  const [connOrigin, setConnOrigin] = useState('');
  const [connPrefixes, setConnPrefixes] = useState('/');
  const [connMethods, setConnMethods] = useState('GET');
  const [connSecret, setConnSecret] = useState('');
  const [connHeader, setConnHeader] = useState('Authorization');
  const [connFormat, setConnFormat] = useState('Bearer {secret}');

  // Provider form
  const [provAlias, setProvAlias] = useState('');
  const [provKind, setProvKind] = useState<'llm' | 'stt'>('llm');
  const [provDriver, setProvDriver] = useState<'openai' | 'fake'>('openai');
  const [provBaseUrl, setProvBaseUrl] = useState('');
  const [provModel, setProvModel] = useState('');
  const [provSecret, setProvSecret] = useState('');
  const [provTimeout, setProvTimeout] = useState('30000');

  const [probeStates, setProbeStates] = useState<Record<string, ProbeState>>({});
  const [deleteTarget, setDeleteTarget] = useState<{
    kind: 'connection' | 'provider';
    alias: string;
  } | null>(null);

  async function submitConnection(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setActionError(undefined);
    try {
      const pathPrefixes = connPrefixes
        .split(/[,\n]/)
        .map((s) => s.trim())
        .filter(Boolean);
      const methods = connMethods
        .split(/[,\s]+/)
        .map((s) => s.trim().toUpperCase())
        .filter(Boolean);

      await api.post('/admin/connections', {
        alias: connAlias.trim(),
        origin: connOrigin.trim(),
        pathPrefixes,
        methods,
        ...(connSecret
          ? {
              secretName: connSecret,
              inject: { header: connHeader.trim(), format: connFormat.trim() },
            }
          : {}),
      });
      setConnAlias('');
      setConnOrigin('');
      setConnPrefixes('/');
      setConnMethods('GET');
      setConnSecret('');
      await connections.reload();
    } catch (err) {
      setActionError(err);
    } finally {
      setBusy(false);
    }
  }

  async function submitProvider(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setActionError(undefined);
    try {
      const timeoutMs = Number(provTimeout);
      const options: Record<string, unknown> = {};
      if (Number.isFinite(timeoutMs) && timeoutMs > 0) {
        options.timeoutMs = timeoutMs;
      }

      await api.post('/admin/providers', {
        alias: provAlias.trim(),
        kind: provKind,
        driver: provDriver,
        baseUrl: provDriver === 'openai' ? provBaseUrl.trim() : '',
        model: provModel.trim(),
        ...(provSecret ? { secretName: provSecret } : {}),
        options,
      });
      setProvAlias('');
      setProvBaseUrl('');
      setProvModel('');
      setProvSecret('');
      await providers.reload();
    } catch (err) {
      setActionError(err);
    } finally {
      setBusy(false);
    }
  }

  async function probeProvider(alias: string) {
    setProbeStates((prev) => ({ ...prev, [alias]: { loading: true } }));
    try {
      const result = await api.post<ProbeResult>(
        `/admin/providers/${encodeURIComponent(alias)}/probe`,
        {},
      );
      setProbeStates((prev) => ({ ...prev, [alias]: { result } }));
    } catch (err) {
      setProbeStates((prev) => ({ ...prev, [alias]: { error: err } }));
    }
  }

  async function confirmDelete() {
    if (!deleteTarget) return;
    setBusy(true);
    setActionError(undefined);
    try {
      if (deleteTarget.kind === 'connection') {
        await api.delete(`/admin/connections/${encodeURIComponent(deleteTarget.alias)}`);
        await connections.reload();
      } else {
        await api.delete(`/admin/providers/${encodeURIComponent(deleteTarget.alias)}`);
        await providers.reload();
      }
      setDeleteTarget(null);
    } catch (err) {
      setActionError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <Header
        title="Connections & providers"
        subtitle="Manage outbound HTTP connections and AI model providers"
      />
      {!!actionError && <ErrorBanner error={actionError} />}

      <div className="split-grid">
        <section className="section">
          <h2>Connections</h2>
          <Content data={connections.data} error={connections.error} feature="Connections">
            {connections.data && connections.data.length > 0 ? (
              <Table caption="Approved outbound connections">
                <thead>
                  <tr>
                    <th>Alias</th>
                    <th>Origin</th>
                    <th>Allowed paths</th>
                    <th>Methods</th>
                    <th>Credential</th>
                    <th>Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {connections.data.map((c) => (
                    <tr key={c.alias}>
                      <td className="mono">{c.alias}</td>
                      <td className="mono">{c.origin}</td>
                      <td className="mono">{c.pathPrefixes.join(', ')}</td>
                      <td>{c.methods.join(', ')}</td>
                      <td className="mono">{c.secretName || '—'}</td>
                      <td>
                        <Button
                          variant="danger"
                          disabled={busy}
                          onClick={() => setDeleteTarget({ kind: 'connection', alias: c.alias })}
                        >
                          Delete
                        </Button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </Table>
            ) : (
              <p className="muted" style={{ marginBottom: 16 }}>
                No connections configured yet.
              </p>
            )}
          </Content>

          <Card className="section">
            <h2>Add connection</h2>
            <form onSubmit={(e) => void submitConnection(e)}>
              <div className="form-grid">
                <label>
                  <span>Alias</span>
                  <input
                    required
                    value={connAlias}
                    onChange={(e) => setConnAlias(e.target.value)}
                    placeholder="github-api"
                  />
                </label>
                <label>
                  <span>Origin</span>
                  <input
                    required
                    value={connOrigin}
                    onChange={(e) => setConnOrigin(e.target.value)}
                    placeholder="https://api.github.com"
                  />
                </label>
                <label>
                  <span>Allowed path prefixes</span>
                  <input
                    required
                    value={connPrefixes}
                    onChange={(e) => setConnPrefixes(e.target.value)}
                    placeholder="/repos/, /user"
                  />
                </label>
                <label>
                  <span>Methods</span>
                  <input
                    required
                    value={connMethods}
                    onChange={(e) => setConnMethods(e.target.value)}
                    placeholder="GET, POST"
                  />
                </label>
                <label>
                  <span>Credential alias</span>
                  <select value={connSecret} onChange={(e) => setConnSecret(e.target.value)}>
                    <option value="">None</option>
                    {(secrets.data ?? []).map((s) => (
                      <option key={s.name} value={s.name}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                </label>
                {connSecret && (
                  <>
                    <label>
                      <span>Inject header</span>
                      <input
                        required
                        value={connHeader}
                        onChange={(e) => setConnHeader(e.target.value)}
                      />
                    </label>
                    <label>
                      <span>Inject format</span>
                      <input
                        required
                        value={connFormat}
                        onChange={(e) => setConnFormat(e.target.value)}
                      />
                    </label>
                  </>
                )}
              </div>
              <div className="form-actions">
                <Button type="submit" variant="primary" disabled={busy}>
                  Save connection
                </Button>
              </div>
            </form>
          </Card>
        </section>

        <section className="section">
          <h2>Providers</h2>
          <Content data={providers.data} error={providers.error} feature="Providers">
            {providers.data && providers.data.length > 0 ? (
              <Table caption="AI and speech providers">
                <thead>
                  <tr>
                    <th>Alias</th>
                    <th>Kind</th>
                    <th>Driver</th>
                    <th>Base URL</th>
                    <th>Model</th>
                    <th>Credential</th>
                    <th>Timeout (ms)</th>
                    <th>Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {providers.data.map((p) => {
                    const probe = probeStates[p.alias];
                    const timeoutVal =
                      typeof p.options?.timeoutMs === 'number' ? p.options.timeoutMs : '—';
                    return (
                      <tr key={p.alias}>
                        <td className="mono">{p.alias}</td>
                        <td>{p.kind}</td>
                        <td>{p.driver}</td>
                        <td className="mono">{p.baseUrl || '—'}</td>
                        <td className="mono">{p.model}</td>
                        <td className="mono">{p.secretName || '—'}</td>
                        <td>{timeoutVal}</td>
                        <td>
                          <div className="actions">
                            <Button
                              disabled={busy || probe?.loading}
                              onClick={() => void probeProvider(p.alias)}
                            >
                              {probe?.loading ? 'Probing…' : 'Probe'}
                            </Button>
                            <Button
                              variant="danger"
                              disabled={busy}
                              onClick={() => setDeleteTarget({ kind: 'provider', alias: p.alias })}
                            >
                              Delete
                            </Button>
                          </div>
                          {probe?.result && (
                            <div className="probe-result" role="status">
                              <Badge status={probe.result.reachable ? 'reachable' : 'failed'} />
                              <span className="muted">
                                {probe.result.reachable ? 'Reachable' : 'Unreachable'}
                              </span>
                            </div>
                          )}
                          {!!probe?.error && (
                            <div className="probe-result" role="alert">
                              <Badge status="failed" />
                              <span className="muted">
                                {probe.error instanceof Error
                                  ? probe.error.message
                                  : String(probe.error)}
                              </span>
                            </div>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </Table>
            ) : (
              <p className="muted" style={{ marginBottom: 16 }}>
                No providers configured yet.
              </p>
            )}
          </Content>

          <Card className="section">
            <h2>Add provider</h2>
            <form onSubmit={(e) => void submitProvider(e)}>
              <div className="form-grid">
                <label>
                  <span>Alias</span>
                  <input
                    required
                    value={provAlias}
                    onChange={(e) => setProvAlias(e.target.value)}
                    placeholder="default-llm"
                  />
                </label>
                <label>
                  <span>Kind</span>
                  <select
                    value={provKind}
                    onChange={(e) => setProvKind(e.target.value as 'llm' | 'stt')}
                  >
                    <option value="llm">llm</option>
                    <option value="stt">stt</option>
                  </select>
                </label>
                <label>
                  <span>Driver</span>
                  <select
                    value={provDriver}
                    onChange={(e) => setProvDriver(e.target.value as 'openai' | 'fake')}
                  >
                    <option value="openai">openai</option>
                    <option value="fake">fake</option>
                  </select>
                </label>
                <label>
                  <span>Base URL</span>
                  <input
                    required={provDriver === 'openai'}
                    disabled={provDriver !== 'openai'}
                    value={provBaseUrl}
                    onChange={(e) => setProvBaseUrl(e.target.value)}
                    placeholder="https://api.openai.com/v1"
                  />
                </label>
                <label>
                  <span>Model</span>
                  <input
                    required
                    value={provModel}
                    onChange={(e) => setProvModel(e.target.value)}
                    placeholder="gpt-4o-mini"
                  />
                </label>
                <label>
                  <span>Credential alias</span>
                  <select value={provSecret} onChange={(e) => setProvSecret(e.target.value)}>
                    <option value="">None</option>
                    {(secrets.data ?? []).map((s) => (
                      <option key={s.name} value={s.name}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                </label>
                <label>
                  <span>Timeout (ms)</span>
                  <input
                    type="number"
                    min={1000}
                    max={3600000}
                    value={provTimeout}
                    onChange={(e) => setProvTimeout(e.target.value)}
                  />
                </label>
              </div>
              <div className="form-actions">
                <Button type="submit" variant="primary" disabled={busy}>
                  Save provider
                </Button>
              </div>
            </form>
          </Card>
        </section>
      </div>

      {deleteTarget && (
        <ConfirmDialog
          title={`Delete ${deleteTarget.kind}: ${deleteTarget.alias}`}
          word={deleteTarget.alias}
          busy={busy}
          onClose={() => setDeleteTarget(null)}
          onConfirm={() => void confirmDelete()}
        />
      )}
    </>
  );
}
