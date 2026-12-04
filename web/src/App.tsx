import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { api, ApiError, setCsrfToken } from './api/client';
import type { Session } from './api/types';
import { Button, EmptyState, ErrorBanner, Header, Spinner } from './components';
import { AppDetail } from './pages/AppDetail';
import { Apps } from './pages/Apps';
import { Connections } from './pages/Connections';
import { Devices } from './pages/Devices';
import { Jobs } from './pages/Jobs';
import { Logs } from './pages/Logs';
import { Overview } from './pages/Overview';
import { PairDevice } from './pages/PairDevice';
import { Permissions } from './pages/Permissions';
import { Preview } from './pages/Preview';
import { Sdk } from './pages/Sdk';
import { Secrets } from './pages/Secrets';
import { SourceEditor } from './pages/SourceEditor';
import { Settings } from './pages/Settings';
import { navigation, useRoute } from './router';

function Login({ onLogin }: { onLogin: () => Promise<void> }) {
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [error, setError] = useState<unknown>();
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    try {
      const session = await api.post<Session>('/auth/login', { username, password });
      setCsrfToken(session.csrfToken ?? '');
      await onLogin();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="login-page">
      <div className="login-card">
        <div className="brand">smush</div>
        <p className="tagline">keeping software soft</p>
        <h1>Sign in</h1>
        <p className="muted">Sign in to manage your server.</p>
        {!!error && <ErrorBanner error={error} />}
        <form onSubmit={(e) => void submit(e)}>
          <label>
            <span>Username</span>
            <input
              autoComplete="username"
              required
              value={username}
              onChange={(e) => setUsername(e.target.value)}
            />
          </label>
          <label>
            <span>Password</span>
            <input
              type="password"
              autoComplete="current-password"
              required
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />
          </label>
          <Button variant="primary" disabled={busy} type="submit">
            {busy ? 'Signing in…' : 'Sign in'}
          </Button>
        </form>
        <p className="help">
          First time? Run <code>smush login --bootstrap</code> on the server machine, then set a
          password with <code>smush admin set-password</code>.
        </p>
      </div>
    </main>
  );
}

// SidebarNav marks the item that owns the current route. Previews belong to an app, so /preview/<id>
// highlights Apps; unknown routes highlight nothing. Exactly one item carries aria-current="page".
export function activeNavPath(route: string): string | undefined {
  const owned = route.startsWith('/preview/') ? '/apps' : route;
  if (owned === '/') return '/';
  return navigation
    .map(([, path]) => path)
    .find((path) => path !== '/' && (owned === path || owned.startsWith(`${path}/`)));
}

export function SidebarNav({ route }: { route: string }) {
  const active = activeNavPath(route);
  return (
    <nav aria-label="Main navigation">
      {navigation.map(([label, path]) => (
        <a
          key={path}
          href={`#${path}`}
          className={active === path ? 'active' : undefined}
          aria-current={active === path ? 'page' : undefined}
        >
          {label}
        </a>
      ))}
    </nav>
  );
}

export function App() {
  const [session, setSession] = useState<Session | null>();
  const [error, setError] = useState<unknown>();
  const route = useRoute();

  const load = useCallback(async () => {
    try {
      const me = await api.get<Session>('/auth/me');
      if (me.csrfToken) setCsrfToken(me.csrfToken);
      setSession(me);
      setError(undefined);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setSession(null);
        setError(undefined);
      } else {
        setError(err);
      }
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  async function logout() {
    try {
      await api.post('/auth/logout', {});
      setCsrfToken('');
      setSession(null);
    } catch (err) {
      setError(err);
    }
  }

  if (session === undefined) {
    return (
      <main className="center">
        {error ? <ErrorBanner error={error} /> : <Spinner />}
      </main>
    );
  }

  if (!session) {
    return <Login onLogin={load} />;
  }

  let page;
  if (route.startsWith('/preview/')) {
    page = <Preview key={route} id={route.slice('/preview/'.length)} />;
  } else if (route === '/') {
    page = <Overview />;
  } else if (route === '/apps') {
    page = <Apps />;
  } else if (route.startsWith('/apps/')) {
    let id = route.slice('/apps/'.length);
    try {
      id = decodeURIComponent(id);
    } catch {
      /* keep raw route id */
    }
    page = id.endsWith('/edit') ? (
      <SourceEditor id={id.slice(0, -'/edit'.length)} />
    ) : (
      <>
        <div className="page-header-actions" style={{ justifyContent: 'flex-end', marginBottom: 12 }}>
          <a className="button" href={`#/apps/${encodeURIComponent(id)}/edit`}>
            Edit source
          </a>
        </div>
        <AppDetail id={id} />
      </>
    );
  } else if (route === '/devices') {
    page = <Devices />;
  } else if (route === '/devices/pair') {
    page = <PairDevice />;
  } else if (route === '/jobs') {
    page = <Jobs />;
  } else if (route === '/connections') {
    page = <Connections />;
  } else if (route === '/secrets') {
    page = <Secrets />;
  } else if (route === '/permissions') {
    page = <Permissions />;
  } else if (route === '/logs') {
    page = <Logs />;
  } else if (route === '/sdk') {
    page = <Sdk />;
  } else if (route === '/settings') {
    page = <Settings />;
  } else {
    page = (
      <>
        <Header title="Page not found" />
        <EmptyState title="Page not found" detail={`Unknown route ${route}.`} />
      </>
    );
  }

  return (
    <div className="shell">
      <aside className="sidebar">
        <div className="identity">
          <div className="brand">smush</div>
          <div className="tagline">keeping software soft</div>
        </div>
        <SidebarNav route={route} />
        <div className="sidebar-footer">
          <span>{session.username}</span>
          <Button onClick={() => void logout()}>Log out</Button>
        </div>
      </aside>
      <main className="main">
        {!!error && <ErrorBanner error={error} />}
        {page}
      </main>
    </div>
  );
}
