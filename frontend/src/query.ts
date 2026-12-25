import { useCallback, useEffect, useRef, useState } from 'react';
import { QueryClient, useQuery } from '@tanstack/react-query';
import { request, taskUrl } from './api.ts';
import {
  isFilmDetailPath, isOverviewGroupsKey, isOverviewListKey, isRecordListKey,
  overviewCollectionFilterMismatch, patchOverviewCollection,
} from './query-scope.ts';
import type { FilmCollection, Task } from './types.ts';

export const client = new QueryClient({
  defaultOptions: { queries: { retry: false, staleTime: 15_000, refetchOnWindowFocus: false } },
});

// Monotonic record-write counter. Mounted library lists refresh their first
// screen when it advances and never refetch while a detail covers them.
let recordsVersion = 0;
const recordsListeners = new Set<() => void>();
export const subscribeRecords = (listener: () => void) => {
  recordsListeners.add(listener);
  return () => { recordsListeners.delete(listener); };
};
export const getRecordsVersion = () => recordsVersion;
/** A landed record write (or a probe-detected landing) reaches mounted readers. */
export const bumpRecords = () => {
  recordsVersion += 1;
  for (const listener of recordsListeners) listener();
};

/** Overview lists and group directories are only marked stale, never replayed. */
const isOverviewStaleTarget = (queryKey: readonly unknown[]) =>
  isOverviewListKey(queryKey) || isOverviewGroupsKey(queryKey);

/**
 * Task writes refresh the visible workbench/manual record pages and signal the
 * mounted library to reload its first screen. Overview lists and overview
 * groups are only marked stale (a hidden library list must not replay every
 * loaded page); playback, preview status, children and the 1-item overview
 * probe are not touched.
 */
export const refreshRecords = () => {
  bumpRecords();
  void client.invalidateQueries({
    predicate: query => isRecordListKey(query.queryKey) && !isOverviewListKey(query.queryKey),
  });
  return client.invalidateQueries({
    predicate: query => isOverviewStaleTarget(query.queryKey),
    refetchType: 'none',
  });
};

/** Cover edits and collection recomputes change overview cards and group covers only. */
export const refreshOverviews = () => {
  bumpRecords();
  return client.invalidateQueries({
    predicate: query => isOverviewStaleTarget(query.queryKey),
    refetchType: 'none',
  });
};

/** Rule recomputes change cached film details without touching sub-resources. */
export const invalidateFilmDetails = () => client.invalidateQueries({
  predicate: query => isFilmDetailPath(query.queryKey[0]),
});

/**
 * Patch a manual collection judgement into the current detail and cached
 * overview pages without refetching them. `linkedId` is the resolved
 * `linked_film_id` when the detail was opened as `/film/{auxId}`: overview
 * cards carry the film record id, so both keys are patched. A
 * collection-filtered list whose membership changed is marked stale for the
 * next visible refresh.
 */
export const patchFilmCollection = (id: string, collection: FilmCollection, linkedId?: string) => {
  const ids = linkedId && linkedId !== id ? [id, linkedId] : [id];
  for (const detailId of ids) {
    const detailKey = [taskUrl(detailId)];
    const current = client.getQueryData<Task>(detailKey);
    if (current) client.setQueryData<Task>(detailKey, { ...current, collection });
    // An uncached linked film detail loads fresh next time; only the opened
    // detail itself falls back to an invalidation.
    else if (detailId === id) void client.invalidateQueries({ queryKey: detailKey, exact: true });
  }
  let filtered = false;
  for (const query of client.getQueryCache().getAll()) {
    if (!isOverviewListKey(query.queryKey)) continue;
    const data = query.state.data;
    const next = patchOverviewCollection(data, ids, collection);
    if (next === data) continue;
    client.setQueryData(query.queryKey, next);
    if (overviewCollectionFilterMismatch(query.queryKey[0], collection)) filtered = true;
  }
  if (filtered) {
    bumpRecords();
    void client.invalidateQueries({
      predicate: query => isOverviewListKey(query.queryKey)
        && overviewCollectionFilterMismatch(query.queryKey[0], collection),
      refetchType: 'none',
    });
  }
};

/**
 * Explicit user refresh (the library refresh button). Every mounted view of
 * availability-cached data registers one target; a click takes each target
 * through `manualRefreshPath` once (one request with `refresh=1`) so an
 * external deletion is visible at once instead of waiting out the backend 30s
 * availability TTL. Ordinary polling, including the 1-item liveness probe,
 * never carries the flag and keeps sharing that cache.
 */
type ManualRefreshTarget = () => Promise<unknown>;
const manualRefreshTargets = new Set<ManualRefreshTarget>();
const registerManualRefreshTarget = (target: ManualRefreshTarget) => {
  manualRefreshTargets.add(target);
  return () => { manualRefreshTargets.delete(target); };
};

/** Registers one visible availability view so the refresh button reaches it. */
export function useManualRefreshTarget(target: () => Promise<unknown>) {
  const latest = useRef(target);
  latest.current = target;
  useEffect(() => registerManualRefreshTarget(() => latest.current()), []);
}

/** Runs every registered target; throws the first failure after all settle. */
export async function refreshAvailability() {
  const results = await Promise.allSettled([...manualRefreshTargets].map(target => target()));
  const failed = results.find((result): result is PromiseRejectedResult => result.status === 'rejected');
  if (failed) throw failed.reason;
}

/** Busy and last-failure state for a visible refresh button. */
export function useRefreshAvailability() {
  const running = useRef(false);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState<unknown>();
  const refresh = useCallback(async () => {
    if (running.current) return;
    running.current = true;
    setRefreshing(true);
    setError(undefined);
    try { await refreshAvailability(); }
    catch (failure) { setError(failure); }
    finally { running.current = false; setRefreshing(false); }
  }, []);
  return { refreshing, error, refresh };
}

/**
 * Live polling: the interval stops while the tab is hidden, and a focus return
 * refetches once instead of waiting for the next tick. `backoff` > 1 stretches
 * an idle poll whose response did not change (×2, ×4 … capped) and resets on
 * any new data, so a quiet workbench stops asking every few seconds.
 */
export function useApi<T>(path: string | null, interval?: (value: T | undefined) => number | false, backoff = 1) {
  const streak = useRef(0);
  const previous = useRef<{ value?: T }>({});
  const query = useQuery({
    queryKey: [path], enabled: path !== null,
    queryFn: ({ signal }) => request<T>(path!, { signal }),
    refetchInterval: interval ? query => {
      const delay = interval(query.state.data);
      if (delay === false || backoff <= 1) return delay;
      return delay * Math.min(2 ** streak.current, backoff);
    } : false,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: interval ? true : false,
  });
  useEffect(() => {
    const data = query.data;
    if (data === undefined) return;
    if (previous.current.value === data) streak.current = Math.min(streak.current + 1, 30);
    else { previous.current.value = data; streak.current = 0; }
  }, [query.data, query.dataUpdatedAt]);
  return query;
}

export const activeTask = (task?: Task) => task?.status === 'queued' || task?.status === 'running' || task?.image_retry_running;
export const useTask = (id?: string) => useApi<Task>(id ? taskUrl(id) : null, task => activeTask(task) ? 2500 : false);
