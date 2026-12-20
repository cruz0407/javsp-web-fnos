import type { FilmLocationState, LibraryReturnState, Task } from './types';

/**
 * A library summary may paint the first frame only for the film that owns it.
 * History state survives reloads and version links, so a stale or foreign
 * summary must never leak the previous film's title or artwork.
 */
export function filmSummary(state: unknown, id?: string): Task | undefined {
  if (!state || typeof state !== 'object' || !('film' in state) || !id) return undefined;
  const film = state.film;
  if (!film || typeof film !== 'object' || !('id' in film) || film.id !== id) return undefined;
  // The guarded id proves this is the opened film; the remaining fields are the
  // list payload the library already typed as Task.
  return film as Task;
}

/** Version links keep the image-search alternatives but must not carry the previous film's summary. */
export function filmVersionState(state: unknown): Pick<FilmLocationState, 'imageSearchVersions'> | undefined {
  if (!state || typeof state !== 'object' || !('imageSearchVersions' in state)) return undefined;
  const versions = state.imageSearchVersions;
  if (!Array.isArray(versions)) return undefined;
  // Router state written by the image-search page; the next film recomputes its alternatives.
  return { imageSearchVersions: versions as FilmLocationState['imageSearchVersions'] };
}

/** Only an explicit library link can send the detail back button through history. */
export function filmLibraryReturn(state: unknown): LibraryReturnState | undefined {
  if (!state || typeof state !== 'object' || !('libraryReturn' in state)) return undefined;
  const value = state.libraryReturn;
  if (!value || typeof value !== 'object') return undefined;
  const { key, search } = value as Record<string, unknown>;
  if (typeof key !== 'string' || !key || typeof search !== 'string') return undefined;
  if (search && !search.startsWith('?')) return undefined;
  return { key, search };
}
