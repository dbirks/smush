import { useCallback } from 'react';
import { api, isNotImplementedError, unwrapItems } from '../api/client';
import type {
  AppRecord,
  AuditEvent,
  Deployment,
  Device,
  Enrollment,
  Job,
  Page,
  ServerInfo,
} from '../api/types';
import {
  Badge,
  Card,
  Content,
  Header,
  NotAvailableState,
  Table,
  formatRelative,
} from '../components';
import { useLoad } from '../hooks/useLoad';

interface OverviewSummary {
  apps: AppRecord[];
  appsUnavailable: boolean;
  failedDeployments: number | null;
  queuedJobs: number | null;
}

function formatUptime(info: ServerInfo): string | null {
  if (info.uptime) return info.uptime;
  if (typeof info.uptimeSeconds !== 'number' || !Number.isFinite(info.uptimeSeconds)) {
    return null;
  }
  const total = Math.max(0, Math.floor(info.uptimeSeconds));
  const days = Math.floor(total / 86400);
  const hours = Math.floor((total % 86400) / 3600);
  const mins = Math.floor((total % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h ${mins}m`;
  if (hours > 0) return `${hours}h ${mins}m`;
  return `${mins}m`;
}

function countLatestFailedDeployments(deployments: Deployment[]): number {
  const latestByDevice = new Map<string, Deployment>();
  for (const d of deployments) {
    const prev = latestByDevice.get(d.deviceId);
    if (!prev || d.sequence > prev.sequence) {
      latestByDevice.set(d.deviceId, d);
    }
  }
  let failed = 0;
  for (const d of latestByDevice.values()) {
    const status = d.status.toLowerCase();
    if (status === 'failed' || status === 'blocked') {
      failed += 1;
    }
  }
  return failed;
}

export function Overview() {
  const loadInfo = useCallback(() => api.get<ServerInfo>('/info'), []);
  const loadDevices = useCallback(
    () => api.get<Page<Device> | Device[]>('/devices').then(unwrapItems),
    [],
  );
  const loadEnrollments = useCallback(
    () => api.get<Page<Enrollment> | Enrollment[]>('/admin/enrollments?state=pending').then(unwrapItems),
    [],
  );
  const loadAudit = useCallback(
    () => api.get<Page<AuditEvent> | AuditEvent[]>('/admin/audit?limit=10').then(unwrapItems),
    [],
  );

  const loadSummary = useCallback(async (): Promise<OverviewSummary> => {
    let apps: AppRecord[] = [];
    try {
      const res = await api.get<Page<AppRecord> | AppRecord[]>('/apps');
      apps = unwrapItems(res);
    } catch (e) {
      if (isNotImplementedError(e)) {
        return { apps: [], appsUnavailable: true, failedDeployments: null, queuedJobs: null };
      }
      throw e;
    }

    if (apps.length === 0) {
      return { apps: [], appsUnavailable: false, failedDeployments: 0, queuedJobs: 0 };
    }

    const deployResults = await Promise.allSettled(
      apps.map((app) =>
        api
          .get<Page<Deployment> | Deployment[]>(`/apps/${encodeURIComponent(app.id)}/deployments`)
          .then(unwrapItems),
      ),
    );
    const jobResults = await Promise.allSettled(
      apps.map((app) =>
        api
          .get<Page<Job> | Job[]>(`/apps/${encodeURIComponent(app.id)}/jobs?state=queued`)
          .then(unwrapItems),
      ),
    );

    let failedDeployments: number | null = 0;
    let sawDeploySuccess = false;
    for (const r of deployResults) {
      if (r.status === 'fulfilled') {
        sawDeploySuccess = true;
        failedDeployments = (failedDeployments ?? 0) + countLatestFailedDeployments(r.value);
      }
    }
    if (!sawDeploySuccess) failedDeployments = null;

    let queuedJobs: number | null = 0;
    let sawJobSuccess = false;
    for (const r of jobResults) {
      if (r.status === 'fulfilled') {
        sawJobSuccess = true;
        queuedJobs = (queuedJobs ?? 0) + r.value.length;
      }
    }
    if (!sawJobSuccess) queuedJobs = null;

    return { apps, appsUnavailable: false, failedDeployments, queuedJobs };
  }, []);

  const info = useLoad(loadInfo);
  const devices = useLoad(loadDevices);
  const enrollments = useLoad(loadEnrollments);
  const summary = useLoad(loadSummary);
  const audit = useLoad(loadAudit);

  const uptime = info.data ? formatUptime(info.data) : null;

  return (
    <>
      <Header title="Overview" subtitle="Your server at a glance" />

      <div className="cards">
        <Card>
          <h2>Server</h2>
          <Content data={info.data} error={info.error} feature="Server info">
            {info.data && (
              <dl>
                <dt>Server ID</dt>
                <dd className="mono">{info.data.serverId}</dd>
                <dt>Version</dt>
                <dd>{info.data.version}</dd>
                <dt>Protocol</dt>
                <dd>{info.data.protocolVersion}</dd>
                {uptime && (
                  <>
                    <dt>Uptime</dt>
                    <dd>{uptime}</dd>
                  </>
                )}
              </dl>
            )}
          </Content>
        </Card>

        <Card>
          <h2>Apps</h2>
          <Content data={summary.data} error={summary.error} feature="Apps">
            {summary.data?.appsUnavailable ? (
              <p className="muted">Not available yet on this server.</p>
            ) : (
              <>
                <p className="count">{summary.data?.apps.length ?? 0}</p>
                <a href="#/apps">View apps →</a>
              </>
            )}
          </Content>
        </Card>

        <Card>
          <h2>Devices</h2>
          <Content data={devices.data} error={devices.error} feature="Devices">
            <p className="count">{devices.data?.length ?? 0}</p>
            <a href="#/devices">View devices →</a>
          </Content>
        </Card>

        <Card>
          <h2>Pending pairings</h2>
          <Content data={enrollments.data} error={enrollments.error} feature="Pairings">
            <p className="count">{enrollments.data?.length ?? 0}</p>
            <a href="#/devices">Review pairings →</a>
          </Content>
        </Card>

        <Card>
          <h2>Failed deployments</h2>
          <Content data={summary.data} error={summary.error} feature="Deployments">
            <p className="count">{summary.data?.failedDeployments ?? '—'}</p>
            <a href="#/apps">Inspect apps →</a>
          </Content>
        </Card>

        <Card>
          <h2>Queued jobs</h2>
          <Content data={summary.data} error={summary.error} feature="Jobs">
            <p className="count">{summary.data?.queuedJobs ?? '—'}</p>
            <a href="#/jobs">View jobs →</a>
          </Content>
        </Card>
      </div>

      <section className="section">
        <div className="section-header">
          <h2>Recent activity</h2>
          <a href="#/logs">View all logs &amp; audit →</a>
        </div>
        {audit.error && isNotImplementedError(audit.error) ? (
          <NotAvailableState feature="Audit log" />
        ) : (
          <Content data={audit.data} error={audit.error} feature="Audit log">
            {audit.data && audit.data.length > 0 ? (
              <Table caption="Recent activity">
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
                  {audit.data.slice(0, 10).map((ev) => (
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
                      <td>{formatRelative(ev.at)}</td>
                    </tr>
                  ))}
                </tbody>
              </Table>
            ) : (
              <p className="muted">No recent activity.</p>
            )}
          </Content>
        )}
      </section>
    </>
  );
}
