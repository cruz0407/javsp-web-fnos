import assert from 'node:assert/strict';
import { test } from 'node:test';
import { batchRetryMessage, chunkIds, clearableTask, retryableTask, scrapeTaskPage, selectionFlags, singleRetryMessage, targetPreview, taskDisplayName, withoutSelection, workbenchSnapshot } from '../src/features/scrape/model.ts';


void test('copy task cards show the film title before the file name and keep other tasks unchanged', () => {
  assert.equal(taskDisplayName({
    id: 'copy-1', task_type: 'copy', name: '补简介：DEMO-001.mp4', title: '午夜信号', file_name: 'DEMO-001.mp4',
  }), '午夜信号');
  assert.equal(taskDisplayName({
    id: 'copy-2', task_type: 'copy', name: '补简介：DEMO-002.mp4', title: '',
    file_name: 'DEMO-002.mp4', progress: { metadata: { title: '海边来信' } },
  }), '海边来信');
  assert.equal(taskDisplayName({
    id: 'copy-3', task_type: 'copy', name: '补简介：DEMO-003.mp4', file_name: 'DEMO-003.mp4',
    progress: { metadata: {} },
  }), '补简介：DEMO-003.mp4');
  assert.equal(taskDisplayName({ id: 'copy-4', task_type: 'copy', file_name: 'DEMO-004.mp4' }), 'DEMO-004.mp4');
  assert.equal(taskDisplayName({ id: 'copy-5', task_type: 'copy' }), 'copy-5');
  assert.equal(taskDisplayName({
    id: 'scrape-1', task_type: 'scrape', name: '原文件名.mp4', title: '旧标题', file_name: '原文件名.mp4',
  }), '原文件名.mp4');
  assert.equal(taskDisplayName({
    id: 'scan-1', task_type: 'scan', name: '扫描：待整理', file_name: '待整理',
  }), '扫描：待整理');
});

void test('deleting a last page while it is open keeps navigation on the server-clamped page', () => {
  assert.deepEqual(scrapeTaskPage({ offset: 12, limit: 12, total: 19 }), { previous: 0, next: undefined, first: 13, last: 19 });
  assert.deepEqual(scrapeTaskPage({ offset: 0, limit: 12, total: 0 }), { previous: undefined, next: undefined, first: 0, last: 0 });
  assert.deepEqual(scrapeTaskPage({ offset: 0, limit: 12, total: 19 }), { previous: undefined, next: 12, first: 1, last: 12 });
});

void test('batch retry candidate matches failed-or-stopped, non-media, idle tasks', () => {
  assert.equal(retryableTask({ id: 'a', status: 'failed' }), true);
  assert.equal(retryableTask({ id: 'b', status: 'cancelled', task_type: 'scan' }), true);
  assert.equal(retryableTask({ id: 'c', status: 'succeeded' }), false);
  assert.equal(retryableTask({ id: 'd', status: 'running' }), false);
  assert.equal(retryableTask({ id: 'e', status: 'failed', task_type: 'media' }), false);
  assert.equal(retryableTask({ id: 'f', status: 'failed', image_retry_running: true }), false);
  assert.equal(retryableTask({ id: 'g', status: 'failed', google_cover_search_running: true }), false);
});

void test('terminal selection separates retryable and clearable rows', () => {
  assert.deepEqual(selectionFlags({ id: 'failed', status: 'failed' }),
    { status: 'failed', retryable: true, clearable: true });
  assert.deepEqual(selectionFlags({ id: 'done', status: 'succeeded' }),
    { status: 'succeeded', retryable: false, clearable: true });
  assert.deepEqual(selectionFlags({ id: 'running', status: 'running' }),
    { status: 'running', retryable: false, clearable: false });
  assert.deepEqual(selectionFlags({ id: 'busy', status: 'failed', image_retry_running: true }),
    { status: 'failed', retryable: false, clearable: false });
  assert.deepEqual(selectionFlags({ id: 'media', status: 'failed', task_type: 'media' }),
    { status: 'failed', retryable: false, clearable: false });
  assert.equal(clearableTask({ id: 'cancelled', status: 'cancelled' }), true);
  assert.equal(clearableTask({ id: 'queued', status: 'queued' }), false);
});

void test('long ID selections split into full batches and never truncate', () => {
  const ids = Array.from({ length: 121 }, (_, index) => `task-${index}`);
  const chunks = chunkIds(ids);
  assert.deepEqual(chunks.map(chunk => chunk.length), [50, 50, 21]);
  assert.deepEqual(chunks.flat(), ids);
  assert.deepEqual(chunkIds([]), []);
});

