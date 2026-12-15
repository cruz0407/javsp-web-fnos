/** Contract shared by GET /api/manual-browser and the manual desktop WebSocket. */

export const manualSessionsPath = '/api/manual-browser';
export const manualDesktopDocument = '/google-browser/vnc.html';
export const expirySoonMs = 15_000;
export const sessionEventTtlMs = 60_000;

export type ManualSessionStatus = 'queued' | 'opening' | 'waiting' | 'unknown';
export type BackendPhase = 'queued' | 'starting' | 'opening' | 'waiting' | 'verifying'
  | 'ready' | 'ended' | 'failed' | 'unknown';
export type SessionPhase = ManualSessionStatus | 'starting' | 'verifying' | 'ready' | 'ended'
  | 'failed' | 'expiring' | 'expired';

export type ManualSession = {
  id: string;
  scope: string;
  host: string;
  status: ManualSessionStatus;
  /** Unix seconds, as returned by browser_manager.status(). */
  expires_at: number;
  phase?: BackendPhase;
  viewable?: boolean;
  needs_interaction?: boolean;
  /** Only an explicit backend needs_interaction counts as an automatic prompt. */
  auto_prompt?: boolean;
  stage_started_at?: number;
  phase_deadline?: number;
  total_deadline?: number;
  terminal_reason?: string;
  terminal_at?: number;
  operation_id?: string;
  source?: string;
  period?: string;
  page?: number;
};

export type ManualSessionEventKind = 'expired' | 'ended' | 'cancelled' | 'failed' | 'done';
export type ManualSessionEvent = {
  id: string;
  session: ManualSession;
  kind: ManualSessionEventKind;
  reason?: string;
  at: number;
};

const sessionIdPattern = /^[A-Za-z0-9_-]{1,128}$/;
const backendPhases: readonly BackendPhase[] = [
  'queued', 'starting', 'opening', 'waiting', 'verifying', 'ready', 'ended', 'failed', 'unknown',
];

export function validSessionId(value: unknown): value is string {
  return typeof value === 'string' && sessionIdPattern.test(value);
}

function record(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function text(value: unknown) {
  return typeof value === 'string' ? value.trim() : '';
}

function status(value: unknown): ManualSessionStatus {
  return value === 'queued' || value === 'opening' || value === 'waiting' ? value : 'unknown';
}

function phase(value: unknown, fallbackStatus: ManualSessionStatus): BackendPhase {
  return typeof value === 'string' && backendPhases.includes(value as BackendPhase)
    ? value as BackendPhase : fallbackStatus;
}

function epochSeconds(value: unknown): number | undefined {
  if (typeof value === 'number' && Number.isFinite(value) && value > 0) {
    return value > 1e12 ? value / 1000 : value;
  }
  if (typeof value === 'string' && value.trim()) {
    const numeric = Number(value);
    if (Number.isFinite(numeric) && numeric > 0) return numeric > 1e12 ? numeric / 1000 : numeric;
    const parsed = Date.parse(value);
    if (Number.isFinite(parsed)) return parsed / 1000;
  }
  return undefined;
}

function positivePage(value: unknown): number | undefined {
  const page = typeof value === 'number' ? value : Number(value);
  return Number.isInteger(page) && page > 0 ? page : undefined;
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
    const legacyStatus = status(item.status);
    const rawPhase = phase(item.phase, legacyStatus);
    const viewable = typeof item.viewable === 'boolean' ? item.viewable : rawPhase === 'waiting';
    const needs = typeof item.needs_interaction === 'boolean' ? item.needs_interaction : rawPhase === 'waiting';
    const session: ManualSession = {
      id, scope: text(item.scope), host: text(item.host), status: legacyStatus, expires_at: expires,
      phase: rawPhase, viewable,
      needs_interaction: needs,
      auto_prompt: item.needs_interaction === true,
    };
    const stage = epochSeconds(item.stage_started_at);
    if (stage !== undefined) session.stage_started_at = stage;
    const phaseDeadline = epochSeconds(item.phase_deadline);
    if (phaseDeadline !== undefined) session.phase_deadline = phaseDeadline;
    const totalDeadline = epochSeconds(item.total_deadline);
    if (totalDeadline !== undefined) session.total_deadline = totalDeadline;
    const terminalReason = text(item.terminal_reason);
    if (terminalReason) session.terminal_reason = terminalReason;
    const terminalAt = epochSeconds(item.terminal_at);
    if (terminalAt !== undefined) session.terminal_at = terminalAt;
    const operationId = text(item.operation_id) || text(item.operationId);
    if (operationId) session.operation_id = operationId;
    const source = text(item.source);
    if (source) session.source = source;
    const period = text(item.period);
    if (period) session.period = period;
    const page = positivePage(item.page);
    if (page !== undefined) session.page = page;
    sessions.push(session);
  }
  return sessions;
}

