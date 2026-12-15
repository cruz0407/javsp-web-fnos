import { Clock, ExternalLink, RefreshCw, ShieldAlert, SkipForward } from 'lucide-react';
import {
  actionLabel, countdownText, eventLabels, operationLabel, phaseHints, phaseLabels, redactHost,
  sessionControllable, sessionPhase, sortSessions, terminalReasonText,
  type ManualSession, type ManualSessionEvent,
} from './model';

export type ManualSessionListProps = {
  sessions: readonly ManualSession[];
  events: readonly ManualSessionEvent[];
  now: number;
  selected: string | null;
  privacy: boolean;
  labels?: Readonly<Record<string, string>>;
  busyId?: string | null;
  refreshingId?: string | null;
  extendingId?: string | null;
  confirmId?: string | null;
  error?: string;
  onOpen: (id: string) => void;
  onRefresh: (id: string) => void;
  onExtend: (id: string) => void;
  onSkip: (id: string) => void;
  onConfirmSkip: (id: string) => void;
  onCancelSkip: () => void;
  onDismiss: (id: string) => void;
};

/** Presentational list shared by the center and component tests. */
export function ManualSessionList(props: ManualSessionListProps) {
  const { sessions, events, now, selected, privacy, labels, busyId, refreshingId, extendingId,
    confirmId, error } = props;
  if (!sessions.length && !events.length) {
    return <section className="manual-verification-empty" role="status">
      <ShieldAlert size={22} aria-hidden />
      <h3>当前没有待处理的人工验证</h3>
      <p>后台每 15 秒检查一次；回到本页或点击刷新会立即查询。没有会话时不会连接远程桌面。</p>
    </section>;
  }
  const ordered = sortSessions(sessions, now);
  return <div className="manual-verification-side">
    {error && <p className="manual-verification-error" role="alert">{error}</p>}
    {ordered.length > 0 && <ul className="manual-verification-list" aria-label="待处理的人工验证">
      {ordered.map(session => {
        const phase = sessionPhase(session, now);
        const expiring = phase === 'expiring';
        return <li key={session.id} className={`manual-verification-row${session.id === selected ? ' selected' : ''}`}>
          <div className="manual-verification-row-main">
            <span className={`manual-verification-phase phase-${phase}`}>{phaseLabels[phase]}</span>
            <strong>{redactHost(session.host, privacy)}</strong>
            <small>{operationLabel(session.scope, labels)}</small>
          </div>
          <div className="manual-verification-row-time">
            <Clock size={14} aria-hidden />
            <time aria-label={`剩余 ${countdownText(session.expires_at, now)}`}>
              {countdownText(session.expires_at, now)}
            </time>
          </div>
          <p className="manual-verification-row-hint">{phase === 'failed' || phase === 'ended'
            ? terminalReasonText(session.terminal_reason, phaseHints[phase]) : phaseHints[phase]}</p>
          <div className="manual-verification-row-actions">
            <button type="button" className={`button${expiring ? ' primary' : ''}`} disabled={phase === 'expired' || phase === 'unknown'}
              onClick={() => props.onOpen(session.id)}>
              <ExternalLink size={15} aria-hidden />{actionLabel(phase)}
            </button>
            {sessionControllable(session, now) && <>
              <button type="button" className="button" disabled={busyId === session.id || refreshingId === session.id}
                onClick={() => props.onRefresh(session.id)}>
                <RefreshCw size={15} aria-hidden />{refreshingId === session.id ? '刷新中…' : '刷新页面'}
              </button>
              <button type="button" className="button" disabled={busyId === session.id || extendingId === session.id}
                onClick={() => props.onExtend(session.id)}>
                <Clock size={15} aria-hidden />{extendingId === session.id ? '延长中…' : '继续等待'}
              </button>
            </>}
            {phase !== 'expired' && phase !== 'unknown' && phase !== 'ended' && phase !== 'failed' &&
              <button type="button" className="button" disabled={busyId === session.id}
                aria-label={`跳过 ${redactHost(session.host, privacy)} 的人工验证`} onClick={() => props.onSkip(session.id)}>
                <SkipForward size={15} aria-hidden />跳过此来源
              </button>}
          </div>
          {confirmId === session.id && <div className="manual-verification-confirm" role="alert">
            <p>跳过只结束这一个来源的人工验证，其他任务和其他来源会继续；原操作按失败继续。</p>
            <div>
              <button type="button" className="button primary" disabled={busyId === session.id} onClick={() => props.onConfirmSkip(session.id)}>
                确认跳过
              </button>
              <button type="button" className="button" onClick={props.onCancelSkip}>保留</button>
            </div>
          </div>}
        </li>;
      })}
    </ul>}
    {events.length > 0 && <ul className="manual-verification-events" aria-label="已结束的人工验证">
      {events.map(event => <li key={event.id} className={`event-${event.kind}`}>
        <div><strong>{redactHost(event.session.host, privacy)}</strong><small>{operationLabel(event.session.scope, labels)}</small></div>
        <span>{event.reason ? terminalReasonText(event.reason, eventLabels[event.kind]) : eventLabels[event.kind]}</span>
        <button type="button" className="button" onClick={() => props.onDismiss(event.id)}>知道了</button>
      </li>)}
    </ul>}
  </div>;
}