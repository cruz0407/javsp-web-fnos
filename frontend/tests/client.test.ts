import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { once } from 'node:events';
import { test } from 'node:test';
import { ApiError, request } from '../src/api.ts';
import { filmLibraryReturn, filmSummary, filmVersionState } from '../src/film-summary.ts';
import { actressRoutes, libraryGroupRoute, libraryRequest, nextLibraryOffset, parseLibrary, seriesPrefix, seriesRoute, uniqueLibraryFilms } from '../src/library-url.ts';
import { masonryRowStride } from '../src/masonry-layout.ts';

void test('library deep links preserve the uncategorized filter and encode paths literally', () => {
  const state = parseLibrary(new URLSearchParams('q=path%2F01%2B02&by=year&group=&sort=publish_date%3Aasc&page=2'));
  assert.equal(libraryRequest(state), '/api/tasks?view=overview&limit=12&offset=0&sort=publish_date&direction=asc&query=path%2F01%2B02&group_by=year&group=');
  assert.match(libraryRequest(state, 12), /offset=12/);
});

void test('invalid library query parameters return to the default view', () => {
  const state = parseLibrary(new URLSearchParams('by=unknown&group=2026&sort=asc&page=-1'));
  assert.equal(libraryRequest(state), '/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc');
});

void test('saved entry-sort links keep sorting by first library record', () => {
  const legacy = parseLibrary(new URLSearchParams('sort=created_at%3Aasc'));
  assert.equal(libraryRequest(legacy), '/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=asc');
  const updated = parseLibrary(new URLSearchParams('sort=updated_at%3Adesc'));
  assert.equal(libraryRequest(updated), '/api/tasks?view=overview&limit=12&offset=0&sort=updated_at&direction=desc');
});

void test('collection filters survive deep links and invalid values return to the default view', () => {
  const state = parseLibrary(new URLSearchParams('collection=collection&by=series&group=CJOD'));
  const request = new URLSearchParams(libraryRequest(state).split('?')[1]);
  assert.equal(request.get('collection'), 'collection');
  assert.equal(request.get('group_by'), 'series');
  const invalid = parseLibrary(new URLSearchParams('collection=unknown'));
  assert.equal(invalid.collection, '');
  assert.equal(new URLSearchParams(libraryRequest(invalid).split('?')[1]).has('collection'), false);
});

void test('library stops paginating when the catalog ends or a deleted tail clamps the offset', () => {
  const item = { id: 'film-a', status: 'succeeded' };
  const page = { items: [item], offset: 0, limit: 12, total: 14 };
  assert.equal(nextLibraryOffset(page, 0), 12);
  assert.equal(nextLibraryOffset({ ...page, offset: 12 }, 12), undefined);
  assert.equal(nextLibraryOffset(page, 12), undefined);
  assert.equal(nextLibraryOffset({ ...page, items: [] }, 0), undefined);
});

void test('actress links keep multi-actor raw values distinct and resolve to the exact overview group', () => {
  const links = actressRoutes([' Alice ', 'Bea & 花子', 'Alice', '', '   ']);
  assert.deepEqual(links.map(link => link.name), ['Alice', 'Bea & 花子']);
  assert.equal(links[0].route, '/library?by=actress&group=Alice');
  for (const link of links) {
    const state = parseLibrary(new URLSearchParams(link.route.split('?')[1]));
    assert.equal(state.by, 'actress');
    assert.equal(state.group, link.name);
    const request = new URLSearchParams(libraryRequest(state).split('?')[1]);
    assert.equal(request.get('group_by'), 'actress');
    assert.equal(request.get('group'), link.name);
  }
});

void test('missing or whitespace actress values never produce a group link', () => {
  assert.deepEqual(actressRoutes(undefined), []);
  assert.deepEqual(actressRoutes(''), []);
  assert.deepEqual(actressRoutes('   '), []);
  assert.deepEqual(actressRoutes([]), []);
  assert.equal(libraryGroupRoute('actress', '   '), undefined);
  const route = libraryGroupRoute('actress', ' 爱丽丝 / Alice  ');
  assert.equal(route && new URLSearchParams(route.split('?')[1]).get('group'), '爱丽丝 / Alice');
});

void test('series links use the leading letters of the film number', () => {
  assert.equal(seriesPrefix(' CJOD-522 '), 'CJOD');
  assert.equal(seriesPrefix('cjod-001'), 'CJOD');
  assert.equal(seriesPrefix('CJODE-001'), 'CJODE');
  assert.equal(seriesPrefix('ABC2-009'), 'ABC');
  assert.equal(seriesPrefix('123-456'), '');
  assert.equal(seriesPrefix(undefined), '');
  const route = seriesRoute('CJOD-522');
  assert.equal(route, `/library?${new URLSearchParams({ by: 'series', group: 'CJOD' })}`);
  assert.equal(seriesRoute('cjod-001'), route);
  assert.equal(seriesRoute('123-456'), undefined);
});

