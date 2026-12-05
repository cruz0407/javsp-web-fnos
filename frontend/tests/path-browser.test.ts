import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  absolutePath, breadcrumbs, browserChoice, browserChoiceLabel, emptyHint, entrySelectable, formatBytes, visibleEntries,
} from '../src/organize/path-browser.ts';

const folder = { kind: 'directory' as const, path: '/video/待整理', name: '待整理' };
const mixedFolder = { kind: 'directory' as const, path: '/video/待整理', name: '待整理', scraped: true, unscraped: 2 };
const doneFolder = { kind: 'directory' as const, path: '/video/已整理', name: '已整理', scraped: true, unscraped: 0 };
const emptyFolder = { kind: 'directory' as const, path: '/video/空目录', name: '空目录', scraped: false, unscraped: 0 };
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
  assert.equal(browserChoiceLabel('file', undefined), '选择视频文件');
  assert.equal(browserChoiceLabel('file', folder), '选择视频文件');
  assert.equal(browserChoiceLabel('file', fresh), '选择此文件');
});

void test('directory mode keeps videos visible for context but not selectable', () => {
  assert.equal(entrySelectable('directory', fresh), false);
  assert.equal(entrySelectable('directory', folder), true);
  assert.equal(entrySelectable('any', fresh), true);
  assert.equal(entrySelectable('file', folder), true);
});

void test('empty hints change with the picker mode', () => {
  assert.equal(emptyHint('file', false), '此文件夹没有视频文件，请返回上一级或更换目录。');
  assert.equal(emptyHint('directory', false), '可以选择当前文件夹，或返回上一级。');
  assert.equal(emptyHint('any', false), '可以选择当前文件夹，或返回上一级。');
  assert.equal(emptyHint('file', true), '清除筛选后重试，或打开其他目录。');
});

void test('unscraped filter hides fully scraped folders but keeps mixed folders and search stays literal', () => {
  assert.deepEqual(visibleEntries([mixedFolder, doneFolder, emptyFolder, scraped, fresh], '', true), [mixedFolder, fresh]);
  assert.deepEqual(visibleEntries([folder, scraped, fresh], '', true), [folder, fresh], 'legacy entries without counts stay navigable');
  assert.deepEqual(visibleEntries([folder, scraped, fresh], 'NEW', false), [fresh]);
  assert.deepEqual(visibleEntries([folder, scraped, fresh], '100%', false), []);
  assert.deepEqual(visibleEntries([folder, scraped, fresh], '', false), [folder, scraped, fresh]);
});

void test('file metadata formatting matches the path picker', () => {
  assert.equal(formatBytes(0), '0 B');
  assert.equal(formatBytes(2048), '2.0 KB');
  assert.equal(formatBytes(1024 * 1024), '1.0 MB');
  assert.equal(formatBytes(512 * 1024 * 1024), '512 MB');
});
