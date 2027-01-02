/** Types and pure helpers for the admin conversion/repair center (item 324). */
export const repairsPath = '/api/library/video-repairs';
export const repairJobPath = (id: string) => `${repairsPath}/job?id=${encodeURIComponent(id)}`;
export const repairPreviewPath = `${repairsPath}/preview`;
export const repairBatchesPath = `${repairsPath}/batches`;
export const repairActionsPath = `${repairsPath}/actions`;
export const repairSettingsPath = `${repairsPath}/settings`;
export const repairClearPath = `${repairsPath}/clear`;

export type RepairPolicy = {
  version: number;
  enabled: boolean;
  max_active: number;
  priority: 'low' | 'normal' | string;
  decode_threads: number;
  io_mib_s: number;
  cpu_percent: number;
  rss_mib: number;
  reserve_gib: number;
  adaptive_yield: boolean;
  hardware_decode: 'auto' | 'cpu' | string;
  hardware_encode: 'off' | string;
  window_enabled: boolean;
  window_start: string;
  window_end: string;
  auto_delete_verified_backup: boolean;
  require_playback: boolean;
  updated_at?: string;
};

export type CapabilityItem = {
  requested: string; observed: string; state: string; reason?: string; over_limit?: boolean;
};

export type RepairYieldReport = {
  yielding: boolean;
  reason: 'idle' | 'cpu' | 'io' | 'cpu_io' | 'unavailable' | 'disabled' | 'pending' | string;
  summary: string;
  scope: 'system' | 'delegated-cgroup' | 'unavailable' | 'disabled' | string;
  attribution?: 'self-subtracted' | 'own-io-gate' | 'none' | string;
  sample_valid: boolean;
  cpu_pressure_avg10: number;
  io_pressure_avg10: number;
  cpu_system_some_avg10: number;
  cpu_system_full_avg10: number;
  io_system_some_avg10: number;
  io_system_full_avg10: number;
  other_cpu_util_pct: number;
  own_io_mib_s: number;
};

export type RepairResources = {
  priority: CapabilityItem; nice: CapabilityItem; io_priority: CapabilityItem;
  cgroup: CapabilityItem; adaptive_yield: CapabilityItem; cpu_cap: CapabilityItem;
  io_cap: CapabilityItem; rss_watch: CapabilityItem;
  summary: string; yielding: boolean; wait_reason?: string;
  yield?: RepairYieldReport;
};

export type HardwareDecodeCaps = {
  requested: string; available: boolean; backend: string; device?: string;
  state: string; reason?: string; profiles?: string[];
  h264: boolean; hevc_main8: boolean; hevc_main10: boolean; av1: boolean; note?: string;
};

export type HardwareEncodeCaps = {
  requested: string; available: boolean; enabled: boolean; backends?: string[];
  state: string; reason?: string;
};

export type HardwareCaps = {
  decode: HardwareDecodeCaps; encode: HardwareEncodeCaps; devices?: string[]; checked_at?: string;
};

export type RepairJob = {
  id: string; batch_id: string; film_id: string; version: number; status: string;
  stage: string; stage_done: number; stage_total: number; stage_pct: number; overall_pct: number;
  rate?: string; speed?: { value: number; unit: string } | null; eta_seconds?: number | null;
  attempt: number; retry_of?: string; code: string; detail?: string; backup_state: string;
  backup_bytes?: number; allowed_actions: string[]; awaiting_playback?: boolean;
  created_at?: string; started_at?: string; updated_at?: string; finished_at?: string;
};

export type RepairBatch = {
  id: string; created_at: string; order_mode: string; schedule: string;
  paused: boolean; cancel_requested: boolean; version: number;
  counts: Record<string, number>; summary: string;
};

export type RepairQueue = {
  active: number; busy_job_id?: string; counts: Record<string, number>;
  wait_reason?: string; window: string; enabled: boolean; recovery_notices?: string[];
  free_bytes?: number; retained_bytes?: number;
};

export type RepairDeployment = {
  gate: 'auto' | 'enabled' | 'disabled' | string;
  root_source?: 'env' | 'media_dir' | 'indexed' | 'none' | string;
};

export type RepairsSession = {
  available: boolean; reason_code?: string; reason?: string;
  reason_kind?: string; failed_tool?: string;
  deployment?: RepairDeployment;
  policy: RepairPolicy; resources: RepairResources; hardware: HardwareCaps;
  queue: RepairQueue; batches: RepairBatch[]; jobs: RepairJob[]; next_cursor?: string;
};

