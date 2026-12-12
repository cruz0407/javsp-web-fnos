import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ApiError, errorMessage } from '../src/api.ts';
import {
  bridgePhase, bridgeState, fnosTabs, runCounts, runSummary,
} from '../src/features/fnos/model.ts';
import { bridgeSummary, statusText, summaryText } from '../src/features/fnos/status.ts';
import type { BridgeRun, BridgeSettings, BridgeStatus } from '../src/features/fnos/model.ts';

const settings: BridgeSettings = {
  media_dirs: ['/video'], path_map: {}, trim_db: '/trim/trimmedia.db', trim_img_dir: '/trim/img',
  cron: '5 2 * * *', schedule_mode: 'incremental', http_timeout: 25, proxy: '',
  enabled: false, auto_sync_after_scrape: true, plot_backfill_enabled: true,
  backup_db: true, overwrite: false, sync_artwork: true, sync_subtitles: true, download_actor_images: false,
};

function status(overrides: Partial<BridgeStatus> = {}): BridgeStatus {
  return {
    settings,
    preflight: {
      media_dirs: [{ path: '/video', exists: true }],
      trim_db: { path: '/trim/trimmedia.db', exists: true },
      trim_img_dir: { path: '/trim/img', exists: true },
    },
    running: false, syncing: false, enabled: false, auto_sync_pending: false,
    auto_sync_due_ts: null, resume_pending: false, current_mode: null,
    incremental: { known: 12, pending: 0, retry: 0, baseline_at: 1, baseline_entries: 12, last_batch: null },
    next_run: null, next_run_tz: 'Asia/Shanghai', next_run_ts: null, logs_tail: ['[INFO] 服务端日志'],
    last_run: null, ...overrides,
  };
}

const run = (overrides: Partial<BridgeRun> = {}): BridgeRun =>
  ({ dry_run: false, mode: 'manual', scope: 'incremental', updated: 2, skipped: 1, failed: 0, results: [], ...overrides });

/** The workbench chip and the film summary must name one state for one payload. */
function parity(value: BridgeStatus) {
  const summary = bridgeSummary(value);
  assert.equal(summary.phase, bridgePhase(value));
  assert.deepEqual(summary.state, bridgeState(value));
  return summary;
}

void test('an empty history reads as idle on both surfaces', () => {
  const value = status({ incremental: { known: 0, pending: 0, retry: 0, baseline_at: 0, baseline_entries: 0, last_batch: null } });
  const summary = parity(value);
  assert.equal(summary.state.label, '空闲');
  assert.equal(summary.lastRun, null);
  assert.equal(summaryText(summary), '暂无同步记录。');
  assert.match(statusText(value), /尚无增量基线/);
});

void test('a running full sync reports its scope and never carries settings, paths or logs', () => {
  const value = status({ syncing: true, current_mode: 'full', logs_tail: ['[DEBUG] 秘密路径 /vol1/private'] });
  const summary = parity(value);
  assert.equal(summary.state.label, '同步中');
  assert.equal(summary.mode, 'full');
  assert.equal(summaryText(summary), '全库同步正在执行。');
  assert.match(statusText(value), /^正在遍历媒体目录/);
  assert.deepEqual(Object.keys(summary).sort(), ['lastRun', 'mode', 'phase', 'state']);
  const printed = `${summary.state.label} ${summaryText(summary)}`;
  for (const leaked of ['/trim', 'cron', 'secret', 'logs_tail', '[DEBUG]']) assert.equal(printed.includes(leaked), false);
  assert.equal(bridgeSummary(status({ syncing: true, current_mode: null })).mode, 'incremental');
  assert.equal(summaryText(bridgeSummary(status({ syncing: true }))), '增量同步正在执行。');
});

void test('a pending merge outranks a resumable batch on both surfaces, then a batch alone shows resume', () => {
  const both = status({ auto_sync_pending: true, auto_sync_due_ts: 1_900_000_000, resume_pending: true, last_run: run() });
  assert.equal(parity(both).state.label, '等待合并同步');
  assert.equal(summaryText(bridgeSummary(both)), '新刮削结果等待合并同步。');
  assert.match(statusText(both), /等待自动同步执行/);

  const resumeOnly = status({ resume_pending: true, last_run: run() });
  assert.equal(parity(resumeOnly).state.label, '等待恢复批次');
  assert.equal(summaryText(bridgeSummary(resumeOnly)), '上次未完成的同步批次等待恢复。');
  assert.match(statusText(resumeOnly), /等待自动恢复/);
});

