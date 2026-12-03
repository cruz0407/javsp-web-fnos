import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { once } from 'node:events';
import { test } from 'node:test';
import { ApiError, request } from '../src/api.ts';
import { libraryRequest, nextLibraryOffset, parseLibrary, uniqueLibraryFilms } from '../src/library-url.ts';

void test('library deep links preserve the uncategorized filter and encode paths literally', () => {
  const state = parseLibrary(new URLSearchParams('q=path%2F01%2B02&by=year&group=&sort=publish_date%3Aasc&page=2'));
  assert.equal(libraryRequest(state), '/api/tasks?view=overview&limit=12&offset=0&sort=publish_date&direction=asc&query=path%2F01%2B02&group_by=year&group=');
  assert.match(libraryRequest(state, 12), /offset=12/);
});

void test('invalid library query parameters return to the default view', () => {
  const state = parseLibrary(new URLSearchParams('by=unknown&group=2026&sort=asc&page=-1'));
  assert.equal(libraryRequest(state), '/api/tasks?view=overview&limit=12&offset=0&sort=created_at&direction=desc');
});

void test('library stops paginating when the catalog ends or a deleted tail clamps the offset', () => {
  const item = { id: 'film-a', status: 'succeeded' };
  const page = { items: [item], offset: 0, limit: 12, total: 14 };
  assert.equal(nextLibraryOffset(page, 0), 12);
  assert.equal(nextLibraryOffset({ ...page, offset: 12 }, 12), undefined);
  assert.equal(nextLibraryOffset(page, 12), undefined);
  assert.equal(nextLibraryOffset({ ...page, items: [] }, 0), undefined);
});

void test('library deduplicates moving offset pages by id while keeping the first occurrence order', () => {
  const first = { id: 'film-a', status: 'succeeded', name: 'First version' };
  const second = { id: 'film-b', status: 'succeeded' };
  const third = { id: 'film-c', status: 'succeeded' };
  assert.deepEqual(uniqueLibraryFilms([{ items: [first, second] }, { items: [third, { ...first, name: 'Later version' }] }]), [first, second, third]);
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
