import { taskUrl } from './api.ts';
import { linkedArtworkId } from './features/film/linked.ts';
import type { Task } from './types.ts';

type ArtworkIdentity = { id: string }
  & Partial<Pick<Task, 'task_type' | 'linked_film_id' | 'linked_film_status' | 'status'>>;

export const artworkId = (task: ArtworkIdentity) =>
  // Backfill tasks carry no artwork of their own; the associated film record's
  // stable id serves its existing poster/stills/preview instead.
  linkedArtworkId(task as Parameters<typeof linkedArtworkId>[0]) ?? task.id;

/**
 * Canonical artwork version shared by every view of the same film/artwork.
 * The backend supplies `artwork_version` for local films (the owning film
 * record's revision, or a linked auxiliary task's associated film revision);
 * legacy/fixture payloads fall back to the old updated_at/finished_at stamp.
 */
export const artworkVersion = (task: Pick<Task, 'updated_at' | 'finished_at' | 'artwork_version'>) =>
  task.artwork_version !== undefined && task.artwork_version !== null
    ? String(task.artwork_version) : (task.updated_at || task.finished_at || '');

/** One URL builder for artwork derivatives (fixed parameter order: v first). */
export const artworkUrl = (id: string, version: string, kind: 'cover' | 'fanart', index = 0,
  thumbnail = false, width?: number, scope?: 'task') => {
  const params = new URLSearchParams({ v: version });
  if (thumbnail) params.set('thumbnail', 'true');
  if (width) params.set('width', String(width));
  if (scope) params.set('scope', scope);
  return `${taskUrl(id)}/${kind}/${index}?${params}`;
};

export const artwork = (task: Task, kind: 'cover' | 'fanart', index = 0, thumbnail = false, width?: number, scope?: 'task') =>
  artworkUrl(artworkId(task), artworkVersion(task), kind, index, thumbnail, width, scope);

export const coverThumbnailUrl = (id: string, version: string) => artworkUrl(id, version, 'cover', 0, true);

/** Wide fanart/backdrop; library cards crop it into their portrait frame. */
export const backdrop = (task: Task, width = 480) => {
  const params = new URLSearchParams({ v: artworkVersion(task) });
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

/** Preview collage URL; `localVersion` only bumps for an in-page retry/regeneration. */
export const previewArtwork = (task: Task, localVersion = 0) =>
  `${taskUrl(artworkId(task))}/preview?v=${encodeURIComponent(artworkVersion(task))}-${localVersion}`;
