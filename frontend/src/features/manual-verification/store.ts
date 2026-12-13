import { useSyncExternalStore } from 'react';
import { mergeSessionEvents, type ManualSessionEvent } from './model';

type ManualVerificationState = {
  open: boolean;
  selected: string | null;
  reconnectToken: number;
  events: ManualSessionEvent[];
  cancelled: ReadonlySet<string>;
  scopeLabels: Readonly<Record<string, string>>;
};

export const manualVerificationOpenEvent = 'javsp:manual-verification:open';
const openKey = 'javsp-web.manual-verification.open';
const selectedKey = 'javsp-web.manual-verification.selected';

function stored(key: string) {
  try { return localStorage.getItem(key); } catch { return null; }
}

function persist(key: string, value: string) {
  try { localStorage.setItem(key, value); } catch { /* private storage */ }
}

let state: ManualVerificationState = {
  open: false,
  selected: stored(selectedKey),
  reconnectToken: 0,
  events: [],
  cancelled: new Set(),
  scopeLabels: {},
};
let restored = false;
const listeners = new Set<() => void>();

function emit(next: ManualVerificationState) {
  state = next;
  listeners.forEach(listener => listener());
}

function update(patch: Partial<ManualVerificationState>) {
  const next = { ...state, ...patch };
  if (next.open !== state.open) persist(openKey, next.open ? '1' : '0');
  if (next.selected !== state.selected) {
    if (next.selected) persist(selectedKey, next.selected);
    else try { localStorage.removeItem(selectedKey); } catch { /* private storage */ }
  }
  emit(next);
}

export function openManualVerification(sessionId?: string) {
  update({ open: true, ...(sessionId ? { selected: sessionId } : {}) });
}

/** Anyone can collapse the panel; the backend session is untouched. */
export function minimizeManualVerification() {
  update({ open: false });
}

export function selectManualSession(sessionId: string) {
  update({ selected: sessionId });
}

export function reconnectManualDesktop() {
  update({ reconnectToken: state.reconnectToken + 1 });
}

/** C/D can label a scope without threading props through E's Layout mount. */
export function registerManualScopeLabel(scope: string, label: string) {
  if (!scope || !label || state.scopeLabels[scope] === label) return;
  update({ scopeLabels: { ...state.scopeLabels, [scope]: label } });
}

/**
 * Restore an open panel once per page load, but only when a session actually
 * waits for the operator. A queued or opening browser is not a prompt.
 */
export function restoreManualVerificationPanel(needsOperator: boolean) {
  if (restored) return;
  restored = true;
  if (!needsOperator) return;
  if (stored(openKey) !== '1') return;
  const selected = stored(selectedKey);
  update({ open: true, ...(selected ? { selected } : {}) });
}

export function markManualSessionCancelled(sessionId: string) {
  const cancelled = new Set(state.cancelled);
  cancelled.add(sessionId);
  update({ cancelled });
}

export function addManualSessionEvents(fresh: readonly ManualSessionEvent[], nowMs: number) {
  const events = mergeSessionEvents(state.events, fresh, nowMs);
  const ids = new Set(events.map(event => event.id));
  update({ events, cancelled: new Set([...state.cancelled].filter(id => ids.has(id))) });
}

export function dismissManualSessionEvent(sessionId: string, nowMs: number) {
  const events = mergeSessionEvents(state.events.filter(event => event.id !== sessionId), [], nowMs);
  const cancelled = new Set(state.cancelled);
  cancelled.delete(sessionId);
  update({ events, cancelled });
}

export function pruneManualSessionEvents(nowMs: number) {
  const events = mergeSessionEvents(state.events, [], nowMs);
  if (events.length === state.events.length) return;
  const ids = new Set(events.map(event => event.id));
  update({ events, cancelled: new Set([...state.cancelled].filter(id => ids.has(id))) });
}


export function useManualVerificationState() {
  return useSyncExternalStore(
    listener => { listeners.add(listener); return () => { listeners.delete(listener); }; },
    () => state,
    () => state,
  );
}