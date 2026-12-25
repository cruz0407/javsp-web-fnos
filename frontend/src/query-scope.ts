import type { FilmCollection, Task } from './types.ts';

/** `/api/tasks?view=overview&limit=1&offset=0`: the library liveness probe. */
export const overviewProbePath = '/api/tasks?view=overview&limit=1&offset=0';

/** Task list queries (`overview` / `manual` / `all`); never detail, playback,
 *  preview status or children endpoints, which have a path segment after the id. */
export const isTaskListPath = (value: unknown): value is string =>
  typeof value === 'string' && /^\/api\/tasks\?view=(manual|overview|all)&/.test(value);

/** A film detail key (`/api/tasks/{id}`) without a sub-resource suffix. */
export const isFilmDetailPath = (value: unknown): value is string =>
  typeof value === 'string' && /^\/api\/tasks\/[^/?#]+$/.test(value);

/** Overview list queries except the 1-item probe, which polls under its own timer. */
export const isOverviewListKey = (queryKey: readonly unknown[]) =>
  isTaskListPath(queryKey[0]) && /^\/api\/tasks\?view=overview&/.test(queryKey[0] as string)
  && queryKey[0] !== overviewProbePath;

/** Task list keys a record write may refresh, excluding the liveness probe. */
export const isRecordListKey = (queryKey: readonly unknown[]) =>
  isTaskListPath(queryKey[0]) && queryKey[0] !== overviewProbePath;

/**
 * Overview group queries: CollectionHeader keys the URL path itself, while
 * LibraryCategories keys `['overview-groups', by, search]`.
 */
export const isOverviewGroupsKey = (queryKey: readonly unknown[]): boolean => {
  const first = queryKey[0];
  if (first === 'overview-groups') return true;
  return typeof first === 'string' && /^\/api\/tasks\/overview-groups(\?|$)/.test(first);
};

/**
 * Reads served from the backend's 30s availability cache (overview pages and
 * overview groups) accept `refresh=1` to bypass it once.
 */
export const isAvailabilityReadPath = (value: unknown): value is string =>
  typeof value === 'string'
  && (/^\/api\/tasks\?view=overview&/.test(value) || /^\/api\/tasks\/overview-groups(\?|$)/.test(value));

/**
 * URL of one explicit user refresh: the same availability-cached read plus
 * `refresh=1`, so an external deletion is visible at once instead of after the
 * backend TTL. Polling and the 1-item liveness probe never take the flag.
 */
export function manualRefreshPath(path: string): string {
  if (path === overviewProbePath || !isAvailabilityReadPath(path)) return path;
  const index = path.indexOf('?');
  const base = index === -1 ? path : path.slice(0, index);
  const params = new URLSearchParams(index === -1 ? '' : path.slice(index + 1));
  params.set('refresh', '1');
  return `${base}?${params}`;
}

/** Keep only the first loaded page; later pages are fetched again when scrolled. */
export function firstInfinitePage<T extends { pages: unknown[]; pageParams?: unknown[] }>(data: T | undefined): T | undefined {
  if (!data || data.pages.length <= 1) return data;
  const pageParams = Array.isArray(data.pageParams) ? data.pageParams.slice(0, 1) : data.pageParams;
  return { ...data, pages: data.pages.slice(0, 1), pageParams } as T;
}

/**
 * Replace the matching film's collection judgement inside cached overview pages.
 * `ids` may hold both an auxiliary task id opened as `/film/{id}` and its
 * resolved `linked_film_id`: overview cards carry the film record id.
 */
export function patchOverviewCollection<T>(data: T, ids: string | readonly string[], collection: FilmCollection): T {
  const wanted = new Set(typeof ids === 'string' ? [ids] : ids);
  const pages = (data as { pages?: unknown } | undefined)?.pages;
  if (!Array.isArray(pages)) return data;
  let changed = false;
  const nextPages = pages.map(page => {
    const items = (page as { items?: unknown } | undefined)?.items;
    if (!Array.isArray(items)) return page;
    let itemChanged = false;
    const nextItems = items.map(item => {
      const task = item as Task | undefined;
      if (!task || !wanted.has(task.id)) return item;
      itemChanged = true;
      return { ...task, collection };
    });
    if (!itemChanged) return page;
    changed = true;
    return { ...(page as object), items: nextItems };
  });
  return changed ? { ...(data as object), pages: nextPages } as T : data;
}

/** A collection-filtered overview query must reload when the edited film leaves its filter. */
export function overviewCollectionFilterMismatch(path: unknown, collection: FilmCollection): boolean {
  if (!isOverviewListKey([path])) return false;
  const filter = new URLSearchParams((path as string).slice((path as string).indexOf('?') + 1)).get('collection');
  return Boolean(filter) && filter !== collection.state;
}
