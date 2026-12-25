import { useCallback, useMemo, useState } from 'react';
import type { FormEvent } from 'react';
import { useInfiniteQuery } from '@tanstack/react-query';
import type { InfiniteData } from '@tanstack/react-query';
import { Folder, RefreshCw, Search } from 'lucide-react';
import { Link } from 'react-router-dom';
import { errorMessage, request } from '../api';
import { groups } from '../library-url';
import { client, useManualRefreshTarget, useRefreshAvailability } from '../query';
import { manualRefreshPath } from '../query-scope';
import type { GroupList } from '../types';
import { Artwork, Button, Failure, State, coverThumbnailUrl } from '../ui';

const groupPageSize = 24;

export function LibraryCategories({ by, groupLink, active = true }: {
  by: keyof typeof groups; groupLink: (key: string, label: string) => string; active?: boolean;
}) {
  const [search, setSearch] = useState('');
  const label = groups[by];
  const { refreshing, error: refreshError, refresh } = useRefreshAvailability();
  const queryKey = useMemo(() => ['overview-groups', by, search], [by, search]);
  const groupPath = useCallback((offset: number) => {
    const params = new URLSearchParams({ by, limit: String(groupPageSize), offset: String(offset) });
    if (search) params.set('query', search);
    if (by === 'actress') params.set('actress_scope', 'existing');
    return `/api/tasks/overview-groups?${params}`;
  }, [by, search]);
  const query = useInfiniteQuery({
    queryKey, initialPageParam: 0,
    queryFn: ({ signal, pageParam }) => request<GroupList>(groupPath(pageParam), { signal }),
    getNextPageParam: (last, _pages, offset) => {
      const next = last.offset + last.groups.length;
      if (last.offset === offset && next > offset && next < last.total) return next;
    },
  });
  // The library refresh button bypasses the availability TTL once for the
  // visible directory page; later pages reload when the reader loads more.
  useManualRefreshTarget(useCallback(async () => {
    if (!active) return;
    const page = await request<GroupList>(manualRefreshPath(groupPath(0)));
    client.setQueryData<InfiniteData<GroupList>>(queryKey, { pages: [page], pageParams: [0] });
  }, [active, groupPath, queryKey]));
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSearch(String(new FormData(event.currentTarget).get('category')).trim());
  }
  const pages = query.data?.pages;
  const entries = pages?.flatMap(page => page.groups);
  const warnings = pages?.at(-1)?.warnings;
  return <section className="library-directory" aria-label={`${label}分类`} aria-busy={query.isFetching}>
    <div className="section-heading library-directory-header"><h2>按{label}浏览</h2>
      <Button onClick={() => void refresh()} disabled={refreshing} aria-label={`刷新${label}分类`}>
        <RefreshCw size={15} aria-hidden />{refreshing ? '刷新中…' : '刷新'}
      </Button>
      <form className="search-box" role="search" onSubmit={submit} key={search}>
        <Search size={16} aria-hidden />
        <input name="category" type="search" aria-label={`搜索${label}名称`} placeholder={`搜索${label}名称`} defaultValue={search} maxLength={200} />
        <Button type="submit">查找</Button>
      </form>
    </div>
    {refreshError ? <p className="error-text" role="alert">刷新失败：{errorMessage(refreshError)}</p> : null}
    {!pages && (query.isError ? <Failure title={`${label}分类加载失败`} error={query.error} retry={query.refetch} />
      : <State title={`正在读取${label}分类`} mode="loading" />)}
    {Boolean(warnings?.length) && <div className="notice" role="status">
      部分媒体库未能读取。{warnings?.join(' · ')} <Button onClick={() => void query.refetch()} disabled={query.isFetching}>重试</Button>
    </div>}
    {entries && (entries.length ? <div className="library-category-grid">{entries.map(group => {
      const cover = group.covers?.[0];
      const src = group.avatar_id ? `/api/avatars/${encodeURIComponent(group.avatar_id)}`
        : cover ? coverThumbnailUrl(cover.id, cover.v || '') : undefined;
      return <Link className="library-category-card" key={group.key} to={groupLink(group.key, group.name)} aria-label={`${group.name}，${group.count} 部影片`}>
        {src ? <Artwork src={src} /> : <Folder size={20} aria-hidden />}
        <span><strong>{group.name}</strong><small>{group.count} 部影片</small></span>
      </Link>;
    })}</div> : <State title={search ? `没有匹配的${label}分类` : `暂无${label}分类`}>
      {search && <Button onClick={() => setSearch('')}>清除分类搜索</Button>}
    </State>)}
    {pages && query.isError && <p className="error-text" role="alert">{errorMessage(query.error)} <Button onClick={() => void (query.isFetchNextPageError ? query.fetchNextPage({ cancelRefetch: false }) : query.refetch())}>重试分类</Button></p>}
    {query.hasNextPage && !query.isError && <Button onClick={() => void query.fetchNextPage({ cancelRefetch: false })} disabled={query.isFetching}>{query.isFetchingNextPage ? '正在加载更多分类…' : '加载更多分类'}</Button>}
  </section>;
}
