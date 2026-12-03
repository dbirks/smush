import { useCallback, useMemo, useState } from 'react';
import { api, unwrapItems } from '../api/client';
import type { CapabilityCatalogItem, Page } from '../api/types';
import { Content, Header, Table } from '../components';
import { useLoad } from '../hooks/useLoad';

function splitCapabilityId(id: string): { namespace: string; method: string } {
  const dot = id.indexOf('.');
  if (dot === -1) return { namespace: id, method: id };
  return { namespace: id.slice(0, dot), method: id.slice(dot + 1) };
}

export function Sdk() {
  const [query, setQuery] = useState('');

  const loadCatalog = useCallback(
    () =>
      api
        .get<CapabilityCatalogItem[] | Page<CapabilityCatalogItem>>('/sdk/capabilities')
        .then(unwrapItems),
    [],
  );
  const catalog = useLoad(loadCatalog);

  const filtered = useMemo(() => {
    const items = catalog.data ?? [];
    const term = query.trim().toLowerCase();
    if (!term) return items;
    return items.filter((item) => {
      return (
        item.id.toLowerCase().includes(term) ||
        (item.grant ?? '').toLowerCase().includes(term) ||
        item.description.toLowerCase().includes(term)
      );
    });
  }, [catalog.data, query]);

  return (
    <>
      <Header
        title="SDK"
        subtitle="Capability catalog, platform support matrix, and required permission grants"
      />

      <div className="toolbar">
        <label>
          <span>Search capabilities</span>
          <input
            type="search"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Filter by namespace, method, or grant…"
          />
        </label>
      </div>

      <Content data={catalog.data} error={catalog.error} feature="SDK catalog">
        {filtered.length > 0 ? (
          <Table caption="SDK capability matrix">
            <thead>
              <tr>
                <th>Namespace</th>
                <th>Method</th>
                <th>Version</th>
                <th>Watch</th>
                <th>iOS</th>
                <th>Android</th>
                <th>Requires grant</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((cap) => {
                const { namespace, method } = splitCapabilityId(cap.id);
                const hasWatch =
                  cap.targets.includes('watchos') || cap.targets.includes('watch');
                const hasIos = cap.targets.includes('ios');
                const hasAndroid = cap.targets.includes('android');
                return (
                  <tr key={cap.id} title={cap.description}>
                    <td className="mono">{namespace}</td>
                    <td className="mono">{method}</td>
                    <td>v{cap.version}</td>
                    <td>{hasWatch ? '✓' : '—'}</td>
                    <td>{hasIos ? '✓' : '—'}</td>
                    <td>{hasAndroid ? '✓' : '—'}</td>
                    <td className="mono">{cap.grant ?? '—'}</td>
                  </tr>
                );
              })}
            </tbody>
          </Table>
        ) : (
          <p className="muted">No capabilities match your search.</p>
        )}
      </Content>
    </>
  );
}
