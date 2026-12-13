import { useMutation, useQueryClient } from '@tanstack/react-query';
import { ShieldAlert } from 'lucide-react';
import { useEffect, useState } from 'react';
import { ApiError, errorMessage, post, request } from '../../api';
import { useApi } from '../../query';
import type { RankingVerification, RankingVerificationInfo, User } from '../../types';
import { Button } from '../../ui';
import { forgetRankingVerification, rememberRankingVerification, storedRankingVerification } from './recovery';

const terminal = (state?: RankingVerification['state']) =>
  state === 'done' || state === 'expired' || state === 'cancelled' || state === 'failed';

const terminalText: Record<string, string> = {
  done: '验证完成，正在恢复来源页面。',
  expired: '验证等待已超时，旧榜单保持不变。',
  cancelled: '验证已取消，旧榜单保持不变。',
  failed: '验证未完成，旧榜单保持不变。',
};

/**
 * Discovery owns only the challenge notice and the hand-off. The remote
 * desktop, countdown and open/minimize controls belong to the shared
 * manual-verification center; it receives `javsp:manual-verification:open`
 * with the session id created here.
 */
export default function VerificationNotice({ info, onDone, inline = false }: {
  info: RankingVerificationInfo;
  onDone: () => void;
  /** A cached board stays visible; only a compact takeover entry is added. */
  inline?: boolean;
}) {
  const cache = useQueryClient();
  const user = cache.getQueryData<User>(['session']);
  const admin = user?.role === 'admin';
  const [requestId, setRequestId] = useState(() => admin ? storedRankingVerification(info.source, info.period) : '');
  const start = useMutation({
    mutationFn: () => post<RankingVerification>('/api/discovery/rankings/verification', {
      source: info.source, period: info.period,
    }),
    onSuccess: value => {
      rememberRankingVerification(info.source, info.period, value.id);
      setRequestId(value.id);
    },
  });
  const status = useApi<RankingVerification>(
    admin && requestId ? `/api/discovery/rankings/verification/${encodeURIComponent(requestId)}` : null,
    value => terminal(value?.state) ? false : 2000,
  );
  const cancel = useMutation({
    mutationFn: () => request(`/api/discovery/rankings/verification/${encodeURIComponent(requestId)}`, {
      method: 'DELETE',
    }),
    onSuccess: () => {
      forgetRankingVerification(info.source, info.period, requestId);
      setRequestId('');
    },
  });
  const state = status.data?.state;

  useEffect(() => {
    if (!requestId || !terminal(state)) return;
    forgetRankingVerification(info.source, info.period, requestId);
    if (state !== 'done') return;
    setRequestId('');
    onDone();
  }, [info.period, info.source, onDone, requestId, state]);

  // A record cleaned up by the backend must not block a fresh takeover.
  useEffect(() => {
    if (!requestId || !status.isError) return;
    if (!(status.error instanceof ApiError) || status.error.status !== 404) return;
    forgetRankingVerification(info.source, info.period, requestId);
    setRequestId('');
  }, [info.period, info.source, requestId, status.error, status.isError]);

  function openCenter() {
    const session = status.data?.session_id;
    if (!session) return;
    window.dispatchEvent(new CustomEvent('javsp:manual-verification:open', {
      detail: { session_id: session },
    }));
  }

  function retry() {
    setRequestId('');
    start.mutate();
  }

  const statusText = !requestId ? '' : state === 'starting' || !state
    ? '正在确认验证状态…'
    : state === 'waiting' || state === 'verifying'
      ? '验证窗口已就绪。请在验证中心完成验证，成功后本页会自动恢复。'
      : terminalText[state] ?? '正在确认验证状态…';
  const waiting = state === 'waiting' || state === 'verifying';
  const controls = <>
    {admin && !requestId && <Button onClick={() => {
      if (start.isPending) return;
      start.mutate();
    }} disabled={start.isPending}>
      {start.isPending ? '正在准备…' : '人工接管验证'}
    </Button>}
    {admin && requestId && statusText && <p role="status">
      {statusText}
      {waiting && status.data?.expires_at && `（有效期至 ${new Date(status.data.expires_at).toLocaleTimeString('zh-CN', { hour12: false })}）`}
    </p>}
    {admin && requestId && waiting && status.data?.session_id &&
      <Button onClick={openCenter}>在验证中心打开</Button>}
    {admin && requestId && !terminal(state) &&
      <Button onClick={() => cancel.mutate()} disabled={cancel.isPending}>取消验证</Button>}
    {admin && requestId && (state === 'failed' || state === 'expired') &&
      <Button onClick={retry}>重新验证</Button>}
    {status.isError && <p className="error-text">{errorMessage(status.error)}</p>}
    {cancel.isError && <p className="error-text">{errorMessage(cancel.error)}</p>}
    {start.isError && <p className="error-text" role="alert">{errorMessage(start.error)}</p>}
  </>;

  if (inline) {
    if (!admin) return null;
    return <div className="rank-verification-inline">
      <span>来源站要求人机验证；当前显示上次成功更新的榜单，验证只针对当前来源站点。</span>
      {controls}
    </div>;
  }

  return <div className="notice warning verification-notice" role="alert">
    <ShieldAlert size={18} aria-hidden />
    <div>
      <strong>来源站要求人机验证</strong>
      <p>{info.host} 返回了明确的 Cloudflare 验证页，不是登录、限流或断网；旧榜单与筛选保持不变。验证只针对当前来源站点。</p>
      {!admin && <p>需要管理员在验证中心人工接管；操作员不会看到验证入口。</p>}
      {controls}
    </div>
  </div>;
}