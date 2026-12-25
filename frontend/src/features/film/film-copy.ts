export type CopyValues = { plot?: string };
export type CopySavePayload = { plot: string; original_plot?: string };
export type CopyAttempt = { source?: string; label?: string; status?: string; result?: string; reason?: string; suggestion?: string; version?: { choice?: string; short_sha256?: string } };
export type AttemptSummary = {
  kind?: 'success' | 'all_empty' | 'request_failed' | 'mixed_failure' | 'no_sources';
  total?: number; success?: number; empty?: number; failed?: number;
  success_source?: string; empty_sources?: string[]; failed_sources?: string[];
};
export type CopyPreview = {
  code: string;
  source: string;
  source_label?: string;
  source_url: string;
  source_version?: { choice?: string; short_sha256?: string };
  original: CopyValues;
  translated: CopyValues | null;
  translation_error: string;
  existing: { plot: string; manual: boolean };
  attempts?: CopyAttempt[];
  attempt_summary?: AttemptSummary | null;
};
export type CopySelection = { plot: boolean };

const COPY_SOURCE_LABELS: Record<string, string> = {
  dmm: 'DMM/FANZA', jav321: 'Jav321 备用来源', airavfix: 'AirAV（修复版）',
  jav321fix: 'Jav321（修复版）', fanza: 'FANZA', arzon: 'Arzon', arzon_iv: 'Arzon IV',
  dl_getchu: 'DL Getchu', gyutto: 'Gyutto', mgstage: 'MGStage', njav: 'NJav', prestige: 'Prestige',
  missavfix: 'MissAV（修复版）',
};

/** Name the source that actually answered, never the primary source blindly. */
export function copySourceLabel(source: string): string {
  return COPY_SOURCE_LABELS[source] ?? (source || '未知来源');
}

export const COPY_ATTEMPT_LABELS: Record<string, string> = {
  success: '已采用', not_found: '未收录', empty_plot: '同片无简介', missing_plot: '详情缺少简介',
  wrong_code: '返回了其他番号', timeout: '请求超时', blocked: '站点拒绝访问', unavailable: '服务暂不可用',
  manual_verification: '需要人工验证', network_error: '无法连接', parse_error: '页面解析异常',
  http_error: '请求失败', invalid: '请求无法执行', failed: '抓取失败', skipped: '未命中',
};

export function copyAttemptLabel(attempt?: CopyAttempt): string {
  const result = attempt?.result || attempt?.status || 'skipped';
  return COPY_ATTEMPT_LABELS[result] ?? '已跳过';
}

export function copyAttemptSummary(preview: CopyPreview): string {
  const summary = preview.attempt_summary;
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

/** Show the translation only when the user asked for it and the server supplied it. */
export function previewCopy(preview: CopyPreview, translate: boolean): CopyValues {
  const translated = translate && preview.translated ? preview.translated : {};
  return { plot: translated.plot?.trim() || preview.original.plot?.trim() || '' };
}

export function copySelection(preview: CopyPreview, translate = false): CopySelection {
  return { plot: Boolean(previewCopy(preview, translate).plot) };
}

/** Send the confirmed plot plus its Japanese source for originalplot. */
export function copySavePayload(preview: CopyPreview, translate: boolean, selection: CopySelection): CopySavePayload {
  const plot = previewCopy(preview, translate).plot;
  if (!selection.plot || !plot) return { plot: '' };
  const original = preview.original.plot?.trim();
  return original ? { plot, original_plot: original } : { plot };
}

export type CopySaveResult = {
  ok: boolean;
  target?: 'task' | 'library' | 'media';
  film_id?: string;
  dvdid?: string;
  nfo_path?: string;
  nfo_error?: string;
};

/** Make the persistence target and NFO result visible after a save. */
export function copySavedMessage(result: CopySaveResult): { text: string; warning: boolean } {
  const target = result.target === 'library' ? '影片库记录'
    : result.target === 'media' ? '媒体服务器资料' : '任务资料';
  const base = `已保存影片文案到${target}${result.film_id ? `（${result.film_id}）` : ''}。`;
  if (result.nfo_error) return { text: `${base}NFO 未更新：${result.nfo_error}`, warning: true };
  if (result.nfo_path) return { text: `${base}NFO：${result.nfo_path}`, warning: false };
  if (result.target === 'media') return { text: `${base}该记录没有本地 NFO。`, warning: false };
  return { text: base, warning: false };
}

export function translationErrorNeedsAiSettings(error: string): boolean {
  return /AI|模型|接口|密钥|连接|Skill/i.test(error);
}
