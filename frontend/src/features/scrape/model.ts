import type { TaskList } from '../../types';

export function scrapeTaskPage({ offset, limit, total }: Pick<TaskList, 'offset' | 'limit' | 'total'>) {
  return {
    previous: offset > 0 ? Math.max(0, offset - limit) : undefined,
    next: offset + limit < total ? offset + limit : undefined,
    first: total ? offset + 1 : 0,
    last: Math.min(offset + limit, total),
  };
}
