import assert from 'node:assert/strict';
import { test } from 'node:test';
import { artwork, artworkId, artworkSrcSet, artworkUrl, artworkVersion, backdrop, coverThumbnailUrl, previewArtwork } from '../src/artwork.ts';
import { stillSliceKey } from '../src/features/film/stills.ts';
import type { Task } from '../src/types.ts';

const canonical = '2026-12-09T20:53:00.895550+08:00';

const film: Task = {
  id: 'film-66', status: 'succeeded', task_type: 'scrape',
  updated_at: '2026-12-09T20:53:00.895550+08:00',
  finished_at: '2026-12-09T20:53:00.639941+08:00',
  artwork_version: '2026-12-09T20:53:00.895550+08:00',
};
const copy: Task = {
  id: 'copy-1', status: 'succeeded', task_type: 'copy',
  linked_film_id: 'film-66', linked_film_status: 'available',
  updated_at: '2026-12-12T16:49:11.084601+08:00',
  finished_at: '2026-12-11T00:00:00+08:00',
  artwork_version: '2026-12-09T20:53:00.895550+08:00',
};
const preview: Task = {
  id: 'preview-1', status: 'succeeded', task_type: 'preview',
  linked_film_id: 'film-66', linked_film_status: 'available',
  updated_at: '2026-12-13T08:00:00+08:00',
  artwork_version: '2026-12-09T20:53:00.895550+08:00',
};

void test('linked tasks with different updated_at share the film canonical artwork version', () => {
  assert.equal(artworkId(copy), 'film-66');
  assert.equal(artworkId(preview), 'film-66');
  assert.equal(artworkVersion(film), artworkVersion(copy));
  assert.equal(artworkVersion(film), artworkVersion(preview));
  for (const task of [film, copy, preview]) {
    assert.equal(artwork(task, 'cover', 0, true),
      '/api/tasks/film-66/cover/0?v=2026-12-09T20%3A53%3A00.895550%2B08%3A00&thumbnail=true');
    assert.equal(artwork(task, 'fanart', 2, false, 320),
      '/api/tasks/film-66/fanart/2?v=2026-12-09T20%3A53%3A00.895550%2B08%3A00&width=320');
    assert.equal(artworkSrcSet(task, 'fanart', 0, [320, 480]),
      '/api/tasks/film-66/fanart/0?v=2026-12-09T20%3A53%3A00.895550%2B08%3A00&width=320 320w, '
      + '/api/tasks/film-66/fanart/0?v=2026-12-09T20%3A53%3A00.895550%2B08%3A00&width=480 480w');
    assert.equal(backdrop(task),
      '/api/tasks/film-66/backdrop?v=2026-12-09T20%3A53%3A00.895550%2B08%3A00&width=480');
    assert.equal(previewArtwork(task),
      '/api/tasks/film-66/preview?v=2026-12-09T20%3A53%3A00.895550%2B08%3A00-0');
  }
});

void test('one URL builder serves component, category and editor thumbnail shapes', () => {
  assert.equal(coverThumbnailUrl('film-66', canonical),
    artwork(film, 'cover', 0, true));
  assert.equal(artworkUrl('film-66', canonical, 'fanart', 2, false, 320),
    artwork(film, 'fanart', 2, false, 320));
});

void test('still strips keep one key for one artwork and reset after a version change', () => {
  assert.equal(stillSliceKey(film), stillSliceKey(copy));
  assert.equal(stillSliceKey(film), stillSliceKey(preview));
  assert.notEqual(stillSliceKey(film), stillSliceKey({ ...film, artwork_version: '2026-12-14T00:00:00+08:00' }));
});

void test('editing/regenerating artwork changes every URL together', () => {
  const edited = { ...film, artwork_version: '2026-12-14T01:02:03+08:00' };
  for (const build of [
    (task: Task) => artwork(task, 'cover', 0, true),
    (task: Task) => artwork(task, 'fanart', 0, false, 320),
    (task: Task) => backdrop(task, 1280),
    (task: Task) => previewArtwork(task, 0),
  ]) {
    assert.notEqual(build(film), build(edited));
  }
  // A local in-page preview retry suffix still changes only the preview URL,
  // while the base version remains the shared canonical value.
  assert.notEqual(previewArtwork(edited, 0), previewArtwork(edited, 1));
  assert.match(previewArtwork(edited, 1), /v=2026-12-14T01%3A02%3A03%2B08%3A00-1$/);
});

void test('legacy payloads without artwork_version keep the updated_at/finished_at fallback', () => {
  assert.equal(artworkVersion({ updated_at: 'u', finished_at: 'f' }), 'u');
  assert.equal(artworkVersion({ updated_at: '', finished_at: 'f' }), 'f');
  assert.equal(artworkVersion({}), '');
  // An explicit empty canonical version (linked film without timestamps) does
  // not fall back to a newer auxiliary task stamp.
  assert.equal(artworkVersion({ updated_at: 'aux', artwork_version: '' }), '');
});
