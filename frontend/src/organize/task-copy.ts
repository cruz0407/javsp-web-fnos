export type CopyAttempt = { source?: string; label?: string; status?: string; result?: string; reason?: string; suggestion?: string; version?: { choice?: string; short_sha256?: string } };
export type AttemptSummary = {
  kind?: 'success' | 'all_empty' | 'request_failed' | 'mixed_failure' | 'no_sources';
  total?: number; success?: number; empty?: number; failed?: number;
  success_source?: string; empty_sources?: string[]; failed_sources?: string[];
};
export type CopyProgress = {
  status?: string; source?: string; source_url?: string;
  plot?: string; translated?: boolean; error?: string;
  source_version?: { choice?: string; short_sha256?: string };
  attempts?: CopyAttempt[]; attempt_summary?: AttemptSummary | null;
};

export const COPY_LABELS: Record<string, string> = {
  running: '正在抓取简介', success: '已写入日文简介', translated: '已写入中文简介（保留日文原文）',
  translation_failed: '简介翻译失败，保留日文原文', failed: '简介抓取失败，继续其他资料', skipped: '没有可写入的日文简介',
};

export const ATTEMPT_LABELS: Record<string, string> = {
  success: '已采用', not_found: '未收录', empty_plot: '同片无简介', missing_plot: '详情缺少简介',
  wrong_code: '返回了其他番号', timeout: '请求超时', blocked: '站点拒绝访问', unavailable: '服务暂不可用',
  manual_verification: '需要人工验证', network_error: '无法连接', parse_error: '页面解析异常',
  http_error: '请求失败', invalid: '请求无法执行', failed: '抓取失败', skipped: '未命中',
};

export function copyAttemptResult(attempt?: CopyAttempt): string {
  return attempt?.result || attempt?.status || 'skipped';
}

export function copyAttemptLabel(attempt?: CopyAttempt): string {
  return ATTEMPT_LABELS[copyAttemptResult(attempt)] ?? '已跳过';
}

/** The section is hidden for presets and legacy tasks that never enabled copy writing. */
export function copyProgressVisible(copy?: CopyProgress): boolean {
  const status = copy?.status;
  return Boolean(copy && ((status && status !== 'disabled') || copy.plot || copy.error));
}

export function copyStatusLabel(copy?: CopyProgress): string {
  const status = copy?.status || '';
  return COPY_LABELS[status] ?? status;
}

export function copyStatusWarning(copy?: CopyProgress): boolean {
  return copy?.status === 'failed' || copy?.status === 'translation_failed';
}

/** “全无简介” is not a source failure; “部分请求失败” is shown separately. */
export function copyAttemptSummaryLabel(copy?: CopyProgress): string {
  const summary = copy?.attempt_summary;
  if (!summary || !summary.total) return '';
  switch (summary.kind) {
    case 'success': return `已由 ${summary.success_source || '成功来源'} 取得简介，早先尝试仍保留。`;
    case 'all_empty': return `已尝试 ${summary.total} 个来源，均未收录或同片无简介；这不计为渠道故障。`;
    case 'request_failed': return `已尝试 ${summary.total} 个来源，全部请求失败；请查看逐源原因。`;
    case 'mixed_failure': return `已尝试 ${summary.total} 个来源：部分无简介、部分请求失败；请查看逐源原因。`;
    case 'no_sources': return '没有选择文案来源。';
    default: return '';
  }
}
