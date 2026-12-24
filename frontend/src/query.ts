import { useEffect, useRef } from 'react';
import { QueryClient, useQuery } from '@tanstack/react-query';
import { request, taskUrl } from './api';
import {
  isFilmDetailPath, isOverviewListKey, isRecordListKey,
  overviewCollectionFilterMismatch, patchOverviewCollection,
} from './query-scope';
import type { FilmCollection, Task } from './types';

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
const bumpRecords = () => {
  recordsVersion += 1;
  for (const listener of recordsListeners) listener();
};

/**
 * Task writes refresh the visible workbench/manual record pages and signal the
 * mounted library to reload its first screen. Overview caches are only marked
 * stale (a hidden library list must not replay every loaded page); playback,
 * preview status, children and the 1-item overview probe are not touched.
 */
export const refreshRecords = () => {
  bumpRecords();
  void client.invalidateQueries({
    predicate: query => isRecordListKey(query.queryKey) && !isOverviewListKey(query.queryKey),
  });
  return client.invalidateQueries({
    predicate: query => isOverviewListKey(query.queryKey),
    refetchType: 'none',
  });
};

/** Cover edits and collection recomputes change overview cards only. */
export const refreshOverviews = () => {
  bumpRecords();
  return client.invalidateQueries({
    predicate: query => isOverviewListKey(query.queryKey),
    refetchType: 'none',
  });
};

/** Rule recomputes change cached film details without touching sub-resources. */
export const invalidateFilmDetails = () => client.invalidateQueries({
  predicate: query => isFilmDetailPath(query.queryKey[0]),
});

/**
 * Patch a manual collection judgement into the current detail and cached
 * overview pages without refetching them. A collection-filtered list whose
 * membership changed is marked stale for the next visible refresh.
 */
export const patchFilmCollection = (id: string, collection: FilmCollection) => {
  const detailKey = [taskUrl(id)];
  const current = client.getQueryData<Task>(detailKey);
  if (current) client.setQueryData<Task>(detailKey, { ...current, collection });
  else void client.invalidateQueries({ queryKey: detailKey, exact: true });
  let filtered = false;
  for (const query of client.getQueryCache().getAll()) {
    if (!isOverviewListKey(query.queryKey)) continue;
    const data = query.state.data;
    const next = patchOverviewCollection(data, id, collection);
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
