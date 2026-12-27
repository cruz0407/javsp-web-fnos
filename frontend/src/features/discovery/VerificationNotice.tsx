import { useMutation, useQueryClient } from '@tanstack/react-query';
import { ShieldAlert } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { ApiError, errorMessage, post, request } from '../../api';
import { useApi } from '../../query';
import type { RankingVerification, RankingVerificationInfo, User } from '../../types';
import { Button, Modal } from '../../ui';
import {
  broadcastRankingVerification, forgetRankingVerification,
  operationFromRecord, recordMatchesOperation, rememberRankingWait,
  startRankingVerificationOnce, storedRankingWait, subscribeRankingVerification,
  verificationPage, type VerificationOperation,
} from './recovery';

export type VerificationRecord = RankingVerification & {
  operation_id?: string;
  page?: number;
  target_page?: number;
  import_scope?: string;
  phase?: string;
  viewable?: boolean;
  needs_interaction?: boolean;
  terminal_reason?: string;
  error_detail?: string;
  session?: {
    phase?: string; viewable?: boolean; needs_interaction?: boolean;
    terminal_reason?: string; session_id?: string; id?: string;
  };
};

type Outcome = {
  kind: 'done' | 'cancelled' | 'expired' | 'failed' | 'unknown';
  reason: string;
};

const terminalStates = new Set(['done', 'expired', 'cancelled', 'failed']);

const failureReasons: Record<string, string> = {
  stalled: '站点一直停在验证页，没有可操作控件，验证失败。',
  empty_stalled: '站点长时间没有返回页面内容，可能连接异常，验证失败。',
  connection: '远程浏览器连接中断，验证失败。',
  connection_lost: '远程浏览器连接中断，验证失败。',
  disconnected: '远程浏览器连接中断，验证失败。',
  navigation_failed: '远程浏览器无法打开来源站点，验证失败。',
  timeout: '验证等待超时，旧榜单保持不变。',
  expired: '验证等待已超时，旧榜单保持不变。',
  login: '来源站要求登录，验证失败；旧榜单保持不变。',
  empty: '来源站返回空页面，验证失败；旧榜单保持不变。',
  browser_start: '远程浏览器启动失败，旧榜单保持不变。',
  browser_error: '远程浏览器启动或操作失败，旧榜单保持不变。',
  redirect: '验证页跳转到其他网站，已停止；旧榜单保持不变。',
  permission: '来源站权限受限，验证失败；旧榜单保持不变。',
  verify_failed: '验证未完成，旧榜单保持不变。',
  cancelled: '验证已取消，旧榜单保持不变。',
  cancel: '验证已取消，旧榜单保持不变。',
};

function textOf(value: unknown) {
  return typeof value === 'string' ? value.trim() : '';
}

function recordState(record?: VerificationRecord) {
  return textOf(record?.state);
}

function recordPhase(record?: VerificationRecord): string {
  const explicit = textOf(record?.phase) || textOf(record?.session?.phase);
  if (explicit) return explicit;
  const state = recordState(record);
  if (state === 'starting') return 'starting';
  if (state === 'waiting') return 'waiting';
  // Legacy records use "verifying" while the operator is still interacting;
  // v2 records carry an explicit phase/session signal for the restore stage.
  if (state === 'verifying') return 'waiting';
  if (state === 'done') return 'ready';
  if (terminalStates.has(state)) return state;
  return 'opening';
}

function recordTerminalKind(record?: VerificationRecord): Outcome['kind'] | null {
  const state = recordState(record);
  const phase = textOf(record?.phase) || textOf(record?.session?.phase);
  if (state === 'done') return 'done';
  if (state === 'expired') return 'expired';
  if (state === 'cancelled') return 'cancelled';
  if (state === 'failed') return 'failed';
  if (phase === 'failed' || phase === 'ended') {
    const reason = textOf(record?.terminal_reason).toLowerCase();
    if (reason.includes('cancel') || reason.includes('skip')) return 'cancelled';
    if (reason.includes('expire') || reason.includes('timeout')) return 'expired';
    if (reason === 'done' || reason === 'success') return 'done';
    return 'failed';
  }
  return null;
}

function recordReason(record?: VerificationRecord): string {
  const reason = textOf(record?.terminal_reason) || textOf(record?.session?.terminal_reason)
    || textOf(record?.error_code);
  const error = textOf(record?.error) || textOf(record?.error_detail);
  const mapped = reason ? failureReasons[reason.toLowerCase()] : '';
  if (mapped) return mapped;
  if (error) return error;
  const state = recordState(record);
  if (state === 'expired') return '验证等待已超时，旧榜单保持不变。';
  if (state === 'cancelled') return '验证已取消，旧榜单保持不变。';
  if (state === 'failed') return '验证未完成，旧榜单保持不变。';
  return '验证未完成，旧榜单保持不变。';
}

