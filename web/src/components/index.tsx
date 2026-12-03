import {
  useEffect,
  useRef,
  useState,
  type ButtonHTMLAttributes,
  type KeyboardEvent,
  type ReactNode,
} from 'react';
import { ApiError, isNotImplementedError } from '../api/client';

export function Header({
  title,
  subtitle,
  actions,
}: {
  title: string;
  subtitle?: string;
  actions?: ReactNode;
}) {
  return (
    <header className="page-header">
      <div>
        <h1>{title}</h1>
        {subtitle && <p>{subtitle}</p>}
      </div>
      {actions && <div className="page-header-actions">{actions}</div>}
    </header>
  );
}

export function Button({
  variant = 'secondary',
  className = '',
  type = 'button',
  ...props
}: ButtonHTMLAttributes<HTMLButtonElement> & {
  variant?: 'primary' | 'secondary' | 'danger';
}) {
  return <button type={type} className={`button ${variant} ${className}`.trim()} {...props} />;
}

export function Card({ children, className = '' }: { children: ReactNode; className?: string }) {
  return <section className={`card ${className}`.trim()}>{children}</section>;
}

export function Table({ caption, children }: { caption?: string; children: ReactNode }) {
  return (
    <div className="table-wrap">
      <table>
        {caption && <caption className="sr-only">{caption}</caption>}
        {children}
      </table>
    </div>
  );
}

const OK_STATUSES = new Set(['healthy', 'active', 'ok', 'succeeded', 'reachable']);
const WARN_STATUSES = new Set(['queued', 'pending', 'downloading', 'activating', 'running', 'warn']);
const DANGER_STATUSES = new Set(['failed', 'blocked', 'revoked', 'fail', 'denied', 'error']);

export function Badge({ status }: { status: string }) {
  const normalized = status.toLowerCase();
  const tone = OK_STATUSES.has(normalized)
    ? 'ok'
    : WARN_STATUSES.has(normalized)
      ? 'warn'
      : DANGER_STATUSES.has(normalized)
        ? 'danger'
        : 'muted';
  return <span className={`badge ${tone}`}>{status}</span>;
}

export function EmptyState({
  title,
  detail = 'No items to display.',
}: {
  title: string;
  detail?: string;
}) {
  return (
    <div className="empty">
      <span className="empty-icon" aria-hidden="true">
        ◇
      </span>
      <strong>{title}</strong>
      <span>{detail}</span>
    </div>
  );
}

export function NotAvailableState({ feature }: { feature?: string }) {
  return (
    <EmptyState
      title="Not available yet on this server"
      detail={
        feature
          ? `${feature} endpoint is not available on this server yet.`
          : 'This endpoint is not available on this server yet.'
      }
    />
  );
}

export function ErrorBanner({ error }: { error: unknown }) {
  const apiError = error instanceof ApiError ? error : null;
  return (
    <div className="error" role="alert">
      <strong>{apiError?.code ?? 'ERROR'}</strong>{' '}
      {error instanceof Error ? error.message : String(error)}
      {apiError?.requestId && <div className="mono">Request ID: {apiError.requestId}</div>}
    </div>
  );
}

export function Spinner() {
  return <span className="spinner" role="status" aria-label="Loading" />;
}

export function Content({
  data,
  error,
  feature,
  children,
}: {
  data: unknown;
  error: unknown;
  feature?: string;
  children: ReactNode;
}) {
  if (error) {
    if (isNotImplementedError(error)) {
      return <NotAvailableState feature={feature} />;
    }
    return <ErrorBanner error={error} />;
  }
  if (data === undefined) {
    return <Spinner />;
  }
  return children;
}

export function CopyField({ value }: { value: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <span className="copy">
      <span className="mono">{value}</span>{' '}
      <Button
        onClick={() => {
          void navigator.clipboard.writeText(value).then(() => setCopied(true));
        }}
      >
        {copied ? 'Copied' : 'Copy'}
      </Button>
    </span>
  );
}

