export type LibraryPosition = { hash: string; y: number; count: number };

const prefix = 'javsp-web.library-position:';

/** Validate one stored browsing position against the history entry's current search string. */
export function parseLibraryPosition(raw: string | null, hash: string): LibraryPosition | undefined {
  if (!raw) return undefined;
  try {
    const value: unknown = JSON.parse(raw);
    if (!value || typeof value !== 'object') return undefined;
    const { hash: savedHash, y, count } = value as Record<string, unknown>;
    if (savedHash !== hash || typeof y !== 'number' || !Number.isFinite(y) || y < 0) return undefined;
    const loaded = typeof count === 'number' && Number.isFinite(count) && count > 0 ? Math.floor(count) : 0;
    return { hash, y: Math.round(y), count: loaded };
  } catch { return undefined; }
}

export function readLibraryPosition(key: string, hash: string) {
  try { return parseLibraryPosition(sessionStorage.getItem(prefix + key), hash); }
  catch { return undefined; }
}

export function writeLibraryPosition(key: string, position: LibraryPosition) {
  try { sessionStorage.setItem(prefix + key, JSON.stringify(position)); }
  catch { /* Session storage can be unavailable in private or restricted contexts. */ }
}
