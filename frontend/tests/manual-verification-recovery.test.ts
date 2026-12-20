import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  forgetRankingVerification, rankingRecovered, rememberRankingVerification, settleRankingVerification,
  storedRankingVerification, verificationBlocked, verificationInline,
} from '../src/features/discovery/recovery.ts';
import {
  actionablePhase, hasActionableSessions, sessionPhase, type ManualSession,
} from '../src/features/manual-verification/model.ts';
import { sessionEnded } from '../src/features/task/manual-verification.ts';

const now = 1_700_000_000_000;
const session = (overrides: Partial<ManualSession> = {}): ManualSession => ({
  id: 'session_abc-123', scope: 'discovery:one', host: 'javdb.test', status: 'waiting',
  expires_at: 1_700_000_090, ...overrides,
});

const memory = new Map<string, string>();
const storage: Storage = {
  getItem: key => memory.get(key) ?? null,
  setItem: (key, value) => { memory.set(key, value); },
  removeItem: key => { memory.delete(key); },
  clear: () => memory.clear(),
  key: index => [...memory.keys()][index] ?? null,
  get length() { return memory.size; },
};
Object.defineProperty(globalThis, 'localStorage', { value: storage, configurable: true });

const challenge = (items: unknown[] = []) => ({
  source: 'javdb', period: 'daily', items, error_code: 'challenge',
  verification: { available: true },
});
// A recovered/loaded board carries the timestamp of the data on screen.
const normal = (items: unknown[] = [{ code: 'ABC-001' }]) => ({
  source: 'javdb', period: 'daily', items, error_code: '',
  fetched_at: new Date(now + 5_000).toISOString(),
});

void test('a challenge only becomes a blocking prompt when no board is on screen', () => {
  assert.equal(verificationBlocked(challenge()), true);
  assert.equal(verificationInline(challenge()), false);
  assert.equal(verificationBlocked(normal()), false);
  assert.equal(verificationInline(normal()), false);
  assert.equal(verificationBlocked({ ...challenge([{ code: 'ABC-001' }]) }), false);
  assert.equal(verificationInline(challenge([{ code: 'ABC-001' }])), true);
});

void test('normal loads, login, empty and non-challenge failures never prompt', () => {
  assert.equal(rankingRecovered(normal()), true);
  assert.equal(rankingRecovered(normal([])), false);
  for (const error_code of ['login', 'rate_limit', 'forbidden', 'offline', 'not_indexed', 'parse', 'page']) {
    const chart = { source: 'javdb', period: 'daily', items: [], error_code, verification: { available: true } };
    assert.equal(verificationBlocked(chart), false, error_code);
    assert.equal(verificationInline(chart), false, error_code);
    assert.equal(rankingRecovered(chart), false, error_code);
  }
  assert.equal(verificationBlocked(null), false);
  assert.equal(verificationInline(undefined), false);
  assert.equal(rankingRecovered({ source: 'javdb', period: 'daily', items: [{ code: 'ABC-001' }], error_code: 'login' }), false);
});

void test('only a waiting or expiring session counts as needing the operator', () => {
  assert.equal(hasActionableSessions([], now), false);
  assert.equal(hasActionableSessions([session({ status: 'queued' })], now), false);
  assert.equal(hasActionableSessions([session({ status: 'opening' })], now), false);
  assert.equal(hasActionableSessions([session({ status: 'unknown' })], now), false);
  assert.equal(hasActionableSessions([session({ expires_at: now / 1000 - 1 })], now), false);
  assert.equal(hasActionableSessions([session()], now), true);
  assert.equal(hasActionableSessions([session({ expires_at: now / 1000 + 10 })], now), true);
  assert.equal(actionablePhase(sessionPhase(session(), now)), true);
});

void test('the waiting entry is retired once after the source recovers, never twice', async () => {
  memory.clear();
  rememberRankingVerification('javdb', 'daily', 'verification-1', { startedAt: now });
  assert.equal(storedRankingVerification('javdb', 'daily'), 'verification-1');
  const removed: string[] = [];
  const chart = normal();
  assert.equal(await settleRankingVerification(chart, async id => { removed.push(id); }), true);
  assert.deepEqual(removed, ['verification-1']);
  assert.equal(storedRankingVerification('javdb', 'daily'), '');
  assert.equal(await settleRankingVerification(chart, async id => { removed.push(id); }), false);
  assert.deepEqual(removed, ['verification-1']);
});

void test('a stale wait is only settled by a successful, non-challenge board', async () => {
  memory.clear();
  rememberRankingVerification('javdb', 'daily', 'verification-2', { startedAt: now });
  const removed: string[] = [];
  const remove = async (id: string) => { removed.push(id); };
  assert.equal(await settleRankingVerification(normal([]), remove), false);
  assert.equal(await settleRankingVerification({ ...normal(), error_code: 'challenge' }, remove), false);
  assert.equal(await settleRankingVerification({ ...normal(), error_code: 'login' }, remove), false);
  assert.deepEqual(removed, []);
  assert.equal(storedRankingVerification('javdb', 'daily'), 'verification-2');
  forgetRankingVerification('javdb', 'daily');
  assert.equal(storedRankingVerification('javdb', 'daily'), '');
});

void test('an older board on screen never cancels the verification that is running now', async () => {
  memory.clear();
  rememberRankingVerification('more_hot', 'daily', 'auto-1', { startedAt: now });
  const removed: string[] = [];
  const remove = async (id: string) => { removed.push(id); };
  // The board on screen is a verified first-page snapshot imported ten minutes
  // before the automatic verification started: it proves nothing about this round.
  const oldSnapshot = {
    source: 'more_hot', period: 'daily', items: [{ code: 'OLD-001' }], error_code: '',
    import_origin: 'verification', import_scope: 'first_page',
    imported_at: new Date(now - 600_000).toISOString(),
    fetched_at: new Date(now - 600_000).toISOString(),
  };
  assert.equal(await settleRankingVerification(oldSnapshot, remove), false);
  assert.deepEqual(removed, []);
  assert.equal(storedRankingVerification('more_hot', 'daily'), 'auto-1');
  // A board without any timestamp cannot prove this round either.
  assert.equal(await settleRankingVerification({ source: 'more_hot', period: 'daily', items: [{ code: 'X' }] }, remove), false);
  assert.equal(storedRankingVerification('more_hot', 'daily'), 'auto-1');
  // A board newer than the wait retires it, unless the current chart still
  // references that automatic operation as in flight.
  const fresh = { ...oldSnapshot, imported_at: new Date(now + 30_000).toISOString(),
    fetched_at: new Date(now + 30_000).toISOString() };
  assert.equal(await settleRankingVerification(fresh, remove, { keepId: 'auto-1' }), false);
  assert.equal(storedRankingVerification('more_hot', 'daily'), 'auto-1');
  assert.equal(await settleRankingVerification(fresh, remove, { keepId: 'other' }), true);
  assert.deepEqual(removed, ['auto-1']);
  assert.equal(storedRankingVerification('more_hot', 'daily'), '');
});

void test('a finished scrape wait refreshes its task exactly once', () => {
  assert.equal(sessionEnded(null, null), false);
  assert.equal(sessionEnded(null, 'session-1'), false);
  assert.equal(sessionEnded('session-1', 'session-1'), false);
  assert.equal(sessionEnded('session-2', 'session-1'), false);
  assert.equal(sessionEnded('session-1', null), true);
});