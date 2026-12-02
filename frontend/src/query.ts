import { QueryClient, useQuery } from '@tanstack/react-query';
import { request, taskUrl } from './api';
import type { Task } from './types';

export const client = new QueryClient({
  defaultOptions: { queries: { retry: false, staleTime: 15_000, refetchOnWindowFocus: false } },
});

export function useApi<T>(path: string | null, interval?: (value: T | undefined) => number | false) {
  return useQuery({
    queryKey: [path], enabled: path !== null,
    queryFn: ({ signal }) => request<T>(path!, { signal }),
    refetchInterval: interval ? query => interval(query.state.data) : false,
  });
}

export const activeTask = (task?: Task) => task?.status === 'queued' || task?.status === 'running' || task?.image_retry_running;
export const useTask = (id?: string) => useApi<Task>(id ? taskUrl(id) : null, task => activeTask(task) ? 2500 : false);
