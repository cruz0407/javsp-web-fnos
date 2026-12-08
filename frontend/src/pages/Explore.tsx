import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Globe, RefreshCw } from 'lucide-react';
import { useEffect, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { errorMessage, httpLink, post, request } from '../api';
import { useApi } from '../query';
import type { CatalogFilm, Period, Ranking, RankingImportRequest, RankingImportStatus, RankSource, Source } from '../types';
import { Button, CatalogCard, Failure, State } from '../ui';
import './Explore.css';

const periods: Record<string, string> = { daily: '日榜', weekly: '周榜', monthly: '月榜', all: '总榜', '': '单期' };
const dateTime = (value: string | null) => value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '尚未更新';
const bridgeChannel = 'javsp-ranking-extension';

/** The token crosses only page → isolated bridge → extension background. */
function registerWithExtension(value: RankingImportRequest) {
  return new Promise<void>((resolve, reject) => {
    const id = typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : `${Date.now()}-${Math.random()}`;
    const timer = window.setTimeout(() => {
      window.removeEventListener('message', listener);
      reject(new Error('未检测到 JavSP 浏览器扩展。请安装或启用扩展，在扩展选项中保存 NAS 地址后刷新本页。'));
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

function RankInfo({ ranking, refresh, refreshing }: { ranking: Ranking; refresh: () => void; refreshing: boolean }) {
  const source = httpLink(ranking.source_url);
  const failed = ranking.failed_at ? dateTime(ranking.failed_at) : '';
  return <>
    <div className="rank-info"><span>{ranking.stale ? '最后成功更新时间' : '更新时间'} {dateTime(ranking.fetched_at)}</span>
      {ranking.import_origin === 'browser' && ranking.imported_at &&
        <span className="chip">浏览器导入 · {dateTime(ranking.imported_at)}</span>}
      {source && <a href={source} target="_blank" rel="noreferrer">来源页面 ↗</a>}
      {ranking.stale && <span className="chip warning">旧缓存</span>}
    </div>
    {ranking.error && <div className="notice" role="alert">
      <span>本次更新失败{failed && `（${failed}）`}：{ranking.error}。当前显示上次成功榜单。</span>
      <Button onClick={refresh} disabled={refreshing}>重试榜单</Button>
    </div>}
  </>;
}

function Rankings({ source, period, sourceName }: { source: RankSource; period: Period; sourceName: string }) {
  const path = `/api/discovery/rankings?${new URLSearchParams({ source, period })}`;
  const label = Object.hasOwn(periods, period) ? periods[period] : period;
  const query = useApi<Ranking>(path);
  const cache = useQueryClient();
  const refresh = useMutation({ mutationFn: () => request<Ranking>(`${path}&refresh=true`), onSuccess: value => cache.setQueryData([path], value) });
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
      setNotice(`浏览器回传成功，已更新 ${sourceName} · ${label} 榜单。`);
      void cache.invalidateQueries({ queryKey: [path] });
    } else if (importStatus.data.state === 'expired') {
      setRequestId('');
      setNotice('浏览器回传请求已过期，旧榜单保持不变。请重新点击「浏览器刷新」。');
    }
  }, [cache, importStatus.data, label, path, requestId, sourceName]);

  useEffect(() => {
    if (!importStatus.isError) return;
    setRequestId('');
    setNotice(`无法确认浏览器回传状态：${errorMessage(importStatus.error)}。旧榜单保持不变，可重新发起。`);
  }, [importStatus.error, importStatus.isError]);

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

  const update = <Button onClick={() => refresh.mutate()} disabled={refresh.isPending}><RefreshCw size={16} aria-hidden />{refresh.isPending ? '更新中…' : '更新榜单'}</Button>;
  return <>
    <div className="actions rank-actions">{update}
      {importable && <Button onClick={browserRefresh} disabled={opening}>
        <Globe size={16} aria-hidden />{opening ? '准备中…' : requestId ? '重新打开榜单' : '浏览器刷新'}
      </Button>}
    </div>
    {refresh.isError && <p className="error-text" role="alert">{errorMessage(refresh.error)}</p>}
    {notice && <div className="notice info" role="status"><span>{notice}</span></div>}
    {!query.data ? query.isError
      ? <State mode="error" title="榜单加载失败" detail={`${sourceName} · ${label}：${errorMessage(query.error)}。当前没有可用的旧榜单缓存，请稍后重试。`}>
        <Button onClick={() => refresh.mutate()}>重试</Button>
      </State>
      : <State title="正在读取榜单" mode="loading" />
      : <><RankInfo ranking={query.data} refresh={() => refresh.mutate()} refreshing={refresh.isPending} />
        <Section name={`${sourceName} · ${label}`} items={query.data.items} />
      </>}
  </>;
}

export default function Explore() {
  const [url, setUrl] = useSearchParams();
  const sources = useApi<{ sources: Source[] }>('/api/discovery/sources');
  const available = sources.data?.sources;
  const source = available?.find(item => item.id === url.get('source')) ?? available?.[0];
  const value = url.get('period');
  const period = source?.periods.find(item => item === value) ?? source?.default_period ?? source?.periods[0];
  function select(next: { source: RankSource; period: Period }) {
    setUrl(current => {
      const params = new URLSearchParams(current);
      params.set('source', next.source);
      params.set('period', next.period);
      return params;
    });
  }
  return <>
    {sources.isError ? <Failure title="来源加载失败" error={sources.error} retry={sources.refetch} /> : !available ? <State title="正在读取来源" mode="loading" />
      : !source || period === undefined ? <State title="暂无榜单来源" /> : <>
        <div className="rank-controls" aria-label="榜单筛选">
          <label>来源<select value={source.id} onChange={event => {
            const next = available.find(item => item.id === event.target.value);
            if (!next) return;
            const nextPeriod = period && next.periods.includes(period) ? period
              : next.default_period ?? next.periods[0];
            select({ source: next.id, period: nextPeriod });
          }}>
            {available.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
          </select></label>
          <div className="segments" role="group" aria-label="周期">{source.periods.map(item => <Button key={item} aria-pressed={period === item} onClick={() => select({ source: source.id, period: item })}>{Object.hasOwn(periods, item) ? periods[item] : item}</Button>)}</div>
        </div>
        <Rankings key={`${source.id}-${period}`} source={source.id} period={period} sourceName={source.name} />
      </>}
  </>;
}
