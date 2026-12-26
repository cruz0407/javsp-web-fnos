import type { BatchRetryResult, TaskList } from '../../types';

export type TaskDisplaySource = {
  id?: string; task_type?: string; title?: string; name?: string; file_name?: string;
  progress?: { metadata?: { title?: string } };
};

/** Copy tasks are named 补简介：<file> on disk; the card should show the film title first. */
export function taskDisplayName(task: TaskDisplaySource) {
  if (task.task_type === 'copy') {
    const title = [task.title, task.progress?.metadata?.title].find(value => typeof value === 'string' && value.trim());
    if (title) return title.trim();
  }
  return task.name || task.file_name || task.id || '';
}

export const retryLimit = 50;
export const terminalStatuses = ['succeeded', 'failed', 'cancelled'] as const;
export type RetryCandidate = {
  id: string; status: string; task_type?: string;
  image_retry_running?: boolean; google_cover_search_running?: boolean;
};
export type SelectionFlags = { status?: string; retryable: boolean; clearable: boolean };
export type SelectionSnapshot = { id: string; status?: string; retryable: boolean; clearable: boolean };

export const retryableTask = (task: RetryCandidate) =>
  ['failed', 'cancelled'].includes(task.status) && task.task_type !== 'media'
  && !task.image_retry_running && !task.google_cover_search_running;

/** Terminal records can leave the workbench; live, busy and library rows cannot. */
export const clearableTask = (task: RetryCandidate) =>
  terminalStatuses.includes(task.status as typeof terminalStatuses[number]) && task.task_type !== 'media'
  && !task.image_retry_running && !task.google_cover_search_running;

export const selectionFlags = (task: RetryCandidate): SelectionFlags => ({
  status: task.status, retryable: retryableTask(task), clearable: clearableTask(task),
});

export function chunkIds(ids: string[], size = retryLimit) {
  const chunks: string[][] = [];
  for (let index = 0; index < ids.length; index += size) chunks.push(ids.slice(index, index + size));
  return chunks;
}

/** A smart plan row reports its background phase instead of the generic task status. */
export function gapPlanLabel(task: { status: string; gap_plan?: { phase?: string } }) {
  if (!task.gap_plan) return '';
  if (task.status === 'running') return task.gap_plan.phase === 'creating' ? '创建修复任务中' : '扫描中';
  return ({ queued: '排队', succeeded: '已完成', failed: '失败', cancelled: '已取消' } as Record<string, string>)[task.status] ?? '';
}

export function withoutSelection(selected: Set<string>, ids: string[]) {
  if (!ids.some(id => selected.has(id))) return selected;
  const next = new Set(selected);
  for (const id of ids) next.delete(id);
  return next;
}

export function singleRetryMessage(result: BatchRetryResult, id: string) {
  const skipped = result.skipped?.find(item => item.id === id);
  if (skipped) return `重试未提交：${skipped.reason}`;
  const tasks = result.tasks ?? [];
  if (tasks.length || (result.count ?? 0) > 0) {
    // Repair children (preview/copy/artwork/actor) retry as their own task type,
    // not as a fresh mount scan, so do not promise a scan task.
    const repair = tasks.some(task => task.task_type && task.task_type !== 'scan');
    return repair ? '已提交重试，新任务会出现在列表中。' : '已提交重试，新的扫描任务会出现在列表中。';
  }
  const reason = result.skipped?.[0]?.reason;
  return reason ? `重试未提交：${reason}` : '没有任务符合重试条件，未提交重试。';
}

/** Batch response summary that never reports zero enqueued items as success. */
export function batchRetryMessage(result: BatchRetryResult) {
  const accepted = result.tasks?.length || (result.count ?? 0);
  const skipped = result.skipped ?? [];
  const reasons = [...new Set(skipped.map(item => item.reason).filter(Boolean))];
  const detail = reasons.length ? `：${reasons.join('；')}` : '';
  if (!accepted && skipped.length) return `重试未提交${detail || '：没有任务符合重试条件'}`;
  if (accepted && skipped.length) return `已提交 ${accepted} 个任务重试；${skipped.length} 个未提交${detail}`;
  if (accepted) return `已提交 ${accepted} 个任务重试。`;
  return '没有任务符合重试条件，未提交重试。';
}

const imageLabels: Record<string, string> = {
  pending: '等待处理', downloading: '下载中', running: '处理中', completed: '已保存', done: '已保存',
  failed: '失败', duplicate: '已剔除 · 重复图片', rolled_back: '已回滚', skipped: '已跳过',
};

export const imageLabel = (status?: string) => status ? imageLabels[status] || status : '无进度记录';

/** Filters and scroll offsets carried from the workbench into a task detail and back. */
export type WorkbenchSnapshot = { search: string; status: string; offset: number; scrollY: number; listTop: number };

export function workbenchSnapshot(value: unknown): WorkbenchSnapshot | undefined {
  if (!value || typeof value !== 'object') return undefined;
  const item = value as Record<string, unknown>;
  if (typeof item.search !== 'string' || typeof item.status !== 'string'
    || typeof item.offset !== 'number' || !Number.isFinite(item.offset) || item.offset < 0) return undefined;
  return {
    search: item.search, status: item.status, offset: Math.floor(item.offset),
    scrollY: typeof item.scrollY === 'number' && Number.isFinite(item.scrollY) && item.scrollY > 0 ? item.scrollY : 0,
    listTop: typeof item.listTop === 'number' && Number.isFinite(item.listTop) && item.listTop > 0 ? item.listTop : 0,
  };
}

export function scrapeTaskPage({ offset, limit, total }: Pick<TaskList, 'offset' | 'limit' | 'total'>) {
  return {
    previous: offset > 0 ? Math.max(0, offset - limit) : undefined,
    next: offset + limit < total ? offset + limit : undefined,
    first: total ? offset + 1 : 0,
    last: Math.min(offset + limit, total),
  };
}

export type TargetPresetConfig = { move_files?: boolean; path?: { output_folder_pattern?: string } };

/** 只在预设明确把资料写到源目录之外时返回目标模板；不在前端虚构路径。 */
export function targetPreview(source: string, config?: TargetPresetConfig) {
  if (!config || config.move_files === false) return undefined;
  const pattern = config.path?.output_folder_pattern?.trim();
  if (!pattern) return undefined;
  const normalize = (value: string) => value.trim().replace(/\\/g, '/').replace(/\/+$/, '');
  return normalize(pattern) === normalize(source) ? undefined : pattern;
}


/**
 * Tracks task statuses across workbench polls and reports when a task just
 * landed as succeeded. The workbench uses this to invalidate the library /
 * overview queries for that single film immediately, instead of leaving the
 * 影片库 cache stale until the whole scrape batch ends or the user reloads.
 */
export function trackSucceededTasks(previous: Map<string, string>, items: { id: string; status: string; task_type?: string }[]) {
  let landed = false;
  const next = new Map(previous);
  for (const task of items) {
    const before = previous.get(task.id);
    const libraryFilm = !task.task_type || task.task_type === 'scrape';
    if (before !== undefined && before !== 'succeeded' && task.status === 'succeeded' && libraryFilm) landed = true;
    next.set(task.id, task.status);
  }
  return { landed, next };
}
