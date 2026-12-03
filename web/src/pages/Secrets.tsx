import { useCallback, useState, type FormEvent } from 'react';
import { api, unwrapItems } from '../api/client';
import type { Connection, Page, Provider, SecretMeta } from '../api/types';
import {
  Button,
  Card,
  ConfirmDialog,
  Content,
  ErrorBanner,
  Header,
  Table,
  formatRelative,
} from '../components';
import { useLoad } from '../hooks/useLoad';

export function Secrets() {
  const loadSecrets = useCallback(async (): Promise<SecretMeta[]> => {
    const items = unwrapItems(
      await api.get<Page<SecretMeta> | SecretMeta[]>('/admin/secrets'),
    );
    const [connsRes, provsRes] = await Promise.allSettled([
      api.get<Page<Connection> | Connection[]>('/admin/connections').then(unwrapItems),
      api.get<Page<Provider> | Provider[]>('/admin/providers').then(unwrapItems),
    ]);

    const attached = new Map<string, string[]>();
    if (connsRes.status === 'fulfilled') {
      for (const c of connsRes.value) {
        if (c.secretName) {
          attached.set(c.secretName, [
            ...(attached.get(c.secretName) ?? []),
            `connection:${c.alias}`,
          ]);
        }
      }
    }
    if (provsRes.status === 'fulfilled') {
      for (const p of provsRes.value) {
        if (p.secretName) {
          attached.set(p.secretName, [
            ...(attached.get(p.secretName) ?? []),
            `provider:${p.alias}`,
          ]);
        }
      }
    }

    return items.map((s) => {
      const merged = Array.from(new Set([...(s.attachedTo ?? []), ...(attached.get(s.name) ?? [])]));
      return { ...s, attachedTo: merged };
    });
  }, []);

  const list = useLoad(loadSecrets);

  const [name, setName] = useState('');
  const [value, setValue] = useState('');
  const [confirmValue, setConfirmValue] = useState('');
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<unknown>();
  const [notice, setNotice] = useState('');
  const [revokeTarget, setRevokeTarget] = useState<string | null>(null);

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    const secretName = name.trim();
    const secretValue = value;
    const secretConfirm = confirmValue;

    // Clear write-only secret inputs from state immediately on submit.
    setValue('');
    setConfirmValue('');
    setActionError(undefined);
    setNotice('');

    if (!secretName || !secretValue) {
      setActionError(new Error('Secret name and value are required.'));
      return;
    }
    if (secretValue !== secretConfirm) {
      setActionError(new Error('Secret confirmation does not match.'));
      return;
    }

    setBusy(true);
    try {
      const res = await api.post<{ name: string; version: number }>('/admin/secrets', {
        name: secretName,
        value: secretValue,
      });
      setName('');
      setNotice(`Stored secret ${res.name} (version ${res.version}).`);
      await list.reload();
    } catch (err) {
      setActionError(err);
    } finally {
      setBusy(false);
    }
  }

  async function revokeSecret(targetName: string) {
    setBusy(true);
    setActionError(undefined);
    setNotice('');
    try {
      await api.post(`/admin/secrets/${encodeURIComponent(targetName)}/revoke`, {});
      setRevokeTarget(null);
      setNotice(`Revoked secret ${targetName}.`);
      await list.reload();
    } catch (err) {
      setActionError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <Header
        title="Secrets"
        subtitle="Write-only encrypted vault aliases (secret values are never readable from the console)"
      />
      {!!actionError && <ErrorBanner error={actionError} />}
      {notice && (
        <div className="success-banner" role="status">
          {notice}
        </div>
      )}

      <Card className="section">
        <h2>Set secret</h2>
        <form onSubmit={(e) => void onSubmit(e)}>
          <div className="form-grid">
            <label>
              <span>Secret name</span>
              <input
                required
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="openai_api_key"
              />
            </label>
            <label>
              <span>Secret value</span>
              <input
                type="password"
                autoComplete="new-password"
                required
                value={value}
                onChange={(e) => setValue(e.target.value)}
              />
            </label>
            <label>
              <span>Confirm secret value</span>
              <input
                type="password"
                autoComplete="new-password"
                required
                value={confirmValue}
                onChange={(e) => setConfirmValue(e.target.value)}
              />
            </label>
          </div>
          <div className="form-actions">
            <Button type="submit" variant="primary" disabled={busy}>
              {busy ? 'Saving…' : 'Set secret'}
            </Button>
          </div>
        </form>
      </Card>

      <section className="section">
        <h2>Stored secrets</h2>
        <Content data={list.data} error={list.error} feature="Secrets">
          {list.data && list.data.length > 0 ? (
            <Table caption="Vault secrets metadata">
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Versions</th>
                  <th>Updated</th>
                  <th>Attached to</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {list.data.map((secret) => (
                  <tr key={secret.name}>
                    <td className="mono">{secret.name}</td>
                    <td>v{secret.version}</td>
                    <td>{formatRelative(secret.createdAt)}</td>
                    <td className="mono">
                      {secret.attachedTo && secret.attachedTo.length > 0
                        ? secret.attachedTo.join(', ')
                        : '—'}
                    </td>
                    <td>
                      <Button
                        variant="danger"
                        disabled={busy}
                        onClick={() => setRevokeTarget(secret.name)}
                      >
                        Revoke
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </Table>
          ) : (
            <p className="muted">No active secrets stored yet.</p>
          )}
        </Content>
      </section>

      {revokeTarget && (
        <ConfirmDialog
          title={`Revoke secret: ${revokeTarget}`}
          detail="Revoking marks all versions inactive immediately."
          word={revokeTarget}
          confirmLabel="Revoke secret"
          busy={busy}
          onClose={() => setRevokeTarget(null)}
          onConfirm={() => void revokeSecret(revokeTarget)}
        />
      )}
    </>
  );
}