const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

export function Dialog({
  title,
  onClose,
  children,
}: {
  title: string;
  onClose: () => void;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);

  useEffect(() => {
    const prevFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const dialog = ref.current;
    if (dialog) {
      if (typeof dialog.showModal === 'function') {
        if (!dialog.open) dialog.showModal();
      } else {
        dialog.setAttribute('open', '');
      }
      const focusTarget = dialog.querySelector<HTMLElement>(FOCUSABLE_SELECTOR);
      focusTarget?.focus();
    }
    return () => {
      if (dialog) {
        if (typeof dialog.close === 'function' && dialog.open) {
          dialog.close();
        } else {
          dialog.removeAttribute('open');
        }
      }
      prevFocus?.focus();
    };
  }, []);

  function handleKeyDown(e: KeyboardEvent<HTMLDialogElement>) {
    if (e.key === 'Escape') {
      e.preventDefault();
      onClose();
      return;
    }
    if (e.key !== 'Tab' || !ref.current) return;
    const focusable = Array.from(ref.current.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR));
    if (focusable.length === 0) return;
    const first = focusable[0];
    const last = focusable[focusable.length - 1];
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first.focus();
    }
  }

  return (
    <dialog
      ref={ref}
      aria-modal="true"
      aria-labelledby="dialog-title"
      onCancel={(e) => {
        e.preventDefault();
        onClose();
      }}
      onKeyDown={handleKeyDown}
    >
      <h2 id="dialog-title">{title}</h2>
      {children}
    </dialog>
  );
}

export function ConfirmDialog({
  title,
  detail,
  word,
  confirmLabel = 'Confirm',
  destructive = true,
  busy = false,
  onConfirm,
  onClose,
}: {
  title: string;
  detail?: string;
  word?: string;
  confirmLabel?: string;
  destructive?: boolean;
  busy?: boolean;
  onConfirm: () => void;
  onClose: () => void;
}) {
  const [input, setInput] = useState('');
  const disabled = busy || (!!word && input !== word);

  return (
    <Dialog title={title} onClose={onClose}>
      {detail && <p>{detail}</p>}
      {word && (
        <div className="dialog-body">
          <label>
            <span>
              Type <strong>{word}</strong> to confirm
            </span>
            <input value={input} onChange={(e) => setInput(e.target.value)} autoFocus />
          </label>
        </div>
      )}
      <div className="dialog-actions">
        <Button onClick={onClose} disabled={busy}>
          Cancel
        </Button>
        <Button
          variant={destructive ? 'danger' : 'primary'}
          disabled={disabled}
          onClick={onConfirm}
        >
          {busy ? 'Working…' : confirmLabel}
        </Button>
      </div>
    </Dialog>
  );
}

export function formatRelative(value?: string | null): string {
  if (!value) return '—';
  const parsed = Date.parse(value);
  if (!Number.isFinite(parsed)) return value;
  const seconds = Math.max(0, Math.floor((Date.now() - parsed) / 1000));
  if (seconds < 60) return 'just now';
  if (seconds < 3600) return `${Math.floor(seconds / 60)} min ago`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600)} hr ago`;
  const days = Math.floor(seconds / 86400);
  return `${days} ${days === 1 ? 'day' : 'days'} ago`;
}

export function formatDateTime(value?: string | null): string {
  if (!value) return '—';
  const parsed = Date.parse(value);
  if (!Number.isFinite(parsed)) return value;
  return new Date(parsed).toLocaleString();
}

export function Countdown({ value }: { value: string }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);
  const s = Math.max(0, Math.ceil((Date.parse(value) - now) / 1000));
  return Number.isFinite(s) ? (
    <>
      {Math.floor(s / 60)}:{String(s % 60).padStart(2, '0')}
    </>
  ) : (
    <>—</>
  );
}
