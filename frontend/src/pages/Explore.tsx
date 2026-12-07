import { useMutation, useQueryClient } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { useSearchParams } from 'react-router-dom';
import { errorMessage, httpLink, request } from '../api';
import { useApi } from '../query';
import type { CatalogFilm, Period, Ranking, RankSource, Source } from '../types';
import { Button, CatalogCard, Failure, State } from '../ui';
import './Explore.css';

const periods: Record<string, string> = { daily: '日榜', weekly: '周榜', monthly: '月榜', all: '总榜', '': '单期' };
const dateTime = (value: string | null) => value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '尚未更新';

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
  const query = useApi<Ranking>(path);
  const cache = useQueryClient();
  const refresh = useMutation({ mutationFn: () => request<Ranking>(`${path}&refresh=true`), onSuccess: value => cache.setQueryData([path], value) });
  const update = <Button onClick={() => refresh.mutate()} disabled={refresh.isPending}><RefreshCw size={16} aria-hidden />{refresh.isPending ? '更新中…' : '更新榜单'}</Button>;
  const label = Object.hasOwn(periods, period) ? periods[period] : period;
  return <>
    <div className="actions rank-actions">{update}</div>
    {refresh.isError && <p className="error-text" role="alert">{errorMessage(refresh.error)}</p>}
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
