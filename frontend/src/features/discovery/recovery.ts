/** Structural slice of a ranking response; keeps this module free of UI types. */
export type RankingSignal = {
  source?: string;
  period?: string;
  page?: number;
  imported_page?: number | null;
  items?: readonly unknown[];
  error?: string | null;
  error_code?: string;
  stale?: boolean;
  fetched_at?: string | null;
  failed_at?: string | null;
  imported_at?: string | null;
  import_origin?: string;
  import_scope?: string;
  imported_count?: number | null;
  total_items?: number | null;
  is_complete?: boolean;
  operation_id?: string;
  verification_id?: string;
  version?: string | number;
  board_version?: string | number;
  revision?: string | number;
  verification?: { available?: boolean } | null;
} | null | undefined;

export type VerificationOperation = {
  /** Identifier accepted by the verification status endpoint. */
  id: string;
  /** Correlated operation id shared by the verification record and the new board. */
  operation_id: string;
  source: string;
  period: string;
  page: number;
  /** Epoch milliseconds when this operation started. */
  started_at: number;
  expected_version?: string;
  import_scope?: string;
};

const STORAGE_KEY = 'javsp-web.ranking-verification';
const LOCK_KEY = 'javsp-web.ranking-verification-lock';
const CHANNEL_NAME = 'javsp-ranking-verification';
const verificationIdPattern = /^[A-Za-z0-9_-]{1,128}$/;
const LOCK_TTL_MS = 15_000;
const CLOCK_TOLERANCE_MS = 1_500;

type StoredWait = VerificationOperation;

type StoredWaits = Record<string, StoredWait>;

export type RankingVerificationEvent = {
  type: 'wait' | 'done' | 'cancel';
  wait: VerificationOperation;
};

function webStorage(): Storage | null {
  if (typeof localStorage === 'undefined') return null;
  try { return localStorage; } catch { return null; }
}

export function verificationKey(source: string, period: string, page = 1) {
  return page === 1 ? `${source}:${period}` : `${source}:${period}:${page}`;
}

function positivePage(value: unknown, fallback = 1): number {
  const page = typeof value === 'number' ? value : Number(value);
  return Number.isInteger(page) && page > 0 ? page : fallback;
}

function text(value: unknown) {
  return typeof value === 'string' ? value.trim() : '';
}

function epochMs(value: unknown): number | undefined {
  if (typeof value === 'number' && Number.isFinite(value) && value > 0) {
    return value > 1e12 ? value : value * 1000;
  }
  if (typeof value === 'string' && value.trim()) {
    const numeric = Number(value);
    if (Number.isFinite(numeric) && numeric > 0) return numeric > 1e12 ? numeric : numeric * 1000;
    const parsed = Date.parse(value);
    if (Number.isFinite(parsed)) return parsed;
  }
  return undefined;
}

function isStoredWait(value: unknown): value is StoredWait {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const record = value as Record<string, unknown>;
  return typeof record.id === 'string' && verificationIdPattern.test(record.id);
}

function normalizeStoredWait(value: StoredWait): StoredWait {
  return {
    id: value.id,
    operation_id: value.operation_id || value.id,
    source: value.source,
    period: value.period,
    page: positivePage(value.page, 1),
    started_at: Number.isFinite(value.started_at) && value.started_at > 0 ? value.started_at : Date.now(),
    ...(value.expected_version ? { expected_version: value.expected_version } : {}),
    ...(value.import_scope ? { import_scope: value.import_scope } : {}),
  };
}

