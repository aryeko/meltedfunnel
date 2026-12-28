import { useCallback, useEffect, useState } from 'react';
import { inProject, request } from './api';
import type { List } from './api';

export interface Loaded<T> {
  /** The last answer. While the next one loads it is still here, so a page does not flicker. */
  data?: T;
  error?: string;
  loading: boolean;
  reload: () => void;
}

/**
 * Loads something each time key changes, and cancels what is no longer wanted. A null key loads nothing.
 * The key must hold everything that load depends on.
 */
export function useLoad<T>(key: string | null, load: (signal: AbortSignal) => Promise<T>): Loaded<T> {
  const [turn, setTurn] = useState(0);
  const now = `${turn} ${key}`;
  const [answer, setAnswer] = useState<{ of?: string; data?: T; error?: string }>({});
  useEffect(() => {
    if (key === null) return;
    const stop = new AbortController();
    load(stop.signal).then(
      (data) => { if (!stop.signal.aborted) setAnswer({ of: now, data }); },
      (e: Error) => { if (!stop.signal.aborted) setAnswer({ of: now, error: e.message }); },
    );
    return () => stop.abort();
    // oxlint-disable-next-line react-hooks/exhaustive-deps -- load is new on each render, its key is not
  }, [now]);
  const reload = useCallback(() => setTurn((t) => t + 1), []);
  if (key === null) return { loading: false, reload };
  const { of, ...rest } = answer;
  return { ...rest, error: of === now ? rest.error : undefined, loading: of !== now, reload };
}

export const useGet = <T>(path: string | null) => useLoad<T>(path, (signal) => request<T>('GET', path!, undefined, signal));

/** The names of a project's events, the most common first. */
export function useEventNames(project: number) {
  const { data } = useGet<List<{ name: string }>>(inProject(project, '/event_definitions/'));
  return data?.results.map((e) => e.name);
}

export function usePropertyNames(project: number, events?: string[]) {
  const query = events?.length ? `?event_names=${encodeURIComponent(JSON.stringify(events))}` : '';
  const { data } = useGet<List<{ name: string }>>(inProject(project, `/property_definitions/${query}`));
  return data?.results.map((p) => p.name) ?? [];
}

/** Runs one change at a time and keeps what went wrong. */
export function useAction() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const run = async (f: () => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    setError(undefined);
    try { await f(); } catch (e) { setError((e as Error).message); }
    setBusy(false);
  };
  return { busy, error, run, clear: () => setError(undefined) };
}
