import { ApiError } from '../api/client';
import { Button } from './index';

/**
 * The G-02 approval request carried by a refused deployment. Only the two schema
 * versions are read out of the server's `details.migrations`; no server text is
 * ever rendered (the reason code is matched, not printed).
 */
export interface MigrationApprovalRequest {
  fromSchemaVersion: string;
  toSchemaVersion: string;
}

/** The reason value the server puts in `error.details.reason` (internal/releases/deploy.go). */
const MIGRATION_APPROVAL_REASON = 'migration_approval_required';

/** A schema version renders as its number, or `unknown` when the server omitted it. */
function versionText(value: unknown): string {
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  if (typeof value === 'string' && /^\d+$/.test(value)) return value;
  return 'unknown';
}

/**
 * Recognise the "approve the migration and resend" conflict (409 CONFLICT with
 * `details.reason = "migration_approval_required"`) that a storage-schema
 * downgrade answers when the request carried no `approveMigration: true`.
 * Returns null for every other error, so callers keep their normal banner.
 */
export function migrationApprovalRequest(error: unknown): MigrationApprovalRequest | null {
  if (!(error instanceof ApiError) || error.status !== 409) return null;
  const details = (error.details ?? {}) as Record<string, unknown>;
  if (details.reason !== MIGRATION_APPROVAL_REASON) return null;
  const migrations = (details.migrations ?? {}) as Record<string, unknown>;
  return {
    fromSchemaVersion: versionText(migrations.fromSchemaVersion),
    toSchemaVersion: versionText(migrations.toSchemaVersion),
  };
}

/**
 * Inline confirmation for that conflict: it names the schema versions, says a
 * data migration is needed, and offers exactly two outcomes — resend with the
 * approval, or cancel and change nothing.
 */
export function MigrationApprovalPanel({
  request,
  subject,
  busy = false,
  onApprove,
  onCancel,
}: {
  request: MigrationApprovalRequest;
  subject?: string;
  busy?: boolean;
  onApprove: () => void;
  onCancel: () => void;
}) {
  return (
    <section className="card" role="alert" aria-live="assertive" style={{ marginBottom: 16 }}>
      <h2>Storage migration approval required</h2>
      {subject && <p>{subject}</p>}
      <p>
        This deployment lowers the app storage schema from version{' '}
        <strong>{request.fromSchemaVersion}</strong> to{' '}
        <strong>{request.toSchemaVersion}</strong>, so the data already on the device has to be
        migrated — it may be rewritten or lost. Back up the server data before approving.
      </p>
      <div className="dialog-actions">
        <Button onClick={onCancel} disabled={busy}>
          Cancel
        </Button>
        <Button variant="danger" onClick={onApprove} disabled={busy}>
          {busy ? 'Deploying…' : 'Approve migration and deploy'}
        </Button>
      </div>
    </section>
  );
}
