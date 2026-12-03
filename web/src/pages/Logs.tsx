import { useCallback, useEffect, useState } from 'react';
import { api, isNotImplementedError, unwrapItems } from '../api/client';
import type { AppLog, AppRecord, AuditEvent, Device, Page } from '../api/types';
import {
  Badge,
  Button,
  Content,
  ErrorBanner,
  Header,
  NotAvailableState,
  Spinner,
  Table,
  formatDateTime,
} from '../components';
import { useLoad } from '../hooks/useLoad';

function LogsTab() {
  const [appFilter, setAppFilter] = useState('');
  const [deviceFilter, setDeviceFilter] = useState('');
  const [levelFilter, setLevelFilter] = useState('');
  const [autoRefresh, setAutoRefresh] = useState(false);

  const loadApps = useCallback(
    () =>
      api
        .get<Page<AppRecord> | AppRecord[]>('/apps')
        .then(unwrapItems)
        .catch(() => [] as AppRecord[]),
    [],
  );
  const loadDevices = useCallback(
    () =>
      api
        .get<Page<Device> | Device[]>('/devices')
        .then(unwrapItems)
        .catch(() => [] as Device[]),
    [],
  );

  const loadLogs = useCallback(() => {
    const params = new URLSearchParams();
    if (appFilter) params.set('app', appFilter);
    if (deviceFilter) params.set('device', deviceFilter);
    if (levelFilter) params.set('level', levelFilter);
    const qs = params.toString();
    return api
      .get<Page<AppLog> | AppLog[]>(`/admin/logs${qs ? `?${qs}` : ''}`)
      .then(unwrapItems);
  }, [appFilter, deviceFilter, levelFilter]);

  const apps = useLoad(loadApps);
  const devices = useLoad(loadDevices);
  const logs = useLoad(loadLogs, autoRefresh ? 2000 : undefined);

  return (
    <section className="section">
      <div className="toolbar">
        <label>
          <span>App</span>
          <select value={appFilter} onChange={(e) => setAppFilter(e.target.value)}>
            <option value="">All apps</option>
            {(apps.data ?? []).map((a) => (
              <option key={a.id} value={a.id}>
                {a.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          <span>Device</span>
          <select value={deviceFilter} onChange={(e) => setDeviceFilter(e.target.value)}>
            <option value="">All devices</option>
            {(devices.data ?? []).map((d) => (
              <option key={d.id} value={d.id}>
                {d.label}
              </option>
            ))}
          </select>
        </label>
        <label>
          <span>Level</span>
          <select value={levelFilter} onChange={(e) => setLevelFilter(e.target.value)}>
            <option value="">All levels</option>
            <option value="debug">debug</option>
            <option value="info">info</option>
            <option value="warn">warn</option>
            <option value="error">error</option>
          </select>
        </label>
        <label className="inline-check">
          <input
            type="checkbox"
            checked={autoRefresh}
            onChange={(e) => setAutoRefresh(e.target.checked)}
          />
          <span>Auto-refresh (2 s)</span>
        </label>
        <Button onClick={() => void logs.reload()}>Refresh</Button>
      </div>

      <Content data={logs.data} error={logs.error} feature="Logs">
        {logs.data && logs.data.length > 0 ? (
          <div className="log-list" role="log" aria-label="Application logs">
            {logs.data.map((entry) => {
              const lvl = entry.level.toLowerCase();
              const levelClass =
                lvl === 'error' ? 'level-error' : lvl === 'warn' ? 'level-warn' : '';
              return (
                <div key={entry.id} className={`log-row ${levelClass}`.trim()}>
                  <span>{formatDateTime(entry.createdAt)}</span>
                  <span>{entry.level}</span>
                  <span>{entry.source}</span>
                  <span>{entry.message}</span>
                </div>
              );
            })}
          </div>
        ) : (
          <p className="muted">No log entries match the current filters.</p>
        )}
      </Content>
    </section>
  );
}

function AuditTab() {
  const [items, setItems] = useState<AuditEvent[]>();
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [error, setError] = useState<unknown>();
  const [loadingMore, setLoadingMore] = useState(false);

  const loadPage = useCallback(async (cursor?: string | null) => {
    const params = new URLSearchParams({ limit: '25' });
    if (cursor) params.set('cursor', cursor);
    return api.get<Page<AuditEvent>>(`/admin/audit?${params.toString()}`);
  }, []);

  useEffect(() => {
    let cancelled = false;
    setItems(undefined);
    setError(undefined);
    void loadPage()
      .then((res) => {
        if (cancelled) return;
        setItems(res.items ?? []);
        setNextCursor(res.nextCursor ?? null);
      })
      .catch((err) => {
        if (cancelled) return;
        setError(err);
      });
    return () => {
      cancelled = true;
    };
  }, [loadPage]);

  async function loadMore() {
    if (!nextCursor) return;
    setLoadingMore(true);
    setError(undefined);
    try {
      const res = await loadPage(nextCursor);
      setItems((prev) => [...(prev ?? []), ...(res.items ?? [])]);
      setNextCursor(res.nextCursor ?? null);
    } catch (err) {
      setError(err);
    } finally {
      setLoadingMore(false);
    }
  }

  if (error && items === undefined) {
    return isNotImplementedError(error) ? (
      <NotAvailableState feature="Audit log" />
    ) : (
      <ErrorBanner error={error} />
    );
  }

  if (items === undefined) {
    return <Spinner />;
  }

  return (
    <section className="section">
      {!!error && <ErrorBanner error={error} />}
      {items.length > 0 ? (
        <>
          <Table caption="Audit events">
            <thead>
              <tr>
                <th>Actor</th>
                <th>Action</th>
                <th>Target</th>
                <th>Outcome</th>
                <th>Time</th>
              </tr>
            </thead>
            <tbody>
              {items.map((ev) => (
                <tr key={ev.seq}>
                  <td>
                    {ev.actorKind}
                    {ev.actorId ? <span className="muted"> ({ev.actorId})</span> : null}
                  </td>
                  <td className="mono">{ev.action}</td>
                  <td className="mono">{ev.target || '—'}</td>
                  <td>
                    <Badge status={ev.outcome} />
                  </td>
                  <td>{formatDateTime(ev.at)}</td>
                </tr>
              ))}
            </tbody>
          </Table>
          {nextCursor && (
            <div className="form-actions">
              <Button disabled={loadingMore} onClick={() => void loadMore()}>
                {loadingMore ? 'Loading…' : 'Load more'}
              </Button>
            </div>
          )}
        </>
      ) : (
        <p className="muted">No audit events recorded yet.</p>
      )}
    </section>
  );
}

export function Logs() {
  const [tab, setTab] = useState<'Logs' | 'Audit'>('Logs');

  return (
    <>
      <Header title="Logs & audit" subtitle="Runtime logs and immutable administrative audit trail" />
      <div className="tabs" role="tablist" aria-label="Logs and audit tabs">
        {(['Logs', 'Audit'] as const).map((t) => (
          <button
            key={t}
            type="button"
            role="tab"
            aria-selected={tab === t}
            className={tab === t ? 'selected' : undefined}
            onClick={() => setTab(t)}
          >
            {t}
          </button>
        ))}
      </div>
      {tab === 'Logs' ? <LogsTab /> : <AuditTab />}
    </>
  );
}
