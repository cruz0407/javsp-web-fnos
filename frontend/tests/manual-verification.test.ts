import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  actionLabel, badgeCount, countdownText, desktopPath, desktopUrl, eventLabels, firstActionable,
  mergeSessionEvents, operationLabel, parseSessions, phaseLabels, pollInterval, redactHost,
  sessionAutoPrompt, sessionControllable, sessionControlPath, sessionEvents, sessionNeedsInteraction,
  sessionPhase, sessionViewable, sortSessions, validSessionId, type ManualSession,
} from '../src/features/manual-verification/model.ts';

const session = (overrides: Partial<ManualSession> = {}): ManualSession => ({
  id: 'session_abc-123', scope: 'task-1', host: 'javdb.test', status: 'waiting',
  expires_at: 1_700_000_090, ...overrides,
});
const now = 1_700_000_000_000;

void test('session contract drops malformed rows and keeps unknown statuses visible', () => {
  const parsed = parseSessions({ sessions: [
    session(), session({ id: 'second_ok' }),
    { id: 'bad/id', scope: 'x', host: 'h', status: 'waiting', expires_at: 1_700_000_090 },
    { id: 'bad_expiry', scope: 'x', host: 'h', status: 'waiting', expires_at: 'soon' },
    { id: 'future', scope: 's', host: 'h', status: 'new-state', expires_at: 1_700_000_090 },
    'nope',
  ] });
  assert.deepEqual(parsed.map(item => item.id), ['session_abc-123', 'second_ok', 'future']);
  assert.equal(parsed[2].status, 'unknown');
  assert.deepEqual(parseSessions(null), []);
  assert.deepEqual(parseSessions({ sessions: 'no' }), []);
});

void test('phases separate waiting, expiring and expired using Unix-second expiry', () => {
  assert.equal(sessionPhase(session(), now), 'waiting');
  assert.equal(sessionPhase(session({ expires_at: now / 1000 + 15 }), now), 'expiring');
  assert.equal(sessionPhase(session({ expires_at: now / 1000 + 16 }), now), 'waiting');
  assert.equal(sessionPhase(session({ expires_at: now / 1000 - 1 }), now), 'expired');
  assert.equal(sessionPhase(session({ status: 'opening' }), now), 'opening');
  assert.equal(sessionPhase(session({ status: 'queued' }), now), 'queued');
  assert.equal(phaseLabels.expired, '已过期');
});

void test('badge count ignores expired rows but keeps queued and opening work', () => {
  const rows = [
    session(),
    session({ id: 'queued', status: 'queued' }),
    session({ id: 'opening', status: 'opening' }),
    session({ id: 'expired', expires_at: now / 1000 - 1 }),
  ];
  assert.equal(badgeCount(rows, now), 3);
  assert.equal(badgeCount([], now), 0);
});

void test('countdown clamps at expiry and formats minutes and hours', () => {
  assert.equal(countdownText(now / 1000 + 90, now), '01:30');
  assert.equal(countdownText(now / 1000 + 5.2, now), '00:06');
  assert.equal(countdownText(now / 1000, now), '已过期');
  assert.equal(countdownText(now / 1000 + 3_600, now), '1:00:00');
  assert.equal(countdownText(Number.NaN, now), '--:--');
});

void test('ordering puts actionable sessions first and nearest expiry ahead', () => {
  const rows = [
    session({ id: 'queued', status: 'queued', expires_at: 1_700_000_010 }),
    session({ id: 'later', expires_at: 1_700_000_120 }),
    session({ id: 'opening', status: 'opening', expires_at: 1_700_000_005 }),
    session({ id: 'sooner', expires_at: 1_700_000_060 }),
  ];
  assert.deepEqual(sortSessions(rows, now).map(item => item.id), ['sooner', 'later', 'opening', 'queued']);
  assert.equal(firstActionable(rows, now)?.id, 'sooner');
  assert.equal(firstActionable([session({ expires_at: now / 1000 - 1 })], now), null);
});

void test('poll cadence is active-aware, idles slowly and stops in a hidden tab', () => {
  assert.equal(pollInterval([], true, now), 15_000);
  assert.equal(pollInterval([session({ status: 'queued' })], true, now), 3_000);
  assert.equal(pollInterval([session()], true, now), 2_000);
  assert.equal(pollInterval([session()], false, now), false);
  assert.equal(pollInterval([], false, now), false);
});

void test('desktop URL reuses noVNC and keeps the socket path same-origin', () => {
  assert.equal(validSessionId('session_abc-123'), true);
  assert.equal(validSessionId('a/b'), false);
  assert.equal(validSessionId(''), false);
  assert.equal(desktopPath('session_abc-123'), '/api/manual-browser/session_abc-123/desktop');
  for (const id of ['', '../x', 'a/b', 'a b', 'x'.repeat(129)]) assert.equal(desktopPath(id), null);
  assert.equal(desktopUrl('a/b'), null);
  const url = desktopUrl('session_abc-123');
  assert.ok(url?.startsWith('/google-browser/vnc.html?'));
  const params = new URL(url!, 'https://example.test').searchParams;
  assert.equal(params.get('autoconnect'), 'true');
  assert.equal(params.get('resize'), 'scale');
  assert.equal(params.get('reconnect'), 'false',
    'disconnects surface through the viewer failure state and explicit reconnect');
  assert.equal(params.get('path'), '/api/manual-browser/session_abc-123/desktop');
  assert.ok(params.get('path')?.startsWith('/api/'), 'noVNC must not join the path onto /google-browser');
  for (const forbidden of ['token', 'cookie', 'http', 'ws://', 'wss://']) assert.ok(!url!.includes(forbidden), forbidden);
});

