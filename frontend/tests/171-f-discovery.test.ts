import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  boardMatchesOperation,
  forgetRankingVerification,
  operationFromRecord,
  recordMatchesOperation,
  rememberRankingVerification,
  settleRankingVerification,
  startRankingVerificationOnce,
  storedRankingVerification,
  storedRankingWait,
  verificationKey,
  type VerificationOperation,
} from '../src/features/discovery/recovery.ts';
import {
  actionLabel,
  firstViewable,
  hasActionableSessions,
  parseSessions,
  sessionEvents,
  sessionNeedsInteraction,
  sessionPhase,
  sessionViewable,
  terminalReasonText,
  type ManualSession,
} from '../src/features/manual-verification/model.ts';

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

const operation = (overrides: Partial<VerificationOperation> = {}): VerificationOperation => ({
  id: 'verification-1', operation_id: 'op-1', source: 'javdb', period: 'daily', page: 1,
  started_at: 1_700_000_000_000, ...overrides,
});

const board = (overrides: Record<string, unknown> = {}) => ({
  source: 'javdb', period: 'daily', imported_page: 1, import_scope: 'first_page',
  import_origin: 'verification', imported_at: '2023-11-14T22:13:25+00:00',
  fetched_at: '2023-11-14T22:13:25+00:00', stale: false, error: null, error_code: '',
  items: [{ code: 'ROUND-171' }], ...overrides,
});

void test('an operation is correlated by id, source, period and page', () => {
  const record = {
    id: 'verification-1', operation_id: 'op-1', source: 'javdb', period: 'daily', page: 1,
    state: 'done', started_at: 1_700_000_000,
  };
  const parsed = operationFromRecord(record);
  assert.equal(parsed?.id, 'verification-1');
  assert.equal(parsed?.operation_id, 'op-1');
  assert.equal(parsed?.page, 1);
  assert.equal(recordMatchesOperation(record, operation()), true);
  assert.equal(recordMatchesOperation({ ...record, source: 'fc2' }, operation()), false);
  assert.equal(recordMatchesOperation({ ...record, period: 'weekly' }, operation()), false);
  assert.equal(recordMatchesOperation({ ...record, page: 2 }, operation()), false);
  assert.equal(recordMatchesOperation({ ...record, operation_id: 'op-old' }, operation()), false);
  assert.equal(recordMatchesOperation({ ...record, id: 'verification-old' }, operation()), false);
});

void test('a board counts only when it is the new round for this branch and page', () => {
  const op = operation();
  assert.equal(boardMatchesOperation(board({ operation_id: 'op-1' }), op), true);
  assert.equal(boardMatchesOperation(board({ operation_id: 'op-2' }), op), false);
  assert.equal(boardMatchesOperation(board({ source: 'fc2' }), op), false);
  assert.equal(boardMatchesOperation(board({ period: 'weekly' }), op), false);
  assert.equal(boardMatchesOperation(board({ imported_page: 2 }), op), false);
  assert.equal(boardMatchesOperation(board({ error_code: 'challenge', items: [] }), op), false);
  assert.equal(boardMatchesOperation(board({ items: [] }), op), false);
  assert.equal(boardMatchesOperation(board({ imported_at: '2023-11-14T22:00:00+00:00' }), op), false,
    'an older cached import is not this round');
  assert.equal(boardMatchesOperation(board({ imported_at: '2023-11-14T22:13:26+00:00' }), op), true,
    'a verified import after the operation start belongs to this round');
});

void test('waits stay separated by page and only the matching page is forgotten', () => {
  memory.clear();
  rememberRankingVerification('javdb', 'daily', 'verification-1', { operationId: 'op-1', page: 1, startedAt: 100 });
  rememberRankingVerification('javdb', 'daily', 'verification-2', { operationId: 'op-2', page: 2, startedAt: 200 });
  assert.equal(storedRankingVerification('javdb', 'daily', 1), 'verification-1');
  assert.equal(storedRankingVerification('javdb', 'daily', 2), 'verification-2');
  assert.equal(storedRankingWait('javdb', 'daily', 2)?.operation_id, 'op-2');
  assert.notEqual(verificationKey('javdb', 'daily', 1), verificationKey('javdb', 'daily', 2));
  forgetRankingVerification('javdb', 'daily', 'verification-2', 1);
  assert.equal(storedRankingVerification('javdb', 'daily', 2), 'verification-2',
    'a page-1 cleanup never clears the page-2 wait');
  forgetRankingVerification('javdb', 'daily', 'verification-2', 2);
  assert.equal(storedRankingVerification('javdb', 'daily', 2), '');
});

void test('settling a recovered board retires only the matching page wait once', async () => {
  memory.clear();
  rememberRankingVerification('javdb', 'daily', 'verification-2', { operationId: 'op-2', page: 2, startedAt: 200 });
  const removed: string[] = [];
  const remove = async (id: string) => { removed.push(id); };
  // The recovered board was produced after the wait started (200ms).
  const recovered = { source: 'javdb', period: 'daily', items: [{ code: 'ROUND-171' }], error_code: '',
    imported_page: 1, imported_at: '1970-01-01T00:00:01.000Z' };
  assert.equal(await settleRankingVerification(recovered, remove), false,
    'a page-1 board cannot retire a page-2 wait');
  const pageTwo = { ...recovered, imported_page: 2 };
  assert.equal(await settleRankingVerification(pageTwo, remove), true);
  assert.deepEqual(removed, ['verification-2']);
  assert.equal(await settleRankingVerification(pageTwo, remove), false);
  assert.deepEqual(removed, ['verification-2']);
});

