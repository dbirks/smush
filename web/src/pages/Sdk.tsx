import { useCallback, useMemo, useState } from 'react';
import targetGapsRaw from '../../../protocol/target-gaps.json?raw';
import { api, unwrapItems } from '../api/client';
import type { CapabilityCatalogItem, Page } from '../api/types';
import { Content, Header, Table } from '../components';
import { useLoad } from '../hooks/useLoad';

function splitCapabilityId(id: string): { namespace: string; method: string } {
  const dot = id.indexOf('.');
  if (dot === -1) return { namespace: id, method: id };
  return { namespace: id.slice(0, dot), method: id.slice(dot + 1) };
}

// Accepted gaps (protocol/target-gaps.json) are per method + target: the registry claims the target,
// the platform has deliberately deferred the method. The catalog is served by the API, so the small
// gaps file is bundled into the web build statically instead of adding a server endpoint.
export type GapTarget = 'watchos' | 'ios' | 'android' | 'preview';
type TargetGaps = { [method: string]: { [target in GapTarget]?: string } };
const targetGaps = JSON.parse(targetGapsRaw) as TargetGaps;

const MATRIX: readonly { key: GapTarget; label: string; aliases: readonly string[] }[] = [
  { key: 'watchos', label: 'Watch', aliases: ['watchos', 'watch'] },
  { key: 'ios', label: 'iOS', aliases: ['ios'] },
  { key: 'android', label: 'Android', aliases: ['android'] },
];

export function gapReason(capId: string, target: GapTarget): string | undefined {
  return targetGaps[capId]?.[target];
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
          <>
            <Table caption="SDK capability matrix">
              <thead>
                <tr>
                  <th>Namespace</th>
                  <th>Method</th>
                  <th>Version</th>
                  {MATRIX.map((column) => (
                    <th key={column.key}>{column.label}</th>
                  ))}
                  <th>Requires grant</th>
                </tr>
              </thead>
              <tbody>
                {filtered.map((cap) => {
                  const { namespace, method } = splitCapabilityId(cap.id);
                  return (
                    <tr key={cap.id} title={cap.description}>
                      <td className="mono">{namespace}</td>
                      <td className="mono">{method}</td>
                      <td>v{cap.version}</td>
                      {MATRIX.map((column) => {
                        const claimed = column.aliases.some((alias) => cap.targets.includes(alias));
                        const gap = claimed ? gapReason(cap.id, column.key) : undefined;
                        if (gap) {
                          return (
                            <td key={column.key} className="gap">
                              <span className="gap-mark" title={gap}>
                                —
                                <span className="sr-only">{` gap: not yet implemented on ${column.key}: ${gap}`}</span>
                              </span>
                            </td>
                          );
                        }
                        return <td key={column.key}>{claimed ? '✓' : '—'}</td>;
                      })}
                      <td className="mono">{cap.grant ?? '—'}</td>
                    </tr>
                  );
                })}
              </tbody>
            </Table>
            <p className="muted gap-legend">
              A tick means the target is claimed; a dashed cell with a tooltip is an accepted gap
              recorded in<code> protocol/target-gaps.json</code>.
            </p>
          </>
        ) : (
          <p className="muted">No capabilities match your search.</p>
        )}
      </Content>
    </>
  );
}