void test('a dry run keeps its trial wording and counts on both surfaces', () => {
  const value = status({ last_run: run({ dry_run: true, updated: 3, skipped: 2, failed: 0 }) });
  const summary = parity(value);
  assert.equal(summary.state.label, '空闲');
  assert.equal(summary.lastRun?.dry_run, true);
  assert.match(summaryText(summary), /^上次试运行 · 增量 · 更新 3 · 跳过 2 · 失败 0$/);
  const workbench = runSummary(value.last_run!);
  assert.match(workbench, /^试运行 · 预计更新 3 · 跳过 2 · 失败 0/);
  assert.deepEqual(summary.lastRun && runCounts(summary.lastRun), { updated: 3, skipped: 2, failed: 0 });
});

void test('a partial failure keeps the same counts and warning tone as the workbench', () => {
  const value = status({ last_run: run({ updated: 1, skipped: 4, failed: 2 }) });
  const summary = parity(value);
  assert.equal(summary.state.label, '上次同步有失败');
  assert.equal(summary.state.tone, 'warning');
  assert.match(summaryText(summary), /失败 2$/);
  const workbench = runSummary(value.last_run!);
  assert.match(workbench, /已更新 1 · 跳过 4 · 失败 2 · 增量/);
  assert.deepEqual(summary.lastRun && runCounts(summary.lastRun), { updated: 1, skipped: 4, failed: 2 });
});

void test('a failed run reports the error in the summary while the workbench only points at the log', () => {
  const value = status({ last_run: run({ error: '数据库不存在', updated: 0 }) });
  const summary = parity(value);
  assert.equal(summary.state.label, '上次同步异常');
  assert.equal(summaryText(summary), '上次增量同步失败：数据库不存在');
  assert.equal(statusText(value), '上次同步未完成。请按检查点修复后重试。');
});

void test('a blocked preflight is visible as a state without exposing its paths to the summary', () => {
  const value = status({
    preflight: { ...status().preflight, trim_db: { path: '/missing/trimmedia.db', exists: false } },
    last_run: run({ updated: 0, skipped: 0 }),
  });
  const summary = parity(value);
  assert.equal(summary.state.label, '需要检查');
  assert.match(statusText(value), /有阻断项：影视数据库未找到/);
  assert.equal(JSON.stringify(summary).includes('/missing'), false);
});

void test('a restricted role sees only the sync settings entry, not the database tool', () => {
  assert.deepEqual(fnosTabs(false).map(([value]) => value), ['settings']);
  assert.deepEqual(fnosTabs(true).map(([value]) => value), ['settings', 'tools']);
  assert.equal(errorMessage(new ApiError(403, '需要管理员权限')), '权限不足 · 需要管理员权限');
});

void test('offline reads as a connection error on both surfaces', () => {
  assert.equal(errorMessage(new ApiError(0, '无法连接服务，请检查网络后重试。')), '无法连接服务，请检查网络后重试。');
  const cached = bridgeSummary(status({ last_run: run({ updated: 4 }) }));
  assert.match(summaryText(cached), /更新 4/);
});

void test('a late response is mapped from its own payload and never rewrites an earlier state', () => {
  const older = status({ syncing: true, current_mode: 'full', last_run: run({ updated: 1 }) });
  const newer = status({ last_run: run({ updated: 5, failed: 1 }) });
  const before = structuredClone(older);
  const first = bridgeSummary(older);
  const latest = bridgeSummary(newer);
  const replay = bridgeSummary(older);
  assert.deepEqual(older, before);
  assert.deepEqual(replay, first);
  assert.equal(summaryText(latest), '上次同步 · 增量 · 更新 5 · 跳过 1 · 失败 1');
  assert.equal(first.state.label, '同步中');
  assert.notDeepEqual(first, latest);
});