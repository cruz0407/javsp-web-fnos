import { useMutation, useQueryClient } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { errorMessage, httpLink, request } from '../api';
import { client, useApi } from '../query';
import { isMonthlySource, periodLabel, periodOptions, rankingPaths, resolvePeriod } from '../ranking-periods';
import type { CatalogFilm, Period, Ranking, RankingSnapshots, RankSource, Source } from '../types';
import { Button, CatalogCard, Failure, State } from '../ui';
import VerificationNotice, { type VerificationRecord } from '../features/discovery/VerificationNotice';
import {
  boardMatchesOperation, rankingRecovered, settleRankingVerification, verificationBlocked,
  verificationInline, type VerificationOperation,
} from '../features/discovery/recovery';
import { effectiveSnapshotPreference, readSnapshotPreference, snapshotChoice, writeSnapshotPreference } from '../features/discovery/snapshot-toggle';
import './Explore.css';

const dateTime = (value: string | null) => value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '尚未更新';
const pagedSources = new Set(['more_hot', 'javlibrary_top', 'javlibrary_wanted']);
const errorLabels: Record<string, string> = {
  challenge: '来源站要求人机验证', login: '来源站要求登录', rate_limit: '来源站限流（429）',
  forbidden: '来源站拒绝访问（403）', offline: '无法连接来源站', unavailable: '来源站暂不可用',
  not_indexed: '来源站未收录', parse: '页面解析异常', page: '验证页面与页码不一致',
};

function Section({ name, items }: { name: string; items: CatalogFilm[] }) {
  const cards = items.map(item => <CatalogCard key={item.code} item={item} fanart />);
  return <section className="catalog-section">
    <div className="section-heading"><h2>{name} <small>{items.length} 部</small></h2></div>
    {cards.length ? <div className="ranking-grid">{cards}</div> : <p className="empty-row">暂无影片。</p>}
  </section>;
}

function importScopeLabel(ranking: Ranking) {
  const count = ranking.imported_count ?? ranking.items.length;
  if (ranking.import_origin === 'verification') {
    return `${ranking.import_scope === 'first_page' ? '人工验证恢复 · 首页快照' : '人工验证恢复'}（${count} 条）`;
  }
  if (ranking.import_scope === 'first_page') {
    if (ranking.is_complete === false) return `榜单导入 · 第${ranking.imported_page ?? 1}页（部分，共 ${count} 条）`;
    return `榜单导入 · 第${ranking.imported_page ?? 1}页更新（${count} 条，完整共 ${ranking.total_items ?? count} 条）`;
  }
  if (ranking.import_scope === 'full') return `榜单导入 · 完整（${ranking.imported_count ?? count} 条）`;
  return '榜单导入';
}

function RankInfo({ ranking, refresh, refreshing, onVerified }: {
  ranking: Ranking;
  refresh: () => void;
  refreshing: boolean;
  onVerified: (operation: VerificationOperation, record?: VerificationRecord) => void;
}) {
  const source = httpLink(ranking.source_url);
  const failed = ranking.failed_at ? dateTime(ranking.failed_at) : '';
  const imported = (ranking.import_origin === 'browser' || ranking.import_origin === 'verification')
    && ranking.imported_at;
  const code = ranking.error_code ? errorLabels[ranking.error_code] : '';
  const verification = ranking.verification;
  const autoVerification = Boolean(verification?.auto);
  const stale = ranking.stale || (Boolean(ranking.error_code || ranking.error) && ranking.items.length > 0);
  return <>
    <div className="rank-info"><span>{ranking.import_scope === 'first_page' ? '快照导入时间' : stale ? '最后成功更新时间' : '更新时间'} {dateTime(ranking.fetched_at)}</span>
      {imported && <span className="chip">{importScopeLabel(ranking)} · {dateTime(ranking.imported_at ?? null)}</span>}
      {source && <a href={source} target="_blank" rel="noreferrer">来源页面 ↗</a>}
      {stale && <span className="chip warning">旧缓存</span>}
      {code && <span className="chip">{code}</span>}
    </div>
    {verificationBlocked(ranking) && verification
      ? <VerificationNotice info={verification} onDone={onVerified}/>
      : <>
        {ranking.error && !autoVerification && <div className="notice" role="alert">
          <span>本次更新失败{failed && `（${failed}）`}：{ranking.error}。当前显示上次成功榜单。</span>
          <Button onClick={refresh} disabled={refreshing}>重试榜单</Button>
        </div>}
        {verificationInline(ranking) && verification &&
          <VerificationNotice info={verification} onDone={onVerified} inline />}
      </>}
  </>;
}

