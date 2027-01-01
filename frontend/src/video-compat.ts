export type VideoCompatState = 'ok' | 'unsupported' | 'missing' | 'error' | string;

export type VideoCompatItem = {
  film_id: string;
  film_ids: string[];
  title: string;
  dvdid: string;
  state: VideoCompatState;
  reason: string;
  missing_ctts: boolean;
  has_b_frames: boolean;
  risk: boolean;
  risk_label: string;
  container: string;
  video_codec: string;
  detect_method: string;
  checked_at: string;
  size: number;
  mtime_ns: number;
  /** Present only for administrators; non-admin responses omit path fields. */
  path?: string;
  file_name?: string;
};

export type VideoCompatSummary = {
  total: number;
  checked: number;
  risky: number;
  missing_ctts_only: number;
  safe: number;
  missing_paths: number;
  unsupported: number;
  errors: number;
  b_frames: number;
};

export type VideoCompatScan = {
  running: boolean;
  total: number;
  checked: number;
  scanned: number;
  reused: number;
  missing: number;
  unsupported: number;
  errors: number;
  risky: number;
  started_at?: string;
  finished_at?: string;
  error?: string;
};

export type VideoCompatSnapshot = {
  summary: VideoCompatSummary;
  scan: VideoCompatScan;
  updated_at?: string;
  generated_at: string;
  items: VideoCompatItem[];
};

export type CompatFilter = 'risky' | 'missing' | 'other' | 'all';

export const compatibilityPath = '/api/library/video-compatibility';

export const compatibilityFilmPath = (filmId: string) =>
  `${compatibilityPath}?film_id=${encodeURIComponent(filmId)}`;

/** Every film record id a compatibility entry belongs to (card/detail match). */
export function compatibilityFilmIds(snapshot?: VideoCompatSnapshot): Set<string> {
  const ids = new Set<string>();
  for (const item of snapshot?.items ?? []) {
    if (!item.risk) continue;
    const values = item.film_ids?.length ? item.film_ids : [item.film_id];
    for (const value of values) if (value) ids.add(value);
  }
  return ids;
}

export const compatibilityFilters: { key: CompatFilter; label: string }[] = [
  { key: 'risky', label: '高风险' },
  { key: 'missing', label: '仅缺 ctts' },
  { key: 'other', label: '跳过与异常' },
  { key: 'all', label: '全部' },
];

export const compatibilityOtherCount = (summary?: VideoCompatSummary) =>
  (summary?.unsupported ?? 0) + (summary?.missing_paths ?? 0) + (summary?.errors ?? 0);

export function matchesCompatFilter(item: VideoCompatItem, filter: CompatFilter): boolean {
  switch (filter) {
    case 'risky': return item.risk;
    case 'missing': return item.state === 'ok' && item.missing_ctts && !item.has_b_frames && !item.risk;
    case 'other': return item.state !== 'ok';
    default: return true;
  }
}

export function compatFilterCount(snapshot: VideoCompatSnapshot | undefined, filter: CompatFilter): number {
  if (!snapshot) return 0;
  if (filter === 'risky') return snapshot.summary.risky;
  if (filter === 'missing') return snapshot.summary.missing_ctts_only;
  if (filter === 'other') return compatibilityOtherCount(snapshot.summary);
  return snapshot.summary.total;
}

export function compatStateLabel(item: VideoCompatItem): string {
  switch (item.state) {
    case 'ok': return item.risk ? '高风险' : '已检测';
    case 'unsupported': return '已跳过';
    case 'missing': return '路径不存在';
    case 'error': return '读取失败';
    default: return item.state || '未检测';
  }
}

export function compatCodecLabel(codec: string): string {
  switch (codec) {
    case 'h264': return 'H.264';
    case 'hevc': return 'HEVC';
    default: return codec ? codec.toUpperCase() : '未知编码';
  }
}

const methodLabels: Record<string, string> = {
  h264_sps_vui_max_num_reorder_frames: 'H.264 SPS VUI（max_num_reorder_frames）',
  h264_sps_baseline_profile: 'H.264 Baseline 配置',
  h264_sps_no_vui: 'H.264 SPS（无 VUI 限制）',
  hevc_sps_max_num_reorder_pics: 'HEVC SPS（sps_max_num_reorder_pics）',
  slice_scan_b: '样本切片扫描（发现 B 帧）',
  slice_scan: '样本切片扫描（未见 B 帧）',
  unknown: '未判定',
};

export function compatMethodLabel(method: string): string {
  if (!method) return '未判定';
  return method.split('+').map(token => methodLabels[token] || token).join(' + ');
}

export function compatTimeLabel(value?: string): string {
  if (!value) return '未记录';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString('zh-CN', { hour12: false });
}

/** Short "why" fallback for rows whose backend reason is empty. */
export function compatItemReason(item: VideoCompatItem): string {
  if (item.risk_label) return item.risk_label;
  if (item.reason) return item.reason;
  return item.state === 'ok' ? '未发现直放兼容性问题' : compatStateLabel(item);
}

/** The film record id used for links, posters and repair selection. */
export function compatItemFilmId(item: VideoCompatItem): string {
  return item.film_id || item.film_ids?.[0] || '';
}

/**
 * The admin workspace and the read-only list only surface the high-risk class
 * (missing ctts + B frames). Other detection states stay available in the API
 * snapshot but are never mixed into the film list.
 */
export function riskyCompatItems(snapshot?: VideoCompatSnapshot): VideoCompatItem[] {
  return (snapshot?.items ?? []).filter(item => item.risk);
}

export type CompatSort = 'risk' | 'title' | 'recent';

export const compatibilitySorts: { key: CompatSort; label: string }[] = [
  { key: 'risk', label: '默认顺序' },
  { key: 'title', label: '按标题' },
  { key: 'recent', label: '最近检测' },
];

export function compatSearchText(item: VideoCompatItem): string {
  return [item.title, item.dvdid, item.file_name, compatCodecLabel(item.video_codec), compatStateLabel(item)]
    .filter(Boolean).join(' ').toLowerCase();
}

export function filterRiskyCompatItems(items: VideoCompatItem[], query = ''): VideoCompatItem[] {
  const needle = query.trim().toLowerCase();
  const risky = items.filter(item => item.risk);
  if (!needle) return risky;
  return risky.filter(item => compatSearchText(item).includes(needle));
}

export function sortCompatItems(items: VideoCompatItem[], sort: CompatSort): VideoCompatItem[] {
  if (sort === 'title') {
    return [...items].sort((a, b) => (a.title || a.dvdid || '').localeCompare(b.title || b.dvdid || '', 'zh-CN'));
  }
  if (sort === 'recent') {
    return [...items].sort((a, b) => (b.checked_at || '').localeCompare(a.checked_at || ''));
  }
  return items;
}

/** Short high-risk explanation for cards: avoids repeating the long API label. */
export function compatRiskSummary(item: VideoCompatItem): string {
  if (item.risk) return '缺少 ctts 且含 B 帧，直连播放可能抽搐。';
  return compatItemReason(item);
}
