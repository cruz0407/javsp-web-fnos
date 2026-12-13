import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  countdown, desktopUrl, remainingSeconds, scopedSession, sessionOutcome, skipPath, statusLabel,
  verificationNotice,
} from '../src/features/task/manual-verification.ts';

const session = (id: string, scope: string, status = 'waiting', expires_at = 1_000) => ({ id, scope, status, host: 'site.test', expires_at });

void test('only sessions bound to this task scope are shown', () => {
  const sessions = [session('a', 'task-one'), session('b', 'task-two'), session('c', 'crawler-test-1234')];
  assert.equal(scopedSession(sessions, 'task-one')?.id, 'a');
  assert.equal(scopedSession(sessions, 'task-three'), null);
  assert.equal(scopedSession(undefined, 'task-one'), null);
});

void test('the session the operator can take over wins over queued ones', () => {
  const sessions = [session('queued', 'task-one', 'queued'), session('open', 'task-one', 'opening'), session('waiting', 'task-one', 'waiting')];
  assert.equal(scopedSession(sessions, 'task-one')?.id, 'waiting');
  assert.equal(scopedSession([session('opening', 'task-one', 'opening'), session('later', 'task-one', 'queued')], 'task-one')?.id, 'opening');
});

void test('countdown never goes negative and expires_at stays epoch seconds', () => {
  assert.equal(remainingSeconds(1_000, 900_000), 100);
  assert.equal(remainingSeconds(1_000, 5_000_000), 0);
  assert.equal(countdown(0), '0:00');
  assert.equal(countdown(59), '0:59');
  assert.equal(countdown(301), '5:01');
});

void test('status labels distinguish queueing from waiting for the operator', () => {
  assert.equal(statusLabel('waiting'), '等待人工验证');
  assert.equal(statusLabel('queued'), '等待其他验证结束');
  assert.equal(statusLabel('opening'), '正在打开浏览器');
});

void test('desktop and skip URLs reuse the mounted noVNC proxy', () => {
  assert.equal(desktopUrl('abc-123_XY'), '/google-browser/vnc.html?autoconnect=true&resize=scale&path=%2Fapi%2Fmanual-browser%2Fabc-123_XY%2Fdesktop');
  assert.equal(skipPath('abc-123_XY'), '/api/manual-browser/abc-123_XY');
  assert.throws(() => desktopUrl('../escape'), /验证会话无效/);
});

void test('disabled presets point at the settings location without rewriting it', () => {
  const enabled = verificationNotice({ task_type: 'scrape', manual_verification: { supported: true, enabled: true, timeout: 180 } });
  assert.equal(enabled, null);
  const disabled = verificationNotice({
    task_type: 'scrape',
    manual_verification: { supported: true, enabled: false, timeout: 180, hint: '设置 → 预设 → 网络：开启“允许人工接管站点验证”。' },
  });
  assert.equal(disabled?.tone, 'info');
  assert.match(disabled!.text, /设置 → 预设 → 网络/);
  assert.match(disabled!.text, /不会自动改写/);
});

void test('unsupported paths state their limit instead of offering a button', () => {
  for (const task_type of ['preview', 'scan', 'gap', 'artwork_repair']) {
    const notice = verificationNotice({ task_type, manual_verification: { supported: false, reason: `${task_type} 不支持`, enabled: false, timeout: 180 } });
    assert.equal(notice?.text, `${task_type} 不支持`);
  }
});

void test('plot copy and single-source tests expose the same task entry contract', () => {
  for (const task_type of ['copy', 'crawler_test']) {
    assert.equal(verificationNotice({ task_type, manual_verification: { supported: true, enabled: true, timeout: 180 } }), null);
    const disabled = verificationNotice({
      task_type,
      manual_verification: { supported: true, enabled: false, timeout: 180, hint: '设置 → 预设 → 网络：开启“允许人工接管站点验证”。' },
    });
    assert.equal(disabled?.tone, 'info');
    assert.match(disabled!.text, /设置 → 预设 → 网络/);
  }
});

void test('a closed page or skipped source is never reported as scrape success', () => {
  const text = sessionOutcome('waiting');
  assert.match(text, /不代表刮削成功/);
  assert.doesNotMatch(text, /已完成|成功刮削|已保存/);
  assert.equal(sessionOutcome('queued'), '');
});