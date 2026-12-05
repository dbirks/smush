import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { api, isNotImplementedError, unwrapItems } from '../api/client';
import type {
  AppConfigResponse,
  AppConfigSchema,
  AppLog,
  AppRecord,
  Deployment,
  Device,
  Generation,
  Page,
  PreviewSession,
  SecretMeta,
} from '../api/types';
import {
  Badge,
  Button,
  Card,
  Content,
  Dialog,
  EmptyState,
  ErrorBanner,
  Header,
  NotAvailableState,
  Spinner,
  Table,
  formatDateTime,
  formatRelative,
} from '../components';
import { useLoad } from '../hooks/useLoad';
import {
  MigrationApprovalPanel,
  migrationApprovalRequest,
  type MigrationApprovalRequest,
} from '../components/MigrationApproval';

const TABS = ['Overview', 'Generations', 'Config', 'Source', 'Preview', 'Runtime errors'] as const;
type Tab = (typeof TABS)[number];

function shortHash(value?: string): string {
  if (!value) return '—';
  const stripped = value.startsWith('sha256:') ? value.slice(7) : value;
  return stripped.slice(0, 12);
}

function latestByDevice(deployments: Deployment[]): Deployment[] {
  const map = new Map<string, Deployment>();
  for (const d of deployments) {
    const prev = map.get(d.deviceId);
    if (!prev || d.sequence > prev.sequence) {
      map.set(d.deviceId, d);
    }
  }
  return Array.from(map.values());
}

function setNestedValue(
  root: Record<string, unknown>,
  path: string[],
  value: unknown,
): Record<string, unknown> {
  if (path.length === 0) return root;
  const [head, ...tail] = path;
  if (tail.length === 0) {
    return { ...root, [head]: value };
  }
  const current =
    root[head] && typeof root[head] === 'object' && !Array.isArray(root[head])
      ? (root[head] as Record<string, unknown>)
      : {};
  return { ...root, [head]: setNestedValue(current, tail, value) };
}

function mergeConfigAliases(
  values: Record<string, unknown>,
  aliases?: Record<string, string>,
): Record<string, unknown> {
  if (!aliases) return values;
  let merged = { ...values };
  for (const [dotPath, alias] of Object.entries(aliases)) {
    merged = setNestedValue(merged, dotPath.split('.'), alias);
  }
  return merged;
}

function ConfigField({
  name,
  schema,
  value,
  required,
  secrets,
  onChange,
}: {
  name: string;
  schema: AppConfigSchema;
  value: unknown;
  required: boolean;
  secrets: SecretMeta[];
  onChange: (next: unknown) => void;
}) {
  if (schema.type === 'object') {
    const props = schema.properties ?? {};
    const objVal =
      value && typeof value === 'object' && !Array.isArray(value)
        ? (value as Record<string, unknown>)
        : {};
    const reqSet = new Set(schema.required ?? []);
    return (
      <fieldset className="fieldset">
        <legend>{name}</legend>
        {Object.entries(props).map(([childKey, childSchema]) => (
          <ConfigField
            key={childKey}
            name={childKey}
            schema={childSchema}
            value={objVal[childKey]}
            required={reqSet.has(childKey)}
            secrets={secrets}
            onChange={(nextChild) => onChange({ ...objVal, [childKey]: nextChild })}
          />
        ))}
      </fieldset>
    );
  }

  if (schema['x-smush-secret']) {
    const strVal = typeof value === 'string' ? value : '';
    return (
      <label>
        <span>
          {name} <span className="muted">(secret alias)</span>
        </span>
        <select
          required={required}
          value={strVal}
          onChange={(e) => onChange(e.target.value)}
        >
          <option value="">Select secret alias…</option>
          {secrets.map((s) => (
            <option key={s.name} value={s.name}>
              {s.name}
            </option>
          ))}
          {strVal && !secrets.some((s) => s.name === strVal) && (
            <option value={strVal}>{strVal}</option>
          )}
        </select>
      </label>
    );
  }

  if (schema.enum && schema.enum.length > 0) {
    const strVal = value !== undefined ? String(value) : '';
    return (
      <label>
        <span>{name}</span>
        <select
          required={required}
          value={strVal}
          onChange={(e) => {
            const raw = e.target.value;
            const match = schema.enum?.find((opt) => String(opt) === raw);
            onChange(match ?? raw);
          }}
        >
          <option value="">Select…</option>
          {schema.enum.map((opt) => (
            <option key={String(opt)} value={String(opt)}>
              {String(opt)}
            </option>
          ))}
        </select>
      </label>
    );
  }

  if (schema.type === 'boolean') {
    return (
      <label className="inline-check">
        <input
          type="checkbox"
          checked={Boolean(value)}
          onChange={(e) => onChange(e.target.checked)}
        />
        <span>{name}</span>
      </label>
    );
  }

  if (schema.type === 'number' || schema.type === 'integer') {
    return (
      <label>
        <span>{name}</span>
        <input
          type="number"
          required={required}
          min={schema.minimum}
          max={schema.maximum}
          step={schema.type === 'integer' ? 1 : 'any'}
          value={typeof value === 'number' ? value : ''}
          onChange={(e) => onChange(e.target.value === '' ? undefined : Number(e.target.value))}
        />
      </label>
    );
  }

  return (
    <label>
      <span>{name}</span>
      <input
        type="text"
        required={required}
        minLength={schema.minLength}
        maxLength={schema.maxLength}
        value={typeof value === 'string' ? value : ''}
        onChange={(e) => onChange(e.target.value)}
      />
    </label>
  );
}

