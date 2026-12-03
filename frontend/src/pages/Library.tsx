import { useLayoutEffect } from 'react';
import type { FormEvent } from 'react';
import { FolderInput, Search } from 'lucide-react';
import { Link, useSearchParams } from 'react-router-dom';
import { groups, libraryRequest, parseLibrary, sorts } from '../library-url';
import { Button, Header } from '../ui';
import { LibraryCategories } from './LibraryCategories';
import { LibraryResults } from './LibraryResults';

function SearchBox({ query, submit }: { query: string; submit: (query: string) => void }) {
  function search(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    submit(String(new FormData(event.currentTarget).get('query')).trim());
  }
  return <form className="search-box" onSubmit={search} role="search">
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
  const filters = parseLibrary(params);
  const category = filters.by;
  const selected = category && filters.group !== null;
  const all = { search: libraryParams(params, { by: null, group: null, label: null }).toString() };
  const resultKey = libraryRequest(filters);

  useLayoutEffect(() => { window.scrollTo(0, 0); }, [resultKey, category]);

  function update(values: Record<string, string | null>, replace = false) {
    setParams(libraryParams(params, values), { replace });
  }

  function clear() { update({ q: null, by: null, group: null, label: null }); }
  const categoryName = params.get('label') || filters.group || '未分类';
  return <>
    <Header title="影片库"><Link className="button primary organize-link" to="/organize"><FolderInput size={16} aria-hidden />整理影片</Link></Header>
    <nav className="library-categories" aria-label="影片分类">
      <Link className="button" to={all} aria-current={!category ? 'page' : undefined}>全部影片</Link>
      {Object.entries(groups).map(([by, label]) => <Link className="button" key={by} to={{ search: libraryParams(params, { by, group: null, label: null }).toString() }}
        aria-current={category === by ? 'page' : undefined}>{label}</Link>)}
    </nav>
    {category && !selected ? <LibraryCategories key={category} by={category} groupLink={(group, label) => `?${libraryParams(params, {
      group, label: group === label ? null : label,
    })}`} /> : <>
      {category && selected && <div className="library-selection"><span>{groups[category]} · <strong>{categoryName}</strong></span><Link to={all}>清除分类</Link></div>}
      <div className="filter-bar">
        <SearchBox key={filters.query} query={filters.query} submit={value => update({ q: value || null })} />
        <label className="sort-control"><span className="sr-only">排序</span><select value={filters.sort} onChange={event => update({ sort: event.target.value }, true)}>
          {Object.entries(sorts).map(([key, value]) => <option key={key} value={key}>{value}</option>)}
        </select></label>
      </div>
      <LibraryResults key={resultKey} filters={filters} clear={clear} />
    </>}
  </>;
}
