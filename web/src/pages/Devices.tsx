import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { api, isNotImplementedError, unwrapItems } from '../api/client';
import type {
  AppRecord,
  DebugSession,
  Deployment,
  Device,
  Enrollment,
  Page,
} from '../api/types';
import {
  Badge,
  Button,
  ConfirmDialog,
  Content,
  Countdown,
  ErrorBanner,
  Header,
  NotAvailableState,
  Table,
  formatRelative,
} from '../components';
import { useLoad } from '../hooks/useLoad';

interface DeviceDeploymentRow {
  app: AppRecord;
  deployment: Deployment;
}

function isSessionActive(session: DebugSession): boolean {
  if (session.status !== 'active') return false;
  const expiresMs = Date.parse(session.expiresAt);
  return !Number.isFinite(expiresMs) || expiresMs > Date.now();
}

function DeviceDrawer({
  device,
  onClose,
}: {
  device: Device;
  onClose: () => void;
}) {
  const [selectedAppId, setSelectedAppId] = useState('');
  const [ttlSeconds, setTtlSeconds] = useState(900);
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<unknown>();

  const loadApps = useCallback(
    () => api.get<Page<AppRecord> | AppRecord[]>('/apps').then(unwrapItems),
    [],
  );
  const loadDeployments = useCallback(async (): Promise<DeviceDeploymentRow[]> => {
    const apps = unwrapItems(await api.get<Page<AppRecord> | AppRecord[]>('/apps'));
    const results = await Promise.allSettled(
      apps.map(async (app) => {
        const list = unwrapItems(
          await api.get<Page<Deployment> | Deployment[]>(
            `/apps/${encodeURIComponent(app.id)}/deployments?deviceId=${encodeURIComponent(device.id)}`,
          ),
        );
        const latest = list.reduce<Deployment | null>(
          (best, cur) => (!best || cur.sequence > best.sequence ? cur : best),
          null,
        );
        return latest ? { app, deployment: latest } : null;
      }),
    );
    const rows: DeviceDeploymentRow[] = [];
    for (const r of results) {
      if (r.status === 'fulfilled' && r.value) {
        rows.push(r.value);
      }
    }
    return rows;
  }, [device.id]);

  const loadDebugSessions = useCallback(
    () =>
      api
        .get<Page<DebugSession> | DebugSession[]>('/debug/sessions')
        .then((res) => unwrapItems(res).filter((s) => s.deviceId === device.id && isSessionActive(s))),
    [device.id],
  );

  const apps = useLoad(loadApps);
  const deployments = useLoad(loadDeployments);
  const debugSessions = useLoad(loadDebugSessions, 5000);

  useEffect(() => {
    if (!selectedAppId && apps.data && apps.data.length > 0) {
      setSelectedAppId(apps.data[0].id);
    }
  }, [apps.data, selectedAppId]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onClose]);

  async function startDebug(e: FormEvent) {
    e.preventDefault();
    if (!selectedAppId) return;
    setBusy(true);
    setActionError(undefined);
    try {
      await api.post('/debug/sessions', {
        appId: selectedAppId,
        deviceId: device.id,
        ttlSeconds,
      });
      await debugSessions.reload();
    } catch (err) {
      setActionError(err);
    } finally {
      setBusy(false);
    }
  }

  async function closeDebugSession(sessionId: string) {
    setBusy(true);
    setActionError(undefined);
    try {
      await api.post(`/debug/sessions/${encodeURIComponent(sessionId)}/close`, {});
      await debugSessions.reload();
    } catch (err) {
      setActionError(err);
    } finally {
      setBusy(false);
    }
  }

  const activeSession = debugSessions.data?.[0];

  return (
    <div
      className="drawer-backdrop"
      role="presentation"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <aside className="drawer" aria-label={`Device details for ${device.label}`}>
        <div className="drawer-header">
          <div>
            <h2>{device.label}</h2>
            <p className="muted mono">{device.id}</p>
          </div>
          <Button onClick={onClose}>Close</Button>
        </div>

        <dl style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '8px 16px', margin: 0 }}>
          <div>
            <dt className="muted">Platform</dt>
            <dd style={{ margin: 0 }}>{device.platform}</dd>
          </div>
          <div>
            <dt className="muted">Status</dt>
            <dd style={{ margin: 0 }}>
              <Badge status={device.status} />
            </dd>
          </div>
          <div>
            <dt className="muted">Last seen</dt>
            <dd style={{ margin: 0 }}>{formatRelative(device.lastSeenAt ?? device.lastSeen)}</dd>
          </div>
          <div>
            <dt className="muted">Runtime</dt>
            <dd style={{ margin: 0 }}>{device.runtimeVersion || '—'}</dd>
          </div>
        </dl>

        <section>
          <h3 style={{ marginBottom: 8 }}>Deployments</h3>
          <Content data={deployments.data} error={deployments.error} feature="Deployments">
            {deployments.data && deployments.data.length > 0 ? (
              <Table caption={`Deployments on ${device.label}`}>
                <thead>
                  <tr>
                    <th>App</th>
                    <th>Desired</th>
                    <th>Observed</th>
                    <th>Status</th>
                  </tr>
                </thead>
                <tbody>
                  {deployments.data.map((row) => (
                    <tr key={row.deployment.id}>
                      <td>{row.app.name}</td>
                      <td>v{row.deployment.desiredGeneration}</td>
                      <td>
                        {row.deployment.observedGeneration !== undefined &&
                        row.deployment.observedGeneration !== null
                          ? `v${row.deployment.observedGeneration}`
                          : '—'}
                      </td>
                      <td>
                        <Badge status={row.deployment.status} />
                      </td>
                    </tr>
                  ))}
                </tbody>
              </Table>
            ) : (
              <p className="muted">No app deployments on this device.</p>
            )}
          </Content>
        </section>

        <section>
          <h3 style={{ marginBottom: 8 }}>Debug session</h3>
          {!!actionError && <ErrorBanner error={actionError} />}
          {debugSessions.error && isNotImplementedError(debugSessions.error) ? (
            <NotAvailableState feature="Debug sessions" />
          ) : (
            <>
              {activeSession ? (
                <div className="session-pill" role="status">
                  <div>
                    <div>
                      <Badge status="active" />{' '}
                      <strong style={{ marginLeft: 6 }}>Debug session active</strong>
                    </div>
                    <div className="muted" style={{ marginTop: 4 }}>
                      Expires in <Countdown value={activeSession.expiresAt} />
                    </div>
                  </div>
                  <Button
                    variant="danger"
                    disabled={busy}
                    onClick={() => void closeDebugSession(activeSession.id)}
                  >
                    Close
                  </Button>
                </div>
              ) : (
                <form onSubmit={(e) => void startDebug(e)}>
                  <div className="form-grid">
                    <label>
                      <span>App</span>
                      <select
                        required
                        value={selectedAppId}
                        onChange={(e) => setSelectedAppId(e.target.value)}
                      >
                        {(apps.data ?? []).length === 0 ? (
                          <option value="">No apps available</option>
                        ) : (
                          (apps.data ?? []).map((app) => (
                            <option key={app.id} value={app.id}>
                              {app.name}
                            </option>
                          ))
                        )}
                      </select>
                    </label>
                    <label>
                      <span>TTL</span>
                      <select
                        value={ttlSeconds}
                        onChange={(e) => setTtlSeconds(Number(e.target.value))}
                      >
                        <option value={300}>5 minutes</option>
                        <option value={900}>15 minutes</option>
                        <option value={3600}>60 minutes</option>
                      </select>
                    </label>
                  </div>
                  <div className="form-actions">
                    <Button
                      type="submit"
                      variant="primary"
                      disabled={busy || !selectedAppId}
                    >
                      {busy ? 'Starting…' : 'Start debug session'}
                    </Button>
                  </div>
                </form>
              )}
            </>
          )}
        </section>
      </aside>
    </div>
  );
}