function recordViewable(record?: VerificationRecord) {
  if (typeof record?.viewable === 'boolean') return record.viewable;
  if (typeof record?.session?.viewable === 'boolean') return record.session.viewable;
  const state = recordState(record);
  return state === 'waiting' || state === 'verifying';
}

function recordNeedsInteraction(record?: VerificationRecord) {
  if (typeof record?.needs_interaction === 'boolean') return record.needs_interaction;
  if (typeof record?.session?.needs_interaction === 'boolean') return record.session.needs_interaction;
  const state = recordState(record);
  return state === 'waiting' || state === 'verifying';
}

function sessionIdOf(record?: VerificationRecord) {
  return textOf(record?.session_id) || textOf(record?.session?.session_id) || textOf(record?.session?.id);
}

function tabId() {
  const key = 'javsp-web.tab-id';
  try {
    const existing = sessionStorage.getItem(key);
    if (existing) return existing;
    const fresh = `tab-${Math.random().toString(36).slice(2)}`;
    sessionStorage.setItem(key, fresh);
    return fresh;
  } catch { return `tab-${Math.random().toString(36).slice(2)}`; }
}

function verificationInfoRecord(info: RankingVerificationInfo): Record<string, unknown> {
  // SAFETY: RankingVerificationInfo is a plain JSON object from the discovery API.
  return info as unknown as Record<string, unknown>;
}

/**
 * Discovery owns the challenge notice, operation correlation and the hand-off
 * to the shared manual-verification center. Recovery succeeds only when the
 * new round's items are actually rendered by Explore.
 */
