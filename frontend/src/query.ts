import { useEffect, useRef } from 'react';
import { QueryClient, useQuery } from '@tanstack/react-query';
import { request, taskUrl } from './api';
import type { Task } from './types';

export const client = new QueryClient({
  defaultOptions: { queries: { retry: false, staleTime: 15_000, refetchOnWindowFocus: false } },
});

/** Task writes refresh every list that can show the record, without touching other caches. */
export const refreshRecords = () => client.invalidateQueries({
  predicate: query => typeof query.queryKey[0] === 'string' && /^\/api\/tasks\?view=(manual|overview|all)&/.test(query.queryKey[0]),
});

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
