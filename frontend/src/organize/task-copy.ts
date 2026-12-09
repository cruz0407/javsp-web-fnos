export type CopyAttempt = { source?: string; label?: string; status?: string; reason?: string };
export type CopyProgress = {
  status?: string; source?: string; source_url?: string;
  plot?: string; translated?: boolean; error?: string; attempts?: CopyAttempt[];
};

export const COPY_LABELS: Record<string, string> = {
  running: '正在抓取简介', success: '已写入日文简介', translated: '已写入中文简介（保留日文原文）',
  translation_failed: '简介翻译失败，保留日文原文', failed: '简介抓取失败，继续其他资料', skipped: '没有可写入的日文简介',
};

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
