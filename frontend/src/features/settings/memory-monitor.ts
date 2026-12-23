export type MemoryCgroupStat = {
  file?: number;
  anon?: number;
  kernel?: number;
  slab?: number;
  slab_reclaimable?: number;
  slab_unreclaimable?: number;
  shmem?: number;
  active_file?: number;
  inactive_file?: number;
  active_anon?: number;
  inactive_anon?: number;
  sock?: number;
  page_tables?: number;
  kernel_stack?: number;
  file_mapped?: number;
  file_dirty?: number;
  file_writeback?: number;
  pgfault?: number;
  pgmajfault?: number;
};

export type MemoryCgroupEvents = {
  low?: number;
  high?: number;
  max?: number;
  oom?: number;
  oom_kill?: number;
  oom_group_kill?: number;
};

export type MemoryPsiLine = {
  avg10: number;
  avg60: number;
  avg300: number;
  total: number;
};

export type MemoryCgroup = {
  available: boolean;
  version: number;
  path?: string;
  current?: number;
  peak?: number;
  limit?: number;
  stat: MemoryCgroupStat;
  events?: MemoryCgroupEvents;
  psi?: { some?: MemoryPsiLine; full?: MemoryPsiLine };
  error?: string;
};

export type MemoryProcess = {
  pid: number;
  comm?: string;
  rss?: number;
  hwm?: number;
  pss?: number;
  rss_anon?: number;
  rss_file?: number;
  threads?: number;
};

export type MemoryProcesses = {
  source?: string;
  listed?: number;
  inspected?: number;
  truncated?: boolean;
  error?: string;
  top?: MemoryProcess[];
};

export type MemoryGoStats = {
  heap_alloc: number;
  heap_sys: number;
  heap_inuse: number;
  heap_idle: number;
  heap_released: number;
  stack_inuse: number;
  sys: number;
  next_gc?: number;
  num_gc: number;
  goroutines: number;
};

export type MemorySample = {
  ts: string;
  ts_unix_ms: number;
  seq: number;
  pid: number;
  os: string;
  arch: string;
  interval_s?: number;
  cgroup: MemoryCgroup;
  processes: MemoryProcesses;
  go: MemoryGoStats;
  truncated?: boolean;
};

export type MemoryHistoryStats = {
  file: string;
  file_exists: boolean;
  current_bytes: number;
  backup_files: number;
  total_bytes: number;
};

export type MemoryBurstConfig = {
  enabled: boolean;
  threshold_bytes: number;
  interval_seconds: number;
  max_duration_seconds: number;
  stable_samples: number;
  scan_interval_seconds: number;
  short_lived_limit: number;
};

export type MemoryMonitorStatus = {
  enabled: boolean;
  read_only: boolean;
  interval_seconds: number;
  min_interval_seconds: number;
  file: string;
  max_file_bytes: number;
  max_backups: number;
  max_total_bytes: number;
  max_line_bytes: number;
  samples_written: number;
  last_sample_at?: string;
  last_write_error?: string;
  log_writable: boolean | null;
  history: MemoryHistoryStats;
  ops_file?: string;
  ops_history?: MemoryHistoryStats;
  burst_config?: MemoryBurstConfig;
  last_sample: MemorySample | null;
};

export type MemoryClearScopeResult = {
  scope: string;
  removed_files: number;
  removed_bytes: number;
  removed_lines: number;
  error?: string;
};

export type MemoryClearResult = {
  scope: string;
  removed_files: number;
  removed_bytes: number;
  removed_lines: number;
  details: MemoryClearScopeResult[];
  status_kept: boolean;
  history: MemoryHistoryStats;
  ops_history: MemoryHistoryStats;
};

export type MemoryHistoryResponse = {
  count: number;
  limit: number;
  truncated: boolean;
  skipped_invalid?: number;
  file: string;
  max_lines: number;
  max_export_bytes: number;
  read_error?: string;
  lines: MemorySample[];
};

export const memoryMonitorPath = '/api/memory-monitor';
export const memoryMonitorHistoryPath = '/api/memory-monitor/history';
export const memoryMonitorOperationsPath = '/api/memory-monitor/operations';
export const memoryMonitorSamplePath = '/api/memory-monitor/sample';
export const memoryMonitorClearPath = '/api/memory-monitor/clear';
export const memoryMonitorExportPath = '/api/memory-monitor/history?export=1';
export const memoryMonitorOperationsExportPath = '/api/memory-monitor/operations?export=1';
export const memoryMonitorHistoryLines = 20;

export const memoryStatFields: readonly [keyof MemoryCgroupStat, string][] = [
  ['file', '文件缓存 file'],
  ['anon', '匿名内存 anon'],
  ['kernel', '内核 kernel'],
  ['slab', 'slab'],
  ['slab_reclaimable', 'slab 可回收'],
  ['slab_unreclaimable', 'slab 不可回收'],
  ['shmem', '共享内存 shmem'],
  ['active_file', '活跃文件页 active_file'],
  ['inactive_file', '不活跃文件页 inactive_file'],
  ['active_anon', '活跃匿名页 active_anon'],
  ['inactive_anon', '不活跃匿名页 inactive_anon'],
  ['sock', '套接字 sock'],
  ['page_tables', '页表 page_tables'],
  ['kernel_stack', '内核栈 kernel_stack'],
  ['file_mapped', '映射文件 file_mapped'],
  ['file_dirty', '脏页 file_dirty'],
  ['file_writeback', '回写中 file_writeback'],
];

