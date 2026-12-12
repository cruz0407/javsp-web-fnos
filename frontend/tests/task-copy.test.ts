import assert from 'node:assert/strict';
import { test } from 'node:test';
import { copyAttemptLabel, copyAttemptSummaryLabel, copyProgressVisible, copyStatusLabel, copyStatusWarning } from '../src/organize/task-copy.ts';

void test('legacy and disabled tasks hide the copy stage', () => {
  assert.equal(copyProgressVisible(undefined), false);
  assert.equal(copyProgressVisible({ status: 'disabled' }), false);
});

void test('copy results and failures stay visible with readable labels', () => {
  const translated = { status: 'translated', translated: true, plot: '日文简介' };
  assert.equal(copyProgressVisible(translated), true);
  assert.equal(copyStatusLabel(translated), '已写入中文简介（保留日文原文）');
  assert.equal(copyStatusWarning(translated), false);
  const failed = { status: 'translation_failed', error: '翻译失败，已保留日文原文。' };
  assert.equal(copyProgressVisible(failed), true);
  assert.equal(copyStatusLabel(failed), '简介翻译失败，保留日文原文');
  assert.equal(copyStatusWarning(failed), true);
  assert.equal(copyStatusLabel({ status: 'failed' }), '简介抓取失败，继续其他资料');
});

void test('copy attempt labels distinguish empty results from real request failures', () => {
  assert.equal(copyAttemptLabel({ result: 'not_found' }), '未收录');
  assert.equal(copyAttemptLabel({ result: 'empty_plot' }), '同片无简介');
  assert.equal(copyAttemptLabel({ status: 'success', result: 'success' }), '已采用');
  assert.equal(copyAttemptLabel({ result: 'timeout' }), '请求超时');
});

void test('copy summary separates all-empty from partial request failure', () => {
  assert.match(copyAttemptSummaryLabel({ attempt_summary: { kind: 'all_empty', total: 2, failed: 0 } })!, /不计为渠道故障/);
  assert.match(copyAttemptSummaryLabel({ attempt_summary: { kind: 'mixed_failure', total: 3, failed: 1 } })!, /部分无简介、部分请求失败/);
  assert.match(copyAttemptSummaryLabel({ attempt_summary: { kind: 'success', total: 2, success_source: 'jav321' } })!, /jav321/);
  assert.equal(copyAttemptSummaryLabel({}), '');
});
