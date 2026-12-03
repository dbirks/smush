import { useCallback, useEffect, useMemo, useState, type FormEvent } from 'react';
import { api, isNotImplementedError, unwrapItems } from '../api/client';
import type {
  AppRecord,
  CapabilityCatalogItem,
  Device,
  Grant,
  Page,
} from '../api/types';
import {
  Badge,
  Button,
  Card,
  ConfirmDialog,
  Content,
  ErrorBanner,
  Header,
  NotAvailableState,
  Table,
  formatDateTime,
} from '../components';
import { useLoad } from '../hooks/useLoad';

interface PermissionsData {
  apps: AppRecord[];
  devices: Device[];
  catalog: CapabilityCatalogItem[];
  grants: Grant[];
  unavailable: boolean;
}

function grantStatus(g: Grant): string {
  if (g.revokedAt) return 'revoked';
  if (g.expiresAt && Date.parse(g.expiresAt) <= Date.now()) return 'expired';
  return 'active';
}

export function Permissions() {
  const [appId, setAppId] = useState('');
  const [deviceId, setDeviceId] = useState('');
  const [capability, setCapability] = useState('');
  const [decision, setDecision] = useState<'allow' | 'deny'>('allow');
  const [expiresAt, setExpiresAt] = useState('');
  const [confirmSensitive, setConfirmSensitive] = useState(false);

  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<unknown>();
  const [revokeTarget, setRevokeTarget] = useState<Grant | null>(null);

  const loadData = useCallback(async (): Promise<PermissionsData> => {
    const [appsRes, devicesRes, catalogRes] = await Promise.allSettled([
      api.get<Page<AppRecord> | AppRecord[]>('/apps').then(unwrapItems),
      api.get<Page<Device> | Device[]>('/devices').then(unwrapItems),
      api.get<CapabilityCatalogItem[] | Page<CapabilityCatalogItem>>('/sdk/capabilities').then(
        unwrapItems,
      ),
    ]);

    if (appsRes.status === 'rejected' && isNotImplementedError(appsRes.reason)) {
      return {
        apps: [],
        devices: devicesRes.status === 'fulfilled' ? devicesRes.value : [],
        catalog: catalogRes.status === 'fulfilled' ? catalogRes.value : [],
        grants: [],
        unavailable: true,
      };
    }

    const apps = appsRes.status === 'fulfilled' ? appsRes.value : [];
    const devices = devicesRes.status === 'fulfilled' ? devicesRes.value : [];
    const catalog = catalogRes.status === 'fulfilled' ? catalogRes.value : [];

    if (apps.length === 0) {
      return { apps, devices, catalog, grants: [], unavailable: false };
    }

    const permResults = await Promise.allSettled(
      apps.map((app) =>
        api.get<{ grants?: Grant[] }>(`/apps/${encodeURIComponent(app.id)}/permissions`),
      ),
    );

    const grants: Grant[] = [];
    let anySuccess = false;
    let allNotImpl = true;

    for (const r of permResults) {
      if (r.status === 'fulfilled') {
        anySuccess = true;
        allNotImpl = false;
        grants.push(...(r.value.grants ?? []));
      } else if (!isNotImplementedError(r.reason)) {
        allNotImpl = false;
      }
    }

    if (!anySuccess && allNotImpl) {
      return { apps, devices, catalog, grants: [], unavailable: true };
    }

    return { apps, devices, catalog, grants, unavailable: false };
  }, []);

  const state = useLoad(loadData);

  const grantableOptions = useMemo(() => {
    const catalog = state.data?.catalog ?? [];
    const withGrants = catalog.filter((c) => c.grant !== null);
    return withGrants.length > 0 ? withGrants : catalog;
  }, [state.data?.catalog]);

  useEffect(() => {
    if (!appId && state.data?.apps.length) {
      setAppId(state.data.apps[0].id);
    }
  }, [state.data?.apps, appId]);

  useEffect(() => {
    if (!capability && grantableOptions.length > 0) {
      const first = grantableOptions[0];
      setCapability(first.grant ?? first.id);
    }
  }, [grantableOptions, capability]);

  const selectedCatalog = grantableOptions.find(
    (c) => (c.grant ?? c.id) === capability || c.id === capability,
  );
  const needsSensitiveConfirm = Boolean(selectedCatalog?.sensitive && decision === 'allow');

  const appNames = new Map((state.data?.apps ?? []).map((a) => [a.id, a.name]));
  const deviceNames = new Map((state.data?.devices ?? []).map((d) => [d.id, d.label]));

  async function submitGrant(e: FormEvent) {
    e.preventDefault();
    if (!appId || !capability) return;
    setBusy(true);
    setActionError(undefined);
    try {
      await api.post('/admin/grants', {
        appId,
        deviceId: deviceId || null,
        capability,
        decision,
        expiresAt: expiresAt ? new Date(expiresAt).toISOString() : null,
        confirm: needsSensitiveConfirm ? confirmSensitive : true,
      });
      setExpiresAt('');
      setConfirmSensitive(false);
      await state.reload();
    } catch (err) {
      setActionError(err);
    } finally {
      setBusy(false);
    }
  }

  async function revokeGrant(grant: Grant) {
    setBusy(true);
    setActionError(undefined);
    try {
      await api.post(`/admin/grants/${encodeURIComponent(grant.id)}/revoke`, {});
      setRevokeTarget(null);
      await state.reload();
    } catch (err) {
      setActionError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <Header title="Permissions" subtitle="Manage app capability grants per device or globally" />
      {!!actionError && <ErrorBanner error={actionError} />}

      <Card className="section">
        <h2>Create grant</h2>
        <form onSubmit={(e) => void submitGrant(e)}>
          <div className="form-grid">
            <label>
              <span>App</span>
              <select required value={appId} onChange={(e) => setAppId(e.target.value)}>
                {(state.data?.apps ?? []).length === 0 ? (
                  <option value="">No apps available</option>
                ) : (
                  (state.data?.apps ?? []).map((app) => (
                    <option key={app.id} value={app.id}>
                      {app.name}
                    </option>
                  ))
                )}
              </select>
            </label>
            <label>
              <span>Device</span>
              <select value={deviceId} onChange={(e) => setDeviceId(e.target.value)}>
                <option value="">all devices</option>
                {(state.data?.devices ?? []).map((d) => (
                  <option key={d.id} value={d.id}>
                    {d.label} ({d.platform})
                  </option>
                ))}
              </select>
            </label>
            <label>
              <span>Capability</span>
              <select
                required
                value={capability}
                onChange={(e) => setCapability(e.target.value)}
              >
                {grantableOptions.length === 0 ? (
                  <option value="">No capabilities loaded</option>
                ) : (
                  grantableOptions.map((c) => {
                    const value = c.grant ?? c.id;
                    return (
                      <option key={c.id} value={value}>
                        {c.id}
                        {c.grant ? ` (${c.grant})` : ''}
                        {c.sensitive ? ' [sensitive]' : ''}
                      </option>
                    );
                  })
                )}
              </select>
            </label>
            <label>
              <span>Decision</span>
              <select
                value={decision}
                onChange={(e) => setDecision(e.target.value as 'allow' | 'deny')}
              >
                <option value="allow">allow</option>
                <option value="deny">deny</option>
              </select>
            </label>
            <label>
              <span>Expiry (optional)</span>
              <input
                type="datetime-local"
                value={expiresAt}
                onChange={(e) => setExpiresAt(e.target.value)}
              />
            </label>
          </div>
          {needsSensitiveConfirm && (
            <div style={{ marginTop: 12 }}>
              <label className="inline-check">
                <input
                  type="checkbox"
                  checked={confirmSensitive}
                  onChange={(e) => setConfirmSensitive(e.target.checked)}
                />
                <span>Confirm granting sensitive capability ({capability})</span>
              </label>
            </div>
          )}
          <div className="form-actions">
            <Button
              type="submit"
              variant="primary"
              disabled={
                busy || !appId || !capability || (needsSensitiveConfirm && !confirmSensitive)
              }
            >
              {busy ? 'Saving…' : 'Create grant'}
            </Button>
          </div>
        </form>
      </Card>

      <section className="section">
        <h2>Grants</h2>
        <Content data={state.data} error={state.error} feature="Permissions">
          {state.data?.unavailable ? (
            <NotAvailableState feature="Permissions" />
          ) : state.data && state.data.grants.length > 0 ? (
            <Table caption="Capability grants">
              <thead>
                <tr>
                  <th>App</th>
                  <th>Device</th>
                  <th>Capability</th>
                  <th>Decision</th>
                  <th>Expiry</th>
                  <th>Status</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {state.data.grants.map((g) => {
                  const status = grantStatus(g);
                  return (
                    <tr key={g.id}>
                      <td>{appNames.get(g.appId) ?? g.appId}</td>
                      <td>{g.deviceId ? (deviceNames.get(g.deviceId) ?? g.deviceId) : 'all devices'}</td>
                      <td className="mono">{g.capability}</td>
                      <td>
                        <Badge status={g.decision === 'allow' ? 'ok' : 'denied'} />
                      </td>
                      <td>{g.expiresAt ? formatDateTime(g.expiresAt) : 'Never'}</td>
                      <td>
                        <Badge status={status} />
                      </td>
                      <td>
                        {!g.revokedAt ? (
                          <Button
                            variant="danger"
                            disabled={busy}
                            onClick={() => setRevokeTarget(g)}
                          >
                            Revoke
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
            <p className="muted">No capability grants recorded yet.</p>
          )}
        </Content>
      </section>

      {revokeTarget && (
        <ConfirmDialog
          title={`Revoke grant for ${revokeTarget.capability}?`}
          detail={`App: ${appNames.get(revokeTarget.appId) ?? revokeTarget.appId}`}
          confirmLabel="Revoke"
          busy={busy}
          onClose={() => setRevokeTarget(null)}
          onConfirm={() => void revokeGrant(revokeTarget)}
        />
      )}
    </>
  );
}