function OverviewTab({
  deployments,
  devices,
}: {
  deployments: ReturnType<typeof useLoad<Deployment[]>>;
  devices: ReturnType<typeof useLoad<Device[]>>;
}) {
  const deviceMap = new Map((devices.data ?? []).map((d) => [d.id, d]));

  return (
    <section className="section">
      <h2>Desired vs actual per device</h2>
      <Content data={deployments.data} error={deployments.error} feature="Deployments">
        {deployments.data && deployments.data.length > 0 ? (
          <Table caption="Desired vs actual deployments per device">
            <thead>
              <tr>
                <th>Device</th>
                <th>Desired gen</th>
                <th>Observed gen</th>
                <th>Status</th>
                <th>Updated</th>
              </tr>
            </thead>
            <tbody>
              {latestByDevice(deployments.data).map((d) => {
                const statusLower = d.status.toLowerCase();
                const isDanger = statusLower === 'failed' || statusLower === 'blocked';
                const dev = deviceMap.get(d.deviceId);
                return (
                  <tr key={d.id} className={isDanger ? 'row-danger' : undefined}>
                    <td>
                      {dev ? (
                        <>
                          {dev.label} <span className="muted">({dev.platform})</span>
                        </>
                      ) : (
                        <span className="mono">{d.deviceId}</span>
                      )}
                    </td>
                    <td>{d.desiredGeneration}</td>
                    <td>{d.observedGeneration ?? '—'}</td>
                    <td>
                      <Badge status={d.status} />
                    </td>
                    <td>{formatRelative(d.updatedAt)}</td>
                  </tr>
                );
              })}
            </tbody>
          </Table>
        ) : (
          <p className="muted">No deployments for this app yet.</p>
        )}
      </Content>
    </section>
  );
}

