/** Structural slice of a ranking response; keeps this module free of UI types. */
export type RankingSignal = {
  source?: string;
  period?: string;
  items?: readonly unknown[];
  error_code?: string;
  verification?: { available?: boolean } | null;
} | null | undefined;

const STORAGE_KEY = 'javsp-web.ranking-verification';
const verificationIdPattern = /^[A-Za-z0-9_-]{1,128}$/;

type StoredWait = { id: string };
type StoredWaits = Record<string, StoredWait>;

function webStorage(): Storage | null {
  if (typeof localStorage === 'undefined') return null;
  try { return localStorage; } catch { return null; }
}

function cacheKey(source: string, period: string) {
  return `${source}:${period}`;
}

function isStoredWait(value: unknown): value is StoredWait {
  return typeof value === 'object' && value !== null && 'id' in value
    && typeof value.id === 'string' && verificationIdPattern.test(value.id);
}

function isStoredWaits(value: unknown): value is StoredWaits {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    && Object.values(value).every(isStoredWait);
}

function readWaits(): StoredWaits {
  const storage = webStorage();
  if (!storage) return {};
  try {
    const raw: unknown = JSON.parse(storage.getItem(STORAGE_KEY) || '{}');
    return isStoredWaits(raw) ? raw : {};
  } catch {
    return {};
  }
}

function writeWaits(waits: StoredWaits) {
  const storage = webStorage();
  if (!storage) return;
  try {
    if (Object.keys(waits).length) storage.setItem(STORAGE_KEY, JSON.stringify(waits));
    else storage.removeItem(STORAGE_KEY);
  } catch { /* private mode or quota: the backend still expires the wait */ }
}

/** Remember the pending wait so a reload can resume it instead of posting again. */
export function rememberRankingVerification(source: string, period: string, id: string) {
  if (!source || !period || !verificationIdPattern.test(id)) return;
  writeWaits({ ...readWaits(), [cacheKey(source, period)]: { id } });
}

export function storedRankingVerification(source: string, period: string): string {
  if (!source || !period) return '';
  return readWaits()[cacheKey(source, period)]?.id ?? '';
}

export function forgetRankingVerification(source: string, period: string, id?: string) {
  const waits = readWaits();
  const key = cacheKey(source, period);
  const stored = waits[key];
  if (!stored || (id !== undefined && stored.id !== id)) return;
  delete waits[key];
  writeWaits(waits);
}

/**
 * A challenge asks for interaction only when the backend explicitly reports it
 * and there is no usable board on screen. A cached board keeps its normal view.
 */
export function verificationBlocked(chart: RankingSignal): boolean {
  return Boolean(chart?.verification?.available)
    && chart?.error_code === 'challenge'
    && (chart?.items?.length ?? 0) === 0;
}

/** A cached board still offers a compact takeover entry, never the blocking notice. */
export function verificationInline(chart: RankingSignal): boolean {
  return Boolean(chart?.verification?.available)
    && chart?.error_code === 'challenge'
    && (chart?.items?.length ?? 0) > 0;
}

/** A completed normal load retires any wait left from an earlier attempt. */
export function rankingRecovered(chart: RankingSignal): boolean {
  return Boolean(chart) && !chart?.error_code && (chart?.items?.length ?? 0) > 0;
}

const settling = new Set<string>();

/**
 * Cancel a wait that is no longer needed, once per stored request. The entry is
 * removed before the request so a duplicate effect or tab cannot re-submit it.
 */
export async function settleRankingVerification(
  chart: RankingSignal,
  remove: (id: string) => Promise<unknown>,
): Promise<boolean> {
  if (!rankingRecovered(chart) || !chart?.source || !chart.period) return false;
  const id = storedRankingVerification(chart.source, chart.period);
  if (!id || settling.has(id)) return false;
  settling.add(id);
  forgetRankingVerification(chart.source, chart.period, id);
  try {
    await remove(id);
  } catch {
    /* 404 or a transient failure: the server expires the wait by itself. */
  } finally {
    settling.delete(id);
  }
  return true;
}