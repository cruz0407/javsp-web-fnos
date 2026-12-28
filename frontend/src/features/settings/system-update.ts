// Pure state helpers for the personal one-click system update panel.
//
// The browser only talks to two fixed same-origin endpoints; it never sends
// a URL, image, command or token. Before triggering the upgrade we remember
// the old process identity (started_at / revision / version) in localStorage,
// so after the container is recreated (new started_at, possibly a new
// revision) the panel can still tell "upgrading" from "done", even when the
// restart logged the browser out and the page is opened again later.

export const SYSTEM_UPDATE_STATUS_PATH = '/api/system-update/status';
export const SYSTEM_UPDATE_RUN_PATH = '/api/system-update/run';
export const SYSTEM_UPDATE_POLL_MS = 2000;
export const SYSTEM_UPDATE_TIMEOUT_MS = 10 * 60 * 1000;
export const SYSTEM_UPDATE_MARKER_STALE_MS = 24 * 60 * 60 * 1000;
export const SYSTEM_UPDATE_MARKER_KEY = 'javsp.system-update.marker.v1';

export type SystemUpdateState = 'idle' | 'requested' | 'accepted' | 'failed';

export type SystemUpdateStatus = {
  configured: boolean;
  version: string;
  revision: string;
  started_at: string;
  image?: string;
  upgrading: boolean;
  state: string;
  detail?: string;
  last_request_at?: string;
  hint?: string;
};

export type SystemUpdateMarker = {
  requested_at: number;
  started_at: string;
  version: string;
  revision: string;
};

export type SystemUpdatePhase = 'idle' | 'unconfigured' | 'running' | 'succeeded' | 'failed' | 'timeout';

export type StorageLike = {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
};

type RecordLike = Record<string, unknown>;

const isRecord = (value: unknown): value is RecordLike =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

const text = (value: unknown): string => typeof value === 'string' ? value : '';

export function parseStatus(value: unknown): SystemUpdateStatus {
  if (!isRecord(value)) {
    return { configured: false, version: '', revision: '', started_at: '', upgrading: false, state: 'idle' };
  }
  return {
    configured: value.configured === true,
    version: text(value.version),
    revision: text(value.revision),
    started_at: text(value.started_at),
    ...(text(value.image) ? { image: text(value.image) } : {}),
    upgrading: value.upgrading === true,
    state: text(value.state) || 'idle',
    ...(text(value.detail) ? { detail: text(value.detail) } : {}),
    ...(text(value.last_request_at) ? { last_request_at: text(value.last_request_at) } : {}),
    ...(text(value.hint) ? { hint: text(value.hint) } : {}),
  };
}

/** Snapshot the process identity before triggering the upgrade. */
export function createMarker(status: SystemUpdateStatus, now: number): SystemUpdateMarker {
  return {
    requested_at: now,
    started_at: status.started_at || '',
    version: status.version || '',
    revision: status.revision || '',
  };
}

function normalizeMarker(value: unknown, now: number): SystemUpdateMarker | null {
  if (!isRecord(value)) return null;
  const requestedAt = value.requested_at;
  if (typeof requestedAt !== 'number' || !Number.isFinite(requestedAt) || requestedAt <= 0) return null;
  // Reject clock jumps far in the future and stale markers from days ago.
  if (requestedAt > now + 60_000 || now - requestedAt > SYSTEM_UPDATE_MARKER_STALE_MS) return null;
  return {
    requested_at: requestedAt,
    started_at: text(value.started_at),
    version: text(value.version),
    revision: text(value.revision),
  };
}

export function readMarker(storage: StorageLike | null | undefined, now: number): SystemUpdateMarker | null {
  if (!storage) return null;
  let raw: string | null;
  try {
    raw = storage.getItem(SYSTEM_UPDATE_MARKER_KEY);
  } catch {
    return null;
  }
  if (!raw) return null;
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    clearMarker(storage);
    return null;
  }
  const marker = normalizeMarker(parsed, now);
  if (!marker) clearMarker(storage);
  return marker;
}

