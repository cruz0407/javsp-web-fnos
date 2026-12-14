import {
  sessionNeedsInteraction, sessionViewable, type ManualSession,
} from '../manual-verification/model.ts';

/** Task-scoped manual verification: the browser session belongs to one task scope. */
export type VerificationSession = {
  id: string; scope: string; host: string; status: 'queued' | 'opening' | 'waiting' | string;
  /** Epoch seconds, as returned by GET /api/manual-browser. */
  expires_at: number;
  phase?: ManualSession['phase'];
  viewable?: boolean;
  needs_interaction?: boolean;
  terminal_reason?: string;
};
export type SessionList = { sessions: VerificationSession[] };
export type ManualVerification = {
  supported: boolean; reason?: string; enabled: boolean; timeout: number; hint?: string;
};

export const SESSIONS_PATH = '/api/manual-browser';
const STATUS_RANK: Record<string, number> = { waiting: 0, opening: 1, queued: 2 };

/** One task can queue two page requests; show the one the operator can actually take over. */
export function scopedSession(sessions: VerificationSession[] | undefined, scope: string): VerificationSession | null {
  let best: VerificationSession | null = null;
  let bestRank = 99;
  const now = Date.now();
  for (const session of sessions ?? []) {
    if (session.scope !== scope) continue;
    const asManual = session as unknown as ManualSession;
    const rank = sessionNeedsInteraction(asManual, now) ? 0
      : sessionViewable(asManual, now) ? 1
        : (STATUS_RANK[session.status] ?? 4);
    if (!best || rank < bestRank) {
      best = session;
      bestRank = rank;
    }
  }
  return best;
}

export function statusLabel(status: string) {
  return status === 'waiting' ? '等待人工验证'
    : status === 'opening' ? '正在打开浏览器'
      : status === 'starting' ? '正在启动浏览器'
        : status === 'verifying' ? '正在恢复榜单'
          : status === 'ready' ? '验证页面已就绪'
            : status === 'queued' ? '等待其他验证结束' : '验证状态未知';
}

export function remainingSeconds(expiresAt: number, now = Date.now()) {
  if (!Number.isFinite(expiresAt)) return 0;
  return Math.max(0, Math.ceil(expiresAt - now / 1000));
}

export function countdown(seconds: number) {
  const safe = Math.max(0, Math.floor(seconds));
  return `${Math.floor(safe / 60)}:${String(safe % 60).padStart(2, '0')}`;
}

/** noVNC is mounted by server.py at /google-browser; the session id is the only variable part. */
export function desktopUrl(sessionId: string) {
  if (!/^[A-Za-z0-9_-]+$/.test(sessionId)) throw Error('验证会话无效');
  return `/google-browser/vnc.html?autoconnect=true&resize=scale&path=${encodeURIComponent(`/api/manual-browser/${sessionId}/desktop`)}`;
}

export function skipPath(sessionId: string) {
  return `${SESSIONS_PATH}/${encodeURIComponent(sessionId)}`;
}

/**
 * Copy for the task panel. A vanished page or a skipped session only ends this
 * source's wait; success is still the scrape result that parsed and wrote the film.
 */
export function verificationNotice(task: { task_type?: string; manual_verification?: ManualVerification }) {
  const state = task.manual_verification;
  if (!state) return null;
  if (!state.supported) return state.reason ? { tone: 'info' as const, text: state.reason } : null;
  if (!state.enabled) {
    return { tone: 'info' as const, text: `${state.hint || '预设未开启人工验证。'} 本任务沿用创建时的预设，不会自动改写。` };
  }
  return null;
}

export function sessionOutcome(status: string) {
  return status === 'waiting'
    ? '页面消失或会话结束不代表刮削成功，任务会按实际同片解析与写入继续判定。'
    : '';
}

/** Refresh the task once when its scoped wait disappears, never on first mount. */
export function sessionEnded(previousId: string | null, currentId: string | null) {
  return Boolean(previousId && !currentId);
}
