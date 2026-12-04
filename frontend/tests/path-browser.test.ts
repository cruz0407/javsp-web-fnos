import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  absolutePath, breadcrumbs, browserChoice, browserChoiceLabel, entrySelectable, formatBytes, visibleEntries,
} from '../src/organize/path-browser.ts';

const folder = { kind: 'directory' as const, path: '/video/待整理', name: '待整理' };
const scraped = { kind: 'file' as const, path: '/video/old.mp4', name: 'old.mp4', scraped: true };
const fresh = { kind: 'file' as const, path: '/video/new.mp4', name: 'new.mp4', scraped: false };

void test('breadcrumbs expose the container root and every parent path', () => {
  assert.deepEqual(breadcrumbs('/'), [{ label: '根目录', path: '/' }]);
  assert.deepEqual(breadcrumbs('/video/待整理/'), [
    { label: '根目录', path: '/' }, { label: 'video', path: '/video' }, { label: '待整理', path: '/video/待整理' },
  ]);
});

void test('address entry rejects relative paths without changing the current directory', () => {
  assert.equal(absolutePath('/video/待整理'), '/video/待整理');
  assert.equal(absolutePath('  / '), '/');
  assert.equal(absolutePath('video/待整理'), undefined);
  assert.equal(absolutePath(''), undefined);
});

void test('any mode returns a selected file or folder, otherwise the current folder', () => {
  assert.equal(browserChoice('any', '/video', undefined), '/video');
  assert.equal(browserChoice('any', '/video', folder), '/video/待整理');
  assert.equal(browserChoice('any', '/video', fresh), '/video/new.mp4');
  assert.equal(browserChoiceLabel('any', undefined), '选择当前文件夹');
  assert.equal(browserChoiceLabel('any', folder), '选择此文件夹');
  assert.equal(browserChoiceLabel('any', fresh), '选择此文件');
});

void test('directory mode never submits a video and file mode requires a video', () => {
  assert.equal(browserChoice('directory', '/video', fresh), '/video');
  assert.equal(browserChoice('directory', '/video', folder), '/video/待整理');
  assert.equal(browserChoice('file', '/video', undefined), undefined);
  assert.equal(browserChoice('file', '/video', folder), undefined);
  assert.equal(browserChoice('file', '/video', fresh), '/video/new.mp4');
  assert.equal(browserChoiceLabel('file', undefined), '选择当前文件夹');
});

void test('directory mode keeps videos visible for context but not selectable', () => {
  assert.equal(entrySelectable('directory', fresh), false);
  assert.equal(entrySelectable('directory', folder), true);
  assert.equal(entrySelectable('any', fresh), true);
  assert.equal(entrySelectable('file', folder), true);
});

void test('unscraped filter keeps mixed folders navigable and search stays literal', () => {
  assert.deepEqual(visibleEntries([folder, scraped, fresh], '', true), [folder, fresh]);
  assert.deepEqual(visibleEntries([folder, scraped, fresh], 'NEW', false), [fresh]);
  assert.deepEqual(visibleEntries([folder, scraped, fresh], '100%', false), []);
  assert.deepEqual(visibleEntries([folder, scraped, fresh], '', false), [folder, scraped, fresh]);
});

void test('file metadata formatting matches the classic picker', () => {
  assert.equal(formatBytes(0), '0 B');
  assert.equal(formatBytes(2048), '2.0 KB');
  assert.equal(formatBytes(1024 * 1024), '1.0 MB');
  assert.equal(formatBytes(512 * 1024 * 1024), '512 MB');
});
