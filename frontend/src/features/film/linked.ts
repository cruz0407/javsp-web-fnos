import type { Task } from '../../types';

/**
 * Backfill children that never own the film's artwork or metadata: they show
 * the associated film record's existing poster, stills, preview and metadata.
 * Mirrors tasks.IsAuxiliaryTaskType on the Go side.
 */
export const AUXILIARY_TASK_TYPES = ['copy', 'actor_backfill', 'artwork_repair', 'preview'] as const;

type LinkedArtworkTask = Pick<Task, 'task_type' | 'linked_film_id' | 'linked_film_status' | 'status'>;

export const isAuxiliaryTask = (task: { task_type?: string } | undefined): boolean =>
  !!task?.task_type && (AUXILIARY_TASK_TYPES as readonly string[]).includes(task.task_type);

/** An auxiliary task whose existing film record was resolved by the server. */
export const linkedFilmAvailable = (task?: LinkedArtworkTask): boolean =>
  !!task && isAuxiliaryTask(task) && !!task.linked_film_id && task.linked_film_status !== 'missing';

/** Only a terminal task can truthfully say the film record is gone. */
export const linkedFilmMissing = (task?: LinkedArtworkTask): boolean =>
  !!task && isAuxiliaryTask(task) && task.linked_film_status === 'missing'
  && !['queued', 'running'].includes(task.status);

/** Name of the film id artwork/preview endpoints should use for this task. */
export const linkedArtworkId = (task?: LinkedArtworkTask): string | undefined =>
  linkedFilmAvailable(task) ? task?.linked_film_id : undefined;
