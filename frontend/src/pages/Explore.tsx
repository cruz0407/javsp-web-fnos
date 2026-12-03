import { useMutation, useQueryClient } from '@tanstack/react-query';
import { RefreshCw } from 'lucide-react';
import { Link, useSearchParams } from 'react-router-dom';
import { errorMessage, httpLink, request } from '../api';
import { Masonry } from '../Masonry';
import { useApi } from '../query';
import type { CatalogFilm, Discovery, Period, Ranking, RankSource, Source } from '../types';
import { Button, CatalogCard, Failure, Header, State } from '../ui';

const periods: Record<string, string> = { daily: '日榜', weekly: '周榜', monthly: '月榜', all: '总榜', '': '单期' };
const dateTime = (value: string | null) => value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '尚未更新';

function Section({ name, items, children, masonry = true }: { name: string; items: CatalogFilm[]; children?: React.ReactNode; masonry?: boolean }) {
  const cards = items.map(item => <CatalogCard key={item.code} item={item} />);
  return <section className="catalog-section">
    <div className="section-heading"><h2>{name} <small>{items.length} 部</small></h2>{children}</div>
    {cards.length ? masonry ? <Masonry>{cards}</Masonry> : <div className="poster-grid">{cards}</div> : <p className="empty-row">暂无影片。</p>}
  </section>;
}

function RankInfo({ ranking, refresh, refreshing }: { ranking: Ranking; refresh: () => void; refreshing: boolean }) {
  const source = httpLink(ranking.source_url);
  return <>
    <div className="rank-info"><span>更新时间 {dateTime(ranking.fetched_at)}</span>
      {source && <a href={source} target="_blank" rel="noreferrer">来源页面 ↗</a>}
      {ranking.stale && <span className="chip warning">旧缓存</span>}
    </div>
    {ranking.error && <div className="notice" role="alert">{ranking.error} <Button onClick={refresh} disabled={refreshing}>重试榜单</Button></div>}
  </>;
}

function Rankings({ source, period, sourceName }: { source: RankSource; period: Period; sourceName: string }) {
  const path = `/api/discovery/rankings?${new URLSearchParams({ source, period })}`;
  const query = useApi<Ranking>(path);
  const cache = useQueryClient();
  const refresh = useMutation({ mutationFn: () => request<Ranking>(`${path}&refresh=true`), onSuccess: value => cache.setQueryData([path], value) });
  const update = <Button onClick={() => refresh.mutate()} disabled={refresh.isPending}><RefreshCw size={16} aria-hidden />{refresh.isPending ? '更新中…' : '更新榜单'}</Button>;
  return <>
    <div className="actions rank-actions">{update}</div>
    {refresh.isError && <p className="error-text" role="alert">{errorMessage(refresh.error)}</p>}
    {!query.data ? query.isError ? <Failure title="榜单加载失败" error={query.error} retry={() => refresh.mutate()} /> : <State title="正在读取榜单" mode="loading" />
      : <><RankInfo ranking={query.data} refresh={() => refresh.mutate()} refreshing={refresh.isPending} />
        <Section name={`${sourceName} · ${Object.hasOwn(periods, period) ? periods[period] : period}`} items={query.data.items} masonry={false} />
      </>}
  </>;
}

function DiscoverySections({ source, period }: { source: RankSource; period: Period }) {
  const params = new URLSearchParams({ source, period });
  const path = `/api/discovery?${params}`;
  const query = useApi<Discovery>(path);
  const cache = useQueryClient();
  const refresh = useMutation({ mutationFn: () => request<Discovery>(`${path}&refresh=true`), onSuccess: value => cache.setQueryData([path], value) });
  if (query.isError && !query.data) return <Failure title="发现加载失败" error={query.error} retry={query.refetch} />;
  if (!query.data) return <State title="正在读取发现" mode="loading" />;
  const { local, subscriptions, ranking, subscription_errors } = query.data;
  return <>
    {refresh.isError && <p className="error-text" role="alert">{errorMessage(refresh.error)}</p>}
    <Section name="最近入库" items={local}><Link to="/library">查看影片 ›</Link></Section>
    <Section name="订阅上新" items={subscriptions}><Link to="/subscriptions">管理订阅 ›</Link></Section>
    {subscription_errors.length > 0 && <p className="notice">{subscription_errors.map(item => `${item.name} · ${item.error}`).join('；')}</p>}
    <RankInfo ranking={ranking} refresh={() => refresh.mutate()} refreshing={refresh.isPending} />
    <Section name="热门榜单" items={ranking.items}><Link to={`/rankings?${params}`}>查看排行榜 ›</Link></Section>
  </>;
}

export default function Explore({ ranked = false }: { ranked?: boolean }) {
  const [url, setUrl] = useSearchParams();
  const sources = useApi<{ sources: Source[] }>('/api/discovery/sources');
  const available = sources.data?.sources;
  const source = available?.find(item => item.id === url.get('source')) ?? available?.[0];
  const value = url.get('period');
  const period = source?.periods.find(item => item === value) ?? source?.default_period ?? source?.periods[0];
  return <>
    <Header title={ranked ? '排行榜' : '发现'} />
    {sources.isError ? <Failure title="来源加载失败" error={sources.error} retry={sources.refetch} /> : !available ? <State title="正在读取来源" mode="loading" />
      : !source || period === undefined ? <State title="暂无榜单来源" /> : <>
        <div className="rank-controls" aria-label="榜单筛选">
          <label>来源<select value={source.id} onChange={event => setUrl({ source: event.target.value, period })}>
            {available.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
          </select></label>
          <div className="segments" role="group" aria-label="周期">{source.periods.map(item => <Button key={item} aria-pressed={period === item} onClick={() => setUrl({ source: source.id, period: item })}>{Object.hasOwn(periods, item) ? periods[item] : item}</Button>)}</div>
        </div>
        {ranked ? <Rankings key={`${source.id}-${period}`} source={source.id} period={period} sourceName={source.name} />
          : <DiscoverySections key={`${source.id}-${period}`} source={source.id} period={period} />}
      </>}
  </>;
}
