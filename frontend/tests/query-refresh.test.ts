import assert from 'node:assert/strict';
import { test } from 'node:test';
import { client, getRecordsVersion, patchFilmCollection, refreshOverviews, refreshRecords } from '../src/query.ts';
import { overviewProbePath } from '../src/query-scope.ts';
import type { FilmCollection, Task } from '../src/types.ts';

const collection = (state: FilmCollection['state']): FilmCollection => ({
  key: 'film-66', state, source: 'manual', manual: state === 'collection' ? 'collection' : 'not_collection',
  rule: 'manual', reason: '', confidence: null, updated_at: '',
  auto: { state: 'unjudged', rule: '', reason: '', confidence: 0, updated_at: '' },
});

const film = (id: string, state: FilmCollection['state'] = 'collection'): Task => ({
  id, status: 'succeeded', collection: collection(state),
});

const overviewList = '/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc';
const overviewKey = [overviewList, 'instance'];
const manualList = '/api/tasks?view=manual&limit=12&offset=0';
const groupHeaderPath = '/api/tasks/overview-groups?by=actress&group=A&limit=1';
const groupDirectoryKey = ['overview-groups', 'actress', ''];

const seed = () => {
  client.clear();
  client.setQueryData(overviewKey, { pages: [{ items: [film('film-66')], offset: 0 }], pageParams: [0] });
  client.setQueryData([groupHeaderPath], { groups: [], offset: 0, total: 0 });
  client.setQueryData(groupDirectoryKey, { pages: [{ groups: [], offset: 0, total: 0 }], pageParams: [0] });
  client.setQueryData([manualList], { items: [], offset: 0, limit: 12, total: 0 });
  client.setQueryData([overviewProbePath], { total: 0 });
};

const invalidated = (key: readonly unknown[]) => client.getQueryState(key)?.isInvalidated;

void test('record writes mark overview groups stale like overview lists', async () => {
  seed();
  assert.equal(invalidated([groupHeaderPath]), false);
  assert.equal(invalidated(groupDirectoryKey), false);
  await refreshRecords();
  assert.equal(invalidated([groupHeaderPath]), true, 'CollectionHeader key is marked stale');
  assert.equal(invalidated(groupDirectoryKey), true, 'LibraryCategories key is marked stale');
  assert.equal(invalidated(overviewKey), true, 'the overview list is marked stale');
  assert.equal(invalidated([manualList]), true, 'the visible manual record list still refreshes');
  assert.equal(invalidated([overviewProbePath]), false, 'the 1-item liveness probe is never touched');
});

void test('cover edits mark overview groups stale and notify mounted readers', async () => {
  seed();
  const before = getRecordsVersion();
  await refreshOverviews();
  assert.equal(getRecordsVersion(), before + 1);
  assert.equal(invalidated([groupHeaderPath]), true);
  assert.equal(invalidated(groupDirectoryKey), true);
  assert.equal(invalidated(overviewKey), true);
  assert.equal(invalidated([manualList]), false, 'a cover edit leaves the manual record list alone');
  assert.equal(invalidated([overviewProbePath]), false);
});

void test('an auxiliary task judgement patches the linked film card and both details', () => {
  seed();
  const auxKey = ['/api/tasks/copy-aux'];
  const filmKey = ['/api/tasks/film-66'];
  client.setQueryData(auxKey, film('copy-aux', 'collection'));
  client.setQueryData(filmKey, film('film-66', 'collection'));
  patchFilmCollection('copy-aux', collection('not_collection'), 'film-66');
  assert.equal(client.getQueryData<Task>(auxKey)?.collection?.state, 'not_collection');
  assert.equal(client.getQueryData<Task>(filmKey)?.collection?.state, 'not_collection',
    'the cached film record detail follows the linked judgement');
  const page = client.getQueryData<{ pages: { items: Task[] }[] }>(overviewKey);
  assert.equal(page?.pages[0].items[0].collection?.state, 'not_collection',
    'the overview card keyed by the film id is patched in place');
});

void test('a filtered overview is marked stale when the auxiliary judgement leaves its filter', () => {
  seed();
  const filtered = '/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc&collection=collection';
  const filteredKey = [filtered, 'instance'];
  client.setQueryData(filteredKey, { pages: [{ items: [film('film-66')], offset: 0 }], pageParams: [0] });
  const before = getRecordsVersion();
  patchFilmCollection('copy-aux', collection('not_collection'), 'film-66');
  assert.equal(invalidated(filteredKey), true);
  assert.equal(getRecordsVersion(), before + 1, 'mounted library readers are told to reload');
  assert.equal(client.getQueryData<{ pages: { items: Task[] }[] }>(filteredKey)?.pages[0].items[0].collection?.state,
    'not_collection');
  assert.equal(client.getQueryData<Task>(['/api/tasks/copy-aux']), undefined,
    'an uncached opened detail is left for the next read instead of patched');
});
