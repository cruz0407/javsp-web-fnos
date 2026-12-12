import assert from 'node:assert/strict';
import { test } from 'node:test';
import { cooldownText, elapsedText, healthTime, healthTone, stageText } from '../src/source-health.ts';

void test('health tones separate healthy, transient and channel failures', () => {
  assert.equal(healthTone('ok'), 'ok');
  assert.equal(healthTone('not_found'), 'ok');
  assert.equal(healthTone('invalid_response'), 'muted');
  assert.equal(healthTone('timeout'), 'warn');
  assert.equal(healthTone('ip_banned'), 'danger');
});

void test('cooldown text shows a trial hint at zero and rounded minutes otherwise', () => {
  assert.equal(cooldownText(0), '冷却结束，等待试探');
  assert.equal(cooldownText(12), '12 秒后试探');
  assert.equal(cooldownText(60), '1 分钟后试探');
  assert.equal(cooldownText(121), '3 分钟后试探');
});

void test('health timestamps are rendered without a timezone shift', () => {
  assert.equal(healthTime(''), '未记录');
  assert.equal(healthTime('2026-12-09T08:05:07'), '2026-12-09 08:05:07');
});

void test('elapsed text distinguishes a measured zero from a missing timing', () => {
  assert.equal(elapsedText(null), '耗时未知');
  assert.equal(elapsedText(undefined), '耗时未知');
  assert.equal(elapsedText(0), '耗时 0 毫秒');
  assert.equal(elapsedText(1250), '耗时 1.3 秒');
  assert.equal(stageText('parent_timeout'), '父进程截止');
  assert.equal(stageText(''), '');
});
