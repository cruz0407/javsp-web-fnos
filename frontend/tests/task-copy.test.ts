import assert from 'node:assert/strict';
import { test } from 'node:test';
import { copyProgressVisible, copyStatusLabel, copyStatusWarning } from '../src/organize/task-copy.ts';

void test('legacy and disabled tasks hide the copy stage', () => {
  assert.equal(copyProgressVisible(undefined), false);
  assert.equal(copyProgressVisible({ status: 'disabled' }), false);
});

void test('copy results and failures stay visible with readable labels', () => {
  const translated = { status: 'translated', translated: true, title: '日文标题', plot: '日文简介' };
  assert.equal(copyProgressVisible(translated), true);
  assert.equal(copyStatusLabel(translated), '已写入中文译文（保留日文原文）');
  assert.equal(copyStatusWarning(translated), false);
  const failed = { status: 'translation_failed', error: '翻译失败，已保留日文原文。' };
  assert.equal(copyProgressVisible(failed), true);
  assert.equal(copyStatusLabel(failed), '翻译失败，保留日文原文');
  assert.equal(copyStatusWarning(failed), true);
  assert.equal(copyStatusLabel({ status: 'failed' }), '抓取失败，继续其他资料');
});