function GenerationsTab({
  app,
  generations,
  devices,
  deployments,
  onReload,
}: {
  app: AppRecord;
  generations: ReturnType<typeof useLoad<Generation[]>>;
  devices: ReturnType<typeof useLoad<Device[]>>;
  deployments: ReturnType<typeof useLoad<Deployment[]>>;
  onReload: () => Promise<void>;
}) {
  const [actionError, setActionError] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  const [deployGen, setDeployGen] = useState<Generation | null>(null);
  const [rollbackGen, setRollbackGen] = useState<Generation | null>(null);
  const [selectedDeviceId, setSelectedDeviceId] = useState('');
  // Set when a deploy/rollback was refused with "approve the migration first"
  // (G-02): the panel replaces the dialog until the operator decides.
  const [migration, setMigration] = useState<
    (MigrationApprovalRequest & { rollback: boolean; generation: number }) | null
  >(null);

  const deviceList = devices.data ?? [];
  const latestDeployMap = new Map(
    latestByDevice(deployments.data ?? []).map((d) => [d.deviceId, d]),
  );

  function openDeploy(g: Generation) {
    setActionError(undefined);
    setMigration(null);
    setSelectedDeviceId(deviceList[0]?.id ?? '');
    setDeployGen(g);
  }

  function openRollback(g: Generation) {
    setActionError(undefined);
    setMigration(null);
    const deployedDeviceId = deployments.data?.[0]?.deviceId ?? deviceList[0]?.id ?? '';
    setSelectedDeviceId(deployedDeviceId);
    setRollbackGen(g);
  }

  async function togglePin(g: Generation) {
    setBusy(true);
    setActionError(undefined);
    try {
      await api.post(
        `/apps/${encodeURIComponent(app.id)}/generations/${g.generation}/pin`,
        { pinned: !g.pinned },
      );
      await onReload();
    } catch (e) {
      setActionError(e);
    } finally {
      setBusy(false);
    }
  }

  async function submitDeploy(rollback: boolean, generation: number, approveMigration = false) {
    if (!selectedDeviceId) return;
    setBusy(true);
    setActionError(undefined);
    try {
      await api.post(`/apps/${encodeURIComponent(app.id)}/deployments`, {
        deviceId: selectedDeviceId,
        generation,
        rollback,
        ...(rollback ? { confirm: true } : {}),
        ...(approveMigration ? { approveMigration: true } : {}),
      });
      setDeployGen(null);
      setRollbackGen(null);
      setMigration(null);
      await onReload();
    } catch (e) {
      // A storage-schema downgrade needs an explicit second consent (G-02): show
      // the versions and the approve button instead of the bare conflict. An
      // already-approved request that still fails is reported as-is.
      const request = approveMigration ? null : migrationApprovalRequest(e);
      if (request) {
        setMigration({ ...request, rollback, generation });
        setDeployGen(null);
        setRollbackGen(null);
      } else {
        setActionError(e);
      }
    } finally {
      setBusy(false);
    }
  }

  const appSlug = app.slug ?? app.appId ?? app.id;
  const currentDeploy = selectedDeviceId ? latestDeployMap.get(selectedDeviceId) : undefined;
  const fromGen = currentDeploy?.observedGeneration ?? currentDeploy?.desiredGeneration;
  const targetDevice = deviceList.find((d) => d.id === selectedDeviceId);

  return (
    <section className="section">
      <h2>Generations</h2>
      {!!actionError && <ErrorBanner error={actionError} />}
      {migration && (
        <MigrationApprovalPanel
          request={migration}
          subject={`Deploy generation v${migration.generation} of ${app.name}${
            targetDevice ? ` to ${targetDevice.label}` : ''
          }.`}
          busy={busy}
          onApprove={() => void submitDeploy(migration.rollback, migration.generation, true)}
          onCancel={() => setMigration(null)}
        />
      )}
      <Content data={generations.data} error={generations.error} feature="Generations">
        {generations.data && generations.data.length > 0 ? (
          <Table caption="App generations">
            <thead>
              <tr>
                <th>Gen</th>
                <th>Created</th>
                <th>Entry hash</th>
                <th>Pinned</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {generations.data.map((g) => {
                const fullHash = g.entryObject ?? g.bundleObject ?? g.manifestHash ?? '';
                return (
                  <tr key={g.generation}>
                    <td>v{g.generation}</td>
                    <td>{formatDateTime(g.createdAt)}</td>
                    <td className="mono" title={fullHash}>
                      {shortHash(fullHash)}
                    </td>
                    <td>
                      <Button
                        disabled={busy}
                        onClick={() => void togglePin(g)}
                        aria-pressed={g.pinned}
                      >
                        {g.pinned ? 'Pinned' : 'Pin'}
                      </Button>
                    </td>
                    <td className="actions">
                      <Button
                        variant="primary"
                        disabled={busy || deviceList.length === 0}
                        onClick={() => openDeploy(g)}
                      >
                        Deploy…
                      </Button>
                      <Button
                        variant="danger"
                        disabled={busy || deviceList.length === 0}
                        onClick={() => openRollback(g)}
                      >
                        Roll back to this…
                      </Button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </Table>
        ) : (
          <p className="muted">No generations built yet.</p>
        )}
      </Content>

      {deployGen && (
        <Dialog title={`Deploy generation v${deployGen.generation}`} onClose={() => setDeployGen(null)}>
          <p>
            Deploy generation <strong>v{deployGen.generation}</strong> of{' '}
            <strong>{app.name}</strong> to a device.
          </p>
          <div className="dialog-body">
            <label>
              <span>Device</span>
              <select
                value={selectedDeviceId}
                onChange={(e) => setSelectedDeviceId(e.target.value)}
              >
                {deviceList.map((d) => (
                  <option key={d.id} value={d.id}>
                    {d.label} ({d.platform})
                  </option>
                ))}
              </select>
            </label>
          </div>
          <div className="dialog-actions">
            <Button onClick={() => setDeployGen(null)} disabled={busy}>
              Cancel
            </Button>
            <Button
              variant="primary"
              disabled={busy || !selectedDeviceId}
              onClick={() => void submitDeploy(false, deployGen.generation)}
            >
              {busy ? 'Deploying…' : 'Deploy'}
            </Button>
          </div>
        </Dialog>
      )}

      {rollbackGen && (
        <RollbackDialog
          appName={app.name}
          appSlug={appSlug}
          fromGen={fromGen}
          toGen={rollbackGen.generation}
          devices={deviceList}
          selectedDeviceId={selectedDeviceId}
          deviceLabel={targetDevice ? `${targetDevice.label} (${targetDevice.platform})` : selectedDeviceId}
          busy={busy}
          onChangeDevice={setSelectedDeviceId}
          onClose={() => setRollbackGen(null)}
          onConfirm={() => void submitDeploy(true, rollbackGen.generation)}
        />
      )}
    </section>
  );
}

function RollbackDialog({
  appName,
  appSlug,
  fromGen,
  toGen,
  devices,
  selectedDeviceId,
  deviceLabel,
  busy,
  onChangeDevice,
  onClose,
  onConfirm,
}: {
  appName: string;
  appSlug: string;
  fromGen?: number | null;
  toGen: number;
  devices: Device[];
  selectedDeviceId: string;
  deviceLabel: string;
  busy: boolean;
  onChangeDevice: (id: string) => void;
  onClose: () => void;
  onConfirm: () => void;
}) {
  const [typed, setTyped] = useState('');

  return (
    <Dialog title={`Roll back ${appName}`} onClose={onClose}>
      <p>
        Roll back device <strong>{deviceLabel}</strong> from generation{' '}
        <strong>{fromGen ?? '—'}→{toGen}</strong>.
      </p>
      <div className="dialog-body">
        <label>
          <span>Device</span>
          <select value={selectedDeviceId} onChange={(e) => onChangeDevice(e.target.value)}>
            {devices.map((d) => (
              <option key={d.id} value={d.id}>
                {d.label} ({d.platform})
              </option>
            ))}
          </select>
        </label>
        <label>
          <span>
            Type <strong>{appSlug}</strong> to confirm rollback
          </span>
          <input value={typed} onChange={(e) => setTyped(e.target.value)} autoFocus />
        </label>
      </div>
      <div className="dialog-actions">
        <Button onClick={onClose} disabled={busy}>
          Cancel
        </Button>
        <Button
          variant="danger"
          disabled={busy || !selectedDeviceId || typed !== appSlug}
          onClick={onConfirm}
        >
          {busy ? 'Rolling back…' : 'Confirm rollback'}
        </Button>
      </div>
    </Dialog>
  );
}

function ConfigTab({ appId }: { appId: string }) {
  const loadSchema = useCallback(
    () => api.get<AppConfigSchema>(`/apps/${encodeURIComponent(appId)}/config/schema`),
    [appId],
  );
  const loadConfig = useCallback(
    () => api.get<AppConfigResponse>(`/apps/${encodeURIComponent(appId)}/config`),
    [appId],
  );
  const loadSecrets = useCallback(
    () =>
      api
        .get<Page<SecretMeta> | SecretMeta[]>('/admin/secrets')
        .then(unwrapItems)
        .catch(() => [] as SecretMeta[]),
    [],
  );

  const schema = useLoad(loadSchema);
  const config = useLoad(loadConfig);
  const secrets = useLoad(loadSecrets);

  const [values, setValues] = useState<Record<string, unknown>>({});
  const [saveError, setSaveError] = useState<unknown>();
  const [savedVersion, setSavedVersion] = useState<number | null>(null);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (config.data) {
      setValues(mergeConfigAliases(config.data.values ?? {}, config.data.aliases));
    }
  }, [config.data]);

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setSaving(true);
    setSaveError(undefined);
    setSavedVersion(null);
    try {
      const res = await api.post<{ version?: number }>(
        `/apps/${encodeURIComponent(appId)}/config`,
        { values },
      );
      setSavedVersion(res.version ?? null);
      await config.reload();
    } catch (err) {
      setSaveError(err);
    } finally {
      setSaving(false);
    }
  }

  return (
    <section className="section">
      <h2>App configuration</h2>
      {!!saveError && <ErrorBanner error={saveError} />}
      {savedVersion !== null && (
        <div className="success-banner" role="status">
          Configuration saved (version {savedVersion}).
        </div>
      )}
      <Content data={schema.data} error={schema.error} feature="App config schema">
        <Content data={config.data} error={config.error} feature="App config">
          {schema.data && (
            <Card>
              <form onSubmit={(e) => void onSubmit(e)}>
                <div className="dialog-body">
                  {Object.keys(schema.data.properties ?? {}).length > 0 ? (
                    Object.entries(schema.data.properties ?? {}).map(([key, propSchema]) => (
                      <ConfigField
                        key={key}
                        name={key}
                        schema={propSchema}
                        value={values[key]}
                        required={(schema.data?.required ?? []).includes(key)}
                        secrets={secrets.data ?? []}
                        onChange={(next) => setValues((prev) => ({ ...prev, [key]: next }))}
                      />
                    ))
                  ) : (
                    <p className="muted">This app defines no configurable fields.</p>
                  )}
                </div>
                <div className="form-actions">
                  <Button type="submit" variant="primary" disabled={saving}>
                    {saving ? 'Saving…' : 'Save configuration'}
                  </Button>
                </div>
              </form>
            </Card>
          )}
        </Content>
      </Content>
    </section>
  );
}

function SourceTab({
  appId,
  generations,
}: {
  appId: string;
  generations: Generation[];
}) {
  const [selectedGen, setSelectedGen] = useState<number>(() => generations[0]?.generation ?? 1);
  const [files, setFiles] = useState<string[]>();
  const [listError, setListError] = useState<unknown>();
  const [selectedPath, setSelectedPath] = useState('');
  const [manualPath, setManualPath] = useState('');
  const [content, setContent] = useState<string>();
  const [fileError, setFileError] = useState<unknown>();
  const [loadingFile, setLoadingFile] = useState(false);

  useEffect(() => {
    if (generations.length > 0 && !generations.some((g) => g.generation === selectedGen)) {
      setSelectedGen(generations[0].generation);
    }
  }, [generations, selectedGen]);

  useEffect(() => {
    if (generations.length === 0) return;
    let cancelled = false;
    setFiles(undefined);
    setListError(undefined);
    setContent(undefined);
    setSelectedPath('');

    void api
      .get<string[] | { files?: string[]; items?: string[] }>(
        `/apps/${encodeURIComponent(appId)}/generations/${selectedGen}/files`,
      )
      .then((res) => {
        if (cancelled) return;
        const nextFiles = Array.isArray(res)
          ? res
          : Array.isArray(res.files)
            ? res.files
            : Array.isArray(res.items)
              ? res.items
              : [];
        setFiles(nextFiles);
        if (nextFiles.length > 0) {
          setSelectedPath(nextFiles[0]);
        }
      })
      .catch((err) => {
        if (cancelled) return;
        setListError(err);
      });

    return () => {
      cancelled = true;
    };
  }, [appId, selectedGen, generations.length]);

  useEffect(() => {
    if (!selectedPath) return;
    let cancelled = false;
    setLoadingFile(true);
    setFileError(undefined);
    void api
      .getText(
        `/apps/${encodeURIComponent(appId)}/generations/${selectedGen}/files?path=${encodeURIComponent(selectedPath)}`,
      )
      .then((text) => {
        if (!cancelled) setContent(text);
      })
      .catch((err) => {
        if (!cancelled) setFileError(err);
      })
      .finally(() => {
        if (!cancelled) setLoadingFile(false);
      });
    return () => {
      cancelled = true;
    };
  }, [appId, selectedGen, selectedPath]);

  if (generations.length === 0) {
    return <EmptyState title="No source available" detail="Build a generation first to inspect source." />;
  }

  return (
    <section className="section">
      <div className="toolbar">
        <label>
          <span>Generation</span>
          <select
            value={selectedGen}
            onChange={(e) => setSelectedGen(Number(e.target.value))}
          >
            {generations.map((g) => (
              <option key={g.generation} value={g.generation}>
                v{g.generation}
              </option>
            ))}
          </select>
        </label>

        <form
          className="actions"
          onSubmit={(e) => {
            e.preventDefault();
            if (manualPath.trim()) setSelectedPath(manualPath.trim());
          }}
        >
          <label>
            <span>Inspect path</span>
            <input
              value={manualPath}
              onChange={(e) => setManualPath(e.target.value)}
              placeholder="src/index.tsx"
            />
          </label>
          <Button type="submit">Load file</Button>
        </form>
      </div>

      {listError ? (
        isNotImplementedError(listError) ? (
          <NotAvailableState feature="Source file listing" />
        ) : selectedPath ? null : (
          <EmptyState
            title="Source listing unavailable"
            detail="Enter a file path above to view a file from this generation's source archive."
          />
        )
      ) : files === undefined ? (
        <Spinner />
      ) : files.length === 0 ? (
        <EmptyState title="Empty source archive" detail="No source files recorded for this generation." />
      ) : (
        <div className="source-layout">
          <div className="source-files" role="list" aria-label="Source files">
            {files.map((filePath) => (
              <button
                key={filePath}
                type="button"
                className={selectedPath === filePath ? 'selected' : undefined}
                onClick={() => setSelectedPath(filePath)}
              >
                {filePath}
              </button>
            ))}
          </div>
          <div>
            {!!fileError && <ErrorBanner error={fileError} />}
            {loadingFile ? (
              <Spinner />
            ) : content !== undefined ? (
              <pre className="source-viewer">{content}</pre>
            ) : (
              <p className="muted">Select a file to inspect.</p>
            )}
          </div>
        </div>
      )}

      {!!listError && selectedPath && (
        <div style={{ marginTop: 16 }}>
          {!!fileError && <ErrorBanner error={fileError} />}
          {loadingFile ? (
            <Spinner />
          ) : content !== undefined ? (
            <pre className="source-viewer">{content}</pre>
          ) : null}
        </div>
      )}
    </section>
  );
}

function PreviewTab({
  app,
  generations,
}: {
  app: AppRecord;
  generations: Generation[];
}) {
  const [profile, setProfile] = useState<'watch' | 'iphone' | 'android'>('watch');
  const defaultGen =
    generations[0]?.generation ??
    (typeof app.latestGeneration === 'number' ? app.latestGeneration : 0);
  const [generation, setGeneration] = useState<number>(defaultGen);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();

  useEffect(() => {
    if (generation === 0 && defaultGen > 0) {
      setGeneration(defaultGen);
    }
  }, [defaultGen, generation]);

  async function openPreview() {
    setBusy(true);
    setError(undefined);
    try {
      const session = await api.post<PreviewSession>('/preview/sessions', {
        appId: app.id,
        generation,
        profile,
      });
      location.hash = `#/preview/${encodeURIComponent(session.id)}`;
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="section">
      <Card>
        <h2>Browser preview</h2>
        {!!error && <ErrorBanner error={error} />}
        <p className="muted" style={{ marginBottom: 16 }}>
          Launch an isolated QuickJS browser preview session for this app.
        </p>
        <div className="toolbar">
          <label>
            <span>Device profile</span>
            <select
              value={profile}
              onChange={(e) => setProfile(e.target.value as 'watch' | 'iphone' | 'android')}
            >
              <option value="watch">Watch</option>
              <option value="iphone">iPhone</option>
              <option value="android">Android</option>
            </select>
          </label>
          {generations.length > 0 && (
            <label>
              <span>Generation</span>
              <select
                value={generation}
                onChange={(e) => setGeneration(Number(e.target.value))}
              >
                {generations.map((g) => (
                  <option key={g.generation} value={g.generation}>
                    v{g.generation}
                  </option>
                ))}
              </select>
            </label>
          )}
        </div>
        <Button variant="primary" disabled={busy} onClick={() => void openPreview()}>
          {busy ? 'Opening…' : 'Open preview'}
        </Button>
      </Card>
    </section>
  );
}

function RuntimeErrorsTab({ appId }: { appId: string }) {
  const loadErrors = useCallback(
    () =>
      api
        .get<Page<AppLog> | AppLog[]>(`/admin/logs?app=${encodeURIComponent(appId)}&level=error`)
        .then(unwrapItems),
    [appId],
  );
  const logs = useLoad(loadErrors);

  return (
    <section className="section">
      <h2>Runtime errors</h2>
      <Content data={logs.data} error={logs.error} feature="Runtime error logs">
        {logs.data && logs.data.length > 0 ? (
          <div className="log-list" role="log" aria-label="Runtime error logs">
            {logs.data.map((entry) => (
              <div key={entry.id} className="log-row level-error">
                <span>{formatDateTime(entry.createdAt)}</span>
                <span>{entry.level}</span>
                <span>{entry.source}</span>
                <span>{entry.message}</span>
              </div>
            ))}
          </div>
        ) : (
          <p className="muted">No runtime errors logged for this app.</p>
        )}
      </Content>
    </section>
  );
}

export function AppDetail({ id }: { id: string }) {
  const [tab, setTab] = useState<Tab>('Overview');

  const loadApp = useCallback(async (): Promise<AppRecord | null> => {
    try {
      return await api.get<AppRecord>(`/apps/${encodeURIComponent(id)}`);
    } catch (e) {
      if (isNotImplementedError(e)) {
        const listRes = await api.get<Page<AppRecord> | AppRecord[]>('/apps');
        const found = unwrapItems(listRes).find((a) => a.id === id || a.slug === id || a.appId === id);
        if (found) return found;
        return null;
      }
      throw e;
    }
  }, [id]);

  const loadDeployments = useCallback(
    () =>
      api
        .get<Page<Deployment> | Deployment[]>(`/apps/${encodeURIComponent(id)}/deployments`)
        .then(unwrapItems),
    [id],
  );
  const loadGenerations = useCallback(
    () =>
      api
        .get<Page<Generation> | Generation[]>(`/apps/${encodeURIComponent(id)}/generations`)
        .then(unwrapItems),
    [id],
  );
  const loadDevices = useCallback(
    () => api.get<Page<Device> | Device[]>('/devices').then(unwrapItems),
    [],
  );

  const appState = useLoad(loadApp);
  const deployments = useLoad(loadDeployments);
  const generations = useLoad(loadGenerations);
  const devices = useLoad(loadDevices);

  async function reloadAll() {
    await Promise.all([appState.reload(), deployments.reload(), generations.reload()]);
  }

  return (
    <Content data={appState.data} error={appState.error} feature="App detail">
      {appState.data ? (
        <>
          <Header
            title={appState.data.name}
            subtitle={appState.data.appId ?? appState.data.id}
            actions={
              <a className="button" href="#/apps">
                ← All apps
              </a>
            }
          />
          <div className="tabs" role="tablist" aria-label="App sections">
            {TABS.map((t) => (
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
          {tab === 'Overview' && <OverviewTab deployments={deployments} devices={devices} />}
          {tab === 'Generations' && (
            <GenerationsTab
              app={appState.data}
              generations={generations}
              devices={devices}
              deployments={deployments}
              onReload={reloadAll}
            />
          )}
          {tab === 'Config' && <ConfigTab appId={appState.data.id} />}
          {tab === 'Source' && (
            <SourceTab appId={appState.data.id} generations={generations.data ?? []} />
          )}
          {tab === 'Preview' && (
            <PreviewTab app={appState.data} generations={generations.data ?? []} />
          )}
          {tab === 'Runtime errors' && <RuntimeErrorsTab appId={appState.data.id} />}
        </>
      ) : (
        <EmptyState title="App not found" detail={`No app found for ${id}.`} />
      )}
    </Content>
  );
}
