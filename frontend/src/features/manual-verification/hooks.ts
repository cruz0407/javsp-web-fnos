import { useEffect, useState, useSyncExternalStore } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { request } from '../../api';
import type { User } from '../../types';
import {
  badgeCount, firstActionable, manualSessionsPath, parseSessions, pollInterval,
  sessionControlPath, type ManualSession,
} from './model';
import { markManualSessionCancelled } from './store';

const sessionKey = ['session'];
export const manualSessionsQueryKey = [manualSessionsPath] as const;

/** Read the session cached by Layout; no extra /api/auth/me request. */
export function useAdminSession() {
  const client = useQueryClient();
  return useSyncExternalStore(
    listener => client.getQueryCache().subscribe(listener),
    () => client.getQueryData<User>(sessionKey)?.role === 'admin',
    () => false,
  );
}

/**
 * One shared query key means every badge, inline entry and the center observe
 * the same GET. Only the center asks for an interval; buttons just reuse cache.
 */
export function useManualSessions(isAdmin: boolean, poll: boolean) {
  return useQuery({
    queryKey: manualSessionsQueryKey,
    queryFn: ({ signal }) => request<unknown>(manualSessionsPath, { signal }),
    enabled: isAdmin,
    select: parseSessions,
    staleTime: 5_000,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: poll,
    refetchInterval: poll ? query => pollInterval(parseSessions(query.state.data), typeof document === 'undefined' || !document.hidden, Date.now()) : false,
  });
}

export function useManualSessionList(isAdmin: boolean) {
  const query = useManualSessions(isAdmin, false);
  return { ...query, sessions: query.data ?? [], count: badgeCount(query.data ?? [], Date.now()) };
}

export function useSkipManualSession() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => request<{ ok: boolean }>(`${manualSessionsPath}/${encodeURIComponent(id)}`, { method: 'DELETE' }),
    onSuccess: (_result, id) => {
      markManualSessionCancelled(id);
      void client.invalidateQueries({ queryKey: manualSessionsQueryKey });
    },
  });
}

export type ManualSessionControlResult = { ok?: boolean; session?: unknown };

function useManualSessionControl(action: 'refresh' | 'extend') {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => {
      const path = sessionControlPath(id, action);
      if (!path) return Promise.reject(new Error('验证会话无效'));
      return request<ManualSessionControlResult>(path, { method: 'POST' });
    },
    onSuccess: () => { void client.invalidateQueries({ queryKey: manualSessionsQueryKey }); },
  });
}

export function useRefreshManualSession() {
  return useManualSessionControl('refresh');
}

export function useExtendManualSession() {
  return useManualSessionControl('extend');
}

/** Second counter used for countdowns; 0 disables the interval. */
export function useNow(intervalMs: number) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!intervalMs) return;
    const timer = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(timer);
  }, [intervalMs]);
  return now;
}

export function useFirstActionable(sessions: readonly ManualSession[]) {
  return firstActionable(sessions, Date.now());
}