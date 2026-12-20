import { useCallback, useEffect, useLayoutEffect, useMemo, useRef } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { FolderInput, Search } from 'lucide-react';
import { Link, useLocation, useSearchParams } from 'react-router-dom';
import { pickLibraryAnchor, readLibraryPosition, writeLibraryPosition } from '../library-position';
import type { LibraryPosition } from '../library-position';
import { collectionFilters, groupLabels, groups, libraryRequest, parseLibrary, sorts } from '../library-url';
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

export default function Library() {
  const [params, setParams] = useSearchParams();
  const location = useLocation();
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
  const saveCurrent = useCallback(() => {
    if (window.location.hash !== entryHash) return;
    const cards = document.querySelectorAll<HTMLElement>('[aria-label="影片结果"] .poster-card[data-film-id]');
    const anchor = pickLibraryAnchor(Array.from(cards, card => {
      const rect = card.getBoundingClientRect();
      return { id: card.dataset.filmId ?? '', top: rect.top, bottom: rect.bottom };
    }), window.innerHeight);
    const next: LibraryPosition = { hash: location.search, y: Math.round(window.scrollY), count: loaded.current };
    if (anchor) next.anchor = anchor;
    saved.current = next;
    writeLibraryPosition(location.key, next);
  }, [entryHash, location.key, location.search]);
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
  }, [resultKey, category, position]);

  useEffect(() => {
    if ('scrollRestoration' in history) history.scrollRestoration = 'manual';
    let frame = 0;
    const save = () => {
      frame = 0;
      // Router transitions update the hash before the old route unmounts; do not record their scroll reset.
      if (!restorePending.current) saveCurrent();
    };
    const schedule = () => { if (!frame) frame = requestAnimationFrame(save); };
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
    setParams(libraryParams(params, values), { replace });
  }

  function clear() { update({ q: null, by: null, group: null, label: null, collection: null }); }
  const categoryName = params.get('label') || filters.group || '未分类';
  const heading = collection
    ? <CollectionHeader by={collection} group={filters.group ?? ''} />
    : <Header title="影片库"><Link className="button primary organize-link" to="/organize"><FolderInput size={16} aria-hidden />整理影片</Link></Header>;
  let content: ReactNode;
  if (category === 'series' && !selected) {
    content = <State title="请从影片详情进入系列" detail="打开一部影片，点击系列名称即可查看同系列影片。">
      <Link className="button primary" to="/library">返回影片库</Link>
    </State>;
  } else if (directory && !selected) {
    content = <LibraryCategories key={directory} by={directory} groupLink={(group, label) => `?${libraryParams(params, {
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
      </div>
      <LibraryResults key={`${location.key}:${resultKey}`} filters={filters} clear={clear} restore={position}
        onLoaded={reportLoaded} onRestored={finishRestore} />
    </>;
  }
  return <>
    {heading}
    <nav className="library-categories" aria-label="影片分类">
      <Link className="button" to={all} aria-current={category ? undefined : 'page'}>全部影片</Link>
      {Object.entries(groups).map(([by, label]) => <Link className="button" key={by} to={{ search: libraryParams(params, { by, group: null, label: null }).toString() }}
        aria-current={category === by ? 'page' : undefined}>{label}</Link>)}
    </nav>
    {content}
  </>;
}
