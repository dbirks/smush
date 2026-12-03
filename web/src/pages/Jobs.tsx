import { useCallback, useMemo, useState } from 'react';
import { api, isNotImplementedError, unwrapItems } from '../api/client';
import type { AppRecord, Job, Page } from '../api/types';
import {
  Badge,
  Button,
  ConfirmDialog,
  Content,
  ErrorBanner,
  Header,
  NotAvailableState,
  Table,
  formatRelative,
} from '../components';
import { useLoad } from '../hooks/useLoad';

interface JobsData {
  apps: AppRecord[];
  jobs: Job[];
  unavailable: boolean;
}

const JOB_STATES = ['', 'queued', 'running', 'succeeded', 'failed', 'cancelled'] as const;

export function Jobs() {
  const [appFilter, setAppFilter] = useState('');
  const [statusFilter, setStatusFilter] = useState('');
  const [cancelTarget, setCancelTarget] = useState<Job | null>(null);
  const [actionError, setActionError] = useState<unknown>();
  const [busy, setBusy] = useState(false);

  const loadJobs = useCallback(async (): Promise<JobsData> => {
    let apps: AppRecord[];
    try {
      apps = unwrapItems(await api.get<Page<AppRecord> | AppRecord[]>('/apps'));
    } catch (e) {
      if (isNotImplementedError(e)) {
        return { apps: [], jobs: [], unavailable: true };
      }
      throw e;
    }

    const targetApps = appFilter ? apps.filter((a) => a.id === appFilter) : apps;
    if (targetApps.length === 0) {
      return { apps, jobs: [], unavailable: false };
    }

    const query = statusFilter ? `?state=${encodeURIComponent(statusFilter)}` : '';
    const results = await Promise.allSettled(
      targetApps.map((app) =>
        api
          .get<Page<Job> | Job[]>(`/apps/${encodeURIComponent(app.id)}/jobs${query}`)
          .then(unwrapItems),
      ),
    );

    const jobs: Job[] = [];
    let anySuccess = false;
    let allNotImpl = true;
    let firstRealErr: unknown;

    for (const res of results) {
      if (res.status === 'fulfilled') {
        anySuccess = true;
        allNotImpl = false;
        jobs.push(...res.value);
      } else if (!isNotImplementedError(res.reason)) {
        allNotImpl = false;
        if (!firstRealErr) firstRealErr = res.reason;
      }
    }

    if (!anySuccess && allNotImpl) {
      return { apps, jobs: [], unavailable: true };
    }
    if (!anySuccess && firstRealErr) {
      throw firstRealErr;
    }

    jobs.sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt));
    return { apps, jobs, unavailable: false };
  }, [appFilter, statusFilter]);

  const state = useLoad(loadJobs);

  const appNames = useMemo(() => {
    const map = new Map<string, string>();
    for (const app of state.data?.apps ?? []) {
      map.set(app.id, app.name);
    }
    return map;
  }, [state.data?.apps]);

  async function cancelJob(job: Job) {
    setBusy(true);
    setActionError(undefined);
    try {
      await api.post(
        `/jobs/${encodeURIComponent(job.id)}/cancel?app=${encodeURIComponent(job.appId)}`,
        {},
      );
      setCancelTarget(null);
      await state.reload();
    } catch (e) {
      setActionError(e);
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <Header title="Backends & jobs" subtitle="Background jobs and execution state" />
      {!!actionError && <ErrorBanner error={actionError} />}

      <div className="toolbar">
        <label>
          <span>App</span>
          <select value={appFilter} onChange={(e) => setAppFilter(e.target.value)}>
            <option value="">All apps</option>
            {(state.data?.apps ?? []).map((app) => (
              <option key={app.id} value={app.id}>
                {app.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          <span>Status</span>
          <select value={statusFilter} onChange={(e) => setStatusFilter(e.target.value)}>
            {JOB_STATES.map((st) => (
              <option key={st || 'all'} value={st}>
                {st || 'All statuses'}
              </option>
            ))}
          </select>
        </label>
        <Button onClick={() => void state.reload()}>Refresh</Button>
      </div>

      <Content data={state.data} error={state.error} feature="Jobs">
        {state.data?.unavailable ? (
          <NotAvailableState feature="Jobs" />
        ) : state.data && state.data.jobs.length > 0 ? (
          <Table caption="Jobs">
            <thead>
              <tr>
                <th>App</th>
                <th>Kind</th>
                <th>Status</th>
                <th>Attempts</th>
                <th>Created</th>
                <th>Updated</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {state.data.jobs.map((job) => {
                const canCancel = job.state === 'queued' || job.state === 'running';
                return (
                  <tr key={job.id}>
                    <td>{appNames.get(job.appId) ?? job.appId}</td>
                    <td className="mono">{job.type}</td>
                    <td>
                      <Badge status={job.state} />
                    </td>
                    <td>
                      {job.attempt} / {job.maxAttempts}
                    </td>
                    <td>{formatRelative(job.createdAt)}</td>
                    <td>{formatRelative(job.updatedAt)}</td>
                    <td>
                      {canCancel ? (
                        <Button
                          variant="danger"
                          disabled={busy}
                          onClick={() => setCancelTarget(job)}
                        >
                          Cancel
                        </Button>
                      ) : (
                        <span className="muted">—</span>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </Table>
        ) : (
          <p className="muted">No jobs match the current filters.</p>
        )}
      </Content>

      {cancelTarget && (
        <ConfirmDialog
          title={`Cancel job ${cancelTarget.type}?`}
          detail={`Job ${cancelTarget.id} is currently ${cancelTarget.state}.`}
          confirmLabel="Cancel job"
          busy={busy}
          onClose={() => setCancelTarget(null)}
          onConfirm={() => void cancelJob(cancelTarget)}
        />
      )}
    </>
  );
}
