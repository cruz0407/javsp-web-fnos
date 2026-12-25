import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  firstInfinitePage, isAvailabilityReadPath, isFilmDetailPath, isOverviewGroupsKey, isOverviewListKey,
  isRecordListKey, isTaskListPath, manualRefreshPath, overviewCollectionFilterMismatch, overviewProbePath,
  patchOverviewCollection,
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

void test('overview group queries match the path key and the directory key', () => {
  const headerKey = '/api/tasks/overview-groups?by=actress&group=%E6%9E%97%E9%81%A5&limit=1';
  assert.equal(isOverviewGroupsKey([headerKey]), true);
  assert.equal(isOverviewGroupsKey(['overview-groups', 'actress', '']), true);
  assert.equal(isOverviewGroupsKey(['overview-groups', 'series', 'CJOD']), true);
  for (const key of [
    ['/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc'],
    ['/api/tasks/film-66'], ['/api/tasks/film-66/playback'], [overviewProbePath],
    ['/api/tasks?view=manual&limit=12&offset=0'],
  ]) {
    assert.equal(isOverviewGroupsKey(key), false, JSON.stringify(key));
  }
});

void test('an explicit refresh appends refresh=1 only to availability-cached reads', () => {
  const list = '/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc';
  assert.equal(isAvailabilityReadPath(list), true);
  assert.equal(isAvailabilityReadPath('/api/tasks/overview-groups?by=actress&limit=1'), true);
  assert.equal(isAvailabilityReadPath('/api/tasks/overview-groups'), true);
  assert.equal(isAvailabilityReadPath('/api/tasks/film-66'), false);
  assert.equal(isAvailabilityReadPath('/api/tasks?view=manual&limit=12&offset=0'), false);
  const refreshed = manualRefreshPath(`${list}&query=DEMO-001`);
  assert.equal(refreshed, `${list}&query=DEMO-001&refresh=1`);
  assert.equal(new URLSearchParams(refreshed.split('?')[1]).get('refresh'), '1');
  const groups = manualRefreshPath('/api/tasks/overview-groups?by=actress&group=A&limit=1');
  assert.equal(groups, '/api/tasks/overview-groups?by=actress&group=A&limit=1&refresh=1');
  assert.equal(manualRefreshPath(`${list}&refresh=0`), `${list}&refresh=1`, 'an existing flag is replaced');
  assert.equal(manualRefreshPath(overviewProbePath), overviewProbePath, 'the liveness probe never refreshes');
  assert.equal(manualRefreshPath('/api/tasks/film-66'), '/api/tasks/film-66', 'details are not availability cached');
  assert.equal(manualRefreshPath('/api/tasks?view=manual&limit=12&offset=0'), '/api/tasks?view=manual&limit=12&offset=0');
});

void test('a collection patch accepts both the auxiliary task id and the linked film id', () => {
  const data = { pages: [{ items: [film('film-66'), film('film-67')], offset: 0 }], pageParams: [0] };
  const next = patchOverviewCollection(data, ['copy-66', 'film-66'], collection('not_collection'));
  assert.equal(next.pages[0].items[0].collection?.state, 'not_collection');
  assert.equal(next.pages[0].items[1], data.pages[0].items[1], 'unrelated films keep their identity');
  assert.equal(patchOverviewCollection(data, ['copy-66'], collection('not_collection')), data,
    'no matching id keeps the cache object');
});
