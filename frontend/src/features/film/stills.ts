import type { Task } from '../../types';

/** Two rows of four keep the gallery scannable before the reader asks for every still. */
export const stillPreviewLimit = 8;

export const stillCount = (task: Pick<Task, 'fanart_count'>) => Math.max(0, Math.trunc(Number(task.fanart_count) || 0));

export const visibleStillCount = (count: number, expanded: boolean) =>
  count > stillPreviewLimit && !expanded ? stillPreviewLimit : count;

export const stillTitle = (index: number, total: number) => `剧照 ${index + 1} / ${total}`;

export function stepStill(index: number, total: number, delta: number) {
  if (total <= 0) return 0;
  return Math.min(total - 1, Math.max(0, index + delta));
}
