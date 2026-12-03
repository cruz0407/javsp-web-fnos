import type { Task, TaskList } from './types';

export const pageSize = 12;
export const sorts = {
  'created_at:desc': '最近入库', 'created_at:asc': '最早入库',
  'publish_date:desc': '发行日期 · 最新', 'publish_date:asc': '发行日期 · 最早',
};
export const groups = { actress: '演员', year: '发行年份', producer: '厂商', library: '媒体库' };
type Sort = keyof typeof sorts;
type GroupBy = keyof typeof groups | '';

export type LibraryState = { query: string; sort: Sort; by: GroupBy; group: string | null };
export function parseLibrary(params: URLSearchParams): LibraryState {
  const sort = params.get('sort') ?? '';
  const by = params.get('by') ?? '';
  const validGroup = Object.hasOwn(groups, by);
  return {
    query: (params.get('q') ?? '').trim().slice(0, 200),
    sort: Object.hasOwn(sorts, sort) ? sort as Sort : 'created_at:desc',
    by: validGroup ? by as GroupBy : '', group: validGroup ? params.get('group') : null,
  };
}

export function libraryRequest({ query, sort, by, group }: LibraryState, offset = 0) {
  const [field, direction] = sort.split(':');
  const params = new URLSearchParams({ view: 'overview', limit: String(pageSize), offset: String(offset), sort: field, direction });
  if (query) params.set('query', query);
  if (by && group !== null) { params.set('group_by', by); params.set('group', group); }
  return `/api/tasks?${params}`;
}

export function nextLibraryOffset(page: TaskList, requestedOffset: number) {
  const next = page.offset + page.limit;
  if (page.offset === requestedOffset && page.items.length && next > requestedOffset && next < page.total) return next;
  return undefined;
}

export function uniqueLibraryFilms(pages: Pick<TaskList, 'items'>[]) {
  const seen = new Set<string>();
  const films: Task[] = [];
  for (const { items } of pages) {
    for (const item of items) {
      if (seen.has(item.id)) continue;
      seen.add(item.id);
      films.push(item);
    }
  }
  return films;
}
