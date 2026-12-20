export type LibraryAnchor = { id: string; top: number };
export type LibraryPosition = { hash: string; y: number; count: number; anchor?: LibraryAnchor };

type AnchorCard = { id: string; top: number; bottom: number };

const prefix = 'javsp-web.library-position:';

/** Pick the first fully visible card below the viewport top, or the closest visible card. */
export function pickLibraryAnchor(cards: readonly AnchorCard[], viewportHeight: number): LibraryAnchor | undefined {
  if (!(viewportHeight > 0)) return undefined;
  const visible = cards.filter(card => card.id && card.bottom > 0 && card.top < viewportHeight);
  if (!visible.length) return undefined;
  const below = visible.filter(card => card.top >= 0);
  const pick = below.length
    ? below.reduce((best, card) => card.top < best.top ? card : best)
    : visible.reduce((best, card) => card.top > best.top ? card : best);
  return { id: pick.id, top: Math.round(pick.top) };
}

/** Resolve the scroll offset that puts the saved anchor card back at its viewport offset. */
export function resolveLibraryScroll(position: LibraryPosition, currentY: number,
  anchor: Pick<AnchorCard, 'id' | 'top'> | undefined, maxScroll: number): number {
  const raw = position.anchor && anchor && position.anchor.id === anchor.id
    ? currentY + anchor.top - position.anchor.top
    : position.y;
  return Math.min(Math.max(0, Math.round(raw)), Math.max(0, Math.round(maxScroll)));
}

/** Validate one stored browsing position against the history entry's current search string. */
export function parseLibraryPosition(raw: string | null, hash: string): LibraryPosition | undefined {
  if (!raw) return undefined;
  try {
    const value: unknown = JSON.parse(raw);
    if (!value || typeof value !== 'object') return undefined;
    const { hash: savedHash, y, count, anchor } = value as Record<string, unknown>;
    if (savedHash !== hash || typeof y !== 'number' || !Number.isFinite(y) || y < 0) return undefined;
    const loaded = typeof count === 'number' && Number.isFinite(count) && count > 0 ? Math.floor(count) : 0;
    const position: LibraryPosition = { hash, y: Math.round(y), count: loaded };
    if (anchor && typeof anchor === 'object') {
      const { id, top } = anchor as Record<string, unknown>;
      if (typeof id === 'string' && id && typeof top === 'number' && Number.isFinite(top)) {
        position.anchor = { id, top: Math.round(top) };
      }
    }
    return position;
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
