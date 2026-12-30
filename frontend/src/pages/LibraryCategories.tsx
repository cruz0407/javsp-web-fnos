import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useInfiniteQuery } from '@tanstack/react-query';
import type { InfiniteData } from '@tanstack/react-query';
import { Folder, RefreshCw, Search } from 'lucide-react';
import { Link } from 'react-router-dom';
import { errorMessage, request } from '../api';
import { groupPageSize, groupPrefetchMargin, groupTailPosition, nextGroupOffset, showGroupLoadMore, uniqueGroupEntries } from '../library-categories';
import type { GroupTail } from '../library-categories';
import { groups } from '../library-url';
import { client, useManualRefreshTarget, useRefreshAvailability } from '../query';
import { manualRefreshPath } from '../query-scope';
import type { GroupList } from '../types';
import { Artwork, Button, Failure, State, coverThumbnailUrl } from '../ui';

export function LibraryCategories({ by, groupLink, active = true }: {
  by: keyof typeof groups; groupLink: (key: string, label: string) => string; active?: boolean;
}) {
  const [search, setSearch] = useState('');
  // A measured tail belongs to one exact pages snapshot: when data changes
  // (new page, new search, manual refresh) the tail is unknown again until the
  // sentinel is measured, so no stale "filled" state can flash a load button.
  const [tailState, setTailState] = useState<{ pages?: GroupList[]; position: GroupTail }>({ position: 'unknown' });
  const sentinel = useRef<HTMLDivElement>(null);
  const inFlight = useRef(false);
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
    getNextPageParam: (last, pages, offset) => nextGroupOffset(last, offset, pages),
  });
  const { fetchNextPage, hasNextPage, isError, isFetching, isFetchingNextPage } = query;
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
  const entries = useMemo(() => pages ? uniqueGroupEntries(pages) : undefined, [pages]);
  const loaded = entries?.length ?? 0;
  const tail: GroupTail = tailState.pages === pages ? tailState.position : 'unknown';
  const warnings = pages?.at(-1)?.warnings;
  // One page request at a time. An error waits for the explicit retry button
  // instead of spinning the sentinel, and `cancelRefetch: false` never cancels
  // a visible first-page load or manual refresh to satisfy a prefetch.
  const loadMore = useCallback(async () => {
    if (!active || inFlight.current || isFetching || isError || !hasNextPage) return;
    inFlight.current = true;
    try { await fetchNextPage({ cancelRefetch: false }); }
    catch { inFlight.current = false; /* failures surface through query.isError */ }
  }, [active, fetchNextPage, hasNextPage, isError, isFetching]);
  // The lock is released only after React has rendered the settled result, so
  // a sentinel callback firing before that commit cannot start a second page
  // while the first response is still being applied.
  useEffect(() => {
    if (!isFetching) inFlight.current = false;
  }, [isFetching, isError, pages]);
  // The sentinel sits at the bottom of the directory section. While it is
  // inside the viewport (or within the prefetch margin below it) pages load
  // automatically, so a short first page fills the screen before any manual
  // "load more" control can appear.
  useEffect(() => {
    const node = sentinel.current;
    const remember = (position: GroupTail) => setTailState(previous =>
      previous.pages === pages && previous.position === position ? previous : { pages, position });
    if (!active || !node || !hasNextPage || isError) {
      remember('unknown');
      return;
    }
    let frame = 0;
    const measure = () => {
      frame = 0;
      const target = sentinel.current;
      if (!target) return;
      const position = groupTailPosition(target.getBoundingClientRect().top, window.innerHeight);
      remember(position);
      if (position === 'near') void loadMore();
    };
    const schedule = () => { if (!frame) frame = requestAnimationFrame(measure); };
    const observer = typeof IntersectionObserver === 'function'
      ? new IntersectionObserver(schedule, { rootMargin: `0px 0px ${groupPrefetchMargin}px 0px` }) : undefined;
    observer?.observe(node);
    // Older engines without IntersectionObserver still get scroll/resize checks.
    if (!observer) window.addEventListener('scroll', schedule, { passive: true });
    const resizeObserver = typeof ResizeObserver === 'function' ? new ResizeObserver(schedule) : undefined;
    resizeObserver?.observe(node);
    if (node.parentElement) resizeObserver?.observe(node.parentElement);
    window.addEventListener('resize', schedule);
    measure();
    return () => {
      observer?.disconnect();
      resizeObserver?.disconnect();
      window.removeEventListener('scroll', schedule);
      window.removeEventListener('resize', schedule);
      if (frame) cancelAnimationFrame(frame);
    };
  }, [active, hasNextPage, isError, loadMore, pages]);
  return <section className="library-directory" aria-label={`${label}分类`} aria-busy={query.isFetching}>
    <div className="section-heading library-directory-header"><h2>按{label}浏览</h2>
      <Button onClick={() => void refresh()} disabled={refreshing} aria-label={`刷新${label}分类`}>
        <RefreshCw size={15} aria-hidden />{refreshing ? '刷新中…' : '刷新'}
      </Button>
      <form className="search-box" onSubmit={submit} key={search}>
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
      let src: string | undefined;
      if (group.avatar_id) src = `/api/avatars/${encodeURIComponent(group.avatar_id)}`;
      else if (cover) src = coverThumbnailUrl(cover.id, cover.v || '');
      return <Link className="library-category-card" key={group.key} to={groupLink(group.key, group.name)} aria-label={`${group.name}，${group.count} 部影片`}>
        {src ? <Artwork src={src} /> : <Folder size={20} aria-hidden />}
        <span><strong>{group.name}</strong><small>{group.count} 部影片</small></span>
      </Link>;
    })}</div> : <State title={search ? `没有匹配的${label}分类` : `暂无${label}分类`}>
      {search && <Button onClick={() => setSearch('')}>清除分类搜索</Button>}
    </State>)}
    {entries?.length && hasNextPage && !isError
      ? <div ref={sentinel} className="library-category-sentinel" aria-hidden /> : null}
    {pages && query.isError && <p className="error-text" role="alert">{errorMessage(query.error)} <Button onClick={() => void (query.isFetchNextPageError ? query.fetchNextPage({ cancelRefetch: false }) : query.refetch())}>重试分类</Button></p>}
    {showGroupLoadMore({ tail, hasNextPage, isError, hasEntries: loaded > 0 })
      && <Button onClick={() => void loadMore()} disabled={query.isFetching}>{isFetchingNextPage ? '正在加载更多分类…' : '加载更多分类'}</Button>}
  </section>;
}
