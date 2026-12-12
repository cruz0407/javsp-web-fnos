import type { Task, TaskList } from './types';

export const pageSize = 12;
export const sorts = {
  'added_at:desc': '最近入库', 'added_at:asc': '最早入库',
  'updated_at:desc': '最近更新',
  'publish_date:desc': '发行日期 · 最新', 'publish_date:asc': '发行日期 · 最早',
};
// Saved links used the old task timestamp for the entry sort; entry order is now
// the durable first library record.
const legacySorts: Record<string, string> = {
  'created_at:desc': 'added_at:desc', 'created_at:asc': 'added_at:asc',
};
export const groups = { actress: '女优', producer: '片商', year: '年份', library: '媒体库' };
export const collectionFilters = {
  collection: '仅合集', not_collection: '仅非合集', unjudged: '仅未判定',
} as const;
type CollectionFilter = keyof typeof collectionFilters | '';
// Series has no directory entry in the library navigation; films link into it.
export const groupLabels = { ...groups, series: '系列' };
type Sort = keyof typeof sorts;
type GroupBy = keyof typeof groupLabels | '';

export type LibraryState = { query: string; sort: Sort; by: GroupBy; group: string | null; collection: CollectionFilter };
export function parseLibrary(params: URLSearchParams): LibraryState {
  const requested = params.get('sort') ?? '';
  const sort = legacySorts[requested] ?? requested;
  const by = params.get('by') ?? '';
  const validGroup = Object.hasOwn(groupLabels, by);
  const collection = params.get('collection') ?? '';
  return {
    query: (params.get('q') ?? '').trim().slice(0, 200),
    sort: Object.hasOwn(sorts, sort) ? sort as Sort : 'added_at:desc',
    by: validGroup ? by as GroupBy : '', group: validGroup ? params.get('group') : null,
    collection: Object.hasOwn(collectionFilters, collection) ? collection as CollectionFilter : '',
  };
}

export function libraryRequest({ query, sort, by, group, collection }: LibraryState, offset = 0) {
  const [field, direction] = sort.split(':');
  const params = new URLSearchParams({ view: 'overview', limit: String(pageSize), offset: String(offset), sort: field, direction });
  if (query) params.set('query', query);
  if (by && group !== null) { params.set('group_by', by); params.set('group', group); }
  if (collection) params.set('collection', collection);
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

// The series is the leading run of Latin letters in the film number: CJOD-522
// belongs to CJOD and CJODE-001 belongs to CJODE. NFO/Emby series names are
// not used for display or linking.
export function seriesPrefix(identifier?: string) {
  return (identifier ?? '').trim().match(/^[A-Za-z]+/)?.[0].toUpperCase() ?? '';
}

export function seriesRoute(identifier?: string) {
  const key = seriesPrefix(identifier);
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
