import type { Task } from '../types';
import { linkedFilmMissing } from '../features/film/linked.ts';

/**
 * Only a film task owns editable poster/fanart. Scan parents and gap plans
 * aggregate child records but never have artwork of their own, and a copy task
 * whose linked film is gone has nothing to edit.
 */
export function coverEditorAvailable(task?: Task): boolean {
  if (!task) return false;
  if (task.task_type === 'scan' || task.task_type === 'gap') return false;
  if (linkedFilmMissing(task)) return false;
  return true;
}