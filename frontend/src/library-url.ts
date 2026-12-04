import type { Task, TaskList } from './types';

export const pageSize = 12;
export const sorts = {
  'created_at:desc': '最近入库', 'created_at:asc': '最早入库',
  'publish_date:desc': '发行日期 · 最新', 'publish_date:asc': '发行日期 · 最早',
};
export const groups = { actress: '女优', producer: '片商', year: '年份', library: '媒体库' };
// Series has no directory entry in the library navigation; films link into it.
export const groupLabels = { ...groups, series: '系列' };
type Sort = keyof typeof sorts;
type GroupBy = keyof typeof groupLabels | '';

export type LibraryState = { query: string; sort: Sort; by: GroupBy; group: string | null };
export function parseLibrary(params: URLSearchParams): LibraryState {
  const sort = params.get('sort') ?? '';
  const by = params.get('by') ?? '';
  const validGroup = Object.hasOwn(groupLabels, by);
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

const groupUrl = (by: keyof typeof groupLabels, group: string) => `/library?${new URLSearchParams({ by, group })}`;

// Group keys are the raw trimmed names used by /api/tasks/overview-groups and
// the overview group filter; do not resolve aliases or guess identities here.
export function libraryGroupRoute(by: keyof typeof groupLabels, key: string) {
  const group = key.trim();
  return group ? groupUrl(by, group) : undefined;
}

export function actressRoutes(value?: string | string[]) {
  const names = (Array.isArray(value) ? value : value ? [value] : []).map(name => name.trim()).filter(Boolean);
  return [...new Set(names)].map(name => ({ key: name, name, route: groupUrl('actress', name) }));
}

const seriesSeparator = '\u001f';

// Existing data has no series ID (NFO set/name, Emby SeriesName). Key the exact
// trimmed name plus its producer when present so equal names from different
// producers stay separate; missing producer remains its own exact-name group.
export function seriesKey(name: string, producer?: string) {
  const value = name.trim();
  if (!value) return undefined;
  const studio = (producer ?? '').trim();
  return studio ? `${value}${seriesSeparator}${studio}` : value;
}

export function seriesParts(key: string) {
  const [name, producer = ''] = key.split(seriesSeparator);
  return { name, producer };
}

export function seriesRoute(name: string, producer?: string) {
  const key = seriesKey(name, producer);
  return key ? libraryGroupRoute('series', key) : undefined;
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
