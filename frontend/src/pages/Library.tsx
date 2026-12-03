import { useState } from 'react';
import type { FormEvent } from 'react';
import { useInfiniteQuery } from '@tanstack/react-query';
import { FolderInput, Search, SlidersHorizontal } from 'lucide-react';
import { Link, useSearchParams } from 'react-router-dom';
import { errorMessage, request } from '../api';
import { groups, libraryRequest, parseLibrary, sorts } from '../library-url';
import type { LibraryState } from '../library-url';
import type { GroupList } from '../types';
import { Button, Header, Modal } from '../ui';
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

function GroupSelect({ by, group, onChange }: { by: LibraryState['by']; group: string | null; onChange: (value: string | null) => void }) {
  const query = useInfiniteQuery({
    queryKey: ['overview-groups', by], initialPageParam: 0,
    queryFn: ({ signal, pageParam }) => request<GroupList>(`/api/tasks/overview-groups?${new URLSearchParams({ by, limit: '120', offset: String(pageParam) })}`, { signal }),
    getNextPageParam: last => last.offset + last.groups.length < last.total && last.groups.length ? last.offset + last.groups.length : undefined,
  });
  const entries = query.data?.pages.flatMap(page => page.groups) || [];
  return <><label>分组值<select value={group === null ? '' : `g:${group}`} disabled={query.isPending} onChange={event => onChange(event.target.value ? event.target.value.slice(2) : null)}>
    <option value="">{query.isPending ? '正在读取分组…' : '全部'}</option>
    {entries.map(item => <option value={`g:${item.key}`} key={item.key}>{item.name}（{item.count}）</option>)}
    {group !== null && !entries.some(item => item.key === group) && <option value={`g:${group}`}>{group || '未分类'}</option>}
  </select></label>
    {query.isError && <p className="error-text" role="alert">{errorMessage(query.error)} <Button onClick={() => void query.refetch()}>重试分组</Button></p>}
    {query.hasNextPage && <Button onClick={() => void query.fetchNextPage()} disabled={query.isFetchingNextPage}>加载更多分组</Button>}
  </>;
}

export default function Library() {
  const [params, setParams] = useSearchParams();
  const filters = parseLibrary(params);
  const [sheet, setSheet] = useState(false);
  const resultKey = libraryRequest(filters);

  function update(values: Record<string, string | null>, replace = false) {
    window.scrollTo(0, 0);
    setParams(previous => {
      const next = new URLSearchParams(previous);
      next.delete('page');
      for (const [key, value] of Object.entries(values)) {
        if (value === null) next.delete(key);
        else next.set(key, value);
      }
      return next;
    }, { replace });
  }

  function clear() { update({ q: null, by: null, group: null }); }
  const filterFields = <>
    <label>分组<select value={filters.by} onChange={event => update({ by: event.target.value || null, group: null }, true)}>
      <option value="">全部影片</option>{Object.entries(groups).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
    </select></label>
    {filters.by && <GroupSelect by={filters.by} group={filters.group} onChange={value => update({ group: value }, true)} />}
  </>;
  return <>
    <Header title="影片库"><Link className="button primary organize-link" to="/organize"><FolderInput size={16} aria-hidden />整理影片</Link></Header>
    <div className="filter-bar">
      <SearchBox key={filters.query} query={filters.query} submit={value => update({ q: value || null })} />
      <div className="filter-fields">{filterFields}</div>
      <Button className="filter-toggle" aria-label="筛选" onClick={() => setSheet(true)}><SlidersHorizontal size={17} aria-hidden />筛选</Button>
      <label className="sort-control"><span className="sr-only">排序</span><select value={filters.sort} onChange={event => update({ sort: event.target.value }, true)}>
        {Object.entries(sorts).map(([key, value]) => <option key={key} value={key}>{value}</option>)}
      </select></label>
    </div>
    {sheet && <Modal title="筛选影片" sheet onClose={() => setSheet(false)}>{filterFields}
      <div className="actions"><Button onClick={clear}>清除筛选</Button><Button className="primary" onClick={() => setSheet(false)}>查看影片</Button></div>
    </Modal>}
    <LibraryResults key={resultKey} filters={filters} clear={clear} />
  </>;
}
