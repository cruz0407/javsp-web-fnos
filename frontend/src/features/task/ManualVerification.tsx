import { useEffect, useMemo, useRef, useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { errorMessage, request } from '../../api';
import { activeTask, useApi } from '../../query';
import type { Task, User } from '../../types';
import { Button } from '../../ui';
import { ManualDesktopFrame } from '../manual-verification/ManualDesktopFrame';
import {
  isTerminalSession, parseSessions, phaseLabels, sessionNeedsInteraction, sessionPhase, sessionViewable,
  terminalReasonText, type ManualSession,
} from '../manual-verification/model';
import {
  SESSIONS_PATH, countdown, remainingSeconds, scopedSession, sessionEnded, sessionOutcome,
  skipPath, statusLabel, verificationNotice,
} from './manual-verification';
import type { SessionList, VerificationSession } from './manual-verification';

/** Inline entry for a running scrape task; the global center (B) owns the site-wide list. */
export function ManualVerificationPanel({ task, refresh }: { task: Task; refresh: () => unknown }) {
  const me = useApi<User>('/api/auth/me');
  const admin = me.data?.role === 'admin';
  const notice = verificationNotice(task);
  const watching = admin && Boolean(task.manual_verification?.supported && task.manual_verification.enabled) && activeTask(task);
  const sessions = useApi<SessionList | unknown>(watching ? SESSIONS_PATH : null, () => 2000);
  const parsed = useMemo<ManualSession[]>(() => parseSessions(sessions.data), [sessions.data]);
  const session = useMemo(() => {
    if (!watching) return null;
    const scoped = scopedSession(parsed as unknown as VerificationSession[], task.id);
    return scoped ? parsed.find(item => item.id === scoped.id) ?? null : null;
  }, [parsed, task.id, watching]);
  const [open, setOpen] = useState(false);
  const [reconnectToken, setReconnectToken] = useState(0);
  const dialog = useRef<HTMLDialogElement>(null);
  const previousSession = useRef<string | null>(null);
  const refreshedSessions = useRef(new Set<string>());
  useEffect(() => {
    const current = session?.id ?? null;
    if (session && isTerminalSession(session) && !refreshedSessions.current.has(current!)) {
      refreshedSessions.current.add(current!);
      void refresh();
    }
    if (sessionEnded(previousSession.current, current)
        && !refreshedSessions.current.has(previousSession.current!)) {
      refreshedSessions.current.add(previousSession.current!);
      void refresh();
    }
    previousSession.current = current;
  }, [refresh, session]);
  const [, tick] = useState(0);
  const skip = useMutation({
    mutationFn: (id: string) => request(skipPath(id), { method: 'DELETE' }),
    onSettled: () => { void sessions.refetch(); void refresh(); },
  });

  useEffect(() => {
    if (!session) return;
    const timer = setInterval(() => tick(value => value + 1), 1000);
    return () => clearInterval(timer);
  }, [session?.id]);

  const now = Date.now();
  const viewable = session ? sessionViewable(session, now) : false;
  const terminal = session ? isTerminalSession(session) : false;
  const phase = session ? sessionPhase(session, now) : null;
  const needsInteraction = session ? sessionNeedsInteraction(session, now) : false;

  useEffect(() => {
    const element = dialog.current;
    if (!element) return;
    if (session && viewable && open && !element.open) element.showModal();
    if ((!session || !viewable || !open) && element.open) element.close();
  }, [session, viewable, open]);

  if (!notice && !session && !skip.isError) return null;
  const remaining = session ? remainingSeconds(session.expires_at, now) : 0;
  return <section className="manual-verify" aria-label="人工验证">
    {session && <>
      <p className="notice info" role="status">
        <strong>{phase ? phaseLabels[phase] : statusLabel(session.status)}</strong>{' '}
        <code>{session.host}</code>{remaining ? ` · 剩 ${countdown(remaining)}` : ' · 等待任务收回'}
        {needsInteraction && ' · 需要人工操作'}
      </p>
      <div className="actions">
        {admin && session && viewable && <Button onClick={() => setOpen(true)}>打开验证窗口</Button>}
        {admin && phase !== 'expired' && <Button disabled={skip.isPending} onClick={() => skip.mutate(session.id)}>
          {skip.isPending ? '正在跳过…' : '跳过本站验证'}
        </Button>}
      </div>
      {terminal && <p className="film-note" role="status">
        {terminalReasonText(session.terminal_reason, '本次验证已结束，结果以任务实际解析与写入为准。')}
      </p>}
      <p className="film-note">等待期间其他来源继续；跳过只影响 <code>{session.host}</code>，不会停止任务。{sessionOutcome(session.status)}</p>
    </>}
    {notice && <p className="film-note">{notice.text}{notice.tone === 'info' && task.manual_verification?.supported && !task.manual_verification.enabled && admin &&
      <> <a href="/presets">打开预设设置</a></>}</p>}
    {skip.isError && <p className="error-text" role="alert">{errorMessage(skip.error)}</p>}
    {admin && <dialog ref={dialog} className="manual-verify-dialog" aria-label="站点人工验证"
      onCancel={event => { event.preventDefault(); setOpen(false); }}>
      <div className="section-heading"><div><h3>站点人工验证</h3><small>关闭窗口不会取消验证；可稍后重新打开。</small></div>
        <Button onClick={() => setOpen(false)}>关闭窗口</Button></div>
      {open && session && viewable &&
        <ManualDesktopFrame key={`${session.id}:${reconnectToken}`} sessionId={session.id} active
          reconnectToken={reconnectToken} onReconnect={() => setReconnectToken(value => value + 1)} />}
    </dialog>}
  </section>;
}
