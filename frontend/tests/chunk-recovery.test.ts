import assert from 'node:assert/strict';
import { test } from 'node:test';
import { CHUNK_RETRY_WINDOW_MS, clearChunkRetry, isChunkLoadError, markChunkRetry } from '../src/chunk-recovery.ts';

function memoryStorage() {
  const values = new Map<string, string>();
  return {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => void values.set(key, value),
    removeItem: (key: string) => void values.delete(key),
  };
}

test('a chunk reloads once, then waits out the retry window', () => {
  const storage = memoryStorage();
  assert.equal(markChunkRetry(storage, 'discover', 1000), true, 'first failure reloads');
  assert.equal(markChunkRetry(storage, 'discover', 1000 + CHUNK_RETRY_WINDOW_MS - 1), false, 'a repeated failure does not loop');
  assert.equal(markChunkRetry(storage, 'discover', 1000 + CHUNK_RETRY_WINDOW_MS), true, 'later failures may retry again');
  assert.equal(markChunkRetry(storage, 'library', 1000 + CHUNK_RETRY_WINDOW_MS), true, 'the window is per chunk');
});

test('a successful load clears its window', () => {
  const storage = memoryStorage();
  assert.equal(markChunkRetry(storage, 'discover', 1000), true);
  clearChunkRetry(storage, 'discover');
  assert.equal(markChunkRetry(storage, 'discover', 1001), true);
});

test('unavailable storage falls back to the inline failure', () => {
  const storage = { getItem(): string | null { throw Error('denied'); }, setItem(_key: string, _value: string) { throw Error('denied'); }, removeItem(_key: string) {} };
  assert.equal(markChunkRetry(storage, 'discover'), false);
});

test('only dynamic import failures trigger recovery', () => {
  assert.equal(isChunkLoadError(Error('Failed to fetch dynamically imported module: /assets/next/assets/Discover-1.js')), true);
  assert.equal(isChunkLoadError(Error('error loading dynamically imported module')), true);
  assert.equal(isChunkLoadError(Error('Importing a module script failed.')), true);
  assert.equal(isChunkLoadError(Error('Minified React error #130')), false);
  assert.equal(isChunkLoadError('permission denied'), false);
});