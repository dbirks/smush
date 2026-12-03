import { useCallback } from 'react';
import { api, unwrapItems } from '../api/client';
import type { AppRecord, Page } from '../api/types';
import { Badge, Content, Header, Table } from '../components';
import { useLoad } from '../hooks/useLoad';

export function Apps() {
  const loadApps = useCallback(
    () => api.get<Page<AppRecord> | AppRecord[]>('/apps').then(unwrapItems),
    [],
  );
  const list = useLoad(loadApps);

  return (
    <>
      <Header title="Apps" subtitle="Apps on your server" />
      <Content data={list.data} error={list.error} feature="Apps">
        {list.data && list.data.length > 0 ? (
          <Table caption="Apps">
            <thead>
              <tr>
                <th>Name</th>
                <th>App ID</th>
                <th>Latest generation</th>
                <th>Status</th>
                <th>Updated</th>
              </tr>
            </thead>
            <tbody>
              {list.data.map((app) => (
                <tr key={app.id}>
                  <td>
                    <a href={`#/apps/${encodeURIComponent(app.id)}`}>{app.name}</a>
                  </td>
                  <td className="mono">{app.appId ?? app.id}</td>
                  <td>{app.latestGeneration ?? '—'}</td>
                  <td>
                    <Badge status={app.status ?? 'unknown'} />
                  </td>
                  <td>{app.updatedAt ? new Date(app.updatedAt).toLocaleDateString() : '—'}</td>
                </tr>
              ))}
            </tbody>
          </Table>
        ) : (
          <p className="muted">No apps yet.</p>
        )}
      </Content>
    </>
  );
}
