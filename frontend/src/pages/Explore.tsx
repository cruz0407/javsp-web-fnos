import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Download, Globe, RefreshCw } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { errorMessage, httpLink, post, request } from '../api';
import { client, useApi } from '../query';
import { isMonthlySource, periodLabel, periodOptions, rankingPaths, resolvePeriod } from '../ranking-periods';
import type { CatalogFilm, Period, Ranking, RankingImportRequest, RankingImportStatus, RankingSnapshots, RankSource, Source } from '../types';
import { Button, CatalogCard, Failure, State } from '../ui';
import VerificationNotice from '../features/discovery/VerificationNotice';
import { rankingRecovered, settleRankingVerification, verificationBlocked, verificationInline } from '../features/discovery/recovery';
import { effectiveSnapshotPreference, readSnapshotPreference, snapshotChoice, writeSnapshotPreference } from '../features/discovery/snapshot-toggle';
import './Explore.css';

const dateTime = (value: string | null) => value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '尚未更新';
const bridgeChannel = 'javsp-ranking-extension';
const extensionDownloadPath = '/api/discovery/ranking-extension.zip';
const errorLabels: Record<string, string> = {
  challenge: '来源站要求人机验证', login: '来源站要求登录', rate_limit: '来源站限流（429）',
  forbidden: '来源站拒绝访问（403）', offline: '无法连接来源站', unavailable: '来源站暂不可用',
  not_indexed: '来源站未收录', parse: '页面解析异常', page: '验证页面与页码不一致',
};

/** The token crosses only page → isolated bridge → extension background. */
function registerWithExtension(value: RankingImportRequest) {
  return new Promise<void>((resolve, reject) => {
    const id = typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : `${Date.now()}-${Math.random()}`;
    const timer = window.setTimeout(() => {
      window.removeEventListener('message', listener);
      reject(new Error('未检测到 JavSP 浏览器扩展。请点击上方「下载浏览器扩展」并解压；Chrome 打开 chrome://extensions（Edge 打开 edge://extensions），开启「开发者模式」，选择「加载已解压的扩展程序」，选中解压后的 javsp-ranking-extension 文件夹，然后刷新本页并在扩展选项中保存 NAS 地址。'));
    }, 5000);
    function listener(event: MessageEvent) {
      if (event.source !== window || event.origin !== location.origin) return;
      const data = event.data as { channel?: string; type?: string; id?: string; ok?: boolean; error?: string };
      if (!data || data.channel !== bridgeChannel || data.type !== 'ack' || data.id !== id) return;
      clearTimeout(timer);
      window.removeEventListener('message', listener);
      if (data.ok) resolve();
      else reject(new Error(data.error || '扩展未能打开来源站榜单页'));
    }
    window.addEventListener('message', listener);
    window.postMessage({
      channel: bridgeChannel, type: 'register', id,
      request: { token: value.token, source: value.source, period: value.period, expires_at: value.expires_at },
    }, location.origin);
  });
}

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
    if (ranking.is_complete === false) return `浏览器导入 · 第${ranking.imported_page ?? 1}页（部分，共 ${count} 条）`;
    return `浏览器导入 · 第${ranking.imported_page ?? 1}页更新（${count} 条，完整共 ${ranking.total_items ?? count} 条）`;
  }
  if (ranking.import_scope === 'full') return `浏览器导入 · 完整（${ranking.imported_count ?? count} 条）`;
  return '浏览器导入';
}

