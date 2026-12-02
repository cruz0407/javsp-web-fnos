export const pageSize = 12;
export const sorts = {
  'created_at:desc': '最近入库', 'created_at:asc': '最早入库',
  'publish_date:desc': '发行日期 · 最新', 'publish_date:asc': '发行日期 · 最早',
};
export const groups = { actress: '演员', year: '发行年份', producer: '厂商', library: '媒体库' };
type Sort = keyof typeof sorts;
type GroupBy = keyof typeof groups | '';

export type LibraryState = { query: string; sort: Sort; by: GroupBy; group: string | null; page: number };
export function parseLibrary(params: URLSearchParams): LibraryState {
  const sort = params.get('sort') ?? '';
  const by = params.get('by') ?? '';
  const page = Number(params.get('page'));
  const validGroup = Object.hasOwn(groups, by);
  return {
    query: (params.get('q') ?? '').trim().slice(0, 200),
    sort: Object.hasOwn(sorts, sort) ? sort as Sort : 'created_at:desc',
    by: validGroup ? by as GroupBy : '', group: validGroup ? params.get('group') : null,
    page: Number.isSafeInteger(page) && page > 0 && page <= Math.floor(Number.MAX_SAFE_INTEGER / pageSize) ? page : 1,
  };
}

export function libraryRequest({ query, sort, by, group, page }: LibraryState) {
  const [field, direction] = sort.split(':');
  const params = new URLSearchParams({ view: 'overview', limit: String(pageSize), offset: String((page - 1) * pageSize), sort: field, direction });
  if (query) params.set('query', query);
  if (by && group !== null) { params.set('group_by', by); params.set('group', group); }
  return `/api/tasks?${params}`;
}
