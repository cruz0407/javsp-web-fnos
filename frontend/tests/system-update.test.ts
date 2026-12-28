import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import {
  SYSTEM_UPDATE_MARKER_KEY,
  SYSTEM_UPDATE_MARKER_STALE_MS,
  SYSTEM_UPDATE_TIMEOUT_MS,
  canStartUpdate,
  clearMarker,
  createMarker,
  detectRestart,
  evaluateUpdatePhase,
  parseStatus,
  readMarker,
  runReaction,
  saveMarker,
  updatePhaseMessage,
  type StorageLike,
  type SystemUpdateStatus,
} from '../src/features/settings/system-update.ts';

const status: SystemUpdateStatus = {
  configured: true,
  version: '1.1.43',
  revision: 'aaaaaaa',
  started_at: '2026-12-28T10:00:00Z',
  image: 'ghcr.io/cruz0407/javsp-web-fnos',
  upgrading: false,
  state: 'idle',
};

function memoryStorage(): StorageLike & { dump(): Map<string, string> } {
  const map = new Map<string, string>();
  return {
    getItem: key => map.get(key) ?? null,
    setItem: (key, value) => { map.set(key, value); },
    removeItem: key => { map.delete(key); },
    dump: () => map,
  };
}

test('parseStatus keeps only browser-safe fields and defaults to unconfigured', () => {
  assert.deepEqual(parseStatus(null), {
    configured: false, version: '', revision: '', started_at: '', upgrading: false, state: 'idle',
  });
  assert.deepEqual(parseStatus('<html>502</html>'), {
    configured: false, version: '', revision: '', started_at: '', upgrading: false, state: 'idle',
  });
  const parsed = parseStatus({ ...status, token: 'secret', url: 'http://javsp-watchtower:8080', extra: 1 });
  assert.equal(parsed.configured, true);
  assert.equal(parsed.version, '1.1.43');
  assert.equal(parsed.revision, 'aaaaaaa');
  assert.equal('token' in parsed, false);
  assert.equal('url' in parsed, false);
  assert.equal('extra' in parsed, false);
  const partial = parseStatus({ configured: 'yes', upgrading: 1, state: 42 });
  assert.equal(partial.configured, false);
  assert.equal(partial.upgrading, false);
  assert.equal(partial.state, 'idle');
});

test('marker round-trips through localStorage and rejects malformed or stale entries', () => {
  const storage = memoryStorage();
  const now = 1_800_000_000_000;
  const marker = createMarker(status, now);
  assert.deepEqual(marker, { requested_at: now, started_at: status.started_at, version: '1.1.43', revision: 'aaaaaaa' });
  saveMarker(storage, marker);
  assert.deepEqual(readMarker(storage, now + 1000), marker);
  assert.ok(storage.dump().has(SYSTEM_UPDATE_MARKER_KEY));

  // Corrupt JSON is removed instead of throwing.
  storage.setItem(SYSTEM_UPDATE_MARKER_KEY, '{not-json');
  assert.equal(readMarker(storage, now), null);
  assert.equal(storage.getItem(SYSTEM_UPDATE_MARKER_KEY), null);

  // Missing requested_at / non-numeric values are rejected.
  for (const bad of ['{}', '[]', '{"requested_at":"x"}', '{"requested_at":0}', 'null']) {
    storage.setItem(SYSTEM_UPDATE_MARKER_KEY, bad);
    assert.equal(readMarker(storage, now), null, bad);
  }

  // Markers older than the stale window or from the future are discarded.
  storage.setItem(SYSTEM_UPDATE_MARKER_KEY, JSON.stringify({ ...marker, requested_at: now - SYSTEM_UPDATE_MARKER_STALE_MS - 1 }));
  assert.equal(readMarker(storage, now), null);
  storage.setItem(SYSTEM_UPDATE_MARKER_KEY, JSON.stringify({ ...marker, requested_at: now + 120_000 }));
  assert.equal(readMarker(storage, now), null);

  saveMarker(storage, marker);
  clearMarker(storage);
  assert.equal(readMarker(storage, now), null);

  // Storage failures are swallowed (private mode / disabled storage).
  const broken: StorageLike = {
    getItem: () => { throw new Error('denied'); },
    setItem: () => { throw new Error('denied'); },
    removeItem: () => { throw new Error('quota'); },
  };
  assert.equal(readMarker(broken, now), null);
  assert.doesNotThrow(() => saveMarker(broken, marker));
  assert.doesNotThrow(() => clearMarker(broken));
  assert.equal(readMarker(null, now), null);
  assert.doesNotThrow(() => saveMarker(undefined, marker));
});

test('detectRestart prefers started_at and falls back to revision then version', () => {
  const marker = createMarker(status, 1_800_000_000_000);
  assert.equal(detectRestart(marker, status), false);
  assert.equal(detectRestart(marker, { ...status, started_at: '2026-12-28T10:05:00Z', revision: 'bbbbbbb' }), true);
  assert.equal(detectRestart(marker, { ...status, revision: 'bbbbbbb' }), true);
  assert.equal(detectRestart(marker, { ...status, version: '1.1.44' }), true);
  // Empty values never count as a restart (prevents false "succeeded").
  assert.equal(detectRestart(marker, { ...status, started_at: '', revision: '', version: '' }), false);
  assert.equal(detectRestart({ requested_at: 1, started_at: '', version: '', revision: '' }, status), false);
});