void test('target preview hides same-directory presets and never invents a missing pattern', () => {
  assert.equal(targetPreview('/video/待整理', { move_files: false, path: { output_folder_pattern: '#整理完成/{num}' } }), undefined);
  assert.equal(targetPreview('/video/待整理', { move_files: true }), undefined);
  assert.equal(targetPreview('/video/待整理', { move_files: true, path: { output_folder_pattern: '  ' } }), undefined);
  assert.equal(targetPreview('/video/待整理', { move_files: true, path: { output_folder_pattern: '/video/待整理/' } }), undefined);
  assert.equal(targetPreview('/video/待整理', { move_files: true, path: { output_folder_pattern: '#整理完成/{actress}/[{num}] {title}' } }),
    '#整理完成/{actress}/[{num}] {title}');
  assert.equal(targetPreview('/video/待整理', { move_files: true, path: { output_folder_pattern: '/video/已整理/{num}' } }), '/video/已整理/{num}');
});

void test('clearing deleted tasks removes their selection but keeps selections on other pages', () => {
  const selected = new Set(['deleted', 'kept']);
  assert.deepEqual([...withoutSelection(selected, ['deleted', 'missing'])], ['kept']);
  assert.equal(withoutSelection(selected, ['missing']), selected);
  assert.deepEqual([...withoutSelection(new Set(['a', 'b']), ['a', 'b'])], []);
});

void test('workbench snapshot restores valid filters and ignores invalid scroll fields', () => {
  assert.deepEqual(workbenchSnapshot({ search: '海岸', status: 'failed', offset: 12, scrollY: 480, listTop: 96 }),
    { search: '海岸', status: 'failed', offset: 12, scrollY: 480, listTop: 96 });
  assert.deepEqual(workbenchSnapshot({ search: '', status: '', offset: 0, scrollY: -4, listTop: 'x' }),
    { search: '', status: '', offset: 0, scrollY: 0, listTop: 0 });
  assert.equal(workbenchSnapshot(null), undefined);
  assert.equal(workbenchSnapshot({ search: 'x', status: '', offset: -1 }), undefined);
  assert.equal(workbenchSnapshot({ search: 1, status: '', offset: 0 }), undefined);
});

void test('single retry reports success only when the batch response queued a task', () => {
  const queued = { tasks: [{ id: 'scan-1', status: 'queued' }], count: 1, skipped: [] };
  assert.match(singleRetryMessage(queued, 'failed-1'), /已提交重试/);
  const repair = { tasks: [{ id: 'preview-1', status: 'queued', task_type: 'preview' }], count: 1, skipped: [] };
  assert.equal(singleRetryMessage(repair, 'failed-preview'), '已提交重试，新任务会出现在列表中。');
  const skipped = { tasks: [], count: 0, skipped: [{ id: 'failed-1', reason: '已提交重试，请等待扫描完成' }] };
  assert.equal(singleRetryMessage(skipped, 'failed-1'), '重试未提交：已提交重试，请等待扫描完成');
  const empty = { tasks: [], count: 0, skipped: [{ id: 'other', reason: '任务不再处于失败或停止状态' }] };
  assert.equal(singleRetryMessage(empty, 'failed-1'), '重试未提交：任务不再处于失败或停止状态');
  const noResult = { tasks: [], count: 0, skipped: [] };
  assert.equal(singleRetryMessage(noResult, 'failed-1'), '没有任务符合重试条件，未提交重试。');
});

void test('batch retry never reports an all-skipped response as success', () => {
  const allSkipped = { tasks: [], count: 0, skipped: [
    { id: 'a', reason: '历史记录缺少输入路径' }, { id: 'b', reason: '历史记录缺少输入路径' },
  ] };
  assert.equal(batchRetryMessage(allSkipped), '重试未提交：历史记录缺少输入路径');
  const partial = { tasks: [{ id: 'new-1', status: 'queued' }], count: 1, skipped: [{ id: 'b', reason: '任务不再处于失败或停止状态' }] };
  assert.equal(batchRetryMessage(partial), '已提交 1 个任务重试；1 个未提交：任务不再处于失败或停止状态');
  assert.equal(batchRetryMessage({ tasks: [{ id: 'new-1', status: 'queued' }], count: 1, skipped: [] }), '已提交 1 个任务重试。');
  assert.equal(batchRetryMessage({ tasks: [], count: 0, skipped: [] }), '没有任务符合重试条件，未提交重试。');
});
