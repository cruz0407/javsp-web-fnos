export type LinkedDir = { local_path: string; service_path: string };

export type PairSnapshot = {
  status: string;
  connected: boolean;
  expires_at?: number;
  service_url?: string;
  linked_dir?: LinkedDir;
  client_id?: string;
  client_name?: string;
  message?: string;
  remote_revoked?: boolean;
};

export type DownloadManagerSettings = {
  enabled: boolean;
  ledger_error?: string;
  service_url: string;
  connected: boolean;
  client_id?: string;
  client_name?: string;
  linked_dir?: LinkedDir;
  auto_scrape: boolean;
  preset_id: string;
  poll_interval_seconds: number;
  stability_seconds: number;
  pair?: PairSnapshot;
};

/** Seconds left on a pairing request, rounded up and never negative. */
export function remainingSeconds(expiresAt: number | undefined, nowMs: number): number {
  if (!expiresAt) return 0;
  return Math.max(0, Math.ceil((expiresAt * 1000 - nowMs) / 1000));
}

export function countdownLabel(seconds: number): string {
  const safe = Math.max(0, Math.floor(seconds));
  return `${Math.floor(safe / 60)}:${String(safe % 60).padStart(2, '0')}`;
}

export type MagnetEntryState = 'ready' | 'disabled' | 'disconnected';

/** Distinguishes a disconnected service from a connected but disabled manager. */
export function magnetEntryState(settings: DownloadManagerSettings | undefined): MagnetEntryState {
  if (!settings?.connected) return 'disconnected';
  if (!settings.enabled) return 'disabled';
  return 'ready';
}

/** Magnet submission needs both a connected Guangyapan and enabled manager. */
export function canSubmitMagnet(settings: DownloadManagerSettings | undefined): boolean {
  return magnetEntryState(settings) === 'ready';
}

export function pairStatusMessage(pair: PairSnapshot | undefined, connected: boolean): string {
  if (connected || pair?.connected) return '已连接光鸭';
  switch (pair?.status) {
    case 'pending': return pair.message || '等待光鸭管理员确认';
    case 'rejected': return pair.message || '光鸭管理员拒绝了连接请求';
    case 'expired': return pair.message || '配对请求已过期，请重新连接光鸭';
    case 'disconnected': return pair.message || '';
    default: return pair?.message || '';
  }
}