test('evaluateUpdatePhase covers idle, running, success, failure and timeout', () => {
  const now = 1_800_000_000_000;
  const marker = createMarker(status, now);
  assert.equal(evaluateUpdatePhase({ ...status, configured: true }, null, now), 'idle');
  assert.equal(evaluateUpdatePhase({ ...status, configured: false }, null, now), 'unconfigured');
  assert.equal(evaluateUpdatePhase(null, null, now), 'idle');

  // Backend reports the request in flight (or it already returned 2xx).
  for (const state of ['requested', 'accepted']) {
    assert.equal(evaluateUpdatePhase({ ...status, state }, marker, now + 1000), 'running', state);
  }
  assert.equal(evaluateUpdatePhase({ ...status, upgrading: true }, marker, now + 1000), 'running');

  // Same process, idle, still within the wait window: keep waiting.
  assert.equal(evaluateUpdatePhase(status, marker, now + 1000), 'running');
  // Status endpoint unreachable (container restarting): keep waiting.
  assert.equal(evaluateUpdatePhase(null, marker, now + 1000), 'running');

  // New process identity means the upgrade landed.
  assert.equal(evaluateUpdatePhase({ ...status, started_at: '2026-12-28T10:07:00Z' }, marker, now + 2000), 'succeeded');

  // Watchtower was unavailable: the backend reports failure once.
  assert.equal(evaluateUpdatePhase({ ...status, state: 'failed' }, marker, now + 1000), 'failed');

  // Nothing changed and the deadline passed.
  assert.equal(evaluateUpdatePhase(status, marker, now + SYSTEM_UPDATE_TIMEOUT_MS - 1), 'running');
  assert.equal(evaluateUpdatePhase(status, marker, now + SYSTEM_UPDATE_TIMEOUT_MS), 'timeout');
  assert.equal(evaluateUpdatePhase(null, marker, now + SYSTEM_UPDATE_TIMEOUT_MS), 'timeout');
});

test('start gating and POST response reaction match the backend contract', () => {
  assert.equal(canStartUpdate(status, 'idle', false), true);
  assert.equal(canStartUpdate(status, 'succeeded', false), true);
  assert.equal(canStartUpdate(status, 'running', false), false);
  assert.equal(canStartUpdate(status, 'idle', true), false);
  assert.equal(canStartUpdate({ ...status, configured: false }, 'idle', false), false);
  assert.equal(canStartUpdate(null, 'idle', false), false);

  // 202/2xx starts polling; a cut connection (0) may have restarted the container.
  assert.equal(runReaction(202), 'poll');
  assert.equal(runReaction(200), 'poll');
  assert.equal(runReaction(0), 'poll');
  // Explicit backend refusals stop the flow instead of polling for nothing.
  assert.equal(runReaction(400), 'stop');
  assert.equal(runReaction(401), 'stop');
  assert.equal(runReaction(409), 'stop');
  assert.equal(runReaction(503), 'stop');
});

test('phase messages stay short, personal and actionable', () => {
  assert.match(updatePhaseMessage('unconfigured', status), /docs\/oneclick-update\.md/);
  assert.match(updatePhaseMessage('unconfigured', status), /install\.sh/);
  assert.match(updatePhaseMessage('running', status), /正在升级/);
  assert.match(updatePhaseMessage('running', status), /短暂重启/);
  assert.match(updatePhaseMessage('running', { ...status, state: 'accepted' }), /已接受请求/);
  assert.match(updatePhaseMessage('running', { ...status, state: 'accepted' }), /最新镜像/);
  assert.match(updatePhaseMessage('succeeded', status), /升级完成/);
  assert.match(updatePhaseMessage('failed', { ...status, detail: '升级组件返回 HTTP 500' }), /HTTP 500/);
  assert.match(updatePhaseMessage('failed', { ...status, detail: '' }), /Watchtower/);
  assert.match(updatePhaseMessage('timeout', status), /超时/);
  assert.equal(updatePhaseMessage('idle', status), '');
});

test('settings page uses the simple one-click panel instead of the old helper flow', () => {
  const settings = readFileSync(new URL('../src/pages/Settings.tsx', import.meta.url), 'utf8');
  assert.ok(settings.includes("import { SystemUpdate } from '../features/settings/SystemUpdate'"));
  assert.ok(settings.includes("{!legacyMaintenance && tab === 'system-update' && <SystemUpdate />}"));
  // Admin-only gate still wraps the whole settings content.
  assert.ok(settings.includes("const canManage = user.role === 'admin'"));
  assert.ok(settings.includes('{canManage ? <>'));
  // The previous standalone helper / package-upload instructions are gone.
  for (const removed of ['独立更新管理', 'deploy/fnos-personal/install.sh', '上传固定版本发布包', '独立 HTTPS 书签', '独立管理员密码']) {
    assert.equal(settings.includes(removed), false, removed);
  }

  const panel = readFileSync(new URL('../src/features/settings/SystemUpdate.tsx', import.meta.url), 'utf8');
  assert.ok(panel.includes('一键升级到最新版'));
  assert.ok(panel.includes('SYSTEM_UPDATE_STATUS_PATH') && panel.includes('SYSTEM_UPDATE_RUN_PATH'));
  assert.ok(panel.includes("method: 'POST'"));
  // No free-form inputs, no token/password fields and no legacy upload text.
  assert.equal(panel.includes('<input'), false);
  assert.equal(panel.includes('type="password"'), false);
  assert.equal(panel.includes('token'), false);
  assert.equal(panel.includes('上传'), false);
  assert.equal(panel.includes('签名'), false);
  // The run request carries no body and no query string.
  assert.equal(panel.includes('SYSTEM_UPDATE_RUN_PATH +'), false);
  assert.equal(panel.includes('body:'), false);
});
