export type ChannelHealthSource = {
  source: string;
  status: string;
  status_text: string;
  reason: string;
  status_code: number;
  breaker: 'closed' | 'open' | 'half_open';
  breaker_text: string;
  consecutive_failures: number;
  cooldown_remaining: number;
  cooldown_seconds: number;
  last_probe_at: string;
  last_scrape_at: string;
  last_skipped_at: string;
  last_success_at: string;
  origin: string;
  elapsed_ms: number | null;
  stage: string;
  request_timeout_ms: number;
  service_wait_ms: number;
  budget_ms: number;
  parent_timeout_ms: number;
  sample: string;
  module_path: string;
  module_sha256: string;
  active: boolean;
  usable: boolean;
  permanent_unusable: boolean;
  skipped: boolean;
  hit_rate: number | null;
  trips: number;
  threshold: number;
  probe_samples: number;
  scrape_samples: number;
  scrape_success: number;
  scrape_failures: number;
  severity: number;
};

export type ChannelHealth = {
  sources: ChannelHealthSource[];
  summary: {
    total: number;
    active: number;
    ok: number;
    tripped: number;
    half_open: number;
    unusable: number;
    unchecked: number;
    skipped_names: string[];
  };
  settings: {
    auto_probe_enabled: boolean;
    probe_interval_seconds: number;
    probe_timeout_seconds: number;
    probe_concurrency: number;
    cooldown_seconds: number;
    cooldown_max_seconds: number;
  };
  threshold: number;
  generated_at: string;
};

export type HealthTone = 'ok' | 'warn' | 'danger' | 'muted';

const HEALTHY: Record<string, true> = { ok: true, not_found: true, duplicate: true };
const TRANSIENT: Record<string, true> = { invalid_response: true, unchecked: true, skipped: true };

export function healthTone(status: string): HealthTone {
  if (HEALTHY[status]) return 'ok';
  if (status === 'inconclusive') return 'warn';
  if (TRANSIENT[status]) return 'muted';
  if (status === 'timeout' || status === 'network_error' || status === 'dns_error') return 'warn';
  return 'danger';
}

export function cooldownText(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return '冷却结束，等待试探';
  if (seconds < 60) return `${Math.ceil(seconds)} 秒后试探`;
  return `${Math.ceil(seconds / 60)} 分钟后试探`;
}

/** A real zero is shown as measured; a missing measurement is unknown. */
export function elapsedText(ms?: number | null): string {
  if (ms == null) return '耗时未知';
  const value = Math.max(0, ms);
  if (value < 1000) return `耗时 ${Math.round(value)} 毫秒`;
  return `耗时 ${(value / 1000).toFixed(1)} 秒`;
}

const STAGE_TEXT: Record<string, string> = {
  config: '读取配置',
  module_load: '加载模块',
  parse: '请求解析',
  crawl: '请求解析',
  budget: '探活预算',
  parent_timeout: '父进程截止',
  child_exit: '子进程退出',
  spawn: '启动探活',
  probe_error: '探活异常',
  no_result: '无结果',
  done: '完成',
};

export function stageText(stage?: string): string {
  if (!stage) return '';
  return STAGE_TEXT[stage] ?? stage;
}

/** The API emits local `YYYY-MM-DDTHH:mm:ss`; render it without a timezone shift. */
export function healthTime(value?: string): string {
  if (!value) return '未记录';
  return value.replace('T', ' ').slice(0, 19);
}

export function isHealthyStatus(status: string): boolean {
  return Boolean(HEALTHY[status]);
}