export type RepairPreviewItem = {
  film_id: string; eligible: boolean; code?: string; detail?: string;
  rate?: string; size_bytes: number;
};

export type RepairPreview = {
  preview_id: string; expires_at: string; items: RepairPreviewItem[];
  required_bytes: number; available_bytes: number; retained_bytes: number;
  auto_delete_verified_backup: boolean; require_playback: boolean; policy_version: number;
};

export type RepairChecks = Record<string, unknown>;

export type RepairJobDetail = {
  job: RepairJob;
  events: { stage: string; code?: string; at: string; done?: number; total?: number }[];
  checks: RepairChecks;
  backup: {
    state: string; bytes: number; retained: boolean; restorable: boolean; can_cleanup: boolean;
    phase?: string; created_at?: string; deleted_at?: string; cleanup_code?: string; postchecked_at?: string;
  };
  allowed_actions: string[];
  hardware?: HardwareCaps;
};

// 343: clear-list response summary (bounded counts only, never paths or ids).
export type RepairClearResult = {
  ok: boolean; cleared_jobs: number; cleared_batches: number; cleared_events: number;
  kept_active: number; kept_backup: number; kept_other: number; remaining_jobs: number;
};

export function newRequestId(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') return crypto.randomUUID();
  const bytes = new Uint8Array(16);
  if (typeof crypto !== 'undefined' && crypto.getRandomValues) crypto.getRandomValues(bytes);
  else for (let i = 0; i < bytes.length; i += 1) bytes[i] = Math.floor(Math.random() * 256);
  return Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('');
}

export function formatBytes(value?: number): string {
  if (!value || value <= 0) return '0 B';
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let size = value;
  let index = 0;
  while (size >= 1024 && index < units.length - 1) { size /= 1024; index += 1; }
  return `${size >= 100 || index === 0 ? size.toFixed(0) : size.toFixed(1)} ${units[index]}`;
}

export function formatDuration(seconds?: number | null): string {
  if (seconds == null || !Number.isFinite(seconds) || seconds < 0) return '估算中';
  const total = Math.round(seconds);
  const minutes = Math.floor(total / 60);
  const secs = total % 60;
  if (minutes >= 60) return `${Math.floor(minutes / 60)} 小时 ${minutes % 60} 分`;
  return minutes > 0 ? `${minutes} 分 ${secs} 秒` : `${secs} 秒`;
}

export function formatTime(value?: string): string {
  if (!value) return '未记录';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString('zh-CN', { hour12: false });
}

const stageNames: Record<string, string> = {
  '': '等待', preflight: '预检', extract: '抽流', rebuild: '重建时间戳', remux: '回封',
  verify: '快速校验', verify_source: '验证源', verify_candidate: '验证候选', backing_up: '备份并核对原片', output_digest: '计算候选摘要', backup_digest: '复读校验备份',
  replacing: '原子替换', post_verify: '替换后快速校验', post_verifying: '替换后快速校验', refresh: '刷新兼容性',
  cleaning: '清理备份', job: '任务',
};
export const stageLabel = (stage: string) => stageNames[stage] || stage || '等待';

// 354: cleaning only deletes the retained backup. It has no measurable percent,
// so it must never keep showing the previous stage's percentage or overall bar.
export const isUnmeasuredStage = (stage: string) => stage === 'cleaning';

// 359: stage windows mirror go/internal/videorepair/manager.go stageWeights
// (345 quick verify: verify and post_verify each take 2%). Overall percentages
// use the backend's integer floor so labels and the bar agree.
export type RepairStageWindow = { stage: string; start: number; end: number };
const stageWindowSpecs: readonly [string, number, number][] = [
  ['preflight', 0, 3], ['extract', 3, 19], ['rebuild', 19, 39], ['remux', 39, 65],
  ['verify', 65, 67], ['output_digest', 67, 75], ['backing_up', 75, 85], ['backup_digest', 85, 93],
  ['replacing', 93, 95], ['post_verify', 95, 97], ['refresh', 97, 99], ['cleaning', 99, 100],
];
export const repairStageWindows: readonly RepairStageWindow[] = stageWindowSpecs.map(([stage, start, end]) => ({ stage, start, end }));

// Internal Build/Verify names map to weight windows exactly like overallForInternal.
const stageWeightAliases: Record<string, string> = {
  verify_source: 'verify', verify_candidate: 'verify', post_verifying: 'post_verify',
};

