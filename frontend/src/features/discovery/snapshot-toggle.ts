export type SnapshotView = 'first_page' | 'complete';
export type SnapshotStorage = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;
export type SnapshotChoice = { view: SnapshotView; fetchComplete: boolean };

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

/** No stored choice means the existing behaviour: prefer the first-page snapshot. */
export function effectiveSnapshotPreference(stored: boolean | null): boolean {
  return stored ?? true;
}

export function snapshotView(preferSnapshot: boolean, hasSnapshot: boolean): SnapshotView {
  return preferSnapshot && hasSnapshot ? 'first_page' : 'complete';
}

export function snapshotChoice(input: {
  preferSnapshot: boolean; hasSnapshot: boolean; firstPageLoading: boolean;
}): SnapshotChoice {
  const view = snapshotView(input.preferSnapshot, input.hasSnapshot);
  return {
    view,
    // Turning snapshots off requests the live board immediately; while they are
    // preferred, an absent snapshot only exists once the probe has finished.
    fetchComplete: view === 'complete' && (!input.firstPageLoading || !input.preferSnapshot),
  };
}

export function sameBoard(
  aSource: string, aPeriod: string, bSource: string, bPeriod: string,
): boolean {
  return aSource === bSource && aPeriod === bPeriod;
}