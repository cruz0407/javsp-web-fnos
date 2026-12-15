import { useEffect, useMemo, useRef, useState } from 'react';
import { AlertTriangle, RefreshCw, ShieldAlert, X } from 'lucide-react';
import { usePrivacyMode } from '../../privacy';
import { ManualDesktopFrame } from './ManualDesktopFrame';
import { ManualSessionList } from './ManualSessionList';
import { useAdminSession, useManualSessions, useNow, useSkipManualSession } from './hooks';
import {
  autoPromptSession, badgeCount, firstActionable, firstViewable, hasActionableSessions, isTerminalSession,
  phaseHints, phaseLabels, sessionEvents, sessionPhase, sessionSnapshot, sessionViewable,
  terminalReasonText, validSessionId,
} from './model';
import {
  addManualSessionEvents, dismissManualSessionEvent, manualVerificationOpenEvent,
  minimizeManualVerification, openManualVerification, pruneManualSessionEvents,
  reconnectManualDesktop, restoreManualVerificationPanel, selectManualSession,
  useManualVerificationState,
} from './store';
import './manual-verification.css';

/**
 * Admin-only verification center: one shared poller, one badge and a dialog
 * whose desktop iframe exists only while a viewable session is selected.
 * Mount once in Layout; C/D add ManualVerificationButton entries.
 */
