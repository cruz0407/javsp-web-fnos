import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  artwork, artworkId, artworkSrcSet, posterCoverSizes, posterCoverSrcSet, posterCoverWidths,
} from '../src/artwork.ts';
import type { Task } from '../src/types.ts';

const task = {
  id: 'film-1', status: 'succeeded', task_type: 'scrape',
  updated_at: '2026-12-19T00:00:00+08:00',
} as Task;

void test('poster cover srcSet asks the bounded derivative widths with matching w descriptors', () => {
  assert.deepEqual([...posterCoverWidths], [320, 480, 768, 1280]);
  assert.equal(posterCoverSrcSet(task),
    '/api/tasks/film-1/cover/0?v=2026-12-19T00%3A00%3A00%2B08%3A00&width=320 320w, ' +
    '/api/tasks/film-1/cover/0?v=2026-12-19T00%3A00%3A00%2B08%3A00&width=480 480w, ' +
    '/api/tasks/film-1/cover/0?v=2026-12-19T00%3A00%3A00%2B08%3A00&width=768 768w, ' +
    '/api/tasks/film-1/cover/0?v=2026-12-19T00%3A00%3A00%2B08%3A00&width=1280 1280w');
  // The width derivative never carries thumbnail=true; the square/portrait box
  // is chosen by the cover endpoint itself.
  assert.ok(!posterCoverSrcSet(task).includes('thumbnail=true'));
  assert.ok(posterCoverSizes.includes('260px'));
});

void test('custom cover widths and copy-task artwork id keep the same URL shape', () => {
  const copy = { ...task, id: 'copy-1', task_type: 'copy', linked_film_id: 'film-9' } as Task;
  assert.equal(artworkId(copy), 'film-9');
  assert.equal(artworkId(task), 'film-1');
  assert.equal(posterCoverSrcSet(copy, [480]),
    '/api/tasks/film-9/cover/0?v=2026-12-19T00%3A00%3A00%2B08%3A00&width=480 480w');
  assert.equal(artwork(task, 'cover', 0, true),
    '/api/tasks/film-1/cover/0?v=2026-12-19T00%3A00%3A00%2B08%3A00&thumbnail=true');
  assert.equal(artworkSrcSet(task, 'fanart', 1, [480, 768]),
    '/api/tasks/film-1/fanart/1?v=2026-12-19T00%3A00%3A00%2B08%3A00&width=480 480w, ' +
    '/api/tasks/film-1/fanart/1?v=2026-12-19T00%3A00%3A00%2B08%3A00&width=768 768w');
});