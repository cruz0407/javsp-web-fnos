import type { Task } from '../../types';

/** Default preview keeps the gallery scannable before the reader asks for every still. */
export const stillPreviewLimit = 6;

type ArtworkTask = Pick<Task, 'task_type' | 'cover_count' | 'fanart_count' | 'linked_cover_count' | 'linked_fanart_count'>;

/** Copy tasks never download images; their counts come from the associated film. */
export const artworkCount = (task: ArtworkTask, kind: 'cover' | 'fanart') => {
  const copy = task.task_type === 'copy';
  const value = copy ? kind === 'cover' ? task.linked_cover_count : task.linked_fanart_count
    : kind === 'cover' ? task.cover_count : task.fanart_count;
  return Math.max(0, Math.trunc(Number(value) || 0));
};

export const stillCount = (task: ArtworkTask) => artworkCount(task, 'fanart');

export const visibleStillCount = (count: number, expanded: boolean, limit = stillPreviewLimit) =>
  count > limit && !expanded ? limit : count;

export const stillTitle = (index: number, total: number) => `剧照 ${index + 1} / ${total}`;

export function stepStill(index: number, total: number, delta: number) {
  if (total <= 0) return 0;
  return Math.min(total - 1, Math.max(0, index + delta));
}

/** FC2 films are the only ones with a local frame-extraction entry. */
const fc2Pattern = /FC2[-_ ]*(?:PPV[-_ ]*)?\d{5,9}/i;

export const isFc2Film = (task: Pick<Task, 'progress' | 'title' | 'name' | 'file_name' | 'input_directory' | 'input_files'>) => {
  const values = [
    task.progress?.metadata?.dvdid, task.title, task.name, task.file_name, task.input_directory,
    ...(task.input_files ?? []),
  ];
  return values.some(value => typeof value === 'string' && fc2Pattern.test(value));
};
