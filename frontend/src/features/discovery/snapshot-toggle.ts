export type SnapshotView = 'first_page' | 'complete';
export type SnapshotStorage = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;
export type SnapshotChoice = { view: SnapshotView; fetchComplete: boolean };

/** Structural slice of a ranking board; keeps this module free of UI types. */
export type RankingBoard = {
  is_complete?: boolean;
  import_scope?: string;
  stale?: boolean;
  error?: string | null;
  error_code?: string;
  fetched_at?: string | null;
  imported_at?: string | null;
  items?: readonly unknown[];
  total_items?: number | null;
  imported_count?: number | null;
} | null | undefined;

export const SNAPSHOT_STORAGE_KEY = 'javsp-web.ranking-snapshot';

export function snapshotKey(source: string, period: string) {
  return `${source}:${period}`;
}

function webStorage(): SnapshotStorage | null {
  if (typeof localStorage === 'undefined') return null;
  try { return localStorage; } catch { return null; }
}

function readAll(storage: SnapshotStorage | null) {
  if (!storage) return {};
  try {
    const raw: unknown = JSON.parse(storage.getItem(SNAPSHOT_STORAGE_KEY) || '{}');
    return typeof raw === 'object' && raw !== null && !Array.isArray(raw)
      ? raw as Record<string, unknown> : {};
  } catch { return {}; }
}

export function readSnapshotPreference(
  source: string, period: string, storage: SnapshotStorage | null = webStorage(),
): boolean | null {
  const value = readAll(storage)[snapshotKey(source, period)];
  return typeof value === 'boolean' ? value : null;
}

export function writeSnapshotPreference(
  source: string, period: string, prefer: boolean,
  storage: SnapshotStorage | null = webStorage(),
) {
  if (!storage) return;
  const all = readAll(storage);
  all[snapshotKey(source, period)] = prefer;
  try { storage.setItem(SNAPSHOT_STORAGE_KEY, JSON.stringify(all)); } catch { /* private mode */ }
}

export function clearSnapshotPreference(
  source: string, period: string, storage: SnapshotStorage | null = webStorage(),
) {
  if (!storage) return;
  const all = readAll(storage);
  delete all[snapshotKey(source, period)];
  try {
    if (Object.keys(all).length) storage.setItem(SNAPSHOT_STORAGE_KEY, JSON.stringify(all));
    else storage.removeItem(SNAPSHOT_STORAGE_KEY);
  } catch { /* private mode */ }
}

/**
 * A complete board that reports itself whole outranks any first-page snapshot:
 * after a manual verification restored the board, the owner must see the whole
 * board instead of a 20-row first page.
 */
export function completeIsWhole(complete: RankingBoard): boolean {
  if (!complete) return false;
  if (complete.is_complete === false) return false;
  return complete.import_scope !== 'first_page';
}

function boardTime(board: RankingBoard): number | null {
  if (!board) return null;
  const stamp = board.imported_at ?? board.fetched_at ?? null;
  if (!stamp) return null;
  const parsed = Date.parse(stamp);
  return Number.isFinite(parsed) ? parsed : null;
}

/**
 * The switch only earns its place when the snapshot says something the complete
 * board cannot: it exists, and it is newer than a whole complete board. A
 * snapshot older than a whole complete board is redundant, so no tabs render.
 */
export function snapshotSwitchNeeded(snapshot: RankingBoard, complete: RankingBoard): boolean {
  if (!snapshot) return false;
  if (!completeIsWhole(complete)) return true;
  const snapshotAt = boardTime(snapshot);
  const completeAt = boardTime(complete);
  if (snapshotAt === null || completeAt === null) return true;
  return snapshotAt > completeAt;
}

export type SnapshotChoiceInput = {
  /** Stored user choice: true snapshot, false complete, null never chosen. */
  stored: boolean | null;
  hasSnapshot: boolean;
  completeWhole: boolean;
  firstPageLoading: boolean;
};

/**
 * Without an explicit choice the whole complete board is the default and the
 * snapshot is only a fallback for a missing or partial complete board. The
 * snapshot never becomes the default just because a row of it exists.
 */
export function snapshotView(input: SnapshotChoiceInput): SnapshotView {
  if (input.stored === true) return input.hasSnapshot ? 'first_page' : 'complete';
  if (input.stored === false) return 'complete';
  if (input.completeWhole) return 'complete';
  return input.hasSnapshot ? 'first_page' : 'complete';
}

export function snapshotChoice(input: SnapshotChoiceInput): SnapshotChoice {
  const view = snapshotView(input);
  return {
    view,
    // An explicit "complete" choice requests the live board at once; while a
    // snapshot might still win the probe, the complete request waits for it.
    fetchComplete: view === 'complete' && (!input.firstPageLoading || input.stored === false),
  };
}

export function sameBoard(
  aSource: string, aPeriod: string, bSource: string, bPeriod: string,
): boolean {
  return aSource === bSource && aPeriod === bPeriod;
}