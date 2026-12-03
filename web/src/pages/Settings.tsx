import { useCallback } from 'react';
import { api } from '../api/client';
import type { DoctorCheck, ServerInfo } from '../api/types';
import { Card, Content, Header } from '../components';
import { useLoad } from '../hooks/useLoad';

const CHECK_ICONS: Record<string, string> = {
  ok: '✓',
  warn: '!',
  fail: '✕',
  skip: '–',
};

export function Settings() {
  const loadDoctor = useCallback(() => api.get<{ checks: DoctorCheck[] }>('/doctor'), []);
  const loadInfo = useCallback(() => api.get<ServerInfo>('/info'), []);

  const doctor = useLoad(loadDoctor);
  const info = useLoad(loadInfo);

  const checks = doctor.data?.checks ?? [];
  const listenCheck = checks.find((c) => c.id === 'listen');
  const dataCheck = checks.find((c) => c.id === 'data');

  const listenAddress = info.data?.listen ?? listenCheck?.detail ?? null;
  const previewListen = info.data?.previewListen ?? info.data?.previewOrigin ?? null;
  const dataDir = info.data?.dataDir ?? dataCheck?.detail ?? null;

  return (
    <>
      <Header title="Settings" subtitle="Server configuration and health diagnostics" />

      <section className="section">
        <h2>Server</h2>
        <Content data={info.data} error={info.error} feature="Server info">
          {info.data && (
            <Card>
              <dl>
                <dt>Server ID</dt>
                <dd className="mono">{info.data.serverId}</dd>
                <dt>Version</dt>
                <dd>{info.data.version}</dd>
                <dt>Protocol version</dt>
                <dd>{info.data.protocolVersion}</dd>
                <dt>TLS</dt>
                <dd>{info.data.tls ? 'Enabled' : 'Disabled'}</dd>
                {listenAddress && (
                  <>
                    <dt>Listen address</dt>
                    <dd className="mono">{listenAddress}</dd>
                  </>
                )}
                {previewListen && (
                  <>
                    <dt>Preview origin</dt>
                    <dd className="mono">{previewListen}</dd>
                  </>
                )}
                {dataDir && (
                  <>
                    <dt>Data directory</dt>
                    <dd className="mono">{dataDir}</dd>
                  </>
                )}
              </dl>
            </Card>
          )}
        </Content>
      </section>

      <section className="section">
        <h2>Doctor checks</h2>
        <Content data={doctor.data} error={doctor.error} feature="Doctor checks">
          {checks.length > 0 ? (
            <div className="checks">
              {checks.map((c, i) => (
                <Card key={`${c.id ?? c.title ?? c.name ?? 'check'}-${i}`}>
                  <div className="check">
                    <span className={`check-icon ${c.status}`} aria-label={c.status}>
                      {CHECK_ICONS[c.status] ?? '–'}
                    </span>
                    <div>
                      <strong>{c.title ?? c.name ?? c.id ?? 'Check'}</strong>
                      {c.detail && <p>{c.detail}</p>}
                      {c.remedy && <p>Remedy: {c.remedy}</p>}
                    </div>
                  </div>
                </Card>
              ))}
            </div>
          ) : (
            <p className="muted">No checks available.</p>
          )}
        </Content>
      </section>
    </>
  );
}
