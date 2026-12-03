import { useEffect, useState } from 'react';

export const navigation = [
  ['Overview', '/'],
  ['Apps', '/apps'],
  ['Devices', '/devices'],
  ['Backends & jobs', '/jobs'],
  ['Connections & providers', '/connections'],
  ['Secrets', '/secrets'],
  ['Permissions', '/permissions'],
  ['Logs & audit', '/logs'],
  ['SDK', '/sdk'],
  ['Settings', '/settings'],
] as const;

export function useRoute(): string {
  const [route, setRoute] = useState(() => location.hash.slice(1) || '/');

  useEffect(() => {
    const update = () => setRoute(location.hash.slice(1) || '/');
    window.addEventListener('hashchange', update);
    return () => window.removeEventListener('hashchange', update);
  }, []);

  return route;
}