function effectivePhase(session: ManualSession): BackendPhase {
  if (session.phase) return session.phase;
  return session.status;
}

export function isTerminalSession(session: ManualSession): boolean {
  const phaseValue = effectivePhase(session);
  return phaseValue === 'ended' || phaseValue === 'failed' || Boolean(session.terminal_reason);
}

export function sessionNeedsInteraction(session: ManualSession, nowMs: number): boolean {
  if (sessionPhase(session, nowMs) === 'expired' || isTerminalSession(session)) return false;
  if (typeof session.needs_interaction === 'boolean') return session.needs_interaction;
  return effectivePhase(session) === 'waiting';
}

export function sessionViewable(session: ManualSession, nowMs: number): boolean {
  if (sessionPhase(session, nowMs) === 'expired' || isTerminalSession(session)) return false;
  if (typeof session.viewable === 'boolean') return session.viewable;
  return effectivePhase(session) === 'waiting';
}

export function sessionAutoPrompt(session: ManualSession, nowMs: number): boolean {
  return session.auto_prompt === true && sessionNeedsInteraction(session, nowMs);
}

/** Explicit operator controls are offered only while a session is still active. */
export function sessionControllable(session: ManualSession, nowMs: number): boolean {
  const phaseValue = sessionPhase(session, nowMs);
  return phaseValue === 'opening' || phaseValue === 'waiting'
    || phaseValue === 'verifying' || phaseValue === 'expiring';
}

export function sessionControlPath(id: string, action: 'refresh' | 'extend'): string | null {
  return validSessionId(id) ? `${manualSessionsPath}/${id}/${action}` : null;
}

export function sessionPhase(session: ManualSession, nowMs: number): SessionPhase {
  const phaseValue = effectivePhase(session);
  if (phaseValue === 'failed') return 'failed';
  if (phaseValue === 'ended') return 'ended';
  if (session.terminal_reason) return 'ended';
  if (!(session.expires_at * 1000 > nowMs)) return 'expired';
  if (phaseValue === 'waiting' && session.needs_interaction !== false) {
    const deadline = session.phase_deadline ?? session.expires_at;
    if (deadline * 1000 - nowMs <= expirySoonMs) return 'expiring';
  }
  return phaseValue;
}

export const actionablePhase = (phase: SessionPhase) => phase === 'waiting' || phase === 'expiring';

/** Only a backend needs_interaction signal qualifies for automatic prompts. */
export function hasActionableSessions(sessions: readonly ManualSession[], nowMs: number) {
  return sessions.some(session => sessionNeedsInteraction(session, nowMs));
}

export function autoPromptSession(sessions: readonly ManualSession[], nowMs: number) {
  return sortSessions(sessions, nowMs).find(session => sessionAutoPrompt(session, nowMs)) ?? null;
}

export const phaseLabels: Record<SessionPhase, string> = {
  queued: '排队中',
  starting: '正在启动浏览器',
  opening: '正在打开浏览器',
  waiting: '等待手动验证',
  verifying: '正在恢复榜单',
  ready: '验证页面已就绪',
  ended: '验证已结束',
  failed: '验证失败',
  expiring: '即将过期',
  expired: '已过期',
  unknown: '状态未知',
};

