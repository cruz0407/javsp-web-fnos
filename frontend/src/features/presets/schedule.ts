// Pure helpers for the /next schedule sync editor. Kept React-free so they can
// be exercised by node --experimental-strip-types without a browser.

export type ScheduleRunResult = { count: number; skipped: boolean; message?: string };

export function scheduleRunMessage(result: ScheduleRunResult): string {
  const count = Number.isFinite(result.count) ? result.count : 0;
  if (count > 0) return `已创建 ${count} 个任务。`;
  const message = (result.message ?? '').trim();
  return message || (result.skipped ? '本次已跳过。' : '本次没有创建任务。');
}