export function Devices() {
  const loadEnrollments = useCallback(
    () => api.get<Page<Enrollment> | Enrollment[]>('/admin/enrollments?state=pending').then(unwrapItems),
    [],
  );
  const loadDevices = useCallback(
    () => api.get<Page<Device> | Device[]>('/devices').then(unwrapItems),
    [],
  );

  const pending = useLoad(loadEnrollments, 5000);
  const list = useLoad(loadDevices);
  const [confirm, setConfirm] = useState<{ kind: 'deny' | 'revoke'; id: string; label: string }>();
  const [selectedDevice, setSelectedDevice] = useState<Device | null>(null);
  const [error, setError] = useState<unknown>();

  async function action(path: string, body: unknown) {
    try {
      await api.post(path, body);
      setConfirm(undefined);
      setError(undefined);
      await Promise.all([pending.reload(), list.reload()]);
    } catch (e) {
      setError(e);
    }
  }

  return (
    <>
      <Header
        title="Devices"
        subtitle="Manage devices and pairing requests"
        actions={
          <a className="button primary" href="#/devices/pair">
            Pair a device
          </a>
        }
      />
      {!!error && <ErrorBanner error={error} />}

      <section className="section">
        <h2>Pending enrollments</h2>
        <Content data={pending.data} error={pending.error} feature="Pending enrollments">
          {pending.data && pending.data.length > 0 ? (
            <Table caption="Pending device enrollments">
              <thead>
                <tr>
                  <th>Label</th>
                  <th>Platform</th>
                  <th>Fingerprint</th>
                  <th>Expires in</th>
                  <th>Client IP</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {pending.data.map((e) => (
                  <tr key={e.id}>
                    <td>{e.label}</td>
                    <td>{e.platform}</td>
                    <td className="mono">{e.fingerprint}</td>
                    <td>
                      <Countdown value={e.expiresAt} />
                    </td>
                    <td>{e.clientIp}</td>
                    <td className="actions">
                      <Button
                        variant="primary"
                        onClick={() =>
                          void action(`/admin/enrollments/${encodeURIComponent(e.id)}/approve`, {})
                        }
                      >
                        Approve
                      </Button>
                      <Button
                        variant="danger"
                        onClick={() => setConfirm({ kind: 'deny', id: e.id, label: e.label })}
                      >
                        Deny
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </Table>
          ) : (
            <p className="muted">No pending enrollments.</p>
          )}
        </Content>
      </section>

      <section className="section">
        <h2>Devices</h2>
        <Content data={list.data} error={list.error} feature="Devices">
          {list.data && list.data.length > 0 ? (
            <Table caption="Enrolled devices">
              <thead>
                <tr>
                  <th>Label</th>
                  <th>Platform</th>
                  <th>Status</th>
                  <th>Last seen</th>
                  <th>Created</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {list.data.map((d) => (
                  <tr key={d.id}>
                    <td>
                      <button
                        type="button"
                        className="button link-btn"
                        onClick={() => setSelectedDevice(d)}
                      >
                        {d.label}
                      </button>
                    </td>
                    <td>{d.platform}</td>
                    <td>
                      <Badge status={d.status} />
                    </td>
                    <td>{formatRelative(d.lastSeenAt ?? d.lastSeen)}</td>
                    <td>{d.createdAt ? new Date(d.createdAt).toLocaleDateString() : '—'}</td>
                    <td className="actions">
                      <Button onClick={() => setSelectedDevice(d)}>Details</Button>
                      <Button
                        variant="danger"
                        onClick={() => setConfirm({ kind: 'revoke', id: d.id, label: d.label })}
                      >
                        Revoke
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </Table>
          ) : (
            <p className="muted">No devices yet.</p>
          )}
        </Content>
      </section>

      {selectedDevice && (
        <DeviceDrawer device={selectedDevice} onClose={() => setSelectedDevice(null)} />
      )}

      {confirm && (
        <ConfirmDialog
          title={`${confirm.kind === 'deny' ? 'Deny enrollment' : 'Revoke device'}: ${confirm.label}`}
          word={confirm.kind === 'revoke' ? confirm.label : undefined}
          onClose={() => setConfirm(undefined)}
          onConfirm={() =>
            void action(
              confirm.kind === 'deny'
                ? `/admin/enrollments/${encodeURIComponent(confirm.id)}/deny`
                : `/devices/${encodeURIComponent(confirm.id)}/revoke`,
              { confirm: true },
            )
          }
        />
      )}
    </>
  );
}
