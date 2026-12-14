import { useEffect, useSyncExternalStore } from 'react';
import { validSessionId } from './model';

const LOCK_KEY = 'javsp-web.manual-viewer';
const CHANNEL_NAME = 'javsp-manual-viewer';
const LOCK_TTL_MS = 30_000;
const TAKEOVER_GRACE_MS = 120;

type ViewerLock = { tabId: string; frameId: string; sessionId: string; at: number };

type ViewerState = {
  tabId: string;
  local: { frameId: string; sessionId: string; ready: boolean } | null;
  displacedByTab: string;
};

function tabIdentity() {
  try {
    const key = 'javsp-web.tab-id';
    const existing = sessionStorage.getItem(key);
    if (existing) return existing;
    const fresh = `tab-${Math.random().toString(36).slice(2)}`;
    sessionStorage.setItem(key, fresh);
    return fresh;
  } catch {
    return `tab-${Math.random().toString(36).slice(2)}`;
  }
}

let state: ViewerState = { tabId: tabIdentity(), local: null, displacedByTab: '' };
const listeners = new Set<() => void>();
let installed = false;
let channel: BroadcastChannel | null = null;

function emit(next: Partial<ViewerState>) {
  state = { ...state, ...next };
  listeners.forEach(listener => listener());
}

function parseLock(value: unknown): ViewerLock | null {
  if (typeof value !== 'object' || value === null) return null;
  const data = value as Record<string, unknown>;
  if (typeof data.tabId !== 'string' || typeof data.frameId !== 'string' || typeof data.sessionId !== 'string') return null;
  if (!validSessionId(data.sessionId)) return null;
  return { tabId: data.tabId, frameId: data.frameId, sessionId: data.sessionId,
    at: typeof data.at === 'number' ? data.at : 0 };
}

function readLock(): ViewerLock | null {
  try {
    const raw: unknown = JSON.parse(localStorage.getItem(LOCK_KEY) || 'null');
    const lock = parseLock(raw);
    if (!lock || Date.now() - lock.at > LOCK_TTL_MS) return null;
    return lock;
  } catch { return null; }
}

function writeLock(lock: ViewerLock | null) {
  try {
    if (lock) localStorage.setItem(LOCK_KEY, JSON.stringify(lock));
    else localStorage.removeItem(LOCK_KEY);
  } catch { /* private storage: local single-viewer still applies */ }
}

function broadcast(type: 'claim' | 'release', lock: ViewerLock) {
  if (typeof BroadcastChannel === 'undefined') return;
  try {
    if (!channel) channel = new BroadcastChannel(CHANNEL_NAME);
    channel.postMessage({ type, lock });
  } catch { /* storage events still carry the claim */ }
}

function remoteClaim(lock: ViewerLock) {
  if (lock.tabId === state.tabId) return;
  if (!state.local) {
    emit({ displacedByTab: lock.sessionId });
    return;
  }
  emit({ local: null, displacedByTab: lock.sessionId });
}

function install() {
  if (installed || typeof window === 'undefined') return;
  installed = true;
  window.addEventListener('storage', event => {
    if (event.key !== LOCK_KEY || !event.newValue) return;
    try {
      const lock = parseLock(JSON.parse(event.newValue));
      if (lock) remoteClaim(lock);
    } catch { /* ignore malformed lock */ }
  });
  if (typeof BroadcastChannel !== 'undefined') {
    try {
      channel = new BroadcastChannel(CHANNEL_NAME);
      channel.addEventListener('message', (event: MessageEvent<unknown>) => {
        const data = event.data as { type?: string; lock?: unknown } | null;
        if (!data || data.type !== 'claim') return;
        const lock = parseLock(data.lock);
        if (lock) remoteClaim(lock);
      });
    } catch { channel = null; }
  }
}

function subscribe(listener: () => void) {
  install();
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

function snapshot() {
  return state;
}

function claim(frameId: string, sessionId: string) {
  install();
  if (!validSessionId(sessionId)) return;
  const existing = readLock();
  const otherTab = Boolean(existing && existing.tabId !== state.tabId);
  const lock: ViewerLock = { tabId: state.tabId, frameId, sessionId, at: Date.now() };
  writeLock(lock);
  broadcast('claim', lock);
  if (!otherTab) {
    emit({ local: { frameId, sessionId, ready: true }, displacedByTab: '' });
    return;
  }
  emit({ local: { frameId, sessionId, ready: false }, displacedByTab: '' });
  window.setTimeout(() => {
    const current = state.local;
    if (!current || current.frameId !== frameId || current.sessionId !== sessionId) return;
    emit({ local: { ...current, ready: true } });
  }, TAKEOVER_GRACE_MS);
}

function release(frameId: string) {
  if (state.local?.frameId !== frameId) return;
  const lock = readLock();
  emit({ local: null });
  if (lock && lock.tabId === state.tabId && lock.frameId === frameId) {
    writeLock(null);
    broadcast('release', lock);
  }
}

export function useViewerSlot(frameId: string, sessionId: string, active: boolean) {
  const current = useSyncExternalStore(subscribe, snapshot, snapshot);
  useEffect(() => {
    if (!active || !sessionId) {
      release(frameId);
      return () => release(frameId);
    }
    claim(frameId, sessionId);
    return () => release(frameId);
  }, [active, frameId, sessionId]);
  const local = current.local;
  const owner = Boolean(active && local && local.frameId === frameId && local.sessionId === sessionId && local.ready);
  const pending = Boolean(active && local && local.frameId === frameId && local.sessionId === sessionId && !local.ready);
  const supersededTab = Boolean(active && !owner && !pending && current.displacedByTab);
  const supersededLocal = Boolean(active && !owner && !pending && local && local.frameId !== frameId);
  return {
    owner, pending, supersededTab, supersededLocal,
    reclaim: () => claim(frameId, sessionId),
  };
}