type RecoveryTarget = 'first_page' | 'complete';
type RecoveryState = {
  operation: VerificationOperation;
  status: 'refreshing' | 'awaiting-render' | 'snapshot-ready' | 'rendered' | 'failed';
  target: RecoveryTarget;
  reason?: string;
  record?: VerificationRecord;
};

function recoveryTarget(
  source: RankSource, operation: VerificationOperation, record: VerificationRecord | undefined,
  view: 'first_page' | 'complete', hasSnapshot: boolean,
): RecoveryTarget {
  const scope = record?.import_scope || operation.import_scope;
  if (scope === 'first_page') return 'first_page';
  if (scope === 'full') return view === 'complete' ? 'complete' : 'first_page';
  if (view === 'first_page' && hasSnapshot) return 'first_page';
  return pagedSources.has(source) ? 'first_page' : 'complete';
}

function Rankings({ source, period, sourceName }: { source: RankSource; period: Period; sourceName: string }) {
  const { path, firstPagePath } = rankingPaths(source, period);
  const label = periodLabel(period);
  const firstPage = useApi<RankingSnapshots>(firstPagePath);
  const snapshot = firstPage.data?.snapshot ?? null;
  const cachedComplete = firstPage.data?.complete ?? null;
  const [preference, setPreference] = useState<boolean | null>(() => readSnapshotPreference(source, period));
  const snapshotPreferred = effectiveSnapshotPreference(preference);
  const choice = snapshotChoice({
    preferSnapshot: snapshotPreferred, hasSnapshot: Boolean(snapshot), firstPageLoading: firstPage.isLoading,
  });
  const query = useApi<Ranking>(choice.fetchComplete ? path : null);
  const cache = useQueryClient();
  const refreshAbort = useRef<AbortController | null>(null);
  const wantedComplete = useRef(snapshotPreferred);
  const generation = useRef(0);
  const mounted = useRef(true);
  const refreshSeq = useRef(0);
  const queryRefetch = useRef(query.refetch);
  queryRefetch.current = query.refetch;
  const firstPageRefetch = useRef(firstPage.refetch);
  firstPageRefetch.current = firstPage.refetch;
  const choiceRef = useRef(choice);
  choiceRef.current = choice;
  const snapshotRef = useRef(snapshot);
  snapshotRef.current = snapshot;
  const sectionRef = useRef<HTMLDivElement>(null);
  const [recovery, setRecovery] = useState<RecoveryState | null>(null);
  const recoveryRef = useRef<RecoveryState | null>(null);
  function updateRecovery(next: RecoveryState | null) {
    recoveryRef.current = next;
    setRecovery(next);
  }
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      refreshAbort.current?.abort();
    };
  }, []);
  useEffect(() => {
    if (!snapshotPreferred && wantedComplete.current) void query.refetch();
    wantedComplete.current = snapshotPreferred;
  }, [query.refetch, snapshotPreferred]);
  function chooseSnapshot(next: boolean) {
    writeSnapshotPreference(source, period, next);
    setPreference(next);
  }

  async function recoverBoard(operation: VerificationOperation, record?: VerificationRecord) {
    if (!mounted.current || operation.source !== source || operation.period !== period) return;
    if (operation.page !== 1) {
      updateRecovery({ operation, status: 'failed', target: 'complete',
        reason: '本轮验证页码与当前榜单不一致，未刷新当前视图。', record });
      return;
    }
    const sequence = ++refreshSeq.current;
    const target = recoveryTarget(source, operation, record, choiceRef.current.view, Boolean(snapshotRef.current));
    const targetPath = target === 'first_page' ? firstPagePath : path;
    refreshAbort.current?.abort();
    generation.current += 1;
    updateRecovery({ operation, status: 'refreshing', target, record });
    await Promise.all([
      cache.cancelQueries({ queryKey: [path], exact: true }),
      cache.cancelQueries({ queryKey: [firstPagePath], exact: true }),
    ]);
    if (!mounted.current || sequence !== refreshSeq.current) return;
    let error: unknown = null;
    try {
      if (target === 'first_page') {
        const result = await firstPageRefetch.current({ cancelRefetch: true });
        error = result.error;
      } else {
        const result = await queryRefetch.current({ cancelRefetch: true });
        error = result.error;
      }
    } catch (caught) { error = caught; }
    if (!mounted.current || sequence !== refreshSeq.current) return;
    if (error) {
      updateRecovery({ operation, status: 'failed', target, reason: errorMessage(error), record });
      return;
    }
    const board = target === 'first_page'
      ? cache.getQueryData<RankingSnapshots>([firstPagePath])?.snapshot ?? null
      : cache.getQueryData<Ranking>([path]) ?? null;
    if (!board || !boardMatchesOperation(board, operation)) {
      const snap = cache.getQueryData<RankingSnapshots>([firstPagePath])?.snapshot ?? null;
      if (target === 'complete' && snap && boardMatchesOperation(snap, operation)) {
        updateRecovery({ operation, status: 'snapshot-ready', target: 'first_page', record });
        return;
      }
      updateRecovery({ operation, status: 'failed', target,
        reason: board ? '本轮验证榜单尚未确认写入，旧榜单保持不变。' : `尚未收到本轮验证榜单（${targetPath}）。`,
        record });
      return;
    }
    if (target === 'first_page' && choiceRef.current.view !== 'first_page') {
      updateRecovery({ operation, status: 'snapshot-ready', target, record });
      return;
    }
    updateRecovery({ operation, status: 'awaiting-render', target, record });
  }

  const refresh = useMutation({
    mutationFn: async () => {
      const startedGeneration = generation.current;
      refreshAbort.current?.abort();
      const controller = new AbortController();
      refreshAbort.current = controller;
      const value = await request<Ranking>(`${path}&refresh=true`, { signal: controller.signal });
      return { value, startedGeneration };
    },
    onSuccess: ({ value, startedGeneration }) => {
      if (!mounted.current || startedGeneration !== generation.current) return;
      if (value.source !== source || value.period !== period) return;
      cache.setQueryData([path], value);
      const currentRecovery = recoveryRef.current;
      if (currentRecovery && currentRecovery.status === 'failed'
          && boardMatchesOperation(value, currentRecovery.operation)) {
        updateRecovery({ ...currentRecovery, status: 'awaiting-render' });
      }
      void cache.invalidateQueries({ queryKey: [firstPagePath] });
      wantedComplete.current = false;
      setPreference(false);
    },
  });
  const active = choice.view === 'first_page' ? snapshot : query.data ?? (query.isError ? null : cachedComplete);
  const recovered = rankingRecovered(active);
  useEffect(() => {
    if (!recovered) return;
    void settleRankingVerification(active, id => request(
      `/api/discovery/rankings/verification/${encodeURIComponent(id)}`, { method: 'DELETE' },
    ));
  }, [active, recovered]);

  // The new round is only announced after its items are in the rendered DOM.
  useEffect(() => {
    const current = recoveryRef.current;
    if (!current || current.status === 'rendered' || current.status === 'failed') return;
    if (!active || !boardMatchesOperation(active, current.operation)) return;
    const showingTarget = current.target === 'first_page'
      ? choice.view === 'first_page'
      : choice.view === 'complete';
    if (!showingTarget) {
      if (current.status !== 'snapshot-ready' && current.target === 'first_page') {
        updateRecovery({ ...current, status: 'snapshot-ready' });
      }
      return;
    }
    const section = sectionRef.current;
    if (!section || !section.querySelector('.poster-card')) return;
    const firstCode = active.items[0]?.code;
    if (firstCode && !section.textContent?.includes(String(firstCode))) return;
    const sequence = refreshSeq.current;
    const frame = requestAnimationFrame(() => {
      if (!mounted.current || sequence !== refreshSeq.current) return;
      const latest = recoveryRef.current;
      if (!latest || latest.operation.operation_id !== current.operation.operation_id) return;
      updateRecovery({ ...latest, status: 'rendered' });
    });
    return () => cancelAnimationFrame(frame);
  }, [active, choice.view, recovery]);

  const loading = firstPage.isLoading || (!active && query.isLoading);
  const failure = firstPage.isError ? firstPage.error : (!active && query.isError ? query.error : null);
  const completeBoard = query.data ?? cachedComplete;
  const update = <Button onClick={() => refresh.mutate()} disabled={refresh.isPending}><RefreshCw size={16} aria-hidden />{refresh.isPending ? '更新中…' : '更新榜单'}</Button>;
  const refreshError = refresh.isError && (refresh.error as Error)?.name !== 'AbortError';
  const recoveryNotice = recovery && recovery.operation.source === source && recovery.operation.period === period && <>
    {(recovery.status === 'refreshing' || recovery.status === 'awaiting-render') &&
      <div className="notice info rank-verification-recovery" role="status">
        <span>正在恢复本轮验证榜单，旧榜单保持不变…</span>
      </div>}
    {recovery.status === 'snapshot-ready' &&
      <div className="notice info rank-verification-recovery" role="status">
        <span>本轮验证榜单已写入首页快照；当前仍显示完整榜单。</span>
        <Button onClick={() => chooseSnapshot(true)}>查看本轮首页快照</Button>
      </div>}
    {recovery.status === 'failed' &&
      <div className="notice warning rank-verification-recovery" role="alert">
        <span>本轮验证榜单恢复未确认：{recovery.reason || '旧榜单保持不变。'}</span>
        <Button onClick={() => void recoverBoard(recovery.operation, recovery.record)}>重试刷新</Button>
      </div>}
  </>;
  return <>
    <div className="actions rank-actions">{update}</div>
    {refreshError && <p className="error-text" role="alert">{errorMessage(refresh.error)}</p>}
    {snapshot && <div className="segments" role="group" aria-label="榜单快照">
      <Button aria-pressed={choice.view === 'first_page'} onClick={() => chooseSnapshot(true)}>
        首页快照 · {snapshot.imported_count ?? snapshot.items.length} 条
      </Button>
      <Button aria-pressed={choice.view === 'complete'} onClick={() => chooseSnapshot(false)}>
        上次完整榜单{completeBoard
          ? ` · ${completeBoard.total_items ?? completeBoard.items.length} 条 · ${dateTime(completeBoard.imported_at ?? completeBoard.fetched_at)}`
          : ' · 实时读取'}
      </Button>
    </div>}
    {snapshot && choice.view === 'first_page' && <p className="rank-info">当前显示首页快照；上次完整榜单独立保存，可切换查看，不会混合排名。</p>}
    {!active ? (loading
      ? <State title="正在读取榜单" mode="loading" />
      : failure
        ? <State mode="error" title="榜单加载失败" detail={`${sourceName} · ${label}：${errorMessage(failure)}。当前没有可用的旧榜单缓存，请稍后重试。`}>
          <Button onClick={() => refresh.mutate()}>重试</Button>
        </State>
        : <State title="暂无榜单" />)
      : <><RankInfo ranking={active} refresh={() => refresh.mutate()} refreshing={refresh.isPending}
        onVerified={recoverBoard} />
        {recoveryNotice}
        <div ref={sectionRef}><Section name={`${sourceName} · ${label}${choice.view === 'first_page' && snapshot ? ' · 首页快照' : ''}`} items={active.items} /></div>
      </>}
  </>;
}