function percentNumber(value?: number | null): number | null {
  if (typeof value !== 'number' || !Number.isFinite(value)) return null;
  return Math.min(100, Math.max(0, value));
}

export type RepairSegmentState = 'complete' | 'current' | 'pending';

export type RepairProgressSegment = {
  stage: string; label: string; start: number; end: number; weight: number;
  state: RepairSegmentState; pct: number; fillPct: number | null; stateText: string;
  ariaLabel: string; title: string; unmeasured: boolean; ariaValueNow: number | null;
};

export type RepairProgressView = {
  stage: string; canonicalStage: string; known: boolean; unmeasured: boolean;
  currentIndex: number; stagePct: number; overallPct: number;
  completed: number; total: number; segments: RepairProgressSegment[];
};

type SegmentDraft = { state: RepairSegmentState; pct: number; label?: string; unmeasured?: boolean; fillPct?: number | null };

function segmentStateText(state: RepairSegmentState, pct: number, unmeasured: boolean): string {
  if (state === 'complete') return '已完成';
  if (state === 'pending') return '未开始';
  return unmeasured ? '进行中' : `当前 ${pct}%`;
}

function buildProgressView(input: {
  stage: string; canonicalStage: string; known: boolean; unmeasured: boolean; windows: RepairStageWindow[];
  drafts: SegmentDraft[]; currentIndex: number; stagePct: number; overallPct: number;
}): RepairProgressView {
  const segments: RepairProgressSegment[] = input.windows.map((window, index) => {
    const draft = input.drafts[index];
    const label = draft.label ?? stageLabel(window.stage);
    const unmeasured = Boolean(draft.unmeasured);
    const stateText = segmentStateText(draft.state, draft.pct, unmeasured);
    const ariaLabel = `${label}：${stateText}`;
    const fillPct = draft.fillPct !== undefined
      ? draft.fillPct
      : unmeasured ? null : draft.state === 'complete' ? 100 : draft.state === 'pending' ? 0 : draft.pct;
    const ariaValueNow = unmeasured ? null : draft.state === 'complete' ? 100 : draft.state === 'pending' ? 0 : draft.pct;
    return {
      stage: window.stage, label, start: window.start, end: window.end, weight: window.end - window.start,
      state: draft.state, pct: draft.pct, fillPct, stateText, ariaLabel, title: ariaLabel, unmeasured, ariaValueNow,
    };
  });
  return {
    stage: input.stage, canonicalStage: input.canonicalStage, known: input.known, unmeasured: input.unmeasured,
    currentIndex: input.currentIndex, stagePct: input.stagePct, overallPct: input.overallPct,
    completed: segments.filter(segment => segment.state === 'complete').length, total: segments.length, segments,
  };
}

/**
 * 359: one segmented bar for the current repair job. Completed windows are full,
 * the current window fills by stage_pct, later windows stay empty. Unknown,
 * zero-weight and empty stages never throw and fall back to overall_pct.
 */