function readWaits(): StoredWaits {
  const storage = webStorage();
  if (!storage) return {};
  try {
    const raw: unknown = JSON.parse(storage.getItem(STORAGE_KEY) || '{}');
    if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) return {};
    const waits: StoredWaits = {};
    for (const [key, value] of Object.entries(raw as Record<string, unknown>)) {
      if (isStoredWait(value)) waits[key] = normalizeStoredWait(value);
    }
    return waits;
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

export type RememberVerificationOptions = {
  operationId?: string;
  page?: number;
  startedAt?: number;
  expectedVersion?: string;
  importScope?: string;
};

/** Remember the pending wait so a reload or another tab resumes it instead of posting again. */
export function rememberRankingVerification(
  source: string, period: string, id: string, options: RememberVerificationOptions = {},
) {
  if (!source || !period || !verificationIdPattern.test(id)) return;
  const page = positivePage(options.page, 1);
  const wait: StoredWait = {
    id,
    operation_id: options.operationId || id,
    source, period, page,
    started_at: options.startedAt ?? Date.now(),
    ...(options.expectedVersion ? { expected_version: options.expectedVersion } : {}),
    ...(options.importScope ? { import_scope: options.importScope } : {}),
  };
  writeWaits({ ...readWaits(), [verificationKey(source, period, page)]: wait });
}

export function storedRankingWait(source: string, period: string, page = 1): VerificationOperation | null {
  if (!source || !period) return null;
  const wait = readWaits()[verificationKey(source, period, page)];
  return wait ? { ...wait, source: wait.source || source, period: wait.period || period } : null;
}

export function storedRankingVerification(source: string, period: string, page = 1): string {
  return storedRankingWait(source, period, page)?.id ?? '';
}

export function rememberRankingWait(operation: VerificationOperation) {
  rememberRankingVerification(operation.source, operation.period, operation.id, {
    operationId: operation.operation_id,
    page: operation.page,
    startedAt: operation.started_at,
    expectedVersion: operation.expected_version,
    importScope: operation.import_scope,
  });
}

export function forgetRankingVerification(source: string, period: string, id?: string, page = 1) {
  const waits = readWaits();
  const key = verificationKey(source, period, page);
  const stored = waits[key];
  if (!stored || (id !== undefined && stored.id !== id)) return;
  delete waits[key];
  writeWaits(waits);
}

export function verificationPage(record: unknown, fallback = 1): number {
  if (typeof record !== 'object' || record === null) return fallback;
  const value = record as Record<string, unknown>;
  return positivePage(value.page ?? value.target_page ?? value.imported_page, fallback);
}

export function operationFromRecord(
  record: unknown, fallback: Partial<VerificationOperation> = {},
): VerificationOperation | null {
  if (typeof record !== 'object' || record === null || Array.isArray(record)) return null;
  const data = record as Record<string, unknown>;
  const id = text(data.id) || fallback.id || '';
  const operationId = text(data.operation_id) || text(data.operationId) || fallback.operation_id || id;
  if (!verificationIdPattern.test(id) && !verificationIdPattern.test(operationId)) return null;
  const source = text(data.source) || fallback.source || '';
  const period = text(data.period) || fallback.period || '';
  const page = positivePage(data.page ?? data.target_page ?? data.imported_page, fallback.page ?? 1);
  const started = epochMs(data.started_at) ?? epochMs(data.startedAt) ?? fallback.started_at ?? 0;
  const version = text(data.version) || text(data.board_version) || text(data.expected_version)
    || fallback.expected_version || '';
  const importScope = text(data.import_scope) || fallback.import_scope || '';
  return {
    id: id || operationId,
    operation_id: operationId,
    source, period, page,
    started_at: started,
    ...(version ? { expected_version: version } : {}),
    ...(importScope ? { import_scope: importScope } : {}),
  };
}

export function recordMatchesOperation(record: unknown, operation: VerificationOperation): boolean {
  if (typeof record !== 'object' || record === null || Array.isArray(record)) return false;
  const data = record as Record<string, unknown>;
  const source = text(data.source);
  const period = text(data.period);
  if (source && source !== operation.source) return false;
  if (period && period !== operation.period) return false;
  if ((data.page ?? data.target_page ?? data.imported_page) !== undefined
      && positivePage(data.page ?? data.target_page ?? data.imported_page) !== operation.page) return false;
  const id = text(data.id);
  if (id && id !== operation.id) return false;
  const operationId = text(data.operation_id) || text(data.operationId);
  if (operationId && operationId !== operation.operation_id) {
    // An early POST response may predate operation_id; the id fallback keeps the
    // same verification matched when the status record later adds it.
    if (!(operation.operation_id === operation.id && id === operation.id)) return false;
  }
  return Boolean(source || period || id || operationId);
}

function boardOperationIds(chart: RankingSignal): string[] {
  if (!chart) return [];
  return [text(chart.operation_id), text(chart.verification_id)].filter(Boolean);
}

function boardVersion(chart: RankingSignal): string {
  if (!chart) return '';
  return text(chart.version) || text(chart.board_version) || text(chart.revision);
}

/**
 * A board only proves this round when the operation, source, period and page
 * line up and it is not an older cached import or an error/challenge page.
 */
export function boardMatchesOperation(chart: RankingSignal, operation: VerificationOperation): boolean {
  if (!chart || chart.error || chart.error_code) return false;
  if (chart.source !== operation.source || chart.period !== operation.period) return false;
  if (positivePage(chart.imported_page ?? chart.page, 1) !== operation.page) return false;
  if (!Array.isArray(chart.items) || chart.items.length === 0) return false;
  const ids = boardOperationIds(chart);
  if (operation.expected_version) {
    const version = boardVersion(chart);
    if (version && version !== operation.expected_version) return false;
  }
  if (ids.length) {
    if (ids.includes(operation.operation_id) || ids.includes(operation.id)) return true;
    return false;
  }
  const imported = epochMs(chart.imported_at);
  const fetched = epochMs(chart.fetched_at);
  const stamp = imported ?? fetched;
  if (stamp === undefined) return false;
  if (stamp < operation.started_at - CLOCK_TOLERANCE_MS) return false;
  if (imported !== undefined && operation.started_at > 0 && imported < operation.started_at - CLOCK_TOLERANCE_MS) return false;
  return chart.import_origin === 'verification' || imported !== undefined;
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

/**
 * The timestamp of the data on screen (import time first, then fetch time).
 * Undefined when the board carries no time at all.
 */
function boardStamp(chart: RankingSignal): number | undefined {
  if (!chart) return undefined;
  const imported = epochMs(chart.imported_at);
  if (imported !== undefined) return imported;
  return epochMs(chart.fetched_at);
}

/**
 * Only a board produced at or after the wait started proves that round
 * finished. An older board on screen (a cached board or an earlier verified
 * snapshot) must never cancel the verification that is running now.
 */
export function boardOutdatesWait(chart: RankingSignal, wait: VerificationOperation): boolean {
  const stamp = boardStamp(chart);
  if (stamp === undefined) return false;
  return stamp >= wait.started_at - CLOCK_TOLERANCE_MS;
}

const settling = new Set<string>();

export type SettleOptions = {
  /** The operation the current response still references as automatic work. */
  keepId?: string;
};

/**
 * Cancel a wait that is no longer needed, once per stored request. The entry is
 * removed before the request so a duplicate effect or tab cannot re-submit it.
 * A wait that the current round still references, or whose start is newer than
 * the board on screen, stays untouched (the same round is still running).
 */
export async function settleRankingVerification(
  chart: RankingSignal,
  remove: (id: string) => Promise<unknown>,
  options: SettleOptions = {},
): Promise<boolean> {
  if (!rankingRecovered(chart) || !chart?.source || !chart.period) return false;
  const page = positivePage(chart.imported_page ?? chart.page, 1);
  const wait = storedRankingWait(chart.source, chart.period, page);
  if (!wait || settling.has(wait.id)) return false;
  if (options.keepId && options.keepId === wait.id) return false;
  if (!boardOutdatesWait(chart, wait)) return false;
  settling.add(wait.id);
  forgetRankingVerification(chart.source, chart.period, wait.id, page);
  try {
    await remove(wait.id);
  } catch {
    /* 404 or a transient failure: the server expires the wait by itself. */
  } finally {
    settling.delete(wait.id);
  }
  return true;
}

function broadcastChannel(): BroadcastChannel | null {
  if (typeof BroadcastChannel === 'undefined') return null;
  try { return new BroadcastChannel(CHANNEL_NAME); } catch { return null; }
}

export function broadcastRankingVerification(type: RankingVerificationEvent['type'], wait: VerificationOperation) {
  const channel = broadcastChannel();
  if (!channel) return;
  try {
    channel.postMessage({ type, wait } satisfies RankingVerificationEvent);
  } catch { /* the storage record still carries the state */ }
  finally { channel.close(); }
}

export function subscribeRankingVerification(listener: (event: RankingVerificationEvent) => void) {
  if (typeof BroadcastChannel === 'undefined') return () => {};
  let channel: BroadcastChannel;
  try { channel = new BroadcastChannel(CHANNEL_NAME); } catch { return () => {}; }
  const handler = (event: MessageEvent<unknown>) => {
    const data = event.data as Partial<RankingVerificationEvent> | null;
    if (!data || (data.type !== 'wait' && data.type !== 'done' && data.type !== 'cancel')) return;
    if (!data.wait || typeof data.wait !== 'object' || !isStoredWait(data.wait)) return;
    listener({ type: data.type, wait: normalizeStoredWait(data.wait) });
  };
  channel.addEventListener('message', handler);
  return () => {
    channel.removeEventListener('message', handler);
    channel.close();
  };
}

type LockRecord = { owner: string; at: number };

function readLock(key: string): LockRecord | null {
  const storage = webStorage();
  if (!storage) return null;
  try {
    const raw: unknown = JSON.parse(storage.getItem(key) || 'null');
    if (typeof raw !== 'object' || raw === null) return null;
    const value = raw as Record<string, unknown>;
    return typeof value.owner === 'string' && typeof value.at === 'number'
      ? { owner: value.owner, at: value.at } : null;
  } catch { return null; }
}

function writeLock(key: string, value: LockRecord | null) {
  const storage = webStorage();
  if (!storage) return;
  try {
    if (value) storage.setItem(key, JSON.stringify(value));
    else storage.removeItem(key);
  } catch { /* storage unavailable: caller falls back to single-flight */ }
}

async function withStorageLock<T>(key: string, owner: string, run: () => Promise<T>): Promise<T> {
  const started = Date.now();
  let acquired = false;
  while (!acquired) {
    const current = readLock(key);
    const now = Date.now();
    if (!current || current.owner === owner || now - current.at > LOCK_TTL_MS) {
      writeLock(key, { owner, at: now });
      acquired = readLock(key)?.owner === owner;
    }
    if (!acquired) {
      if (Date.now() - started > 2_000) {
        writeLock(key, { owner, at: Date.now() });
        acquired = true;
        break;
      }
      await new Promise<void>(resolve => setTimeout(resolve, 25));
    }
  }
  try {
    return await run();
  } finally {
    if (readLock(key)?.owner === owner) writeLock(key, null);
  }
}

type NavigatorLocks = {
  request<T>(name: string, callback: () => Promise<T>): Promise<T>;
};

function navigatorLocks(): NavigatorLocks | null {
  if (typeof navigator === 'undefined') return null;
  const locks = (navigator as Navigator & { locks?: NavigatorLocks }).locks;
  return locks && typeof locks.request === 'function' ? locks : null;
}

const inFlight = new Map<string, Promise<{ wait: VerificationOperation; started: boolean }>>();

/**
 * Serialize verification creation per board/page across tabs and reloads. A
 * second click, tab or retry joins the stored operation instead of posting again.
 */
export function startRankingVerificationOnce(
  source: string, period: string, page: number,
  submit: () => Promise<unknown>,
  owner = `tab-${Math.random().toString(36).slice(2)}`,
): Promise<{ wait: VerificationOperation; started: boolean }> {
  const key = `${source}:${period}:${page}`;
  const previous = inFlight.get(key) ?? Promise.resolve({ wait: null as unknown as VerificationOperation, started: false });
  const task = previous.catch(() => undefined).then(async () => {
    const existing = storedRankingWait(source, period, page);
    if (existing) return { wait: existing, started: false };
    const run = async () => {
      const stored = storedRankingWait(source, period, page);
      if (stored) return { wait: stored, started: false };
      const record = await submit();
      const wait = operationFromRecord(record, { source, period, page, started_at: Date.now() });
      if (!wait) throw new Error('人工验证响应无效，请稍后重试');
      rememberRankingWait(wait);
      broadcastRankingVerification('wait', wait);
      return { wait, started: true };
    };
    const locks = navigatorLocks();
    const lockName = `javsp-ranking-verification:${source}:${period}:${page}`;
    if (locks) return locks.request(lockName, run);
    if (webStorage()) return withStorageLock(`${LOCK_KEY}:${key}`, owner, run);
    return run();
  });
  inFlight.set(key, task);
  void task.then(
    () => { if (inFlight.get(key) === task) inFlight.delete(key); },
    () => { if (inFlight.get(key) === task) inFlight.delete(key); },
  );
  return task;
}
