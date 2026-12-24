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

/** Keep only the first loaded page; later pages are fetched again when scrolled. */
export function firstInfinitePage<T extends { pages: unknown[]; pageParams?: unknown[] }>(data: T | undefined): T | undefined {
  if (!data || data.pages.length <= 1) return data;
  const pageParams = Array.isArray(data.pageParams) ? data.pageParams.slice(0, 1) : data.pageParams;
  return { ...data, pages: data.pages.slice(0, 1), pageParams } as T;
}

/** Replace the matching film's collection judgement inside cached overview pages. */
export function patchOverviewCollection<T>(data: T, id: string, collection: FilmCollection): T {
  const pages = (data as { pages?: unknown } | undefined)?.pages;
  if (!Array.isArray(pages)) return data;
  let changed = false;
  const nextPages = pages.map(page => {
    const items = (page as { items?: unknown } | undefined)?.items;
    if (!Array.isArray(items)) return page;
    let itemChanged = false;
    const nextItems = items.map(item => {
      const task = item as Task | undefined;
      if (!task || task.id !== id) return item;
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