export function progressSegments(
  job: Pick<RepairJob, 'stage' | 'stage_pct' | 'overall_pct'> & { status?: string },
  windows: readonly RepairStageWindow[] = repairStageWindows,
): RepairProgressView {
  const displayWindows = windows.filter(window => window.end > window.start);
  const rawStage = job.stage || '';
  const canonicalStage = stageWeightAliases[rawStage] ?? rawStage;
  const baseStagePct = percentNumber(job.stage_pct);
  const baseOverallPct = percentNumber(job.overall_pct);

  if (job.status === 'success' || job.status === 'success_retained') {
    return buildProgressView({
      stage: rawStage, canonicalStage, known: displayWindows.some(window => window.stage === canonicalStage), unmeasured: false,
      windows: displayWindows, drafts: displayWindows.map(() => ({ state: 'complete', pct: 100 })),
      currentIndex: -1, stagePct: 100, overallPct: 100,
    });
  }

  const currentIndex = displayWindows.findIndex(window => window.stage === canonicalStage);
  if (currentIndex >= 0) {
    const window = displayWindows[currentIndex];
    const weight = window.end - window.start;
    const unmeasured = isUnmeasuredStage(canonicalStage);
    let stagePct = 0;
    let overallPct: number;
    if (unmeasured) {
      overallPct = baseOverallPct != null && baseOverallPct >= window.start && baseOverallPct <= window.end
        ? baseOverallPct : window.start;
    } else {
      if (baseStagePct != null) stagePct = baseStagePct;
      else if (baseOverallPct != null) stagePct = Math.min(100, Math.max(0, Math.floor((baseOverallPct - window.start) * 100 / weight)));
      const derivedOverall = window.start + Math.floor(weight * stagePct / 100);
      overallPct = baseOverallPct != null && baseOverallPct >= window.start && baseOverallPct <= window.end
        ? baseOverallPct : derivedOverall;
    }
    const drafts: SegmentDraft[] = displayWindows.map((_, index) => {
      if (index < currentIndex) return { state: 'complete', pct: 100, fillPct: 100 };
      if (index === currentIndex) return {
        state: 'current', pct: unmeasured ? 0 : stagePct, fillPct: unmeasured ? null : stagePct, unmeasured,
      };
      return { state: 'pending', pct: 0, fillPct: 0 };
    });
    return buildProgressView({
      stage: rawStage, canonicalStage, known: true, unmeasured, windows: displayWindows, drafts,
      currentIndex, stagePct, overallPct,
    });
  }

  // Empty stage (queued/legacy) or a stage newer than this frontend: never throw
  // or lose overall_pct; infer the segment states from the overall percentage.
  if (!rawStage) {
    return buildProgressView({
      stage: rawStage, canonicalStage, known: false, unmeasured: false, windows: displayWindows,
      drafts: displayWindows.map(() => ({ state: 'pending', pct: 0, fillPct: 0 })),
      currentIndex: -1, stagePct: baseStagePct ?? 0, overallPct: baseOverallPct ?? 0,
    });
  }
  const overallPct = Math.min(100, Math.max(0, baseOverallPct != null && baseOverallPct > 0 ? baseOverallPct : baseStagePct ?? baseOverallPct ?? 0));
  let inferredIndex = -1;
  const drafts: SegmentDraft[] = displayWindows.map((window, index) => {
    const weight = window.end - window.start;
    if (overallPct >= window.end) return { state: 'complete', pct: 100, fillPct: 100 };
    if (overallPct > 0 && overallPct >= window.start) {
      inferredIndex = index;
      const pct = Math.min(100, Math.max(0, Math.floor((overallPct - window.start) * 100 / weight)));
      return { state: 'current', pct, fillPct: pct, label: stageLabel(rawStage) };
    }
    return { state: 'pending', pct: 0, fillPct: 0 };
  });
  return buildProgressView({
    stage: rawStage, canonicalStage, known: false, unmeasured: false, windows: displayWindows, drafts,
    currentIndex: inferredIndex, stagePct: baseStagePct ?? (inferredIndex >= 0 ? drafts[inferredIndex].pct : 0), overallPct,
  });
}

export function progressLabel(job: Pick<RepairJob, 'stage' | 'stage_pct' | 'overall_pct'>): string {
  if (isUnmeasuredStage(job.stage)) return '清理备份中…';
  const view = progressSegments({ stage: job.stage, stage_pct: job.stage_pct, overall_pct: job.overall_pct });
  const labelStage = view.known ? view.canonicalStage : job.stage;
  return `${stageLabel(labelStage)} ${view.stagePct}% · 总进度约 ${view.overallPct}%`;
}

const statusNames: Record<string, string> = {
  queued: '排队中', running: '进行中', verifying: '验证中', backing_up: '备份中', replacing: '替换中',
  post_verifying: '替换后快速校验中', refreshing: '刷新中', cleaning: '清理中', success: '已完成（备份已删除）',
  success_retained: '已完成（备份保留）', failed: '失败', skipped: '不适用', cancelled: '已取消',
  interrupted: '中断（可重试）', refresh_pending: '已替换，标记更新中', awaiting_playback: '等待实际直放确认',
  paused: '已暂停', restoring: '恢复中', rolled_back: '已回滚到原片', needs_attention: '需人工核对',
  cleanup_failed: '清理备份失败', cleanup_unknown: '删除结果待核', cleanup_failed_retained: '已修复，备份保留',
};
export const statusLabel = (status: string) => statusNames[status] || status || '未知';

export function statusTone(status: string): 'ok' | 'warn' | 'danger' | 'info' | 'muted' {
  switch (status) {
    case 'success': return 'ok';
    case 'success_retained': case 'awaiting_playback': case 'refresh_pending': case 'paused': case 'interrupted': return 'warn';
    case 'failed': case 'cleanup_failed': case 'cleanup_unknown': case 'needs_attention': return 'danger';
    case 'queued': case 'running': case 'verifying': case 'backing_up': case 'replacing': case 'post_verifying': case 'refreshing': case 'cleaning': return 'info';
    case 'rolled_back': return 'warn';
    default: return 'muted';
  }
}