export const phaseHints: Record<SessionPhase, string> = {
  queued: '等待空闲桌面，轮到后自动开始，不会占用其他会话的画面。',
  starting: '远程浏览器正在启动，就绪后可查看。',
  opening: '正在加载来源页面；可主动打开验证中心查看远程浏览器。',
  waiting: '可在远程浏览器中完成验证，或刷新页面、继续等待；原操作会自动继续。',
  verifying: '正在校验并恢复本轮榜单，完成后页面会自动更新。',
  ready: '验证页面已返回，正在恢复原操作。',
  ended: '本次验证已结束，具体结果以原操作日志为准。',
  failed: '本次验证未完成，旧榜单保持不变，可重试或跳过该来源。',
  expiring: '即将到等待上限，请尽快完成验证。',
  expired: '本次等待已超时，原操作会按失败继续处理。',
  unknown: '服务返回了未识别的会话状态。',
};

export const terminalReasonLabels: Record<string, string> = {
  done: '验证完成，原操作已继续',
  success: '验证完成，原操作已继续',
  cancelled: '已取消，仅结束此来源的验证',
  cancel: '已取消，仅结束此来源的验证',
  skipped: '已跳过，仅结束此来源的验证',
  expired: '已过期，原操作按超时处理',
  timeout: '等待超时，原操作按超时处理',
  stalled: '站点长时间停在验证页且没有可操作控件，验证失败',
  empty: '来源站返回空页面，验证失败',
  empty_stalled: '站点长时间没有返回页面内容，可能连接异常，验证失败',
  connection: '远程浏览器连接中断，验证失败',
  connection_lost: '远程浏览器连接中断，验证失败',
  disconnected: '远程浏览器连接中断，验证失败',
  navigation_failed: '远程浏览器无法打开来源站点，验证失败',
  browser_start: '远程浏览器启动失败，验证失败',
  browser_error: '远程浏览器启动或操作失败，验证失败',
  scope_closed: '任务已结束，本次验证已关闭',
  page_too_large: '来源页面过大，验证已停止',
  login: '来源站要求登录，验证失败',
  permission: '来源站权限受限，验证失败',
  redirect: '验证页跳转到其他网站，已停止',
  verify_failed: '验证未完成，旧榜单保持不变',
  failed: '验证失败，旧榜单保持不变',
  ended: '会话已结束，结果以原操作日志为准',
};

export function terminalReasonText(reason?: string, fallback = '会话已结束，结果以原操作日志为准') {
  const key = (reason || '').trim().toLowerCase();
  if (!key) return fallback;
  return terminalReasonLabels[key] ?? reason ?? fallback;
}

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
  expiring: 0, waiting: 0, ready: 1, verifying: 1, starting: 2, opening: 2, queued: 3,
  unknown: 4, ended: 5, failed: 5, expired: 6,
};

export function sortSessions(sessions: readonly ManualSession[], nowMs: number) {
  return [...sessions].sort((left, right) => {
    const delta = ranks[sessionPhase(left, nowMs)] - ranks[sessionPhase(right, nowMs)];
    return delta || left.expires_at - right.expires_at || left.id.localeCompare(right.id);
  });
}

export function badgeCount(sessions: readonly ManualSession[], nowMs: number) {
  return sessions.filter(session => {
    const phaseValue = sessionPhase(session, nowMs);
    return phaseValue !== 'expired' && phaseValue !== 'ended' && phaseValue !== 'failed';
  }).length;
}

export function firstActionable(sessions: readonly ManualSession[], nowMs: number) {
  return sortSessions(sessions, nowMs).find(session => sessionNeedsInteraction(session, nowMs)) ?? null;
}

export function firstViewable(sessions: readonly ManualSession[], nowMs: number) {
  return sortSessions(sessions, nowMs).find(session => sessionViewable(session, nowMs)) ?? null;
}