export function saveMarker(storage: StorageLike | null | undefined, marker: SystemUpdateMarker): void {
  if (!storage) return;
  try {
    storage.setItem(SYSTEM_UPDATE_MARKER_KEY, JSON.stringify(marker));
  } catch {
    // Storage may be unavailable (private mode); polling still works in-page.
  }
}

export function clearMarker(storage: StorageLike | null | undefined): void {
  if (!storage) return;
  try {
    storage.removeItem(SYSTEM_UPDATE_MARKER_KEY);
  } catch {
    // Ignore storage errors.
  }
}

/**
 * A restarted container reports a new process start time; a rebuilt image may
 * also carry a new revision or version. Any of those differences means the
 * upgrade landed. started_at is compared first because it changes on every
 * recreate even when VERSION and revision stay identical.
 */
export function detectRestart(marker: SystemUpdateMarker, status: SystemUpdateStatus): boolean {
  if (marker.started_at && status.started_at && marker.started_at !== status.started_at) return true;
  if (marker.revision && status.revision && marker.revision !== status.revision) return true;
  if (marker.version && status.version && marker.version !== status.version) return true;
  return false;
}

export function evaluateUpdatePhase(
  status: SystemUpdateStatus | null,
  marker: SystemUpdateMarker | null,
  now: number,
): SystemUpdatePhase {
  if (!marker) {
    if (status && status.configured === false) return 'unconfigured';
    return 'idle';
  }
  if (status && detectRestart(marker, status)) return 'succeeded';
  if (status && (status.upgrading || status.state === 'requested' || status.state === 'accepted')) return 'running';
  if (status && status.state === 'failed') return 'failed';
  if (now - marker.requested_at >= SYSTEM_UPDATE_TIMEOUT_MS) return 'timeout';
  return 'running';
}

export function canStartUpdate(status: SystemUpdateStatus | null, phase: SystemUpdatePhase, busy: boolean): boolean {
  return Boolean(status?.configured) && !busy && phase !== 'running';
}

export type RunReaction = 'poll' | 'stop';

/**
 * The POST /run response decides whether to keep polling: 2xx (202) and a
 * network failure (status 0 — the container may have been recreated while the
 * response was in flight) both keep waiting; an explicit 4xx/5xx from our own
 * handler means Watchtower was never triggered.
 */
export function runReaction(statusCode: number): RunReaction {
  if (statusCode === 0) return 'poll';
  return statusCode >= 200 && statusCode < 300 ? 'poll' : 'stop';
}

export function updatePhaseMessage(phase: SystemUpdatePhase, status: SystemUpdateStatus | null): string {
  switch (phase) {
    case 'unconfigured':
      return '尚未启用一键升级：请在 NAS 上按 docs/oneclick-update.md 添加 Compose override 并运行 install.sh（只需一次），然后重新打开本页。';
    case 'running':
      if (status && status.state === 'accepted' && !status.upgrading) {
        return '升级组件已接受请求，正在拉取最新镜像并重建容器；若当前已是最新镜像，容器不会重启，可刷新本页确认版本（等待过久会提示超时）。';
      }
      return '正在升级，容器会短暂重启，请稍候…页面会自动重连；重启后如要求重新登录，登录后回到本页即可看到结果。';
    case 'succeeded':
      return '升级完成，当前版本已刷新。';
    case 'failed':
      return `升级未成功：${status?.detail || '请查看 Watchtower 与 JavSP 容器状态及日志后重试。'}`;
    case 'timeout':
      return '等待超时：升级可能仍在拉取镜像、当前已是最新镜像（容器未重启），或 Watchtower 未运行。请刷新本页确认版本，并检查容器状态与 Watchtower 日志后重试。';
    default:
      return '';
  }
}
