/** Contract shared by GET /api/manual-browser and the manual desktop WebSocket. */

export const manualSessionsPath = '/api/manual-browser';
export const manualDesktopDocument = '/google-browser/vnc.html';
export const expirySoonMs = 15_000;
export const sessionEventTtlMs = 60_000;

export type ManualSessionStatus = 'queued' | 'opening' | 'waiting' | 'unknown';
export type SessionPhase = ManualSessionStatus | 'expiring' | 'expired';

export type ManualSession = {
  id: string;
  scope: string;
  host: string;
  status: ManualSessionStatus;
  /** Unix seconds, as returned by browser_manager.status(). */
  expires_at: number;
};

export type ManualSessionEventKind = 'expired' | 'ended' | 'cancelled';
export type ManualSessionEvent = {
  id: string;
  session: ManualSession;
  kind: ManualSessionEventKind;
  at: number;
};

const sessionIdPattern = /^[A-Za-z0-9_-]{1,128}$/;

export function validSessionId(value: unknown): value is string {
  return typeof value === 'string' && sessionIdPattern.test(value);
}

function record(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function text(value: unknown) {
  return typeof value === 'string' ? value : '';
}

function status(value: unknown): ManualSessionStatus {
  return value === 'queued' || value === 'opening' || value === 'waiting' ? value : 'unknown';
}

/**
 * The endpoint is the only source of sessions. Anything that does not match the
 * contract is dropped instead of rendering a bogus countdown or desktop link.
 */
export function parseSessions(payload: unknown): ManualSession[] {
  const raw = record(payload) && Array.isArray(payload.sessions) ? payload.sessions : [];
  const seen = new Set<string>();
  const sessions: ManualSession[] = [];
  for (const item of raw) {
    if (!record(item)) continue;
    const { id } = item;
    const expires = typeof item.expires_at === 'number' ? item.expires_at : Number(item.expires_at);
    if (!validSessionId(id) || seen.has(id) || !Number.isFinite(expires) || expires <= 0) continue;
    seen.add(id);
    sessions.push({ id, scope: text(item.scope), host: text(item.host), status: status(item.status), expires_at: expires });
  }
  return sessions;
}

export function sessionPhase(session: ManualSession, nowMs: number): SessionPhase {
  if (!(session.expires_at * 1000 > nowMs)) return 'expired';
  if (session.status === 'waiting') return session.expires_at * 1000 - nowMs <= expirySoonMs ? 'expiring' : 'waiting';
  return session.status;
}

export const actionablePhase = (phase: SessionPhase) => phase === 'waiting' || phase === 'expiring';

/** Queued, opening, unknown and expired sessions do not need the operator yet. */
export function hasActionableSessions(sessions: readonly ManualSession[], nowMs: number) {
  return sessions.some(session => actionablePhase(sessionPhase(session, nowMs)));
}

export const phaseLabels: Record<SessionPhase, string> = {
  queued: '排队中',
  opening: '正在打开浏览器',
  waiting: '等待手动验证',
  expiring: '即将过期',
  expired: '已过期',
  unknown: '状态未知',
};

export const phaseHints: Record<SessionPhase, string> = {
  queued: '另一个验证会话正占用桌面，轮到后自动打开。',
  opening: '远程浏览器正在启动，就绪后可操作。',
  waiting: '在远程浏览器中完成验证，原操作会自动继续。',
  expiring: '即将到等待上限，请尽快完成验证。',
  expired: '本次等待已超时，原操作会按失败继续处理。',
  unknown: '服务返回了未识别的会话状态。',
};

export function countdownText(expiresAt: number, nowMs: number) {
  const seconds = Math.ceil((expiresAt * 1000 - nowMs) / 1000);
  if (!Number.isFinite(seconds)) return '--:--';
  if (seconds <= 0) return '已过期';
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (minutes < 60) return `${String(minutes).padStart(2, '0')}:${String(rest).padStart(2, '0')}`;
  return `${Math.floor(minutes / 60)}:${String(minutes % 60).padStart(2, '0')}:${String(rest).padStart(2, '0')}`;
}

const ranks: Record<SessionPhase, number> = {
  expiring: 0, waiting: 0, opening: 1, queued: 2, unknown: 3, expired: 4,
};

export function sortSessions(sessions: readonly ManualSession[], nowMs: number) {
  return [...sessions].sort((left, right) => {
    const delta = ranks[sessionPhase(left, nowMs)] - ranks[sessionPhase(right, nowMs)];
    return delta || left.expires_at - right.expires_at || left.id.localeCompare(right.id);
  });
}

export function badgeCount(sessions: readonly ManualSession[], nowMs: number) {
  return sessions.filter(session => sessionPhase(session, nowMs) !== 'expired').length;
}

export function firstActionable(sessions: readonly ManualSession[], nowMs: number) {
  return sortSessions(sessions, nowMs).find(session => actionablePhase(sessionPhase(session, nowMs))) ?? null;
}

/**
 * Waiting sessions are worth two seconds; live-but-blocked ones three; an idle
 * queue is checked every fifteen. Hidden tabs stop polling entirely and the
 * query refetches once when the tab regains focus.
 */
export function pollInterval(sessions: readonly ManualSession[], visible: boolean, nowMs = Date.now()) {
  if (!visible) return false;
  if (sessions.some(session => actionablePhase(sessionPhase(session, nowMs)))) return 2_000;
  if (sessions.length) return 3_000;
  return 15_000;
}

export function desktopPath(id: string) {
  return validSessionId(id) ? `/api/manual-browser/${id}/desktop` : null;
}

/**
 * noVNC is served from /google-browser and joins a relative path to its own
 * document URL, which would produce /google-browser/api/... . The path must be
 * absolute so the upgraded socket hits the session route on this origin.
 */
export function desktopUrl(id: string) {
  const path = desktopPath(id);
  if (!path) return null;
  const params = new URLSearchParams({
    autoconnect: 'true', resize: 'scale', reconnect: 'true', reconnect_delay: '1500',
    show_dot: 'false', path,
  });
  return `${manualDesktopDocument}?${params.toString()}`;
}

export function redactHost(host: string, privacy: boolean) {
  return privacy ? '站点已隐藏' : host || '未知站点';
}

export function operationLabel(scope: string, labels?: Readonly<Record<string, string>>) {
  return (scope && labels?.[scope]) || scope || '后台操作';
}

/** Sessions that vanished from the list are terminal; classify them for 60s. */
export function sessionEvents(
  previous: ReadonlyMap<string, ManualSession>,
  next: readonly ManualSession[],
  nowMs: number,
  cancelled: ReadonlySet<string>,
): ManualSessionEvent[] {
  const live = new Set(next.map(session => session.id));
  const events: ManualSessionEvent[] = [];
  for (const [id, session] of previous) {
    if (live.has(id)) continue;
    const kind: ManualSessionEventKind = cancelled.has(id) ? 'cancelled'
      : session.expires_at * 1000 <= nowMs ? 'expired' : 'ended';
    events.push({ id, session, kind, at: nowMs });
  }
  return events;
}

export function mergeSessionEvents(existing: readonly ManualSessionEvent[], fresh: readonly ManualSessionEvent[], nowMs: number) {
  const merged = new Map<string, ManualSessionEvent>();
  for (const event of [...existing, ...fresh]) {
    if (nowMs - event.at > sessionEventTtlMs) continue;
    merged.set(event.id, event);
  }
  return [...merged.values()].sort((left, right) => right.at - left.at);
}

export function actionLabel(phase: SessionPhase) {
  if (phase === 'waiting' || phase === 'expiring') return '打开验证';
  if (phase === 'opening') return '查看进度';
  return '查看';
}

export const eventLabels: Record<ManualSessionEventKind, string> = {
  expired: '已过期，原操作按超时处理',
  ended: '会话已结束，结果以原操作日志为准',
  cancelled: '已跳过，仅结束此来源的验证',
};

export function sessionSnapshot(sessions: readonly ManualSession[]) {
  return new Map(sessions.map(session => [session.id, session]));
}