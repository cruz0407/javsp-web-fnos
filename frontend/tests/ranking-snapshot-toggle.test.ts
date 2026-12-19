import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  SNAPSHOT_STORAGE_KEY,
  clearSnapshotPreference,
  completeIsWhole,
  readSnapshotPreference,
  sameBoard,
  snapshotChoice,
  snapshotKey,
  snapshotSwitchNeeded,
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

const whole = {
  is_complete: true, import_scope: 'full', import_origin: 'verification',
  imported_at: '2026-12-19T04:57:42+00:00', fetched_at: '2026-12-19T04:57:42+00:00',
  total_items: 40, items: new Array(40).fill(null),
};
const partialComplete = {
  is_complete: false, import_scope: 'first_page', import_origin: 'browser',
  imported_at: '2026-12-19T04:00:00+00:00', fetched_at: '2026-12-19T04:00:00+00:00',
  total_items: 20, items: new Array(20).fill(null),
};
const newerSnapshot = {
  is_complete: false, import_scope: 'first_page', import_origin: 'verification',
  imported_at: '2026-12-19T05:00:35+00:00', fetched_at: '2026-12-19T05:00:35+00:00',
  imported_count: 20, items: new Array(20).fill(null),
};
const olderSnapshot = { ...newerSnapshot, imported_at: '2026-12-19T03:00:00+00:00', fetched_at: '2026-12-19T03:00:00+00:00' };

void test('only a board that reports itself whole is a whole complete board', () => {
  assert.equal(completeIsWhole(whole), true);
  assert.equal(completeIsWhole({ is_complete: true }), true, 'a plain live board without a scope is whole');
  assert.equal(completeIsWhole(partialComplete), false);
  assert.equal(completeIsWhole({ is_complete: false }), false);
  assert.equal(completeIsWhole({ is_complete: true, import_scope: 'first_page' }), false,
    'a first-page import is never the whole board');
  assert.equal(completeIsWhole(null), false);
  assert.equal(completeIsWhole(undefined), false);
});

void test('without an explicit choice a whole complete board wins over the snapshot', () => {
  assert.equal(snapshotView({ stored: null, hasSnapshot: true, completeWhole: true, firstPageLoading: false }),
    'complete', 'a restored complete board is the default, not the 20-row snapshot');
  assert.equal(snapshotView({ stored: null, hasSnapshot: true, completeWhole: false, firstPageLoading: false }),
    'first_page', 'the snapshot is only the fallback for a missing or partial complete board');
  assert.equal(snapshotView({ stored: null, hasSnapshot: false, completeWhole: true, firstPageLoading: false }),
    'complete');
  assert.equal(snapshotView({ stored: null, hasSnapshot: false, completeWhole: false, firstPageLoading: false }),
    'complete', 'no snapshot and no complete board still asks for the live board');
});

void test('only an explicit choice puts the snapshot on screen next to a whole board', () => {
  assert.equal(snapshotView({ stored: true, hasSnapshot: true, completeWhole: true, firstPageLoading: false }),
    'first_page');
  assert.equal(snapshotView({ stored: true, hasSnapshot: false, completeWhole: true, firstPageLoading: false }),
    'complete', 'a remembered snapshot preference cannot show a snapshot that does not exist');
  assert.equal(snapshotView({ stored: false, hasSnapshot: true, completeWhole: false, firstPageLoading: false }),
    'complete', 'an explicit complete choice stays complete even when the board is partial');
});

void test('the switch is hidden when the snapshot says nothing the complete board cannot', () => {
  assert.equal(snapshotSwitchNeeded(newerSnapshot, whole), true,
    'a snapshot newer than the complete board is worth a switch');
  assert.equal(snapshotSwitchNeeded(olderSnapshot, whole), false,
    'an older snapshot beside a whole complete board is redundant');
  assert.equal(snapshotSwitchNeeded(newerSnapshot, partialComplete), true,
    'a snapshot beside a partial complete board is worth a switch');
  assert.equal(snapshotSwitchNeeded(newerSnapshot, null), true);
  assert.equal(snapshotSwitchNeeded(null, whole), false);
  assert.equal(snapshotSwitchNeeded(whole, { ...whole, imported_at: whole.imported_at }), false,
    'the same timestamp is not a reason to switch');
});

void test('the complete request waits for the probe only while a snapshot might still win', () => {
  assert.deepEqual(snapshotChoice({ stored: true, hasSnapshot: true, completeWhole: true, firstPageLoading: false }),
    { view: 'first_page', fetchComplete: false });
  assert.deepEqual(snapshotChoice({ stored: false, hasSnapshot: true, completeWhole: true, firstPageLoading: true }),
    { view: 'complete', fetchComplete: true },
    'an explicit complete choice requests the live board at once');
  assert.deepEqual(snapshotChoice({ stored: null, hasSnapshot: false, completeWhole: false, firstPageLoading: true }),
    { view: 'complete', fetchComplete: false },
    'the untouched probe decides the default view before the live board is requested');
  assert.deepEqual(snapshotChoice({ stored: null, hasSnapshot: true, completeWhole: true, firstPageLoading: false }),
    { view: 'complete', fetchComplete: true });
  assert.deepEqual(snapshotChoice({ stored: true, hasSnapshot: false, completeWhole: false, firstPageLoading: false }),
    { view: 'complete', fetchComplete: true });
});

void test('an old first-page response cannot take the view back after switching off', () => {
  const late = snapshotChoice({ stored: false, hasSnapshot: true, completeWhole: true, firstPageLoading: false });
  const off = snapshotChoice({ stored: false, hasSnapshot: true, completeWhole: true, firstPageLoading: true });
  assert.deepEqual(late, off, 'the late snapshot only supplies data, the current preference owns the view');
});

void test('a verification result belongs to its own source and period', () => {
  assert.equal(sameBoard(BOARD, 'monthly', BOARD, 'monthly'), true);
  assert.equal(sameBoard(BOARD, 'monthly', BOARD, 'all'), false);
  assert.equal(sameBoard(BOARD, 'monthly', OTHER_BOARD, 'monthly'), false);
  assert.equal(snapshotView({ stored: true, hasSnapshot: true, completeWhole: false, firstPageLoading: false }),
    'first_page', 'the verified snapshot shows in the same board when it is explicitly preferred');
  assert.equal(snapshotView({ stored: null, hasSnapshot: false, completeWhole: true, firstPageLoading: false }),
    'complete', 'another board without a verified snapshot still shows its complete board');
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
  for (const next of [false, true, false, true, false]) {
    writeSnapshotPreference(BOARD, 'monthly', next, storage);
    assert.equal(snapshotView({ stored: next, hasSnapshot: true, completeWhole: true, firstPageLoading: false }),
      next ? 'first_page' : 'complete');
  }
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), false);
  assert.equal(snapshotView({
    stored: readSnapshotPreference(BOARD, 'monthly', storage), hasSnapshot: true, completeWhole: true, firstPageLoading: false,
  }), 'complete', 'a remount reads the last choice, not a transient in-flight response');
});

void test('clearing one board keeps the other remembered choices', () => {
  const storage = new MemoryStorage();
  writeSnapshotPreference(BOARD, 'monthly', false, storage);
  writeSnapshotPreference(OTHER_BOARD, 'all', false, storage);
  clearSnapshotPreference(BOARD, 'monthly', storage);
  assert.equal(readSnapshotPreference(BOARD, 'monthly', storage), null);
  assert.equal(readSnapshotPreference(OTHER_BOARD, 'all', storage), false);
});