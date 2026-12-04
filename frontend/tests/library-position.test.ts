import assert from 'node:assert/strict';
import { test } from 'node:test';
import { parseLibraryPosition } from '../src/library-position.ts';

void test('a saved library position is only reused by the same history entry search', () => {
  assert.deepEqual(parseLibraryPosition('{"hash":"?q=mp4&sort=publish_date%3Aasc","y":1852.4,"count":48}', '?q=mp4&sort=publish_date%3Aasc'),
    { hash: '?q=mp4&sort=publish_date%3Aasc', y: 1852, count: 48 });
  assert.equal(parseLibraryPosition('{"hash":"?q=mp4","y":1852,"count":48}', '?by=producer'), undefined);
});

void test('malformed or impossible library positions are ignored', () => {
  for (const raw of ['', 'null', '[]', 'not-json', '{"y":-1,"count":12}', '{"y":"120","count":12}']) {
    assert.equal(parseLibraryPosition(raw, ''), undefined, raw);
  }
  assert.deepEqual(parseLibraryPosition('{"hash":"","y":120,"count":-4}', ''), { hash: '', y: 120, count: 0 });
});
