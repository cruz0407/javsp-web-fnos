import { useCallback, useEffect, useLayoutEffect, useMemo, useRef } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { FolderInput, RefreshCw, Search, ShieldAlert } from 'lucide-react';
import { Link, useNavigate } from 'react-router-dom';
import { errorMessage } from '../api';
import { pickLibraryAnchor, readLibraryPosition, resolveLibraryScroll, writeLibraryPosition } from '../library-position';
import type { LibraryPosition } from '../library-position';
import { collectionFilters, groupLabels, groups, libraryRequest, parseLibrary, sorts } from '../library-url';
import { useApi, useRefreshAvailability } from '../query';
import { compatibilityPath, type VideoCompatSnapshot } from '../video-compat';
import { CollectionHeader } from '../features/library/CollectionHeader';
import { Button, Header, State } from '../ui';
import { LibraryCategories } from './LibraryCategories';
import { LibraryResults } from './LibraryResults';

function SearchBox({ query, submit }: { query: string; submit: (query: string) => void }) {
  function search(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    submit(String(new FormData(event.currentTarget).get('query')).trim());
  }
  return <form className="search-box" onSubmit={search}>
    <Search size={16} aria-hidden />
    <input aria-label="搜索影片" name="query" type="search" defaultValue={query} maxLength={200} placeholder="番号、标题、演员或路径" />
    <Button type="submit">搜索</Button>
  </form>;
}

function libraryParams(params: URLSearchParams, values: Record<string, string | null>) {
  const next = new URLSearchParams(params);
  next.delete('page');
  for (const [key, value] of Object.entries(values)) {
    if (value === null) next.delete(key);
    else next.set(key, value);
  }
  return next;
}

export type LibraryLocation = { pathname: string; search: string; key: string };

/**
 * `location` is pinned by the library/film stack: while a film detail covers the
 * list the router URL is the film, but this component keeps reading the list
 * entry it last rendered and stays mounted with its loaded pages and DOM.
 */