export default function Explore() {
  const [url, setUrl] = useSearchParams();
  const sources = useApi<{ sources: Source[] }>('/api/discovery/sources');
  const available = sources.data?.sources;
  const source = available?.find(item => item.id === url.get('source')) ?? available?.[0];
  const period = source ? resolvePeriod(source, url.get('period')) : undefined;
  const periods = source ? periodOptions(source) : [];
  const monthly = source ? isMonthlySource(source) : false;
  const previousPaths = useRef<string[]>([]);

  // A fast month/source switch aborts the previous board and its first-page
  // request. React Query keys already separate months, so no stale month can
  // paint into the selected one.
  useEffect(() => {
    const current = new Set(source && period ? Object.values(rankingPaths(source.id, period)) : []);
    for (const stale of previousPaths.current) {
      if (!current.has(stale)) void client.cancelQueries({ queryKey: [stale], exact: true });
    }
    previousPaths.current = [...current];
  }, [source?.id, period]);

  function select(next: { source: RankSource; period: Period }) {
    setUrl(current => {
      const params = new URLSearchParams(current);
      params.set('source', next.source);
      params.set('period', next.period);
      return params;
    });
  }
  function chooseSource(next: Source) {
    const nextPeriod = resolvePeriod(next, period);
    setUrl(current => {
      const params = new URLSearchParams(current);
      params.set('source', next.id);
      if (nextPeriod) params.set('period', nextPeriod);
      else params.delete('period');
      return params;
    });
  }
  return <>
    {sources.isError ? <Failure title="来源加载失败" error={sources.error} retry={sources.refetch} /> : !available ? <State title="正在读取来源" mode="loading" />
      : !source ? <State title="暂无榜单来源" /> : <>
        <div className="rank-controls" aria-label="榜单筛选">
          <label>来源<select value={source.id} onChange={event => {
            const next = available.find(item => item.id === event.target.value);
            if (next) chooseSource(next);
          }}>
            {available.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
          </select></label>
          {monthly
            ? <label>月份<select aria-label="月份" value={period ?? ''} onChange={event => select({ source: source.id, period: event.target.value })}>
              {periods.map(item => <option key={item} value={item}>{periodLabel(item)}</option>)}
            </select></label>
            : <div className="segments" role="group" aria-label="周期">{periods.map(item => <Button key={item} aria-pressed={period === item} onClick={() => select({ source: source.id, period: item })}>{periodLabel(item)}</Button>)}</div>}
        </div>
        {period === undefined
          ? <State title={monthly ? '暂无可选月份' : '暂无可选周期'} detail={`${source.name} 暂无可用榜单周期，请稍后重试。`} />
          : <Rankings key={`${source.id}-${period}`} source={source.id} period={period} sourceName={source.name} />}
      </>}
  </>;
}