export function isActiveJob(job: RepairJob): boolean {
  return ['queued', 'running', 'verifying', 'backing_up', 'replacing', 'post_verifying', 'refreshing', 'cleaning', 'restoring', 'paused', 'awaiting_playback'].includes(job.status);
}

export const actionLabels: Record<string, string> = {
  pause: '暂停', resume: '恢复', cancel: '取消', retry: '重试', restore: '恢复原片', cleanup: '清理备份',
  confirm_playback: '确认实际直放通过', retry_refresh: '重试刷新',
};

export function actionLabel(action: string): string {
  return actionLabels[action] || action;
}

export function batchSummaryLabel(summary: string): string {
  switch (summary) {
    case 'active': return '进行中'; case 'completed': return '已完成'; case 'partial': return '部分完成';
    case 'failed': return '失败'; case 'cancelled': return '已取消'; default: return '待开始';
  }
}

export function requiresConfirm(action: string): boolean {
  return action === 'restore' || action === 'cleanup' || action === 'confirm_playback' || action === 'cancel';
}

// 340: one-screen dialog copy. Short header line + one outcome line per policy;
// technical scheduling/backup details live in a collapsed <details> row.
export const repairDefaultNotice =
  '快速校验不逐帧解码，成功后仍保留原片备份，占用同卷空间。可稍后手动复核清理或恢复。';
export const repairRetainNotice =
  '修复成功或失败都会保留原片备份（占用同卷空间，可稍后手动清理或恢复）。';
export const repairAutoDeleteConsent =
  '我已停止该片的播放、下载和整理；了解修复失败会保留原片备份，快速校验成功也不自动删除备份。';
export const repairRetainConsent =
  '我已停止该片的播放、下载和整理；了解修复失败会保留原片备份，本模式成功后也保留备份并占用同卷空间。';

export function repairConsentText(autoDelete: boolean): string {
  return autoDelete ? repairAutoDeleteConsent : repairRetainConsent;
}

// 340: the dialog shows ONE checkbox, but the backend contract still requires
// three independent confirmation booleans. Map the single confirmation to all
// three; retain mode keeps confirm_auto_delete=false to match preview.AutoDelete.
export type RepairConfirmationFields = {
  confirm_backup: boolean; confirm_stopped: boolean; confirm_auto_delete: boolean;
};
export function repairConfirmationFields(confirmed: boolean, autoDelete: boolean): RepairConfirmationFields {
  const checked = confirmed === true;
  return {
    confirm_backup: checked,
    confirm_stopped: checked,
    confirm_auto_delete: autoDelete ? checked : false,
  };
}

export function groupPreviewByRate(items: RepairPreviewItem[]): { rate: string; count: number; bytes: number }[] {
  const groups = new Map<string, { rate: string; count: number; bytes: number }>();
  for (const item of items) {
    if (!item.eligible) continue;
    const key = item.rate || '未确认';
    const existing = groups.get(key) || { rate: key, count: 0, bytes: 0 };
    existing.count += 1;
    existing.bytes += item.size_bytes;
    groups.set(key, existing);
  }
  return [...groups.values()].sort((a, b) => a.rate.localeCompare(b.rate));
}

export function eligibleBytes(items: RepairPreviewItem[]): number {
  return items.reduce((sum, item) => item.eligible ? sum + (item.size_bytes || 0) : sum, 0);
}

export type RepairRateInfo = {
  key: string; fpsText: string; approximate: boolean; rate: string;
};

function formatFpsText(fps: number): string {
  const rounded = Math.round(fps * 100) / 100;
  return Number.isInteger(rounded) ? String(rounded) : rounded.toFixed(2);
}

// Exact repair frames still use the backend rational (e.g. 2997/100 or the
// derived near-CFR 258993600000/8641839451); the dialog only displays a
// human-readable fps value and marks derived rates as approximate.
export function rateFpsInfo(rate?: string): RepairRateInfo {
  const raw = (rate || '').trim();
  const match = /^(\d+)\s*\/\s*(\d+)$/.exec(raw);
  if (match) {
    const num = Number(match[1]);
    const den = Number(match[2]);
    if (Number.isFinite(num) && Number.isFinite(den) && num > 0 && den > 0) {
      const fpsText = formatFpsText(num / den);
            const exact = (num === 2997 && den === 100) || (num === 30000 && den === 1001);
      return { key: fpsText, fpsText, approximate: !exact, rate: raw };
    }
  }
  return { key: 'unknown', fpsText: '未确认', approximate: false, rate: raw };
}

