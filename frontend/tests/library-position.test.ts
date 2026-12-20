import assert from 'node:assert/strict';
import { test } from 'node:test';
import { parseLibraryPosition, pickLibraryAnchor, resolveLibraryScroll } from '../src/library-position.ts';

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

void test('library anchors pick the first visible card and survive storage round trips', () => {
  const cards = [
    { id: 'above', top: -80, bottom: -10 },
    { id: 'first', top: 18.4, bottom: 200 },
    { id: 'second', top: 210, bottom: 420 },
  ];
  assert.deepEqual(pickLibraryAnchor(cards, 900), { id: 'first', top: 18 });
  assert.deepEqual(pickLibraryAnchor(cards.slice(0, 1), 900), undefined);
  assert.deepEqual(pickLibraryAnchor([{ id: 'partial', top: -12.5, bottom: 90 }], 900), { id: 'partial', top: -12 });
  const saved = JSON.stringify({ hash: '?q=mp4', y: 900, count: 36, anchor: { id: 'first', top: 18 } });
  assert.deepEqual(parseLibraryPosition(saved, '?q=mp4'),
    { hash: '?q=mp4', y: 900, count: 36, anchor: { id: 'first', top: 18 } });
  assert.deepEqual(parseLibraryPosition('{"hash":"?q=mp4","y":900,"count":36,"anchor":{"id":""}}', '?q=mp4'),
    { hash: '?q=mp4', y: 900, count: 36 });
});

void test('library scroll resolution keeps the same card offset and falls back to the saved y', () => {
  const position = { hash: '?q=mp4', y: 900, count: 36, anchor: { id: 'first', top: 18 } };
  assert.equal(resolveLibraryScroll(position, 0, { id: 'first', top: 918.4 }, 3000), 900);
  assert.equal(resolveLibraryScroll(position, 0, { id: 'first', top: 918.4 }, 400), 400);
  assert.equal(resolveLibraryScroll(position, 0, { id: 'moved', top: 40 }, 3000), 900);
  assert.equal(resolveLibraryScroll({ hash: '', y: 120, count: 0 }, 0, undefined, 3000), 120);
});
