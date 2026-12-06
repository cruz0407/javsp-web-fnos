export type CopyProgress = {
  status?: string; source?: string; source_url?: string;
  title?: string; plot?: string; translated?: boolean; error?: string;
};

export const COPY_LABELS: Record<string, string> = {
  running: '正在抓取', success: '已写入日文文案', translated: '已写入中文译文（保留日文原文）',
  translation_failed: '翻译失败，保留日文原文', failed: '抓取失败，继续其他资料', skipped: '没有可写入的日文文案',
};

/** The section is hidden for presets and legacy tasks that never enabled copy writing. */
export function copyProgressVisible(copy?: CopyProgress): boolean {
  const status = copy?.status;
  return Boolean(copy && ((status && status !== 'disabled') || copy.title || copy.plot || copy.error));
}

export function copyStatusLabel(copy?: CopyProgress): string {
  const status = copy?.status || '';
  return COPY_LABELS[status] ?? status;
}

export function copyStatusWarning(copy?: CopyProgress): boolean {
  return copy?.status === 'failed' || copy?.status === 'translation_failed';
}
