import { useEffect, useId, useMemo, useRef } from 'react';
import { useInfiniteQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { request } from '../api';
import type { LibraryPosition } from '../library-position';
import { libraryRequest, nextLibraryOffset, uniqueLibraryFilms } from '../library-url';
import type { LibraryState } from '../library-url';
import { Masonry } from '../Masonry';
import { masonryRowMargin } from '../masonry-layout';
import type { TaskList } from '../types';
import { Button, Failure, PosterCard, State } from '../ui';

export function LibraryResults({ filters, clear, restore, onLoaded }: {
  filters: LibraryState; clear: () => void; restore?: LibraryPosition; onLoaded: (count: number) => void;
}) {
  const instance = useId();
  const tail = useRef<HTMLDivElement>(null);
  const restored = useRef(false);
  const result = useInfiniteQuery({
    queryKey: [libraryRequest(filters), instance],
    initialPageParam: 0,
    queryFn: ({ signal, pageParam }) => request<TaskList>(libraryRequest(filters, pageParam), { signal }),
    getNextPageParam: (last, _pages, offset) => nextLibraryOffset(last, offset),
    gcTime: 0,
  });
  const { data, error, fetchNextPage, hasNextPage, isError, isFetching, isFetchingNextPage, isFetchNextPageError, refetch } = result;
  const films = useMemo(() => data && uniqueLibraryFilms(data.pages), [data]);
  const latest = data?.pages.at(-1);
  const filtered = Boolean(filters.query) || filters.group !== null;

  useEffect(() => { if (films) onLoaded(films.length); }, [films, onLoaded]);

  useEffect(() => {
    if (!restore || !films || restored.current) return;
    if (films.length < restore.count) {
      // Rebuild the saved range one page at a time; the list query itself remains per-visit.
      if (hasNextPage && !isFetching && !isFetchingNextPage && !isError) void fetchNextPage({ cancelRefetch: false });
      return;
    }
    let inner = 0;
    const outer = requestAnimationFrame(() => {
      inner = requestAnimationFrame(() => {
        restored.current = true;
        const max = Math.max(0, document.scrollingElement!.scrollHeight - window.innerHeight);
        window.scrollTo(0, Math.min(restore.y, max));
      });
    });
    return () => { cancelAnimationFrame(outer); cancelAnimationFrame(inner); };
  }, [fetchNextPage, films, hasNextPage, isError, isFetching, isFetchingNextPage, restore]);

  useEffect(() => {
    const node = tail.current;
    if (!node || !hasNextPage || isFetching || isError || !window.IntersectionObserver) return;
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
  }, [data, fetchNextPage, hasNextPage, isError, isFetching]);

  return <>
    <div className="results-meta" role="status">{latest && <><strong>{latest.total}</strong> 部影片 {films?.length ? <span>已显示 {films.length} 部</span> : null}</>}</div>
    <section aria-label="影片结果" aria-busy={isFetching && !isFetchingNextPage}>
      {!films ? isError ? <Failure title="影片库加载失败" error={error} retry={refetch} />
        : <><span className="sr-only" role="status">正在加载影片</span><div className="masonry" aria-hidden>{Array.from({ length: 10 }, (_, index) => <div key={index} className="poster-skeleton" />)}</div></>
        : <>
          {!!latest?.warnings?.length && <div className="notice" role="status">部分媒体库未能读取。 {latest.warnings.map(value => typeof value === 'string' ? value : value.error || value.message || value.name || '媒体连接失败').join(' · ')} <Button onClick={() => void refetch()} disabled={isFetching}>重试</Button></div>}
          {films.length ? <>
            <Masonry>{films.map(task => <PosterCard key={task.id} task={task} />)}</Masonry>
            <div className="library-tail" ref={tail}>
              {isFetchingNextPage ? <p role="status">正在加载更多影片…</p>
                : isError ? <Failure title={isFetchNextPageError ? '更多影片加载失败' : '影片库更新失败'} error={error}
                  retry={isFetchNextPageError ? () => fetchNextPage({ cancelRefetch: false }) : refetch} />
                : hasNextPage ? <Button onClick={() => void fetchNextPage({ cancelRefetch: false })} disabled={isFetching}>加载更多</Button>
                : <p role="status">没有更多影片</p>}
            </div>
          </> : <State title={filtered ? '没有匹配的影片' : latest?.warnings?.length ? '暂无可显示的影片' : '影片库为空'}
            detail={filtered ? '调整搜索词或分组后再试。' : '整理影片后，有资料的记录会出现在这里。'}>
            {filtered ? <Button onClick={clear}>清除筛选</Button> : <Link className="button primary" to="/organize">前往整理</Link>}
          </State>}
        </>}
    </section>
  </>;
}
