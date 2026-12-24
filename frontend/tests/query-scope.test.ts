import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  firstInfinitePage, isFilmDetailPath, isOverviewListKey, isRecordListKey, isTaskListPath,
  overviewCollectionFilterMismatch, overviewProbePath, patchOverviewCollection,
} from '../src/query-scope.ts';
import type { FilmCollection, Task } from '../src/types.ts';

const collection = (state: FilmCollection['state']): FilmCollection => ({
  key: 'film-66', state, source: 'manual', manual: state === 'collection' ? 'collection' : 'not_collection',
  rule: 'manual', reason: '', confidence: null, updated_at: '',
  auto: { state: 'unjudged', rule: '', reason: '', confidence: 0, updated_at: '' },
});

const film = (id: string, state: FilmCollection['state'] = 'collection'): Task => ({
  id, status: 'succeeded', collection: collection(state),
});

void test('task list keys never match detail, playback, preview status or children queries', () => {
  for (const path of [
    '/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc',
    '/api/tasks?view=manual&limit=12&offset=0',
    '/api/tasks?view=all&limit=12&offset=0',
  ]) {
    assert.equal(isTaskListPath(path), true, path);
    assert.equal(isRecordListKey([path]), true, path);
  }
  for (const path of [
    '/api/tasks/film-66', '/api/tasks/film-66/playback', '/api/tasks/film-66/preview/status',
    '/api/tasks/film-66/preview', '/api/tasks/film-66/children', '/api/tasks/overview-groups?by=actress',
  ]) {
    assert.equal(isTaskListPath(path), false, path);
    assert.equal(isRecordListKey([path]), false, path);
  }
  assert.equal(isFilmDetailPath('/api/tasks/film-66'), true);
  assert.equal(isFilmDetailPath('/api/tasks/preview-001'), true);
  assert.equal(isFilmDetailPath('/api/tasks/film-66/playback'), false);
  assert.equal(isFilmDetailPath('/api/tasks/film-66/preview/status'), false);
  assert.equal(isFilmDetailPath('/api/tasks/film-66/children'), false);
  assert.equal(isFilmDetailPath('/api/tasks?view=overview&limit=1&offset=0'), false);
});

void test('the overview liveness probe is not an invalidation target', () => {
  assert.equal(isRecordListKey([overviewProbePath]), false);
  assert.equal(isOverviewListKey([overviewProbePath]), false);
  const list = ['/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc', 'instance'];
  assert.equal(isOverviewListKey(list), true);
  assert.equal(isOverviewListKey(['/api/tasks?view=manual&limit=12&offset=0']), false);
  assert.equal(isOverviewListKey(['/api/tasks?view=all&limit=12&offset=0']), false);
});

void test('only the first loaded page survives an overview refresh', () => {
  const pages = [{ items: [film('a')], offset: 0 }, { items: [film('b')], offset: 12 }, { items: [film('c')], offset: 24 }];
  const data = { pages, pageParams: [0, 12, 24] };
  const trimmed = firstInfinitePage(data);
  assert.deepEqual(trimmed, { pages: [pages[0]], pageParams: [0] });
  const single = { pages: [pages[0]], pageParams: [0] };
  assert.equal(firstInfinitePage(single), single, 'single page keeps the same object');
  assert.equal(firstInfinitePage(undefined), undefined);
});

void test('collection judgement patches cached overview pages in place', () => {
  const data = { pages: [{ items: [film('a'), film('b')], offset: 0 }, { items: [film('c')], offset: 12 }], pageParams: [0, 12] };
  const next = patchOverviewCollection(data, 'b', collection('not_collection'));
  assert.equal(next.pages[0].items[1].collection?.state, 'not_collection');
  assert.equal(next.pages[0].items[0], data.pages[0].items[0], 'other films keep their item identity');
  assert.equal(next.pages[1], data.pages[1], 'untouched pages keep their identity');
  assert.equal(patchOverviewCollection(data, 'missing', collection('collection')), data, 'no match keeps the cache object');
  const flat = { items: [film('a')] };
  assert.equal(patchOverviewCollection(flat, 'a', collection('collection')), flat, 'non-infinite caches are left untouched');
});

void test('a collection-filtered overview is marked when the edited film leaves its filter', () => {
  const filtered = '/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc&collection=collection';
  assert.equal(overviewCollectionFilterMismatch(filtered, collection('not_collection')), true);
  assert.equal(overviewCollectionFilterMismatch(filtered, collection('collection')), false);
  assert.equal(overviewCollectionFilterMismatch('/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc', collection('not_collection')), false);
  assert.equal(overviewCollectionFilterMismatch(overviewProbePath, collection('not_collection')), false);
  assert.equal(overviewCollectionFilterMismatch('/api/tasks/film-66', collection('not_collection')), false);
});