export function ManualVerificationCenter({ isAdmin: adminProp, labels }: {
  isAdmin?: boolean;
  labels?: Readonly<Record<string, string>>;
}) {
  const cachedAdmin = useAdminSession();
  const isAdmin = adminProp ?? cachedAdmin;
  const query = useManualSessions(isAdmin, true);
  const sessions = useMemo(() => query.data ?? [], [query.data]);
  const state = useManualVerificationState();
  const [privacy] = usePrivacyMode();
  const skip = useSkipManualSession();
  const [confirmId, setConfirmId] = useState<string | null>(null);
  const dialog = useRef<HTMLDialogElement>(null);
  const previous = useRef(sessionSnapshot([]));
  const prompted = useRef(new Set<string>());
  const now = useNow(sessions.length ? 1_000 : 0);
  const count = badgeCount(sessions, now);
  const scopeLabels = useMemo(() => ({ ...state.scopeLabels, ...labels }), [state.scopeLabels, labels]);

  // Restore an open panel after a reload only when a session really waits for the operator.
  useEffect(() => {
    if (!query.isSuccess) return;
    restoreManualVerificationPanel(hasActionableSessions(sessions, now));
  }, [query.isSuccess, sessions, now]);

  // Automatic popup is reserved for backend needs_interaction sessions.
  useEffect(() => {
    if (!query.isSuccess || state.open) return;
    const target = autoPromptSession(sessions, now);
    if (!target || prompted.current.has(target.id)) return;
    prompted.current.add(target.id);
    openManualVerification(target.id);
  }, [query.isSuccess, sessions, state.open, now]);

  // Classify backend terminal rows and explicit cancellations; disappearing rows
  // are never guessed as ended.
  useEffect(() => {
    if (!query.isSuccess || query.isError) return;
    const fresh = sessionEvents(previous.current, sessions, Date.now(), state.cancelled);
    if (fresh.length) addManualSessionEvents(fresh, Date.now());
    previous.current = sessionSnapshot(sessions);
  }, [sessions, query.isSuccess, query.isError, state.cancelled]);

  useEffect(() => {
    if (!state.events.length) return;
    const timer = setInterval(() => pruneManualSessionEvents(Date.now()), 15_000);
    return () => clearInterval(timer);
  }, [state.events.length]);

  useEffect(() => {
    const element = dialog.current;
    if (!element) return;
    if (state.open && !element.open) {
      element.showModal();
      element.scrollTop = 0;
    }
    if (!state.open && element.open) element.close();
  }, [state.open]);

  // Android/browser Back collapses the panel instead of leaving the page.
  useEffect(() => {
    if (!state.open) return;
    window.history.pushState({ ...window.history.state, manualVerification: Date.now() }, '');
    let current = true;
    function back() {
      if (!current) return;
      current = false;
      minimizeManualVerification();
    }
    window.addEventListener('popstate', back);
    return () => {
      window.removeEventListener('popstate', back);
      if (current) {
        current = false;
        window.history.back();
      }
    };
  }, [state.open]);

  useEffect(() => {
    function fromPage(event: Event) {
      const sessionId = (event as CustomEvent<{ session_id?: unknown }>).detail?.session_id;
      if (!validSessionId(sessionId)) return;
      selectManualSession(sessionId);
      openManualVerification(sessionId);
      void query.refetch();
    }
    window.addEventListener(manualVerificationOpenEvent, fromPage);
    return () => window.removeEventListener(manualVerificationOpenEvent, fromPage);
  }, [query.refetch]);

  useEffect(() => {
    if (!state.open) setConfirmId(null);
  }, [state.open]);

  useEffect(() => {
    if (!state.open || state.selected) return;
    const next = firstActionable(sessions, now) ?? firstViewable(sessions, now);
    if (next) selectManualSession(next.id);
  }, [state.open, state.selected, sessions, now]);

  if (!isAdmin) return null;
  const selected = sessions.find(session => session.id === state.selected) ?? null;
  const selectedPhase = selected ? sessionPhase(selected, now) : null;
  const desktopActive = selected ? sessionViewable(selected, now) : false;
  const failure = query.isError ? `状态刷新失败：${query.error instanceof Error ? query.error.message : '请稍后重试。'}` : '';
  const visible = count > 0 || state.open || state.events.length > 0 || Boolean(failure);

  function open(id?: string) {
    setConfirmId(null);
    openManualVerification(id);
    void query.refetch();
  }

  function confirmSkip(id: string) {
    skip.mutate(id, { onSuccess: () => setConfirmId(null) });
  }

  const placeholderCopy = selected && selectedPhase
    ? isTerminalSession(selected)
      ? terminalReasonText(selected.terminal_reason, phaseHints[selectedPhase])
      : phaseHints[selectedPhase]
    : '只有可查看或等待手动验证的会话会连接远程桌面；没有任务时不会请求 noVNC 或 WebSocket。';

  return <>
    {visible && <button type="button" className={`manual-verification-badge${count ? ' active' : ''}`}
      aria-haspopup="dialog" aria-expanded={state.open} onClick={() => open((firstActionable(sessions, now) ?? firstViewable(sessions, now))?.id ?? undefined)}>
      <ShieldAlert size={17} aria-hidden />
      <span>人工验证</span>
      <strong aria-label={count ? `${count} 项待处理` : '没有待处理项'}>{failure ? '!' : count}</strong>
    </button>}
    <dialog ref={dialog} className="manual-verification-dialog" aria-labelledby="manual-verification-title"
      onCancel={event => { event.preventDefault(); minimizeManualVerification(); }}
      onClick={event => { if (event.target === dialog.current) minimizeManualVerification(); }}>
      <header className="manual-verification-head">
        <div>
          <h2 id="manual-verification-title">人工验证中心</h2>
          <p>在容器远程浏览器中完成验证后，原操作会自动继续。关闭或最小化面板不会取消验证。</p>
        </div>
        <div className="manual-verification-tools">
          <button type="button" className="button" onClick={() => void query.refetch()} disabled={query.isFetching}>
            <RefreshCw size={15} aria-hidden />{query.isFetching ? '刷新中…' : '刷新'}
          </button>
          <button type="button" className="button" onClick={minimizeManualVerification}>
            <X size={15} aria-hidden />最小化
          </button>
        </div>
      </header>
      <p className="sr-only" aria-live="polite">{count ? `${count} 项请求人工验证` : '没有待处理的人工验证'}</p>
      {failure && <div className="manual-verification-banner" role="alert">
        <AlertTriangle size={16} aria-hidden />
        <span>{failure}</span>
        <button type="button" className="button" onClick={() => void query.refetch()} disabled={query.isFetching}>重试</button>
      </div>}
      <div className="manual-verification-body">
        <ManualSessionList
          sessions={sessions} events={state.events} now={now} selected={state.selected} privacy={privacy}
          labels={scopeLabels} busyId={skip.isPending ? skip.variables : null} confirmId={confirmId}
          error={skip.isError ? `跳过失败：${skip.error instanceof Error ? skip.error.message : '请稍后重试。'}` : ''}
          onOpen={id => { selectManualSession(id); open(id); }}
          onSkip={setConfirmId}
          onConfirmSkip={confirmSkip}
          onCancelSkip={() => setConfirmId(null)}
          onDismiss={id => dismissManualSessionEvent(id, Date.now())}
        />
        <section className="manual-verification-desktop" aria-label="远程浏览器">
          {state.open && selected && selectedPhase && desktopActive
            ? <ManualDesktopFrame key={`${selected.id}:${state.reconnectToken}`} sessionId={selected.id} active
                reconnectToken={state.reconnectToken} onReconnect={reconnectManualDesktop} />
            : <div className="manual-verification-placeholder">
              <ShieldAlert size={24} aria-hidden />
              <h3>{selected && selectedPhase ? phaseLabels[selectedPhase] : '选择一个等待中的会话'}</h3>
              <p>{placeholderCopy}</p>
            </div>}
        </section>
      </div>
      <footer className="manual-verification-foot">
        <span>同一时间只连接一个远程桌面；切换会话会自动断开上一个。</span>
        <span>令牌、Cookie 与完整页面地址不会显示在此面板。</span>
      </footer>
    </dialog>
  </>;
}