const binaryUnits = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];

/** Formats a byte count using the same binary units the kernel reports. */
export function formatBytes(value?: number | null): string {
  if (value === undefined || value === null || !Number.isFinite(value)) return '—';
  const sign = value < 0 ? '-' : '';
  let size = Math.abs(value);
  let unit = 0;
  while (size >= 1024 && unit < binaryUnits.length - 1) {
    size /= 1024;
    unit += 1;
  }
  if (unit === 0) return `${sign}${Math.round(size)} B`;
  return `${sign}${size >= 100 ? size.toFixed(0) : size.toFixed(1)} ${binaryUnits[unit]}`;
}

export function formatNumber(value?: number | null): string {
  if (value === undefined || value === null || !Number.isFinite(value)) return '—';
  return Math.round(value).toLocaleString('zh-CN');
}

export function formatInterval(seconds?: number | null): string {
  if (seconds === undefined || seconds === null || !Number.isFinite(seconds)) return '—';
  if (Number.isInteger(seconds)) return `${seconds} 秒`;
  return `${seconds.toFixed(2)} 秒`;
}

export function formatSampleTime(ts?: string): string {
  if (!ts) return '—';
  const date = new Date(ts);
  if (Number.isNaN(date.getTime())) return ts;
  return date.toLocaleString('zh-CN', { hour12: false });
}

export function logWritableText(logWritable: boolean | null | undefined, error?: string): string {
  if (logWritable === true) return '可写';
  if (logWritable === false) return error ? `不可写（${error}）` : '不可写';
  return '未知（尚未采样）';
}

export function canManualSample(status?: Pick<MemoryMonitorStatus, 'enabled'> | null): boolean {
  return status?.enabled === true;
}

/** Rows for the cgroup stat table: every known field, absent fields shown as —. */
export function cgroupStatRows(stat?: MemoryCgroupStat | null): [string, string][] {
  return memoryStatFields.map(([key, label]) => [label, formatBytes(stat?.[key])]);
}

export function processRows(processes?: MemoryProcesses | null): MemoryProcess[] {
  return Array.isArray(processes?.top) ? processes.top : [];
}

export function historyRows(lines?: MemorySample[] | null): MemorySample[] {
  return Array.isArray(lines) ? lines : [];
}

/** First process (already sorted by RSS desc) is the only one shown in history. */
export function topProcessText(sample: MemorySample): string {
  const top = processRows(sample.processes)[0];
  if (!top) return '—';
  const comm = top.comm || '未知进程';
  return `${comm} · PID ${top.pid} · ${formatBytes(top.rss)}`;
}

/** Summary string for the bounded history file on disk. */
export function historyUsageText(status: Pick<MemoryMonitorStatus, 'history' | 'max_total_bytes'>): string {
  const total = status.history?.total_bytes ?? 0;
  return `${formatBytes(total)} / ${formatBytes(status.max_total_bytes)}`;
}

export function limitsText(status: Pick<MemoryMonitorStatus, 'max_file_bytes' | 'max_backups' | 'max_total_bytes' | 'max_line_bytes'>): string {
  return `单文件 ${formatBytes(status.max_file_bytes)} · 保留 ${status.max_backups} 份备份 · 总计 ${formatBytes(status.max_total_bytes)} · 单行 ${formatBytes(status.max_line_bytes)}`;
}

export function cgroupAvailabilityText(sample?: MemorySample | null): string {
  if (!sample) return '暂无采样';
  const cgroup = sample.cgroup;
  if (!cgroup.available) return cgroup.error || 'cgroup 统计不可用';
  return `cgroup v${cgroup.version}`;
}

/** Human summary for the clear-logs confirmation result. */
export function clearLogsSummary(result: Pick<MemoryClearResult, 'removed_files' | 'removed_bytes' | 'removed_lines' | 'status_kept'>): string {
  const kept = result.status_kept ? '；已保留最近一次状态快照' : '';
  return `已清除 ${result.removed_files} 个监控日志文件（${formatBytes(result.removed_bytes)}，${formatNumber(result.removed_lines)} 行）${kept}。`;
}

export function burstConfigText(config?: MemoryBurstConfig | null): string {
  if (!config) return '—';
  if (!config.enabled) return '已关闭';
  return `file 增长 ≥ ${formatBytes(config.threshold_bytes)} 触发 · 每 ${formatInterval(config.interval_seconds)} 采样 · 上限 ${formatInterval(config.max_duration_seconds)} · 稳定 ${config.stable_samples} 次退出 · 进程扫描 ${formatInterval(config.scan_interval_seconds)}`;
}
