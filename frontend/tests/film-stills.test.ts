import assert from 'node:assert/strict';
import { test } from 'node:test';
import { admitStillSlices, artworkCount, isFc2Film, stillCount, stillPreviewLimit, stillSliceConcurrency, stillSliceKey, stillTitle, stepStill, visibleStillCount } from '../src/features/film/stills.ts';

void test('still count ignores missing and invalid values', () => {
  assert.equal(stillCount({ fanart_count: 3 }), 3);
  assert.equal(stillCount({}), 0);
  assert.equal(stillCount({ fanart_count: Number.NaN }), 0);
  assert.equal(stillCount({ fanart_count: -2 }), 0);
  assert.equal(stillCount({ fanart_count: 7.9 }), 7);
});

void test('copy tasks read artwork counts from the associated film, never their own progress', () => {
  const copy = { task_type: 'copy', cover_count: 0, fanart_count: 0, linked_cover_count: 1, linked_fanart_count: 4 };
  assert.equal(artworkCount(copy, 'cover'), 1);
  assert.equal(stillCount(copy), 4);
  assert.equal(stillCount({ ...copy, linked_fanart_count: undefined, fanart_count: 9 }), 0);
  assert.equal(artworkCount({ task_type: 'scrape', cover_count: 1, fanart_count: 2 }, 'fanart'), 2);
});

void test('the gallery defaults to six stills and supports an eight-still preview', () => {
  assert.equal(stillPreviewLimit, 6);
  assert.equal(visibleStillCount(0, false), 0);
  assert.equal(visibleStillCount(3, false), 3);
  assert.equal(visibleStillCount(6, false), 6);
  assert.equal(visibleStillCount(7, false), 6);
  assert.equal(visibleStillCount(8, false, 8), 8);
  assert.equal(visibleStillCount(9, false, 8), 8);
  assert.equal(visibleStillCount(9, true, 8), 9);
});

void test('lightbox labels keep one-based positions with the total', () => {
  assert.equal(stillTitle(0, 3), '剧照 1 / 3');
  assert.equal(stillTitle(2, 9), '剧照 3 / 9');
});

void test('keyboard navigation clamps at both ends', () => {
  assert.equal(stepStill(0, 3, -1), 0);
  assert.equal(stepStill(0, 3, 1), 1);
  assert.equal(stepStill(1, 3, 1), 2);
  assert.equal(stepStill(2, 3, 1), 2);
  assert.equal(stepStill(2, 0, 1), 0);
});


void test('FC2 detection drives the local-stills entry and rejects other codes', () => {
  assert.equal(isFc2Film({ title: 'FC2-PPV-1234567 某作品' }), true);
  assert.equal(isFc2Film({ progress: { metadata: { dvdid: 'FC2-123456' } } }), true);
  assert.equal(isFc2Film({ input_files: ['/media/FC2-998877.mp4'] }), true);
  assert.equal(isFc2Film({ title: 'FC2 平台介绍' }), false);
  assert.equal(isFc2Film({ title: 'ABC-123', progress: { metadata: { dvdid: 'ABC-123' } } }), false);
});

void test('still slices load two at a time, lowest index first', () => {
  assert.equal(stillSliceConcurrency, 2);
  const none = new Set<number>();
  // The detail page's visible batch of six enters the queue two at a time.
  assert.deepEqual(admitStillSlices([0, 1, 2, 3, 4, 5], none, none), [0, 1]);
  // One slice still loading leaves room for exactly one more, in index order.
  assert.deepEqual(admitStillSlices([0, 1, 2, 3, 4, 5], new Set([0]), new Set([1])), [2]);
  // Both slots busy: nothing else is admitted (the next page's detail request
  // keeps a free connection).
  assert.deepEqual(admitStillSlices([0, 1, 2, 3, 4, 5], new Set([0, 1]), new Set([0, 1])), []);
  // Requested slices are never admitted twice, and indexes outside the count
  // are ignored.
  assert.deepEqual(admitStillSlices([0, 1, 9], new Set([0, 1]), new Set(), 2, 6), []);
  assert.deepEqual(admitStillSlices([3, 1, 1, 9], new Set([0]), new Set(), 2, 6), [1, 3]);
  // A limit of zero (or a negative one) admits nothing.
  assert.deepEqual(admitStillSlices([0, 1], new Set(), new Set(), 0), []);
});

void test('a new artwork stamp for the same film starts a new still-strip generation', () => {
  // The 剧照显示异常 HAR: the library summary carried 2026-12-10 and the detail
  // payload 2026-12-09 for the same film. The strip resets on this key and must
  // re-observe the cards afterwards, otherwise the reset is never refilled.
  const fromList = { id: 'film-1', updated_at: '2026-12-10T00:00:00+08:00', finished_at: '2026-12-01T00:00:00+08:00' };
  const fromDetail = { id: 'film-1', updated_at: '2026-12-09T00:00:00+08:00', finished_at: '2026-12-01T00:00:00+08:00' };
  assert.notEqual(stillSliceKey(fromList), stillSliceKey(fromDetail));
  // Same record re-rendered (React state updates, cache hit) keeps the generation.
  assert.equal(stillSliceKey(fromList), stillSliceKey({ ...fromList }));
  // The canonical backend version is the stable identity; a different
  // updated_at/finished_at with the same artwork_version does not reset.
  const canonical = { ...fromList, artwork_version: 'film-v1' };
  assert.equal(stillSliceKey(canonical), stillSliceKey({ ...canonical, updated_at: '2026-12-11T00:00:00+08:00' }));
  assert.equal(stillSliceKey(canonical), stillSliceKey({ ...canonical, finished_at: '2026-12-02T00:00:00+08:00' }));
  // A new artwork revision (cover/still edit/preview/retry) resets the strip.
  assert.notEqual(stillSliceKey(canonical), stillSliceKey({ ...canonical, artwork_version: 'film-v2' }));
  // A linked auxiliary task shares the associated film's artwork identity/version.
  const linked = { id: 'copy-1', task_type: 'copy', linked_film_id: 'film-1', linked_film_status: 'available' as const,
    updated_at: '2026-12-12T00:00:00+08:00', artwork_version: 'film-v1' };
  assert.equal(stillSliceKey(linked), stillSliceKey(canonical));
  // A different film is always a different generation.
  assert.notEqual(stillSliceKey(fromList), stillSliceKey({ ...fromList, id: 'film-2' }));
  // Missing stamps fall back to empty fields rather than "undefined".
  assert.equal(stillSliceKey({ id: 'film-3' }), 'film-3|');
});