void test('series deep links use the prefix group filter', () => {
  const state = parseLibrary(new URLSearchParams({ by: 'series', group: 'CJOD' }));
  assert.equal(state.by, 'series');
  assert.equal(state.group, 'CJOD');
  const request = new URLSearchParams(libraryRequest(state).split('?')[1]);
  assert.equal(request.get('group_by'), 'series');
  assert.equal(request.get('group'), 'CJOD');
});

void test('film detail paints from a library summary only when it belongs to the opened film', () => {
  const summary = { id: 'film-a', status: 'succeeded', cover_count: 1, progress: { metadata: { title: 'A' } } };
  assert.equal(filmSummary({ film: summary }, 'film-a'), summary);
  assert.equal(filmSummary({ film: summary }, 'film-b'), undefined);
  assert.equal(filmSummary({ film: summary }, undefined), undefined);
  assert.equal(filmSummary({ imageSearchVersions: [] }, 'film-a'), undefined);
  assert.equal(filmSummary({ film: 'not-a-task' }, 'film-a'), undefined);
  assert.equal(filmSummary(null, 'film-a'), undefined);
});

void test('version links keep image-search alternatives without the previous film summary', () => {
  const versions = [{ film_id: 'film-b', title: 'B', file_label: 'Demo-B.mp4' }];
  assert.deepEqual(filmVersionState({ film: { id: 'film-a' }, imageSearchVersions: versions }), { imageSearchVersions: versions });
  assert.equal(filmVersionState({ film: { id: 'film-a' } }), undefined);
  assert.equal(filmVersionState({ imageSearchVersions: 'nope' }), undefined);
  assert.equal(filmVersionState(null), undefined);
});

void test('only a valid library link source is used for detail return history', () => {
  assert.deepEqual(filmLibraryReturn({ libraryReturn: { key: 'k1', search: '?q=mp4&by=producer' } }),
    { key: 'k1', search: '?q=mp4&by=producer' });
  assert.deepEqual(filmLibraryReturn({ libraryReturn: { key: 'k1', search: '' } }), { key: 'k1', search: '' });
  for (const state of [
    null, {}, { libraryReturn: null }, { libraryReturn: { key: '', search: '' } },
    { libraryReturn: { key: 'k1', search: 'https://evil.invalid' } },
    { libraryReturn: { key: 'k1', search: '#/other' } },
  ]) assert.equal(filmLibraryReturn(state), undefined);
});

void test('library deduplicates moving offset pages by id while keeping the first occurrence order', () => {
  const first = { id: 'film-a', status: 'succeeded', name: 'First version' };
  const second = { id: 'film-b', status: 'succeeded' };
  const third = { id: 'film-c', status: 'succeeded' };
  assert.deepEqual(uniqueLibraryFilms([{ items: [first, second] }, { items: [third, { ...first, name: 'Later version' }] }]), [first, second, third]);
});

void test('masonry preloads by the measured card row without overfetching short or empty grids', () => {
  // 12 cards in 5 columns occupy 3 rows: (1194 px packed height + 12 px gap) / 3.
  assert.equal(masonryRowStride(12, 5, 12, 1194), 402);
  assert.equal(masonryRowStride(12, 2, 8, 2032), 340);
  assert.equal(masonryRowStride(7, 5, 12, 800), 406);
  assert.equal(masonryRowStride(0, 5, 12, 0), 0);
  assert.equal(masonryRowStride(12, 0, 12, 1194), 0);
  assert.equal(masonryRowStride(12, 5, Number.NaN, 1194), 398);
});

void test('API boundary distinguishes forbidden, expired, and validation errors', async () => {
  const server = createServer((req, res) => {
    res.setHeader('Content-Type', 'application/json');
    if (req.url === '/invalid') {
      res.statusCode = 422;
      res.end(JSON.stringify({ detail: [{ msg: '字段无效' }] }));
      return;
    }
    res.statusCode = req.url === '/forbidden' ? 403 : 401;
    res.end(JSON.stringify({ detail: '权限或会话错误' }));
  }).listen(0, '127.0.0.1');
  try {
    await once(server, 'listening');
    const address = server.address();
    assert(address && typeof address !== 'string');
    const base = `http://127.0.0.1:${address.port}`;
    for (const [path, status, message] of [['/invalid', 422, '字段无效'], ['/forbidden', 403, '权限或会话错误'], ['/expired', 401, '权限或会话错误']] as const) {
      await assert.rejects(request(base + path), error => error instanceof ApiError && error.status === status && error.message === message);
    }
  } finally {
    server.close();
  }
});
