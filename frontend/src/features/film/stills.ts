import { artworkId, artworkVersion } from '../../artwork.ts';
import type { Task } from '../../types';
import { isAuxiliaryTask, linkedFilmAvailable } from './linked.ts';

/** Default preview keeps the gallery scannable before the reader asks for every still. */
export const stillPreviewLimit = 6;

type ArtworkTask = Pick<Task, 'task_type' | 'cover_count' | 'fanart_count' | 'linked_cover_count' | 'linked_fanart_count'>
  & Partial<Pick<Task, 'status' | 'linked_film_id' | 'linked_film_status'>>;

/**
 * Backfill tasks never download images of their own: when the associated film
 * record is resolved their counts come from that film. Copy tasks always read
 * only the association; the other backfill types fall back to their own counts
 * when no film record exists (e.g. an artwork repair on a new film).
 */
export const artworkCount = (task: ArtworkTask, kind: 'cover' | 'fanart') => {
  const own = kind === 'cover' ? task.cover_count : task.fanart_count;
  const linked = kind === 'cover' ? task.linked_cover_count : task.linked_fanart_count;
  const useLinked = task.task_type === 'copy' || linkedFilmAvailable(task as Parameters<typeof linkedFilmAvailable>[0]);
  const value = useLinked ? linked : isAuxiliaryTask(task) ? own : own ?? linked;
  return Math.max(0, Math.trunc(Number(value) || 0));
};

export const stillCount = (task: ArtworkTask) => artworkCount(task, 'fanart');

export const visibleStillCount = (count: number, expanded: boolean, limit = stillPreviewLimit) =>
  count > limit && !expanded ? limit : count;

export const stillTitle = (index: number, total: number) => `剧照 ${index + 1} / ${total}`;

/**
 * Below-the-fold still slices that may be in flight at once. The film detail
 * page opens with its own detail request plus the hero backdrop and poster; the
 * browser allows six HTTP/1.1 connections per host, so letting the visible
 * stills fire as one batch filled the pool and queued the next page's detail
 * request behind six slice decodes (the 2026-12-19 卡顿 HAR: three detail
 * requests aborted after 760-1182ms with `blocked` = 1182ms and `wait` = 0, i.e.
 * never sent). Two at a time keeps a slot free and still fills the strip.
 */
export const stillSliceConcurrency = 2;

/**
 * Next slice indexes to admit from the wanted (visible) set: not yet requested,
 * lowest index first (left-to-right, the order the reader sees them), capped at
 * `limit` minus what is already in flight.
 */
export function admitStillSlices(wanted: Iterable<number>, requested: ReadonlySet<number>,
  inflight: ReadonlySet<number>, limit = stillSliceConcurrency, count = Number.POSITIVE_INFINITY): number[] {
  const room = Math.max(0, Math.trunc(limit) - inflight.size);
  if (room === 0) return [];
  const candidates = [...new Set(wanted)]
    .filter(index => Number.isInteger(index) && index >= 0 && index < count
      && !requested.has(index) && !inflight.has(index))
    .sort((left, right) => left - right);
  return candidates.slice(0, room);
}

/**
 * Identity of one still-strip generation: a different record or a different
 * artwork version. The strip resets its admission state when this changes, and
 * every observer/load callback that belongs to an older generation must be
 * ignored (a stale callback freeing or filling a slot of the new generation is
 * how the strip used to stall).
 */
export const stillSliceKey = (task: { id: string }
  & Partial<Pick<Task, 'task_type' | 'linked_film_id' | 'linked_film_status' | 'status'
    | 'updated_at' | 'finished_at' | 'artwork_version'>>) =>
  `${artworkId(task)}|${artworkVersion(task)}`;

export function stepStill(index: number, total: number, delta: number) {
  if (total <= 0) return 0;
  return Math.min(total - 1, Math.max(0, index + delta));
}

/** FC2 films are the only ones with a local frame-extraction entry. */
const fc2Pattern = /FC2[-_ ]*(?:PPV[-_ ]*)?\d{5,9}/i;

export const isFc2Film = (task: Pick<Task, 'progress' | 'title' | 'name' | 'file_name' | 'input_directory' | 'input_files'>) => {
  const values = [
    task.progress?.metadata?.dvdid, task.title, task.name, task.file_name, task.input_directory,
    ...(task.input_files ?? []),
  ];
  return values.some(value => typeof value === 'string' && fc2Pattern.test(value));
};
