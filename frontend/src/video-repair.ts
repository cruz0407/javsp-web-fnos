/** Types and pure helpers for the admin conversion/repair center (item 324). */
export const repairsPath = '/api/library/video-repairs';
export const repairJobPath = (id: string) => `${repairsPath}/job?id=${encodeURIComponent(id)}`;
export const repairPreviewPath = `${repairsPath}/preview`;
export const repairBatchesPath = `${repairsPath}/batches`;
export const repairActionsPath = `${repairsPath}/actions`;
export const repairSettingsPath = `${repairsPath}/settings`;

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

export type RepairResources = {
  priority: CapabilityItem; nice: CapabilityItem; io_priority: CapabilityItem;
  cgroup: CapabilityItem; adaptive_yield: CapabilityItem; cpu_cap: CapabilityItem;
  io_cap: CapabilityItem; rss_watch: CapabilityItem;
  summary: string; yielding: boolean; wait_reason?: string;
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
  verify: '全片验证', verify_source: '验证源', verify_candidate: '验证候选', backing_up: '备份原片',
  replacing: '原子替换', post_verify: '正式复验', post_verifying: '正式复验', refresh: '刷新兼容性',
  cleaning: '清理备份', job: '任务',
};
export const stageLabel = (stage: string) => stageNames[stage] || stage || '等待';

const statusNames: Record<string, string> = {
  queued: '排队中', running: '进行中', verifying: '验证中', backing_up: '备份中', replacing: '替换中',
  post_verifying: '正式复验中', refreshing: '刷新中', cleaning: '清理中', success: '已完成（备份已删除）',
  success_retained: '已完成（备份保留）', failed: '失败', skipped: '不适用', cancelled: '已取消',
  interrupted: '中断（可重试）', refresh_pending: '已替换，标记更新中', awaiting_playback: '等待实际直放确认',
  paused: '已暂停', restoring: '恢复中', rolled_back: '已回滚到原片', needs_attention: '需人工核对',
  cleanup_failed: '已修复，删除备份失败', cleanup_unknown: '删除结果待核', cleanup_failed_retained: '已修复，备份保留',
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
  pause: '暂停', resume: '回复', cancel: '取消', retry: '重试', restore: '恢复原片', cleanup: '清理备份',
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

export const repairDefaultNotice =
  '将重建视频时间戳，不重新编码。替换后会再次全片检查；全部通过即自动删除临时原片备份，之后无法在 JavSP 恢复。复验未通过则保留备份。检查可能比转换更久，期间会占用磁盘。请先停止播放、下载和整理；完成后可能需要刷新飞牛影视。';
export const repairRetainNotice =
  '将重建视频时间戳，不重新编码。替换后会再次全片检查；保留模式会保留原片备份并占用同卷空间，可稍后手动清理或恢复。检查可能比转换更久，期间会占用磁盘。请先停止播放、下载和整理；完成后可能需要刷新飞牛影视。';
export const repairAutoDeleteConsent = '我了解复验通过后将永久移除本次原片备份（无法在 JavSP 恢复）';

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

export function hardwareDecodeLabel(hardware?: HardwareCaps | null): string {
  const decode = hardware?.decode;
  if (!decode) return '硬解能力未探测';
  if (decode.available) {
    return `VAAPI 硬解可用（${decode.device || decode.backend}；H.264 ${decode.h264 ? '支持' : '未确认'}，HEVC Main8 ${decode.hevc_main8 ? '支持' : '未确认'}，HEVC Main10 ${decode.hevc_main10 ? '支持' : '未确认'}，AV1 ${decode.av1 ? '支持' : '未确认'}）。实际后端以全片验证结果为准。`;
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

export function activeJobs(jobs: RepairJob[]): RepairJob[] {
  return jobs.filter(job => ['running', 'verifying', 'backing_up', 'replacing', 'post_verifying', 'refreshing', 'cleaning', 'restoring', 'awaiting_playback'].includes(job.status));
}

export function queueJobs(jobs: RepairJob[]): RepairJob[] {
  return jobs.filter(job => ['queued', 'paused', 'running', 'verifying', 'backing_up', 'replacing', 'post_verifying', 'refreshing', 'cleaning', 'restoring', 'awaiting_playback'].includes(job.status));
}

export function historyJobs(jobs: RepairJob[]): RepairJob[] {
  return jobs.filter(job => !queueJobs([job]).length);
}

export function backupJobs(jobs: RepairJob[], details: Record<string, RepairJobDetail | undefined>): RepairJob[] {
  return jobs.filter(job => {
    const detail = details[job.id];
    const state = detail?.backup?.state || job.backup_state;
    return Boolean(state && state !== 'none' && state !== 'deleted' && (detail?.backup?.retained ?? true));
  });
}