/**
 * Sessions needing interaction are worth two seconds; live-but-blocked ones
 * three; an idle queue is checked every fifteen. Hidden tabs stop polling.
 */
export function pollInterval(sessions: readonly ManualSession[], visible: boolean, nowMs = Date.now()) {
  if (!visible) return false;
  if (sessions.some(session => sessionNeedsInteraction(session, nowMs) || sessionViewable(session, nowMs))) return 2_000;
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
    autoconnect: 'true', resize: 'scale', reconnect: 'false',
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

function terminalEvent(session: ManualSession): { kind: ManualSessionEventKind; reason?: string } | null {
  const phaseValue = effectivePhase(session);
  const reason = (session.terminal_reason || '').trim();
  if (phaseValue !== 'ended' && phaseValue !== 'failed' && !reason) return null;
  const lowered = reason.toLowerCase();
  let kind: ManualSessionEventKind;
  if (lowered.includes('cancel') || lowered.includes('skip')) kind = 'cancelled';
  else if (lowered.includes('expire') || lowered.includes('timeout')) kind = 'expired';
  else if (lowered === 'done' || lowered === 'success' || lowered === 'ready' || lowered === 'completed') kind = 'done';
  else if (phaseValue === 'failed' || (reason && !['ended', 'unknown'].includes(lowered))) kind = 'failed';
  else kind = 'ended';
  return { kind, ...(reason ? { reason } : {}) };
}

/** Terminal events come from explicit backend state, never from a row disappearing. */
export function sessionEvents(
  previous: ReadonlyMap<string, ManualSession>,
  next: readonly ManualSession[],
  nowMs: number,
  cancelled: ReadonlySet<string>,
): ManualSessionEvent[] {
  const live = new Map(next.map(session => [session.id, session]));
  const events: ManualSessionEvent[] = [];
  const emitted = new Set<string>();
  for (const [id, session] of previous) {
    const current = live.get(id);
    if (current) {
      const before = terminalEvent(session);
      const after = terminalEvent(current);
      if (!before && after) {
        events.push({ id, session: current, kind: after.kind, ...(after.reason ? { reason: after.reason } : {}), at: nowMs });
        emitted.add(id);
      }
      continue;
    }
    if (cancelled.has(id)) {
      events.push({ id, session, kind: 'cancelled', reason: 'cancelled', at: nowMs });
      emitted.add(id);
      continue;
    }
    const terminal = terminalEvent(session);
    if (terminal) {
      events.push({ id, session, kind: terminal.kind, ...(terminal.reason ? { reason: terminal.reason } : {}), at: nowMs });
      emitted.add(id);
      continue;
    }
    if (session.expires_at * 1000 <= nowMs) {
      events.push({ id, session, kind: 'expired', reason: 'expired', at: nowMs });
      emitted.add(id);
    }
    // An unexpired row that vanished without backend terminal state is unknown;
    // do not invent "ended" or "done".
  }
  for (const session of next) {
    if (emitted.has(session.id) || previous.has(session.id)) continue;
    const terminal = terminalEvent(session);
    if (terminal) {
      events.push({ id: session.id, session, kind: terminal.kind,
        ...(terminal.reason ? { reason: terminal.reason } : {}), at: nowMs });
    }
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
  if (phase === 'opening' || phase === 'starting') return '查看进度';
  if (phase === 'ended' || phase === 'failed' || phase === 'expired') return '查看结果';
  return '查看';
}

export const eventLabels: Record<ManualSessionEventKind, string> = {
  expired: '已过期，原操作按超时处理',
  ended: '会话已结束，结果以原操作日志为准',
  cancelled: '已跳过，仅结束此来源的验证',
  failed: '验证失败，旧榜单保持不变',
  done: '验证完成，原操作已继续',
};

export function sessionSnapshot(sessions: readonly ManualSession[]) {
  return new Map(sessions.map(session => [session.id, session]));
}
