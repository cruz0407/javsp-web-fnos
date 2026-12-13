const prefix = 'javsp-web.chunk-retry:';

/** One reload per chunk per window; a broken bundle must not loop the tab. */
export const CHUNK_RETRY_WINDOW_MS = 30_000;

type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

// Chrome, Firefox and Safari word a failed dynamic import differently; a route
// chunk removed by a deploy is the case worth one automatic reload.
const chunkError = /dynamically imported module|module script failed|error loading dynamically imported module/i;

export const isChunkLoadError = (error: unknown) => chunkError.test(String(error));

/** True when this chunk may reload the page now; records the attempt. */
export function markChunkRetry(storage: StorageLike, name: string, now = Date.now()) {
  try {
    const previous = Number(storage.getItem(prefix + name) || 0);
    if (previous && now - previous < CHUNK_RETRY_WINDOW_MS) return false;
    storage.setItem(prefix + name, String(now));
    return true;
  } catch {
    // Storage can be unavailable; show the inline failure instead of reloading forever.
    return false;
  }
}

export function clearChunkRetry(storage: StorageLike, name: string) {
  try { storage.removeItem(prefix + name); } catch { /* nothing persisted */ }
}