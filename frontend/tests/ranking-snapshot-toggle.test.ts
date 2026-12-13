import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  SNAPSHOT_STORAGE_KEY,
  clearSnapshotPreference,
  effectiveSnapshotPreference,
  readSnapshotPreference,
  sameBoard,
  snapshotChoice,
  snapshotKey,
  snapshotView,
  writeSnapshotPreference,
} from '../src/features/discovery/snapshot-toggle.ts';

class MemoryStorage {
  private readonly values = new Map<string, string>();
  getItem(key: string) { return this.values.get(key) ?? null; }
  setItem(key: string, value: string) { this.values.set(key, value); }
  removeItem(key: string) { this.values.delete(key); }
}

const BOARD = 'javlibrary_top';
const OTHER_BOARD = 'javlibrary_wanted';

void test('a stored snapshot is the default view only while one exists', () => {
  assert.equal(effectiveSnapshotPreference(null), true);
  assert.equal(effectiveSnapshotPreference(true), true);
  assert.equal(effectiveSnapshotPreference(false), false);
  assert.equal(snapshotView(true, true), 'first_page');
  assert.equal(snapshotView(true, false), 'complete');
  assert.equal(snapshotView(false, true), 'complete');
});

void test('the preference is remembered per JavLibrary board and period', () => {
  const storage = new MemoryStorage();
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), null);
  writeSnapshotPreference(BOARD, 'monthly', false, storage);
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), false);
  assert.equal(readSnapshotPreference(BOARD, 'all', storage), null);
  assert.equal(readSnapshotPreference(OTHER_BOARD, 'monthly', storage), null);
  assert.equal(readSnapshotPreference(OTHER_BOARD, 'all', storage), null,
    'monthly and all, high-rated and most-wanted never share one switch');

  writeSnapshotPreference(OTHER_BOARD, 'all', true, storage);
  assert.equal(readSnapshotPreference(OTHER_BOARD, 'all', storage), true);
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), false,
    'writing one board leaves the other boards untouched');
  assert.equal(snapshotKey(OTHER_BOARD, 'all'), 'javlibrary_wanted:all');
});

void test('malformed or non-boolean storage is ignored instead of changing the default', () => {
  const storage = new MemoryStorage();
  storage.setItem(SNAPSHOT_STORAGE_KEY, '{not json');
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), null);
  storage.setItem(SNAPSHOT_STORAGE_KEY, JSON.stringify({
    [snapshotKey(BOARD, 'monthly')]: 'off',
  }));
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), null);
  storage.setItem(SNAPSHOT_STORAGE_KEY, JSON.stringify({
    [snapshotKey(BOARD, 'monthly')]: false,
    [snapshotKey(OTHER_BOARD, 'all')]: true,
  }));
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), false);
  assert.equal(readSnapshotPreference(OTHER_BOARD, 'all', storage), true);
});

void test('rapid switching settles on the last choice and keeps it across a remount', () => {
  const storage = new MemoryStorage();
  let preference = effectiveSnapshotPreference(readSnapshotPreference(BOARD, 'monthly', storage));
  for (const next of [false, true, false, true, false]) {
    preference = next;
    writeSnapshotPreference(BOARD, 'monthly', next, storage);
    assert.equal(snapshotView(preference, true), next ? 'first_page' : 'complete');
  }
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), false);
  assert.equal(snapshotView(effectiveSnapshotPreference(readSnapshotPreference(BOARD, 'monthly', storage)), true),
    'complete', 'a remount reads the last choice, not a transient in-flight response');
});

void test('turning the snapshot off enables the live board immediately', () => {
  assert.deepEqual(snapshotChoice({ preferSnapshot: true, hasSnapshot: true, firstPageLoading: false }),
    { view: 'first_page', fetchComplete: false });
  assert.deepEqual(snapshotChoice({ preferSnapshot: false, hasSnapshot: true, firstPageLoading: true }),
    { view: 'complete', fetchComplete: true },
    'an old snapshot or a loading first-page request cannot delay the live complete board');
  assert.deepEqual(snapshotChoice({ preferSnapshot: true, hasSnapshot: false, firstPageLoading: true }),
    { view: 'complete', fetchComplete: false },
    'the complete request waits for the snapshot probe only when snapshots are preferred');
  assert.deepEqual(snapshotChoice({ preferSnapshot: true, hasSnapshot: false, firstPageLoading: false }),
    { view: 'complete', fetchComplete: true });
});

void test('an old first-page response cannot take the view back after switching off', () => {
  const waiting = snapshotChoice({ preferSnapshot: true, hasSnapshot: false, firstPageLoading: true });
  assert.equal(waiting.view, 'complete');
  const off = snapshotChoice({ preferSnapshot: false, hasSnapshot: true, firstPageLoading: true });
  const late = snapshotChoice({ preferSnapshot: false, hasSnapshot: true, firstPageLoading: false });
  assert.deepEqual(late, off, 'the late snapshot only supplies data, the current preference owns the view');
});

void test('a verification result belongs to its own source and period', () => {
  assert.equal(sameBoard(BOARD, 'monthly', BOARD, 'monthly'), true);
  assert.equal(sameBoard(BOARD, 'monthly', BOARD, 'all'), false);
  assert.equal(sameBoard(BOARD, 'monthly', OTHER_BOARD, 'monthly'), false);
  assert.equal(snapshotView(true, true), 'first_page',
    'the verified snapshot shows in the same board when snapshots are preferred');
  assert.equal(snapshotView(true, false), 'complete',
    'another board without a verified snapshot still shows its complete board');
});

void test('clearing one board keeps the other remembered choices', () => {
  const storage = new MemoryStorage();
  writeSnapshotPreference(BOARD, 'monthly', false, storage);
  writeSnapshotPreference(OTHER_BOARD, 'all', false, storage);
  clearSnapshotPreference(BOARD, 'monthly', storage);
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), null);
  assert.equal(readSnapshotPreference(OTHER_BOARD, 'all', storage), false);
});