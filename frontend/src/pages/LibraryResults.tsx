import { useCallback, useEffect, useId, useMemo, useRef, useSyncExternalStore } from 'react';
import type { ReactNode } from 'react';
import { AlertTriangle } from 'lucide-react';
import { useInfiniteQuery } from '@tanstack/react-query';
import type { InfiniteData } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { request } from '../api';
import { bumpRecords, client, getRecordsVersion, subscribeRecords, useApi, useManualRefreshTarget } from '../query';
import { firstInfinitePage, manualRefreshPath, overviewProbePath } from '../query-scope';
import { resolveLibraryScroll } from '../library-position';
import type { LibraryPosition } from '../library-position';
import { libraryRequest, nextLibraryOffset, uniqueLibraryFilms } from '../library-url';
import type { LibraryState } from '../library-url';
import { Masonry } from '../Masonry';
import { masonryRowMargin } from '../masonry-layout';
import type { TaskList } from '../types';
import { Button, Failure, PosterCard, State } from '../ui';
import { compatibilityFilmIds, compatibilityPath, type VideoCompatSnapshot } from '../video-compat';

export function LibraryResults({ filters, clear, restore, locationKey, search, active = true, onLoaded, onRestored }: {
  filters: LibraryState; clear: () => void; restore?: LibraryPosition;
  locationKey: string; search: string; active?: boolean;
  onLoaded: (count: number) => void; onRestored?: () => void;
}) {
  const instance = useId();
  const tail = useRef<HTMLDivElement>(null);
  const restored = useRef(false);
  const restoreCleanup = useRef<(() => void) | undefined>(undefined);
  const queryKey = useMemo(() => [libraryRequest(filters), instance], [filters, instance]);
  const result = useInfiniteQuery({
    queryKey,
    initialPageParam: 0,
    queryFn: ({ signal, pageParam }) => request<TaskList>(libraryRequest(filters, pageParam), { signal }),
    getNextPageParam: (last, _pages, offset) => nextLibraryOffset(last, offset),
    gcTime: 0,
    refetchOnReconnect: active,
  });
  const { data, error, fetchNextPage, hasNextPage, isError, isFetching, isFetchingNextPage, isFetchNextPageError, refetch } = result;
  // Per-film library sync: a 1-item overview probe reports the task counters
  // that move when any single task lands a library_films record. When that
  // changes, only the first screen is reloaded: later pages are dropped so they
  // fetch again when the reader scrolls instead of replaying every loaded page.
  const watch = useApi<{ total?: number; metrics?: { succeeded?: number; failed?: number; running?: number; queued?: number } }>(
    active ? overviewProbePath : null,
    value => (value?.metrics?.running ?? 0) > 0 ? 2500 : 10000,
  );
  const watchKey = watch.data
    ? `${watch.data.total ?? ''}:${watch.data.metrics?.succeeded ?? ''}:${watch.data.metrics?.failed ?? ''}`
    : '';
  const landedKey = useRef<string | undefined>(undefined);
  const recordsVersion = useSyncExternalStore(subscribeRecords, getRecordsVersion, getRecordsVersion);
  const seenRecords = useRef(recordsVersion);
  const refreshFirstPage = useCallback(() => {
    seenRecords.current = getRecordsVersion();
    client.setQueryData<InfiniteData<TaskList>>(queryKey, data => firstInfinitePage(data));
    return refetch();
  }, [queryKey, refetch]);
  useEffect(() => {
    if (!watchKey) return;
    const previous = landedKey.current;
    landedKey.current = watchKey;
    if (previous !== undefined && previous !== watchKey) {
      // A landed record is a write like any other: mounted collection headers
      // reload their count while the visible list reloads its first screen.
      bumpRecords();
      void refreshFirstPage();
    }
  }, [watchKey, refreshFirstPage]);
  // An explicit library refresh bypasses the availability TTL once: one
  // request for the first screen, later pages reload as the reader scrolls.
  // Ordinary probe polling keeps its plain path and the shared TTL cache.
  useManualRefreshTarget(useCallback(async () => {
    if (!active) return;
    const page = await request<TaskList>(manualRefreshPath(libraryRequest(filters, 0)));
    client.setQueryData<InfiniteData<TaskList>>(queryKey, { pages: [page], pageParams: [0] });
    seenRecords.current = getRecordsVersion();
  }, [active, filters, queryKey]));
  // A write flushed while a film detail covered the list waits until the list
  // is visible again, so the hidden DOM keeps its loaded range and position.
  useEffect(() => {
    if (!active || recordsVersion === seenRecords.current) return;
    void refreshFirstPage();
  }, [active, recordsVersion, refreshFirstPage]);
  const compatibility = useApi<VideoCompatSnapshot>(compatibilityPath, value => value?.scan?.running ? 1500 : false);
  const riskyFilmIds = useMemo(() => compatibilityFilmIds(compatibility.data), [compatibility.data]);
  const compatRisk = compatibility.data?.summary?.risky ?? 0;
  const films = useMemo(() => data && uniqueLibraryFilms(data.pages), [data]);
  const latest = data?.pages.at(-1);
  const filtered = Boolean(filters.query) || filters.group !== null;

  useEffect(() => { if (films) onLoaded(films.length); }, [films, onLoaded]);
  useEffect(() => () => restoreCleanup.current?.(), []);

  useEffect(() => {
    if (!active) {
      restoreCleanup.current?.();
      return;
    }
    if (!restore || !films || restored.current) return;
    if (films.length < restore.count && hasNextPage && !isError) {
      // Rebuild the saved range one page at a time; the list query itself remains per-visit.
      if (!isFetching && !isFetchingNextPage) void fetchNextPage({ cancelRefetch: false });
      return;
    }
    let inner = 0;
    const outer = requestAnimationFrame(() => {
      inner = requestAnimationFrame(() => {
        restored.current = true;
        const scrolling = document.scrollingElement ?? document.documentElement;
        let expected = window.scrollY;
        const apply = () => {
          let anchor: { id: string; top: number } | undefined;
          if (restore.anchor) {
            const cards = document.querySelectorAll<HTMLElement>('[aria-label="影片结果"] .poster-card[data-film-id]');
            for (const card of cards) {
              if (card.dataset.filmId !== restore.anchor.id) continue;
              anchor = { id: restore.anchor.id, top: card.getBoundingClientRect().top };
              break;
            }
          }
          const max = Math.max(0, scrolling.scrollHeight - window.innerHeight);
          const target = resolveLibraryScroll(restore, window.scrollY, anchor, max);
          if (Math.abs(window.scrollY - target) > 1) window.scrollTo(0, target);
          expected = target;
        };
        apply();
        onRestored?.();

        // Images and the masonry grid can still settle after the first frame.
        // Keep the same card anchored until the reader scrolls or interacts.
        let released = false;
        let frame = 0;
        let lastLayout = performance.now();
        let resize: ResizeObserver | undefined;
        let mutations: MutationObserver | undefined;
        const release = () => {
          if (released) return;
          released = true;
          if (frame) cancelAnimationFrame(frame);
          resize?.disconnect();
          mutations?.disconnect();
          for (const [name, listener] of listeners) window.removeEventListener(name, listener);
          restoreCleanup.current = undefined;
        };
        const schedule = () => {
          lastLayout = performance.now();
          if (released || frame) return;
          frame = requestAnimationFrame(() => { frame = 0; if (!released) apply(); });
        };
        const onKeyDown: EventListener = event => {
          if (event instanceof KeyboardEvent && ['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End', ' '].includes(event.key)) release();
        };
        const onScroll = () => {
          if (performance.now() - lastLayout > 300 && Math.abs(window.scrollY - expected) > 2) release();
        };
        const listeners: [string, EventListener][] = [
          ['wheel', release], ['touchstart', release], ['touchmove', release], ['pointerdown', release],
          ['keydown', onKeyDown], ['scroll', onScroll],
        ];
        for (const [name, listener] of listeners) window.addEventListener(name, listener, { passive: true });
        restoreCleanup.current = release;
        const grid = document.querySelector<HTMLElement>('[aria-label="影片结果"] .masonry');
        if (grid && window.ResizeObserver) {
          resize = new ResizeObserver(schedule);
          resize.observe(grid);
          for (const card of grid.children) resize.observe(card);
        }
        if (grid && window.MutationObserver) {
          mutations = new MutationObserver(schedule);
          mutations.observe(grid, { childList: true, attributes: true, attributeFilter: ['style'], subtree: true });
        }
      });
    });
    return () => { cancelAnimationFrame(outer); cancelAnimationFrame(inner); };
  }, [active, fetchNextPage, films, hasNextPage, isError, isFetching, isFetchingNextPage, onRestored, restore]);

  useEffect(() => {
    const node = tail.current;
    if (!active || !node || !hasNextPage || isFetching || isError || !window.IntersectionObserver) return;
    const grid = node.previousElementSibling;
    let observer: IntersectionObserver | undefined;
    let margin = -1;
    // Start the next page once the last loaded row is one full row below the viewport.
    const observe = () => {
      const next = masonryRowMargin(grid) || 240;
      if (next === margin) return;
      margin = next;
      observer?.disconnect();
      observer = new IntersectionObserver(([entry]) => {
        if (entry.isIntersecting) void fetchNextPage({ cancelRefetch: false });
      }, { rootMargin: `0px 0px ${next}px` });
      observer.observe(node);
    };
    observe();
    const resize = grid && window.ResizeObserver ? new ResizeObserver(observe) : undefined;
    if (grid) resize?.observe(grid);
    return () => { observer?.disconnect(); resize?.disconnect(); };
  }, [active, data, fetchNextPage, hasNextPage, isError, isFetching]);

  let body: ReactNode;
  if (!films) {
    if (isError) body = <Failure title="影片库加载失败" error={error} retry={refetch} />;
    else body = <div className="masonry" aria-hidden>
      {Array.from({ length: 10 }, (_, index) => <div key={index} className="poster-skeleton" />)}</div>;
  } else {
    let tailContent: ReactNode;
    if (isFetchingNextPage) tailContent = <p role="status">正在加载更多影片…</p>;
    else if (isError) {
      tailContent = <Failure title={isFetchNextPageError ? '更多影片加载失败' : '影片库更新失败'} error={error}
        retry={isFetchNextPageError ? () => fetchNextPage({ cancelRefetch: false }) : refetch} />;
    } else if (hasNextPage) {
      tailContent = <Button onClick={() => void fetchNextPage({ cancelRefetch: false })} disabled={isFetching}>加载更多</Button>;
    } else tailContent = <p role="status">没有更多影片</p>;
    let emptyTitle: string = '影片库为空';
    if (filtered) emptyTitle = '没有匹配的影片';
    else if (latest?.warnings?.length) emptyTitle = '暂无可显示的影片';
    const listBody = films.length
      ? <><Masonry active={active}>{films.map(task => <PosterCard key={task.id} task={task}
          warning={riskyFilmIds.has(task.id) ? '直放兼容性：缺 ctts + B 帧，可能抽搐' : undefined}
          fromLibrary={{ key: locationKey, search }} />)}</Masonry>
        <div className="library-tail" ref={tail}>{tailContent}</div></>
      : <State title={emptyTitle} detail={filtered ? '调整搜索词或分组后再试。' : '整理影片后，有资料的记录会出现在这里。'}>
        {filtered ? <Button onClick={clear}>清除筛选</Button> : <Link className="button primary" to="/organize">前往整理</Link>}
      </State>;
    const warnings = latest?.warnings?.length
      ? <div className="notice" role="status">部分媒体库未能读取。 {latest.warnings.map(value => typeof value === 'string' ? value : value.error || value.message || value.name || '媒体连接失败').join(' · ')} <Button onClick={() => void refetch()} disabled={isFetching}>重试</Button></div>
      : null;
    const compatNotice = compatRisk > 0
      ? <div className="notice compat-notice" role="status"><AlertTriangle size={15} aria-hidden />
          发现 {compatRisk} 部高风险视频（缺 ctts + B 帧），直连播放可能抽搐。<Link to="/compatibility">查看问题视频清单</Link></div>
      : null;
    body = <>{warnings}{compatNotice}{listBody}</>;
  }
  return <>
    <div className="results-meta" role="status">{latest ? <><strong>{latest.total}</strong> 部影片 {films?.length ? <span>已显示 {films.length} 部</span> : null}</> : !isError && '正在加载影片'}</div>
    <section aria-label="影片结果" aria-busy={isFetching && !isFetchingNextPage}>
      {body}
    </section>
  </>;
}