export function rateFpsLabel(rate?: string): string {
  const info = rateFpsInfo(rate);
  return info.key === 'unknown' ? '未确认' : `${info.approximate ? '≈' : ''}${info.fpsText} fps`;
}

export type RepairRateDisplayGroup = {
  key: string; label: string; count: number; bytes: number; approximate: boolean; rates: string[]; fps: number;
};

// Display-only grouping: exact rates stay intact in groupPreviewByRate and in
// the backend; this merges groups that render to the same fps value (e.g.
// 2997/100, 30000/1001 and the derived near-CFR rate all show ≈29.97 fps).
export function groupPreviewRatesByDisplay(items: RepairPreviewItem[]): RepairRateDisplayGroup[] {
  const groups = new Map<string, RepairRateDisplayGroup>();
  for (const exact of groupPreviewByRate(items)) {
    const info = rateFpsInfo(exact.rate);
    const fps = info.key === 'unknown' ? 0 : Number(info.key);
    const existing = groups.get(info.key) || {
      key: info.key, label: '', count: 0, bytes: 0, approximate: false, rates: [], fps,
    };
    existing.count += exact.count;
    existing.bytes += exact.bytes;
    if (info.approximate) existing.approximate = true;
    if (exact.rate) existing.rates.push(exact.rate);
    existing.label = info.key === 'unknown'
      ? '未确认'
      : `${existing.approximate ? '≈' : ''}${info.fpsText} fps`;
    groups.set(info.key, existing);
  }
  return [...groups.values()].sort((a, b) => b.fps - a.fps || a.label.localeCompare(b.label));
}

export function eligibleItems(preview?: RepairPreview | null): RepairPreviewItem[] {
  return (preview?.items || []).filter(item => item.eligible);
}
export function skippedItems(preview?: RepairPreview | null): RepairPreviewItem[] {
  return (preview?.items || []).filter(item => !item.eligible);
}

export function capacityLabel(resources?: RepairResources): string {
  if (!resources) return '正在探测资源能力';
  return resources.summary || '资源能力未确认';
}

export function capabilityTone(state?: string): 'ok' | 'warn' | 'danger' | 'muted' {
  switch (state) {
    case 'applied': case 'available': return 'ok';
    case 'denied': case 'unsupported': return 'warn';
    case 'unverified': return 'warn';
    case 'off': return 'muted';
    default: return 'muted';
  }
}

export function capabilityStateLabel(state?: string): string {
  switch (state) {
    case 'applied': return '已生效'; case 'available': return '可用'; case 'denied': return '被拒绝';
    case 'unsupported': return '不支持'; case 'unverified': return '未验证'; case 'off': return '关闭'; default: return state || '未知';
  }
}

export function resourceLines(resources?: RepairResources): { label: string; item: CapabilityItem }[] {
  if (!resources) return [];
  return [
    { label: 'CPU 低优先级（nice）', item: resources.nice },
    { label: '磁盘优先级（ionice）', item: resources.io_priority },
    { label: 'cgroup 低权重', item: resources.cgroup },
    { label: '自适应让步（PSI）', item: resources.adaptive_yield },
    { label: 'CPU 软上限', item: resources.cpu_cap },
    { label: 'I/O 软上限', item: resources.io_cap },
    { label: '内存监控', item: resources.rss_watch },
  ];
}

const yieldPct = (value?: number) => `${Math.round(Number.isFinite(value) ? (value as number) : 0)}%`;

/** Short, truthful adaptive-yield label: names the own-app pressure behind a yield, or idle/normal. */
export function yieldLabel(resources?: RepairResources | null): string {
  const report = resources?.yield;
  if (!report) return resources?.yielding ? '正在让出：其他应用资源紧张' : '';
  switch (report.reason) {
    case 'cpu': return `正在让出：其他应用 CPU 压力 ${yieldPct(report.cpu_pressure_avg10)}`;
    case 'io': return `正在让出：其他应用磁盘 I/O 压力 ${yieldPct(report.io_pressure_avg10)}`;
    case 'cpu_io': return `正在让出：其他应用 CPU 压力 ${yieldPct(report.cpu_pressure_avg10)} / 磁盘 I/O 压力 ${yieldPct(report.io_pressure_avg10)}`;
    case 'idle': return '让步检测正常：其他应用空闲（未让出）';
    case 'unavailable': return '让步检测不可用：PSI 压力信号缺失';
    case 'disabled': return '自适应让步已关闭';
    case 'pending': return '让步检测：等待工具运行采样';
    default: return report.summary || (report.yielding ? '正在让出：其他应用资源紧张' : '');
  }
}

