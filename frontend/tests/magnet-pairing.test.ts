import assert from 'node:assert/strict';
import { test } from 'node:test';
import { canSubmitMagnet, countdownLabel, magnetEntryState, pairStatusMessage, remainingSeconds } from '../src/features/downloads/pairing.ts';

void test('pairing countdown rounds up and never goes negative', () => {
  assert.equal(remainingSeconds(undefined, 1000), 0);
  assert.equal(remainingSeconds(1100, 1_000_000), 100);
  assert.equal(remainingSeconds(1100, 1_099_500), 1);
  assert.equal(remainingSeconds(1100, 1_100_000), 0);
  assert.equal(remainingSeconds(1100, 1_200_000), 0);
  assert.equal(countdownLabel(0), '0:00');
  assert.equal(countdownLabel(59), '0:59');
  assert.equal(countdownLabel(61), '1:01');
  assert.equal(countdownLabel(299), '4:59');
});

void test('magnet submission requires an approved Guangyapan connection', () => {
  assert.equal(canSubmitMagnet(undefined), false);
  assert.equal(canSubmitMagnet({
    enabled: true, service_url: 'http://127.0.0.1:8998', connected: false,
    auto_scrape: true, preset_id: 'default', poll_interval_seconds: 10, stability_seconds: 15,
  }), false);
  assert.equal(canSubmitMagnet({
    enabled: true, service_url: 'http://127.0.0.1:8998', connected: true,
    linked_dir: { local_path: '/video', service_path: '/vol1/1000/飞牛影视/11' },
    auto_scrape: true, preset_id: 'default', poll_interval_seconds: 10, stability_seconds: 15,
  }), true);
  // Connected but disabled is not a submittable state and stays distinct from disconnected.
  assert.equal(canSubmitMagnet({
    enabled: false, service_url: 'http://127.0.0.1:8998', connected: true,
    auto_scrape: true, preset_id: 'default', poll_interval_seconds: 10, stability_seconds: 15,
  }), false);
  assert.equal(magnetEntryState({
    enabled: false, service_url: 'http://127.0.0.1:8998', connected: true,
    auto_scrape: true, preset_id: 'default', poll_interval_seconds: 10, stability_seconds: 15,
  }), 'disabled');
  assert.equal(magnetEntryState({
    enabled: true, service_url: 'http://127.0.0.1:8998', connected: false,
    auto_scrape: true, preset_id: 'default', poll_interval_seconds: 10, stability_seconds: 15,
  }), 'disconnected');
});

void test('pair status messages distinguish pending, rejected and expired', () => {
  assert.equal(pairStatusMessage({ status: 'pending', connected: false }, false), '等待光鸭管理员确认');
  assert.equal(pairStatusMessage({ status: 'rejected', connected: false, message: '管理员拒绝' }, false), '管理员拒绝');
  assert.match(pairStatusMessage({ status: 'expired', connected: false }, false), /过期/);
  assert.equal(pairStatusMessage({ status: 'approved', connected: true }, true), '已连接光鸭');
});