void test('host redaction and operation labels never leak a URL', () => {
  assert.equal(redactHost('javdb.test', false), 'javdb.test');
  assert.equal(redactHost('javdb.test', true), '站点已隐藏');
  assert.equal(redactHost('', false), '未知站点');
  assert.equal(operationLabel('task-9', { 'task-9': '刮削 JavDB' }), '刮削 JavDB');
  assert.equal(operationLabel('task-9'), 'task-9');
  assert.equal(operationLabel(''), '后台操作');
  assert.equal(actionLabel('waiting'), '打开验证');
  assert.equal(actionLabel('opening'), '查看进度');
  assert.equal(eventLabels.cancelled, '已跳过，仅结束此来源的验证');
});

void test('vanished sessions become expired or skipped events, never guessed ended', () => {
  const previous = new Map([
    ['live', session({ id: 'live' })],
    ['future', session({ id: 'future', expires_at: 1_700_000_090 })],
    ['timedout', session({ id: 'timedout', expires_at: 1_700_000_000 })],
    ['skipped', session({ id: 'skipped' })],
  ]);
  const events = sessionEvents(previous, [session({ id: 'live' })], now, new Set(['skipped']));
  const kinds = Object.fromEntries(events.map(event => [event.id, event.kind]));
  assert.deepEqual(kinds, { timedout: 'expired', skipped: 'cancelled' },
    'a row disappearing before its deadline is not labelled ended');
  assert.deepEqual(sessionEvents(previous, [...previous.values()], now, new Set()), []);
});

void test('operator controls are available only for active phases and never terminal rows', () => {
  for (const phase of ['opening', 'waiting', 'verifying'] as const) {
    assert.equal(sessionControllable(session({ phase, status: phase === 'opening' ? 'opening' : 'waiting' }), now), true, phase);
  }
  assert.equal(sessionControllable(session({ phase: 'waiting', expires_at: now / 1000 + 10 }), now), true,
    'expiring manual wait still accepts controls');
  for (const phase of ['queued', 'starting', 'ready', 'ended', 'failed'] as const) {
    assert.equal(sessionControllable(session({ phase }), now), false, phase);
  }
  assert.equal(sessionControllable(session({ phase: 'waiting', terminal_reason: 'stalled' }), now), false,
    'terminal reason hides controls even if a stale phase remains');
  assert.equal(sessionControllable(session({ expires_at: now / 1000 - 1 }), now), false);
  assert.equal(sessionControlPath('session_abc-123', 'refresh'), '/api/manual-browser/session_abc-123/refresh');
  assert.equal(sessionControlPath('session_abc-123', 'extend'), '/api/manual-browser/session_abc-123/extend');
  assert.equal(sessionControlPath('bad/id', 'refresh'), null);
});

void test('sustained challenge exposes manual waiting while quick challenge stays opening', () => {
  const [sustained, quick] = parseSessions({ sessions: [
    { id: 'sustained', scope: 'discovery:one', host: 'f101w.test', status: 'waiting',
      phase: 'waiting', viewable: true, needs_interaction: true, expires_at: now / 1000 + 90 },
    { id: 'quick', scope: 'discovery:one', host: 'f101w.test', status: 'opening',
      phase: 'opening', viewable: true, needs_interaction: false, expires_at: now / 1000 + 90 },
  ] });
  assert.equal(sessionPhase(sustained, now), 'waiting');
  assert.equal(sessionNeedsInteraction(sustained, now), true);
  assert.equal(sessionViewable(sustained, now), true);
  assert.equal(sessionAutoPrompt(sustained, now), true);
  assert.equal(sessionPhase(quick, now), 'opening');
  assert.equal(sessionNeedsInteraction(quick, now), false);
  assert.equal(sessionAutoPrompt(quick, now), false, 'quick auto-resolving challenges do not prompt');
});

void test('terminal events merge by id and expire after a minute', () => {
  const old = { id: 'old', session: session(), kind: 'ended' as const, at: now - 61_000 };
  const fresh = { id: 'fresh', session: session(), kind: 'cancelled' as const, at: now - 59_000 };
  const duplicate = { id: 'fresh', session: session(), kind: 'expired' as const, at: now };
  const merged = mergeSessionEvents([old, fresh], [duplicate], now);
  assert.deepEqual(merged.map(event => [event.id, event.kind]), [['fresh', 'expired']]);
  assert.deepEqual(mergeSessionEvents([], [], now), []);
});