/** One-line evidence for the policy panel: only PSI numbers and attribution scope. */
export function yieldDetail(resources?: RepairResources | null): string {
  const report = resources?.yield;
  if (!report || !report.sample_valid) return '';
  const util = Math.round(Number.isFinite(report.other_cpu_util_pct) ? report.other_cpu_util_pct : 0);
  const ownIO = Number.isFinite(report.own_io_mib_s) ? report.own_io_mib_s.toFixed(1) : '0.0';
  const num = (value?: number) => (Number.isFinite(value) ? (value as number).toFixed(1) : '0.0');
  const scope = report.scope === 'delegated-cgroup' ? '委派 cgroup 自身压力已扣除' : '系统级 PSI（未配置委派 cgroup，按其他应用占用与本工具 I/O 归属）';
  return `最近采样（avg10）：系统 CPU some ${num(report.cpu_system_some_avg10)}% / full ${num(report.cpu_system_full_avg10)}%，系统 I/O some ${num(report.io_system_some_avg10)}% / full ${num(report.io_system_full_avg10)}%，其他应用占 CPU ${util}%，本工具读写 ${ownIO} MiB/s；${scope}`;
}

export function hardwareDecodeLabel(hardware?: HardwareCaps | null): string {
  const decode = hardware?.decode;
  if (!decode) return '硬解能力未探测';
  if (decode.available) {
    return `VAAPI 硬解可用（${decode.device || decode.backend}；H.264 ${decode.h264 ? '支持' : '未确认'}，HEVC Main8 ${decode.hevc_main8 ? '支持' : '未确认'}，HEVC Main10 ${decode.hevc_main10 ? '支持' : '未确认'}，AV1 ${decode.av1 ? '支持' : '未确认'}）。仅手动清理时的全片复核使用硬解。`;
  }
  if (decode.state === 'off') return '按策略使用 CPU 解码';
  return `硬解回退 CPU：${decode.reason || '不可用'}`;
}

export function hardwareEncodeLabel(hardware?: HardwareCaps | null): string {
  const encode = hardware?.encode;
  if (!encode) return '硬编能力未探测';
  if (encode.available && encode.backends?.length) {
    return `VAAPI 硬编能力可用（${encode.backends.join(' / ')}），但有损转换模式本版本未开放；无损路径不转码`;
  }
  return `硬编不可用/未开放：${encode.reason || '需要 VAAPI 设备与编码器支持'}`;
}

export function checksSummary(checks?: RepairChecks): string[] {
  if (!checks) return [];
  const lines: string[] = [];
  if (checks.quick === true) {
    if (!checks.passed) return ['快速校验未通过'];
    return [`快速校验通过：展示 ${String(checks.presentation_frames ?? '-')} 帧，容器、时间戳和音视频轨道符合计划；未逐帧解码`];
  }
  const backend = checks.decode_backend;
  if (backend) {
    const fallback = checks.decode_fallback;
    lines.push(`全片解码后端：${backend === 'cpu' ? 'CPU' : String(backend)}${fallback ? `（${String(fallback)}）` : ''}`);
  }
  if (typeof checks.candidate_frames === 'number') {
    lines.push(`解码帧数：源 ${String(checks.source_frames ?? '-')} / 候选 ${checks.candidate_frames}`);
  }
  if (checks.passed === true) {
    lines.push('全片验证通过：PTS 无倒退/重复，视频逐 AU 与音频逐包载荷一致，音画起止在阈值内');
  } else if (checks.passed === false) {
    lines.push('验证未通过');
  }
  return lines;
}

export function jobIsRefreshing(job?: RepairJob | null): boolean {
  return Boolean(job && (job.status === 'refresh_pending' || job.status === 'refreshing'));
}

export function deploymentGateLabel(gate?: string): string {
  switch (gate) {
    case 'disabled': return '部署端强制禁用';
    case 'enabled': return '部署端显式允许（仍需管理员开启）';
    case 'auto': default: return '由管理员中心控制（默认关闭）';
  }
}

