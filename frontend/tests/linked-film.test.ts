import assert from 'node:assert/strict';
import { test } from 'node:test';
import { artworkId } from '../src/artwork.ts';
import { artworkCount, stillCount } from '../src/features/film/stills.ts';
import { isAuxiliaryTask, linkedFilmAvailable, linkedFilmMissing } from '../src/features/film/linked.ts';
import type { Task } from '../src/types.ts';

const task = (values: Partial<Task>): Task => ({ id: 'task-1', status: 'failed', ...values });

void test('auxiliary backfill tasks resolve existing film artwork for every type', () => {
  for (const task_type of ['copy', 'actor_backfill', 'artwork_repair', 'preview']) {
    const linked = task({ task_type, linked_film_id: 'film-9', linked_film_status: 'available',
      cover_count: 0, fanart_count: 0, linked_cover_count: 1, linked_fanart_count: 3 });
    assert.equal(isAuxiliaryTask(linked), true);
    assert.equal(linkedFilmAvailable(linked), true);
    assert.equal(artworkId(linked), 'film-9');
    assert.equal(artworkCount(linked, 'cover'), 1);
    assert.equal(stillCount(linked), 3);
  }
});

void test('missing or ambiguous link keeps the task id and never fabricates artwork', () => {
  const missing = task({ task_type: 'copy', linked_film_id: 'stale-id', linked_film_status: 'missing',
    linked_cover_count: 0, linked_fanart_count: 0 });
  assert.equal(linkedFilmMissing(missing), true);
  assert.equal(linkedFilmAvailable(missing), false);
  assert.equal(artworkId(missing), 'task-1');
  assert.equal(stillCount(missing), 0);
  // A running task has not proven the film record is gone yet.
  const running = task({ status: 'running', task_type: 'actor_backfill', linked_film_status: 'missing' });
  assert.equal(linkedFilmMissing(running), false);
  // Non-copy backfill with no link keeps its own repair artwork counts.
  const repair = task({ task_type: 'artwork_repair', cover_count: 1, fanart_count: 2 });
  assert.equal(artworkCount(repair, 'cover'), 1);
  assert.equal(stillCount(repair), 2);
});