function RankInfo({ ranking, refresh, refreshing, onVerified }: {
  ranking: Ranking; refresh: () => void; refreshing: boolean; onVerified: () => void;
}) {
  const source = httpLink(ranking.source_url);
  const failed = ranking.failed_at ? dateTime(ranking.failed_at) : '';
  const imported = (ranking.import_origin === 'browser' || ranking.import_origin === 'verification')
    && ranking.imported_at;
  const code = ranking.error_code ? errorLabels[ranking.error_code] : '';
  const verification = ranking.verification;
  return <>
    <div className="rank-info"><span>{ranking.import_scope === 'first_page' ? '快照导入时间' : ranking.stale ? '最后成功更新时间' : '更新时间'} {dateTime(ranking.fetched_at)}</span>
      {imported && <span className="chip">{importScopeLabel(ranking)} · {dateTime(ranking.imported_at ?? null)}</span>}
      {source && <a href={source} target="_blank" rel="noreferrer">来源页面 ↗</a>}
      {ranking.stale && <span className="chip warning">旧缓存</span>}
      {code && <span className="chip">{code}</span>}
    </div>
    {verificationBlocked(ranking) && verification
      ? <VerificationNotice info={verification} onDone={onVerified}/>
      : ranking.error && <>
        <div className="notice" role="alert">
          <span>本次更新失败{failed && `（${failed}）`}：{ranking.error}。当前显示上次成功榜单。</span>
          <Button onClick={refresh} disabled={refreshing}>重试榜单</Button>
        </div>
        {verificationInline(ranking) && verification &&
          <VerificationNotice info={verification} onDone={onVerified} inline />}
      </>}
  </>;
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
  useEffect(() => {
    if (!snapshotPreferred && wantedComplete.current) void query.refetch();
    wantedComplete.current = snapshotPreferred;
  }, [query.refetch, snapshotPreferred]);
  function chooseSnapshot(next: boolean) {
    writeSnapshotPreference(source, period, next);
    setPreference(next);
  }
  async function reloadAfterVerification() {
    await Promise.all([
      cache.cancelQueries({ queryKey: [path] }),
      cache.cancelQueries({ queryKey: [firstPagePath] }),
    ]);
    await Promise.all([
      cache.invalidateQueries({ queryKey: [path] }),
      cache.invalidateQueries({ queryKey: [firstPagePath] }),
    ]);
  }
  const refresh = useMutation({
    mutationFn: () => {
      refreshAbort.current?.abort();
      const controller = new AbortController();
      refreshAbort.current = controller;
      return request<Ranking>(`${path}&refresh=true`, { signal: controller.signal });
    },
    onSuccess: value => {
      cache.setQueryData([path], value);
      void cache.invalidateQueries({ queryKey: [firstPagePath] });
      wantedComplete.current = false;
      setPreference(false);
    },
  });
  const [requestId, setRequestId] = useState('');
  const [opening, setOpening] = useState(false);
  const [notice, setNotice] = useState('');
  const importable = source.startsWith('javlibrary_') && ['monthly', 'all'].includes(period);
  const importStatus = useApi<RankingImportStatus>(
    requestId ? `/api/discovery/rankings/import-status/${encodeURIComponent(requestId)}` : null,
    value => value?.state === 'pending' ? 3000 : false,
  );

  useEffect(() => {
    if (!requestId || !importStatus.data) return;
    if (importStatus.data.state === 'used') {
      setRequestId('');
      setNotice(`浏览器回传成功，已生成 ${sourceName} · ${label} 首页快照。`);
      void cache.invalidateQueries({ queryKey: [firstPagePath] });
      void cache.invalidateQueries({ queryKey: [path] });
    } else if (importStatus.data.state === 'expired') {
      setRequestId('');
      setNotice('浏览器回传请求已过期，旧榜单与快照保持不变。请重新点击「浏览器刷新」。');
    }
  }, [cache, firstPagePath, importStatus.data, label, path, requestId, sourceName]);

  useEffect(() => {
    if (!importStatus.isError) return;
    setRequestId('');
    setNotice(`无法确认浏览器回传状态：${errorMessage(importStatus.error)}。旧榜单保持不变，可重新发起。`);
  }, [importStatus.error, importStatus.isError]);

  useEffect(() => () => refreshAbort.current?.abort(), []);

  async function browserRefresh() {
    setNotice('');
    setOpening(true);
    try {
      const value = await post<RankingImportRequest>('/api/discovery/rankings/import-requests', { source, period });
      await registerWithExtension(value);
      setRequestId(value.request_id);
      setNotice('扩展已打开来源站榜单页。请在新页面完成人机验证，再点击右下角「回传当前榜单到 JavSP」；回到本页会自动刷新。');
    } catch (error) {
      setNotice(errorMessage(error));
    } finally {
      setOpening(false);
    }
  }

  const active = choice.view === 'first_page' ? snapshot : query.data ?? (query.isError ? null : cachedComplete);
  const recovered = rankingRecovered(active);
  useEffect(() => {
    if (!recovered) return;
    void settleRankingVerification(active, id => request(
      `/api/discovery/rankings/verification/${encodeURIComponent(id)}`, { method: 'DELETE' },
    ));
  }, [active, recovered]);
  const loading = firstPage.isLoading || (!active && query.isLoading);
  const failure = firstPage.isError ? firstPage.error : (!active && query.isError ? query.error : null);
  const completeBoard = query.data ?? cachedComplete;
  const update = <Button onClick={() => refresh.mutate()} disabled={refresh.isPending}><RefreshCw size={16} aria-hidden />{refresh.isPending ? '更新中…' : '更新榜单'}</Button>;
  return <>
    <div className="actions rank-actions">{update}
      {importable && <Button onClick={browserRefresh} disabled={opening}>
        <Globe size={16} aria-hidden />{opening ? '准备中…' : requestId ? '重新打开榜单' : '浏览器刷新'}
      </Button>}
      {importable && <a className="button" href={extensionDownloadPath}>
        <Download size={16} aria-hidden />下载浏览器扩展
      </a>}
    </div>
    {refresh.isError && <p className="error-text" role="alert">{errorMessage(refresh.error)}</p>}
    {notice && <div className="notice info" role="status"><span>{notice}</span></div>}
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
    {snapshot && choice.view === 'first_page' && <p className="rank-info">当前显示浏览器首页快照；上次完整榜单独立保存，可切换查看，不会混合排名。</p>}
    {!active ? (loading
      ? <State title="正在读取榜单" mode="loading" />
      : failure
        ? <State mode="error" title="榜单加载失败" detail={`${sourceName} · ${label}：${errorMessage(failure)}。当前没有可用的旧榜单缓存，请稍后重试。`}>
          <Button onClick={() => refresh.mutate()}>重试</Button>
        </State>
        : <State title="暂无榜单" />)
      : <><RankInfo ranking={active} refresh={() => refresh.mutate()} refreshing={refresh.isPending}
        onVerified={reloadAfterVerification} />
        <Section name={`${sourceName} · ${label}${choice.view === 'first_page' && snapshot ? ' · 首页快照' : ''}`} items={active.items} />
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
