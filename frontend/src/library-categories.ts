import type { GroupList } from './types.ts';

export const groupPageSize = 24;
/** Prefetch the next category page while the tail sentinel is this close to the viewport bottom. */
export const groupPrefetchMargin = 160;

export type GroupEntry = GroupList['groups'][number];
export type GroupTail = 'unknown' | 'near' | 'far';

/** De-duplicates pages by group key so a shifted offset window cannot render a card twice. */
export function uniqueGroupEntries(pages: Pick<GroupList, 'groups'>[] = []): GroupEntry[] {
  const seen = new Set<string>();
  const entries: GroupEntry[] = [];
  for (const { groups } of pages) {
    for (const group of groups) {
      if (seen.has(group.key)) continue;
      seen.add(group.key);
      entries.push(group);
    }
  }
  return entries;
}

/**
 * Next offset for the group directory, or undefined when nothing is left.
 * `offset` is the page param the request was built with; the backend clamps
 * `last.offset` to a page boundary, so a mismatch means the data shifted and
 * this window cannot be continued safely. `total <= loaded` also ends the
 * directory even when `offset + groups.length` still looks short.
 */
export function nextGroupOffset(last: GroupList, requestedOffset: number, pages: Pick<GroupList, 'groups'>[]): number | undefined {
  if (last.offset !== requestedOffset || last.groups.length === 0) return undefined;
  const next = last.offset + last.groups.length;
  if (next <= requestedOffset || next >= last.total) return undefined;
  if (uniqueGroupEntries(pages).length >= last.total) return undefined;
  return next;
}

/** Where the directory tail sits relative to the viewport plus the prefetch margin. */
export function groupTailPosition(sentinelTop: number, viewportHeight: number, margin = groupPrefetchMargin): GroupTail {
  return sentinelTop <= viewportHeight + margin ? 'near' : 'far';
}

/**
 * The manual fallback button is only offered once the directory already fills
 * the viewport (and its prefetch margin); while the first screen is still
 * shorter the sentinel keeps loading pages on its own.
 */
export function showGroupLoadMore({ tail, hasNextPage, isError, hasEntries }: {
  tail: GroupTail; hasNextPage: boolean; isError: boolean; hasEntries: boolean;
}): boolean {
  return hasEntries && tail === 'far' && hasNextPage && !isError;
}
