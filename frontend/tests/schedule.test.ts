import assert from 'node:assert/strict';
import { test } from 'node:test';
import { scheduleRunMessage } from '../src/features/presets/schedule.ts';

void test('a run with no eligible videos shows the server reason instead of a zero count', () => {
  assert.equal(scheduleRunMessage({
    count: 0, skipped: false, message: '未发现符合条件的影片，已跳过本次运行',
  }), '未发现符合条件的影片，已跳过本次运行');
});

void test('a run skipped because the previous one is still running shows that reason', () => {
  assert.equal(scheduleRunMessage({
    count: 0, skipped: true, message: '上一次定时刮削尚未完成，已跳过本次运行',
  }), '上一次定时刮削尚未完成，已跳过本次运行');
});

void test('a successful run reports the created task count', () => {
  assert.equal(scheduleRunMessage({ count: 3, skipped: false, message: '已创建 3 个任务' }), '已创建 3 个任务。');
});

void test('empty reasons fall back to an explicit skip or empty message', () => {
  assert.equal(scheduleRunMessage({ count: 0, skipped: true }), '本次已跳过。');
  assert.equal(scheduleRunMessage({ count: 0, skipped: false, message: '  ' }), '本次没有创建任务。');
});
