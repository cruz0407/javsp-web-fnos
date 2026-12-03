import assert from 'node:assert/strict';
import { test } from 'node:test';
import { scrapeTaskPage } from '../src/features/scrape/model.ts';

void test('deleting a last page while it is open keeps navigation on the server-clamped page', () => {
  assert.deepEqual(scrapeTaskPage({ offset: 12, limit: 12, total: 19 }), { previous: 0, next: undefined, first: 13, last: 19 });
  assert.deepEqual(scrapeTaskPage({ offset: 0, limit: 12, total: 0 }), { previous: undefined, next: undefined, first: 0, last: 0 });
  assert.deepEqual(scrapeTaskPage({ offset: 0, limit: 12, total: 19 }), { previous: undefined, next: 12, first: 1, last: 12 });
});
