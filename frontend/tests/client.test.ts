import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { once } from 'node:events';
import { test } from 'node:test';
import { ApiError, request } from '../src/api.ts';
import { libraryRequest, parseLibrary } from '../src/library-url.ts';

void test('library deep links preserve the uncategorized filter and encode paths literally', () => {
  const state = parseLibrary(new URLSearchParams('q=path%2F01%2B02&by=year&group=&sort=publish_date%3Aasc&page=2'));
  assert.equal(libraryRequest(state), '/api/tasks?view=overview&limit=12&offset=12&sort=publish_date&direction=asc&query=path%2F01%2B02&group_by=year&group=');
});

void test('invalid library query parameters return to the default view', () => {
  const state = parseLibrary(new URLSearchParams('by=unknown&group=2026&sort=asc&page=-1'));
  assert.equal(libraryRequest(state), '/api/tasks?view=overview&limit=12&offset=0&sort=created_at&direction=desc');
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