export default function Library({ location, active, admin = false }: { location: LibraryLocation; active: boolean; admin?: boolean }) {
  const navigate = useNavigate();
  const params = useMemo(() => new URLSearchParams(location.search), [location.search]);
  const filters = parseLibrary(params);
  const category = filters.by;
  const selected = category && filters.group !== null;
  const collection = selected && filters.group?.trim() && (category === 'actress' || category === 'series') ? category : null;
  const directory = category && category !== 'series' ? category : null;
  const all = { search: libraryParams(params, { by: null, group: null, label: null }).toString() };
  const resultKey = libraryRequest(filters);
  // The history entry owns its browsing position, so a shared or freshly opened link starts at the top.
  const entryHash = `#/library${location.search}`;
  const lastEntry = useRef({ key: location.key, search: location.search });
  const position = useMemo(() => {
    // Search/sort replacements reuse the history key; they must start from the top, not an older position for that key.
    if (lastEntry.current.key === location.key && lastEntry.current.search !== location.search) return undefined;
    return readLibraryPosition(location.key, location.search);
  }, [location.key, location.search]);
  const loaded = useRef(0);
  const saved = useRef<LibraryPosition | undefined>(position);
  const restorePending = useRef(Boolean(position));
  const hidden = useRef(!active);
  const liveY = useRef(0);
  const hideY = useRef<number | undefined>(undefined);
  // Reading the window scroll during render happens before React hides the list
  // in this commit, so a shorter detail page cannot clamp it away first.
  if (!active && !hidden.current) hideY.current = window.scrollY;
  // Measure as if the page were at `y`: cards are located from their absolute
  // document offset, so a clamped scroll offset cannot corrupt the anchor.
  const snapshot = useCallback((y: number): LibraryPosition => {
    void document.scrollingElement?.scrollHeight;
    const scroll = window.scrollY;
    const cards = document.querySelectorAll<HTMLElement>('[aria-label="影片结果"] .poster-card[data-film-id]');
    const anchor = pickLibraryAnchor(Array.from(cards, card => {
      const rect = card.getBoundingClientRect();
      const top = rect.top + scroll - y;
      return { id: card.dataset.filmId ?? '', top, bottom: top + rect.height };
    }), window.innerHeight);
    const next: LibraryPosition = { hash: location.search, y: Math.round(y), count: loaded.current };
    if (anchor) next.anchor = anchor;
    return next;
  }, [location.search]);
  const measure = useCallback(() => snapshot(window.scrollY), [snapshot]);
  const persist = useCallback((next: LibraryPosition) => {
    saved.current = next;
    writeLibraryPosition(location.key, next);
  }, [location.key]);
  const saveCurrent = useCallback(() => {
    if (window.location.hash !== entryHash) return;
    persist(measure());
  }, [entryHash, persist, measure]);
  const finishRestore = useCallback(() => {
    restorePending.current = false;
    saveCurrent();
  }, [saveCurrent]);
  const reportLoaded = useCallback((count: number) => {
    loaded.current = count;
    if (window.location.hash !== entryHash) return;
    const base = saved.current;
    if (restorePending.current && base) {
      // Rebuilding pages on return must not downgrade the saved range or replace
      // the target position with the pre-restore top-of-page / scroll reset.
      const next: LibraryPosition = { hash: location.search, y: base.y, count: Math.max(base.count, count) };
      if (base.anchor) next.anchor = base.anchor;
      saved.current = next;
      writeLibraryPosition(location.key, next);
      return;
    }
    saveCurrent();
  }, [entryHash, location.key, location.search, saveCurrent]);

  useLayoutEffect(() => {
    lastEntry.current = { key: location.key, search: location.search };
    saved.current = position;
    restorePending.current = Boolean(position);
  }, [location.key, location.search, position]);

  useLayoutEffect(() => {
    if (!position) window.scrollTo(0, 0);
  }, [location.key, resultKey, category, position]);

  // The detail route covers this list instead of replacing it. Freeze the
  // browsing position before leaving (child layout effects run before the
  // shell scrolls the detail to the top), pause the list, and put the same
  // DOM back under the saved card on return without rebuilding any page.
  useLayoutEffect(() => {
    if (!active) {
      hidden.current = true;
      persist(snapshot(hideY.current ?? liveY.current));
      hideY.current = undefined;
      return;
    }
    if (!hidden.current) return;
    hidden.current = false;
    const target = saved.current;
    if (!target) return;
    let anchor: { id: string; top: number } | undefined;
    if (target.anchor) {
      const cards = document.querySelectorAll<HTMLElement>('[aria-label="影片结果"] .poster-card[data-film-id]');
      for (const card of cards) {
        if (card.dataset.filmId !== target.anchor.id) continue;
        anchor = { id: target.anchor.id, top: card.getBoundingClientRect().top };
        break;
      }
    }
    const scrolling = document.scrollingElement ?? document.documentElement;
    const max = Math.max(0, scrolling.scrollHeight - window.innerHeight);
    const y = resolveLibraryScroll(target, window.scrollY, anchor, max);
    if (Math.abs(window.scrollY - y) > 1) window.scrollTo(0, y);
    liveY.current = y;
  }, [active, persist, snapshot]);

  useEffect(() => {
    if ('scrollRestoration' in history) history.scrollRestoration = 'manual';
    let frame = 0;
    liveY.current = window.scrollY;
    const save = () => {
      frame = 0;
      // Router transitions update the hash before the old route unmounts; do not record their scroll reset.
      if (!hidden.current && !restorePending.current) saveCurrent();
    };
    const schedule = () => {
      if (hidden.current) return;
      liveY.current = window.scrollY;
      if (!frame) frame = requestAnimationFrame(save);
    };
    window.addEventListener('scroll', schedule, { passive: true });
    return () => {
      window.removeEventListener('scroll', schedule);
      cancelAnimationFrame(frame);
    };
  }, [saveCurrent]);

  // A layout cleanup runs before the router and Layout scroll the next page into place.
  useLayoutEffect(() => () => {
    saveCurrent();
  }, [saveCurrent]);

  function update(values: Record<string, string | null>, replace = false) {
    const search = libraryParams(params, values).toString();
    navigate({ pathname: '/library', search: search ? `?${search}` : '' }, { replace });
  }

  function clear() { update({ q: null, by: null, group: null, label: null, collection: null }); }
  // One explicit refresh takes every visible availability-cached view through
  // one `refresh=1` request; polling probes keep sharing the backend TTL cache.
  const { refreshing, error: refreshError, refresh } = useRefreshAvailability();
  const compatibility = useApi<VideoCompatSnapshot>(compatibilityPath, value => value?.scan?.running ? 1500 : false);
  const compatData = compatibility.data?.summary ? compatibility.data : undefined;
  const compatRisk = compatData?.summary?.risky ?? 0;
  const categoryName = params.get('label') || filters.group || '未分类';
  let content: ReactNode;
  if (category === 'series' && !selected) {
    content = <State title="请从影片详情进入系列" detail="打开一部影片，点击系列名称即可查看同系列影片。">
      <Link className="button primary" to="/library">返回影片库</Link>
    </State>;
  } else if (directory && !selected) {
    content = <LibraryCategories key={directory} by={directory} active={active} groupLink={(group, label) => `?${libraryParams(params, {
      group, label: group === label ? null : label,
    })}`} />;
  } else {
    content = <>
      {category && selected && !collection && <div className="library-selection"><span>{groupLabels[category]} · <strong>{categoryName}</strong></span><Link to={all}>清除分类</Link></div>}
      <div className="filter-bar">
        <SearchBox key={filters.query} query={filters.query} submit={value => update({ q: value || null })} />
        <label className="sort-control"><span className="sr-only">合集判定</span><select value={filters.collection} onChange={event => update({ collection: event.target.value || null }, true)}>
          <option value="">全部合集状态</option>
          {Object.entries(collectionFilters).map(([key, value]) => <option key={key} value={key}>{value}</option>)}
        </select></label>
        <label className="sort-control"><span className="sr-only">排序</span><select value={filters.sort} onChange={event => update({ sort: event.target.value }, true)}>
          {Object.entries(sorts).map(([key, value]) => <option key={key} value={key}>{value}</option>)}
        </select></label>
        <Button onClick={() => void refresh()} disabled={refreshing} aria-label="刷新影片库">
          <RefreshCw size={15} aria-hidden />{refreshing ? '刷新中…' : '刷新'}
        </Button>
      </div>
      {refreshError ? <p className="error-text" role="alert">刷新失败：{errorMessage(refreshError)}</p> : null}
      <LibraryResults key={`${location.key}:${resultKey}`} filters={filters} clear={clear} restore={position}
        locationKey={location.key} search={location.search} active={active}
        onLoaded={reportLoaded} onRestored={finishRestore} />
    </>;
  }
  const categories = <nav className="library-categories" aria-label="影片分类">
      <Link className="button" to={all} aria-current={category ? undefined : 'page'}>全部影片</Link>
      {Object.entries(groups).map(([by, label]) => <Link className="button" key={by} to={{ search: libraryParams(params, { by, group: null, label: null }).toString() }}
        aria-current={category === by ? 'page' : undefined}>{label}</Link>)}
    </nav>;
  return <>
    {collection ? <>
      <CollectionHeader by={collection} group={filters.group ?? ''} active={active} />
      {categories}
    </> : <Header title="影片库">
      {categories}
      <div className="library-heading-actions">
        {compatData && <Link className={`button compat-entry${compatRisk > 0 ? ' warning' : ''}`} to={admin ? '/repairs' : '/compatibility'}
          aria-label={`播放兼容性${compatRisk > 0 ? `：${compatRisk} 部高风险` : ''}`}>
          <ShieldAlert size={16} aria-hidden />直放兼容性{compatRisk > 0 ? <strong className="compat-count">{compatRisk}</strong> : null}
        </Link>}
        <Link className="button primary organize-link" to="/organize"><FolderInput size={16} aria-hidden />整理影片</Link>
      </div>
    </Header>}
    {content}
  </>;
}
