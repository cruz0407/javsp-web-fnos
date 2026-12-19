import { taskUrl } from './api.ts';
import type { Task } from './types.ts';

export const artworkId = (task: Pick<Task, 'id' | 'task_type' | 'linked_film_id'>) =>
  // Plot-only copy tasks have no artwork of their own; the stable association ID
  // serves the film record's existing poster/stills instead.
  task.task_type === 'copy' && task.linked_film_id ? task.linked_film_id : task.id;

export const artwork = (task: Task, kind: 'cover' | 'fanart', index = 0, thumbnail = false, width?: number, scope?: 'task') => {
  const params = new URLSearchParams({ v: task.updated_at || task.finished_at || '' });
  if (thumbnail) params.set('thumbnail', 'true');
  if (width) params.set('width', String(width));
  if (scope) params.set('scope', scope);
  return `${taskUrl(artworkId(task))}/${kind}/${index}?${params}`;
};

/** Wide fanart/backdrop; library cards crop it into their portrait frame. */
export const backdrop = (task: Task, width = 480) => {
  const params = new URLSearchParams({ v: task.updated_at || task.finished_at || '' });
  params.set('width', String(width));
  return `${taskUrl(artworkId(task))}/backdrop?${params}`;
};

/** Source-set for the server's bounded derivative widths; never upscales the source. */
export const artworkSrcSet = (task: Task, kind: 'cover' | 'fanart', index: number, widths: readonly number[]) =>
  widths.map(width => `${artwork(task, kind, index, false, width)} ${width}w`).join(', ');

/**
 * Poster cover derivative widths (CSS px). The cover endpoint derives a
 * portrait JPEG whose width matches the requested width (height bounded by
 * 1.5x), so the `w` descriptors below are the actual pixel widths.
 */
export const posterCoverWidths = [320, 480, 768, 1280] as const;

/** Masonry cards stay within 174-260 CSS px on desktop; phones use 2-3 columns. */
export const posterCoverSizes = '(min-width: 700px) 260px, 46vw';

export const posterCoverSrcSet = (task: Task, widths: readonly number[] = posterCoverWidths) =>
  artworkSrcSet(task, 'cover', 0, widths);