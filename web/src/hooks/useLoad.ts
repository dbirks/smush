import { useCallback, useEffect, useState } from 'react';

export interface LoadState<T> {
  data: T | undefined;
  error: unknown;
  loading: boolean;
  reload: () => Promise<void>;
}

export function useLoad<T>(load: () => Promise<T>, intervalMs?: number): LoadState<T> {
  const [data, setData] = useState<T>();
  const [error, setError] = useState<unknown>();
  const [loading, setLoading] = useState(true);

  const reload = useCallback(async () => {
    try {
      const next = await load();
      setData(next);
      setError(undefined);
    } catch (e) {
      setError(e);
    } finally {
      setLoading(false);
    }
  }, [load]);

  useEffect(() => {
    setLoading(true);
    void reload();
    if (intervalMs && intervalMs > 0) {
      const id = setInterval(() => void reload(), intervalMs);
      return () => clearInterval(id);
    }
    return undefined;
  }, [reload, intervalMs]);

  return { data, error, loading, reload };
}