void test('two tabs submitting together create only one verification operation', async () => {
  memory.clear();
  let posts = 0;
  let release!: () => void;
  const gate = new Promise<void>(resolve => { release = resolve; });
  const submit = async () => {
    posts += 1;
    await gate;
    return { id: 'verification-shared', operation_id: 'op-shared', source: 'javdb', period: 'daily',
      page: 1, state: 'starting' };
  };
  const firstCall = startRankingVerificationOnce('javdb', 'daily', 1, submit, 'tab-a');
  const secondCall = startRankingVerificationOnce('javdb', 'daily', 1, submit, 'tab-b');
  release();
  const [first, second] = await Promise.all([firstCall, secondCall]);
  assert.equal(posts, 1, 'only one POST leaves the two tabs');
  assert.equal(first.started, true);
  assert.equal(second.started, false);
  assert.equal(first.wait.id, 'verification-shared');
  assert.equal(second.wait.id, 'verification-shared');
  assert.equal(storedRankingVerification('javdb', 'daily', 1), 'verification-shared');
});

const now = 1_700_000_000_000;
const session = (overrides: Partial<ManualSession> = {}): ManualSession => ({
  id: 'session_abc-123', scope: 'discovery:one', host: 'javdb.test', status: 'waiting',
  expires_at: 1_700_000_090, ...overrides,
});

void test('v2 session fields split phase, viewable and needs_interaction', () => {
  const rows = parseSessions({ sessions: [{
    id: 's1', scope: 'task-1', host: 'javdb.test', status: 'opening', expires_at: 1_700_000_090,
    phase: 'opening', viewable: false, needs_interaction: false,
    stage_started_at: 1_699_999_990, phase_deadline: 1_700_000_030, total_deadline: 1_700_000_090,
    operation_id: 'op-1', source: 'javdb', period: 'daily', page: 1,
  }, {
    id: 's2', scope: 'task-2', host: 'javdb.test', status: 'waiting', expires_at: 1_700_000_090,
    phase: 'failed', viewable: false, needs_interaction: false,
    terminal_reason: 'stalled', terminal_at: 1_699_999_999,
  }] });
  assert.equal(rows[0].phase, 'opening');
  assert.equal(sessionViewable(rows[0], now), false);
  assert.equal(sessionNeedsInteraction(rows[0], now), false);
  assert.equal(rows[1].phase, 'failed');
  assert.equal(rows[1].terminal_reason, 'stalled');
  assert.equal(sessionPhase(rows[1], now), 'failed');
  assert.equal(sessionViewable(rows[1], now), false);
  assert.equal(rows[0].operation_id, 'op-1');
  assert.equal(rows[0].page, 1);
});

void test('auto prompts only use needs_interaction while explicit viewing uses viewable', () => {
  const waitingNoPrompt = session({
    phase: 'waiting', viewable: true, needs_interaction: false, auto_prompt: false,
  });
  const openingViewable = session({
    id: 'session_view-ab', phase: 'opening', viewable: true, needs_interaction: false, auto_prompt: false,
  });
  const openingHidden = session({
    id: 'session_hidden', phase: 'opening', viewable: false, needs_interaction: false, auto_prompt: false,
  });
  assert.equal(hasActionableSessions([waitingNoPrompt], now), false,
    'waiting without needs_interaction does not auto-prompt');
  assert.equal(hasActionableSessions([session({
    phase: 'waiting', viewable: true, needs_interaction: true, auto_prompt: true,
  })], now), true);
  assert.equal(sessionViewable(openingViewable, now), true,
    'an explicit viewer follows viewable even before interaction is needed');
  assert.equal(sessionViewable(openingHidden, now), false);
  assert.equal(actionLabel('opening'), '查看进度');
  assert.equal(firstViewable([openingViewable], now)?.id, 'session_view-ab',
    'opening sessions that expose the owned desktop are explicitly viewable');
  assert.match(terminalReasonText('stalled'), /站点长时间停在验证页/);
  assert.match(terminalReasonText('connection_lost'), /远程浏览器连接中断/);
  assert.notEqual(terminalReasonText('stalled'), terminalReasonText('connection_lost'));
});

void test('terminal events come from backend reason, never from a session disappearing', () => {
  const previous = new Map<string, ManualSession>([
    ['live', session({ id: 'live', phase: 'waiting', viewable: true, needs_interaction: true })],
    ['vanished', session({ id: 'vanished', phase: 'waiting', viewable: true, needs_interaction: true })],
    ['skipped', session({ id: 'skipped', phase: 'waiting', viewable: true, needs_interaction: true })],
  ]);
  const failed = session({
    id: 'failed', phase: 'failed', terminal_reason: 'stalled', terminal_at: 1_699_999_990,
    viewable: false, needs_interaction: false,
  });
  const events = sessionEvents(previous, [session({ id: 'live' }), failed], now, new Set(['skipped']));
  const byId = Object.fromEntries(events.map(event => [event.id, event]));
  assert.deepEqual(Object.keys(byId).sort(), ['failed', 'skipped']);
  assert.equal(byId.failed.kind, 'failed');
  assert.equal(byId.failed.reason, 'stalled');
  assert.equal(byId.skipped.kind, 'cancelled');
  assert.equal(byId.vanished, undefined, 'a disappearing row is not guessed as ended');
});