export function repairRootSourceLabel(source?: string): string {
  switch (source) {
    case 'env': return '部署端指定根目录';
    case 'media_dir': return '自动推导（媒体目录）';
    case 'indexed': return '自动推导（已索引视频）';
    case 'none': return '未找到可用根目录';
    default: return '未确认';
  }
}

export function repairDeploymentSummary(session?: RepairsSession): string {
  if (!session) return '';
  const gate = deploymentGateLabel(session.deployment?.gate);
  return `${gate} · 根目录：${repairRootSourceLabel(session.deployment?.root_source)}`;
}

export function waitReasonText(session?: RepairsSession): string {
  if (!session) return '';
  if (!session.available) return session.reason || '修复功能当前不可用';
  return session.queue?.wait_reason || '';
}

// 355: unavailable banner view derived from the latest API snapshot. Once a
// runtime tool recheck recovers, the refetched session hides the banner without
// any page reload.
export function repairAvailabilityNotice(session?: Pick<RepairsSession, 'available' | 'reason_code' | 'reason' | 'reason_kind' | 'failed_tool'>): { code: string; detail: string } | null {
  if (!session || session.available) return null;
  return {
    code: session.reason_code || 'UNAVAILABLE',
    detail: session.reason || '运行环境未就绪；历史、恢复告警仍保留，禁止开启新任务。',
  };
}

// 355: poll cadence for the repair center session. Active jobs keep the live
// progress cadence; a TOOLS_UNAVAILABLE state gets a bounded retry poll so a
// runtime recovery surfaces in the UI; healthy idle stays silent.
export function repairSessionPollInterval(data?: Pick<RepairsSession, 'available' | 'reason_code' | 'jobs'>): number | false {
  if (!data) return false;
  const hasActive = (data.jobs || []).some(job => (isActiveJob(job) && job.status !== 'paused') || job.status === 'refresh_pending');
  if (hasActive) return 2000;
  if (!data.available && data.reason_code === 'TOOLS_UNAVAILABLE') return 5000;
  return false;
}

export function activeJobs(jobs: RepairJob[]): RepairJob[] {
  return jobs.filter(job => ['running', 'verifying', 'backing_up', 'replacing', 'post_verifying', 'refreshing', 'cleaning', 'restoring', 'awaiting_playback'].includes(job.status));
}

export function queueJobs(jobs: RepairJob[]): RepairJob[] {
  return jobs.filter(isActiveJob);
}

export function historyJobs(jobs: RepairJob[]): RepairJob[] {
  return jobs.filter(job => !isActiveJob(job));
}

export function backupJobs(jobs: RepairJob[], details: Record<string, RepairJobDetail | undefined>): RepairJob[] {
  return jobs.filter(job => {
    const detail = details[job.id];
    const state = detail?.backup?.state || job.backup_state;
    return Boolean(state && state !== 'none' && state !== 'deleted' && (detail?.backup?.retained ?? true));
  });
}

// 343: list-only clearable terminal jobs. Kept in sync with the backend's
// clearableStatuses + protected backup ledger rule so the button matches what
// POST /clear will actually remove.
const clearableStatuses = ['success', 'failed', 'skipped', 'cancelled', 'interrupted'];
export function clearableJobs(jobs: RepairJob[]): RepairJob[] {
  return jobs.filter(job => clearableStatuses.includes(job.status)
    && (job.backup_state === 'none' || job.backup_state === 'deleted'));
}

export const repairClearConfirmText =
  '只清除列表中的已完成/失败/已取消等终态记录；不删除原片、备份和备份记录，不影响正在运行、排队中的任务。';

export function repairClearSummary(result: RepairClearResult): string {
  const parts: string[] = [];
  if (result.cleared_jobs > 0 || result.cleared_batches > 0) {
    parts.push(`已清除 ${result.cleared_jobs} 条任务记录${result.cleared_batches > 0 ? `、${result.cleared_batches} 个空批次` : ''}`);
  } else {
    parts.push('没有可清除的列表记录');
  }
  if (result.kept_active > 0) parts.push(`保留 ${result.kept_active} 条进行中/排队任务`);
  if (result.kept_backup > 0) parts.push(`保留 ${result.kept_backup} 条与备份/恢复相关的记录`);
  if (result.kept_other > 0) parts.push(`保留 ${result.kept_other} 条其他记录`);
  if (result.cleared_jobs > 0 || result.cleared_batches > 0) parts.push('原片与备份均未删除');
  return `${parts.join('；')}。`;
}