export default function VerificationNotice({ info, onDone, promptAt, inline = false }: {
  info: RankingVerificationInfo;
  promptAt: number;
  onDone: (operation: VerificationOperation, record?: VerificationRecord) => void;
  /** A cached board stays visible; only a compact takeover entry is added. */
  inline?: boolean;
}) {
  const cache = useQueryClient();
  const user = cache.getQueryData<User>(['session']);
  const admin = user?.role === 'admin';
  const infoRecord = verificationInfoRecord(info);
  const page = verificationPage(infoRecord, 1);
  const auto = Boolean(info.auto);
  const infoId = textOf(infoRecord.id);
  const owner = useRef(tabId()).current;
  const cancelledRef = useRef('');
  const handledRef = useRef(new Set<string>());
  const [wait, setWait] = useState<VerificationOperation | null>(() => {
    if (!admin) return null;
    const adopted = operationFromRecord(infoRecord, { source: info.source, period: info.period, page });
    return adopted ?? storedRankingWait(info.source, info.period, page);
  });
  const [outcome, setOutcome] = useState<Outcome | null>(null);
  const waitRef = useRef<VerificationOperation | null>(wait);
  waitRef.current = wait;

  // Only a fresh explicit refresh prompts automatically; a cached challenge
  // keeps its entry without interrupting a read or reopening after dismissal.
  const [confirming, setConfirming] = useState(false);
  const [declined, setDeclined] = useState(false);
  useEffect(() => {
    if (promptAt && !waitRef.current) setConfirming(true);
  }, [promptAt]);
  useEffect(() => {
    if (wait) { setConfirming(false); setDeclined(false); }
  }, [wait]);

  // Adopt a session previously confirmed here or in another tab.
  useEffect(() => {
    if (!admin || !infoId || waitRef.current) return;
    const adopted = operationFromRecord(infoRecord, { source: info.source, period: info.period, page });
    if (!adopted || adopted.id !== infoId) return;
    setOutcome(null);
    setWait(adopted);
  }, [admin, infoId, info.source, info.period, page]);

  useEffect(() => {
    if (!admin || !wait) return;
    rememberRankingWait(wait);
  }, [admin, wait]);

  const start = useMutation({
    mutationFn: () => startRankingVerificationOnce(
      info.source, info.period, page,
      () => post<VerificationRecord>('/api/discovery/rankings/verification', {
        source: info.source, period: info.period, confirmed: true,
      }),
      owner,
    ),
    onSuccess: result => {
      setOutcome(null);
      setWait(result.wait);
      if (result.wait.operation_id) {
        rememberRankingWait(result.wait);
      }
    },
  });
  const status = useApi<VerificationRecord>(
    admin && wait ? `/api/discovery/rankings/verification/${encodeURIComponent(wait.id)}` : null,
    value => recordTerminalKind(value) ? false : 500,
  );
  const cancel = useMutation({
    mutationFn: () => {
      if (!wait) return Promise.reject(new Error('没有可取消的验证'));
      cancelledRef.current = wait.id;
      return request<VerificationRecord>(`/api/discovery/rankings/verification/${encodeURIComponent(wait.id)}`, {
        method: 'DELETE',
      });
    },
    onSuccess: () => {
      const current = waitRef.current;
      if (!current) return;
      forgetRankingVerification(info.source, info.period, current.id, current.page);
      broadcastRankingVerification('cancel', current);
      setWait(null);
      setOutcome({ kind: 'cancelled', reason: failureReasons.cancelled });
    },
    onError: () => { cancelledRef.current = ''; },
  });

  // Other tabs share the same board operation instead of creating another one.
  useEffect(() => {
    if (!admin) return;
    return subscribeRankingVerification(event => {
      const incoming = event.wait;
      if (incoming.source !== info.source || incoming.period !== info.period || incoming.page !== page) return;
      const current = waitRef.current;
      if (event.type === 'wait') {
        if (!current || current.id !== incoming.id) {
          setWait(incoming);
          setOutcome(null);
        }
        return;
      }
      if (!current && event.type === 'cancel') {
        setOutcome({ kind: 'cancelled', reason: failureReasons.cancelled });
        return;
      }
      if (!current || current.id !== incoming.id) return;
      if (event.type === 'cancel') {
        if (cancelledRef.current === current.id) {
          setWait(null);
          return;
        }
        forgetRankingVerification(info.source, info.period, current.id, current.page);
        setWait(null);
        setOutcome({ kind: 'cancelled', reason: failureReasons.cancelled });
        return;
      }
      if (event.type === 'done') {
        if (!finish(current, incoming, null)) return;
      }
    });
  }, [admin, info.period, info.source, page, onDone]);

  function finish(operation: VerificationOperation, latest: VerificationOperation, record: VerificationRecord | null) {
    const key = `${operation.id}:${operation.operation_id}`;
    if (handledRef.current.has(key)) return false;
    if (cancelledRef.current === operation.id) return false;
    handledRef.current.add(key);
    forgetRankingVerification(info.source, info.period, operation.id, operation.page);
    const merged: VerificationOperation = {
      ...operation,
      ...latest,
      source: info.source,
      period: info.period,
      page,
      started_at: operation.started_at || latest.started_at,
      ...(record?.import_scope ? { import_scope: record.import_scope } : {}),
      ...(latest.import_scope ? { import_scope: latest.import_scope } : {}),
    };
    setOutcome({ kind: 'done', reason: '验证完成，正在恢复本轮榜单…' });
    broadcastRankingVerification('done', merged);
    onDone(merged, record ?? undefined);
    return true;
  }

  const record = status.data && wait && recordMatchesOperation(status.data, wait) ? status.data : undefined;
  const terminalKind = record ? recordTerminalKind(record) : null;

  useEffect(() => {
    if (!wait || !record || !terminalKind) return;
    if (cancelledRef.current === wait.id) return;
    if (terminalKind === 'done') {
      const operation = operationFromRecord(record, wait) ?? wait;
      finish(wait, operation, record);
      return;
    }
    forgetRankingVerification(info.source, info.period, wait.id, wait.page);
    if (terminalKind === 'cancelled') broadcastRankingVerification('cancel', wait);
    setWait(null);
    setOutcome({ kind: terminalKind, reason: recordReason(record) });
  }, [info.period, info.source, record, terminalKind, wait, onDone]);

  // A cleaned-up record is unknown: never claim success or failure from it.
  useEffect(() => {
    if (!wait || !status.isError) return;
    if (!(status.error instanceof ApiError) || status.error.status !== 404) return;
    if (cancelledRef.current === wait.id) return;
    forgetRankingVerification(info.source, info.period, wait.id, wait.page);
    setWait(null);
    setOutcome({
      kind: 'unknown',
      reason: '验证记录已清理，无法确认本轮结果；请确认榜单是否已更新。',
    });
  }, [info.period, info.source, status.error, status.isError, wait]);

  function openCenter() {
    const session = sessionIdOf(record);
    if (!session) return;
    window.dispatchEvent(new CustomEvent('javsp:manual-verification:open', {
      detail: { session_id: session },
    }));
  }

  function requestConfirmation() {
    if (!start.isPending && !wait) setConfirming(true);
  }

  function dismiss() {
    setConfirming(false);
    setDeclined(true);
  }

  function submit() {
    if (start.isPending || waitRef.current) return;
    setConfirming(false);
    setDeclined(false);
    setOutcome(null);
    start.mutate();
  }

  const phase = recordPhase(record);
  const terminalNow = Boolean(outcome) || Boolean(terminalKind);
  const viewable = recordViewable(record);
  const needsInteraction = recordNeedsInteraction(record);
  const sessionId = sessionIdOf(record);
  // Only a live session the backend marks as needing manual interaction offers
  // the manual entry. An automatic session that is still opening (viewable only
  // means the remote window can be watched) keeps progress + cancel only.
  const manualEntry = needsInteraction && Boolean(sessionId) && !terminalNow;
  // The automatic progress wording is only true while that attempt is running;
  // an outcome (timeout, failure, cancellation) replaces it honestly.
  const autoRunning = auto && Boolean(wait) && !terminalNow;
  let statusText = '';
  if (outcome) statusText = outcome.reason;
  else if (!wait && (start.isPending || start.isSuccess)) statusText = '正在准备验证会话…';
  else if (wait && !record && !status.isError) statusText = '正在确认验证状态…';
  else if (record) {
    if (phase === 'starting') statusText = '正在启动远程浏览器，请稍候…';
    else if (phase === 'queued') statusText = '正在排队，等待其他验证结束…';
    else if (phase === 'opening') statusText = auto
      ? '正在自动验证来源站挑战，请耐心等待浏览器自动通过（约 1–2 分钟）…'
      : '正在连接远程浏览器并加载来源页面…';
    else if (phase === 'verifying') statusText = '正在恢复本轮榜单…';
    else if (phase === 'ready') statusText = '验证已完成，正在恢复本轮榜单…';
    else if (phase === 'waiting') {
      if (needsInteraction) statusText = '验证窗口已就绪。请在验证中心完成验证，成功后本页会自动恢复。';
      else statusText = viewable
        ? '站点等待中，暂不需要操作；可打开验证中心查看。'
        : '站点等待中，暂不需要操作，页面就绪后可查看。';
    } else statusText = '正在确认验证状态…';
  }

  const controls = <>
    {admin && confirming && !wait && !start.isPending && <Modal title="启动手动验证？" onClose={dismiss}>
      <p>{info.host} 要求人机验证，自动获取榜单未成功。确认后才会启动远程浏览器；取消不会启动验证，稍后可重试。</p>
      <div className="actions">
        <Button autoFocus onClick={dismiss}>取消</Button>
        <Button className="primary" onClick={submit}>确认启动</Button>
      </div>
    </Modal>}
    {admin && declined && !wait && !confirming && !start.isPending && <p role="status">未启动手动验证，可稍后重试。</p>}
    {admin && !wait && !terminalNow && <Button onClick={requestConfirmation} disabled={start.isPending}>
      {start.isPending ? '正在准备…' : '人工接管验证'}
    </Button>}
    {admin && (outcome?.kind === 'failed' || outcome?.kind === 'expired' || outcome?.kind === 'cancelled' || outcome?.kind === 'unknown') &&
      <Button onClick={requestConfirmation} disabled={start.isPending}>{start.isPending ? '正在准备…' : '重新验证'}</Button>}
    {admin && wait && statusText && <p role="status">
      {statusText}
      {wait && record && !terminalNow && typeof record.expires_at === 'string' && phase === 'waiting'
        && `（有效期至 ${new Date(record.expires_at).toLocaleTimeString('zh-CN', { hour12: false })}）`}
    </p>}
    {admin && !wait && outcome && <p role="status">{outcome.reason}</p>}
    {admin && wait && !terminalNow && manualEntry &&
      <Button onClick={openCenter}>在验证中心打开</Button>}
    {admin && wait && !terminalNow &&
      <Button onClick={() => cancel.mutate()} disabled={cancel.isPending}>取消验证</Button>}
    {status.isError && !(status.error instanceof ApiError && status.error.status === 404) &&
      <p className="error-text">{errorMessage(status.error)} <Button onClick={() => void status.refetch()}>重试状态</Button></p>}
    {cancel.isError && <p className="error-text">{errorMessage(cancel.error)}</p>}
    {start.isError && !confirming && <p className="error-text" role="alert">{errorMessage(start.error)}</p>}
  </>;

  if (inline) {
    if (!admin) return null;
    return <div className="rank-verification-inline">
      <span>{autoRunning
        ? '来源站要求人机验证；正在自动尝试通过，旧榜单保持不变，卡住时才需要人工操作。'
        : '来源站要求人机验证；当前显示上次成功更新的榜单，验证只针对当前来源站点。'}</span>
      {controls}
    </div>;
  }

  return <div className="notice warning verification-notice" role="alert">
    <ShieldAlert size={18} aria-hidden />
    <div>
      <strong>来源站要求人机验证</strong>
      <p>{info.host} 返回了明确的 Cloudflare 验证页，不是登录、限流或断网；旧榜单与筛选保持不变。验证只针对当前来源站点。</p>
      {autoRunning && <p role="status">正在自动验证来源站挑战，请耐心等待浏览器自动通过（约 1–2 分钟）；卡住时会自动转到人工验证。</p>}
      {!admin && <p>需要管理员在验证中心人工接管；操作员不会看到验证入口。</p>}
      {controls}
    </div>
  </div>;
}
