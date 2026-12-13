import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  adoptRound, bridgeSummary, pendingRound, roundCountsText, roundHeadline, roundImageText, roundImageWarning,
  roundImages, roundLogs, roundName, roundOf, statusText,
} from '../src/features/fnos/status.ts';
import type { BridgeRun, BridgeSettings, BridgeStatus } from '../src/features/fnos/model.ts';

const settings: BridgeSettings = {
  media_dirs: ['/video'], path_map: {}, trim_db: '/trim/trimmedia.db', trim_img_dir: '/trim/img',
  cron: '5 2 * * *', schedule_mode: 'incremental', http_timeout: 25, proxy: '',
  enabled: false, auto_sync_after_scrape: true, plot_backfill_enabled: true,
  backup_db: true, overwrite: false, sync_artwork: true, sync_subtitles: true, download_actor_images: false,
};

const emptyBatch = { known: 0, pending: 0, retry: 0, baseline_at: 1, baseline_entries: 0, last_batch: null };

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
    incremental: { ...emptyBatch },
    next_run: null, next_run_tz: 'Asia/Shanghai', next_run_ts: null, logs_tail: [], last_run: null, ...overrides,
  };
}

type Extras = Partial<{ id: string; found: number; started_at: number; finished_at: number; pending_before: number; pending_after: number }>;

const run = (overrides: Partial<BridgeRun> & Extras = {}): BridgeRun =>
  ({ dry_run: false, mode: 'manual', scope: 'incremental', updated: 2, skipped: 1, failed: 0, results: [], ...overrides });

void test('a finished full run keeps the full-library mode after current_mode clears', () => {
  const value = status({ last_run: run({ mode: 'full', scope: 'full', updated: 89, found: 89, started_at: 1000, finished_at: 1011 }) });
  const round = roundOf(value);
  assert.equal(round?.label, '全库');
  assert.equal(round?.running, false);
  assert.equal(round?.finishedAt, 1011);
  assert.equal(bridgeSummary(value).mode, 'full', 'the idle summary must not fall back to 增量');
});

void test('a scheduled full run reports the automatic mode and full scope while it runs', () => {
  const value = status({
    syncing: true, current_mode: 'scheduled',
    settings: { ...settings, schedule_mode: 'full' },
    incremental: {
      ...emptyBatch, pending: 4,
      last_batch: { id: 'b1', mode: 'scheduled', scope: 'full', status: 'running', started_at: 500, total: 12 } as unknown as BridgeRun,
    },
  });
  const round = roundOf(value);
  assert.equal(round?.running, true);
  assert.equal(round?.label, '自动');
  assert.equal(roundName(round!), '自动 · 全库');
  assert.equal(round?.scope, 'full');
  assert.equal(round?.startedAt, 500);
  assert.equal(round?.counts.found, 12);
  assert.equal(round?.pending?.before, 4);
  assert.match(statusText(value), /遍历媒体目录/);
  assert.equal(bridgeSummary(value).mode, 'full');
});

void test('an empty run says this round changed nothing instead of repeating older counts', () => {
  const value = status({ last_run: run({ found: 0, updated: 0, skipped: 0, failed: 0, checked: 0, unchanged: 0, started_at: 2000, finished_at: 2002 }) });
  const round = roundOf(value)!;
  assert.equal(round.noChange, true);
  assert.match(roundHeadline(round), /^本轮 增量 · 无变化$/);
  assert.match(statusText(value), /本轮增量同步没有需要处理的变更/);

  const unchanged = status({ last_run: run({ found: 12, checked: 12, unchanged: 12, updated: 0, skipped: 0 }) });
  assert.equal(roundOf(unchanged)!.noChange, true);
  const changed = status({ last_run: run({ found: 12, checked: 12, unchanged: 11, updated: 1 }) });
  assert.equal(roundOf(changed)!.noChange, false);
});

void test('image totals come from this run results, including missing and failed artwork', () => {
  const value = run({ mode: 'full', scope: 'full', updated: 3, found: 4, results: [
    { name: 'A', status: '完成', detail: '字段 4，演员 2，标签 1，图片 2' },
    { name: 'B', status: '完成', detail: '字段 0，演员 0，标签 0，图片 0' },
    { name: 'C', status: '失败', detail: '封面同步失败（C）：cannot write /trim/img' },
    { name: 'D', status: '完成', detail: '字段 3，演员 1，标签 1，图片 1（多影片目录，跳过无法对应的通用封面/背景图）' },
  ] });
  assert.deepEqual(roundImages(value), { written: 3, missing: 1, failed: 1, seen: 4, incomplete: false });
  const round = roundOf(status({ last_run: value }))!;
  assert.match(roundImageText(round), /写入 3 · 未写入 1 · 失败 1/);
  assert.match(roundImageWarning(round)!, /旧海报/);
  assert.equal(roundCountsText(round), '更新 3 · 跳过 1 · 失败 0 · 待处理 0 → 0');
});

void test('a truncated result list marks the image total as partial', () => {
  const value = run({ results: [{ name: 'A', status: '完成', detail: '字段 1，演员 0，标签 0，图片 1' }], results_total: 5 });
  assert.deepEqual(roundImages(value), { written: 1, missing: 0, failed: 0, seen: 1, incomplete: true });
  assert.match(roundImageText(roundOf(status({ last_run: value }))!), /明细仅保留前 1 条/);
});

void test('a response from before the click never replaces the requested round', () => {
  const requested = pendingRound('full', false, 1000, true);
  assert.equal(requested.running, true);
  assert.equal(requested.startedAt, 1000);
  const before = roundOf(status({ last_run: run({ mode: 'manual', scope: 'incremental', updated: 5, started_at: 900, finished_at: 910 }) }))!;
  assert.equal(adoptRound(requested, before), requested, 'the previous run finished before the click');
});

void test('a late response never rewinds a finished round', () => {
  const newer = roundOf(status({ last_run: run({ id: 'new', mode: 'full', scope: 'full', updated: 89, started_at: 1001, finished_at: 1011 }) }))!;
  const older = roundOf(status({ last_run: run({ id: 'old', mode: 'manual', scope: 'incremental', updated: 7, started_at: 800, finished_at: 810 }) }))!;
  assert.equal(adoptRound(newer, older), newer);
  assert.equal(adoptRound(older, newer)?.key, 'run:new');
});

void test('the requested round is adopted once the server reports a run started after the click', () => {
  const requested = pendingRound('incremental', false, 1000, true);
  const started = roundOf(status({
    syncing: true, current_mode: 'manual',
    incremental: { ...emptyBatch, last_batch: { id: 'b2', mode: 'manual', scope: 'incremental', status: 'running', started_at: 1001, total: 3 } as unknown as BridgeRun },
  }))!;
  assert.equal(adoptRound(requested, started)?.key, 'batch:b2');
  const finished = roundOf(status({ last_run: run({ id: 'n2', mode: 'manual', scope: 'incremental', updated: 3, started_at: 1001, finished_at: 1004 }) }))!;
  const done = adoptRound(started, finished)!;
  assert.equal(done.key, 'run:n2');
  assert.equal(done.finishedAt, 1004);
  assert.equal(done.counts.updated, 3);
});

void test('a refreshed status renders the live round without client state', () => {
  const value = status({ last_run: run({ id: 'r1', mode: 'full', scope: 'full', updated: 89, started_at: 1000, finished_at: 1011 }) });
  const first = roundOf(value)!;
  const second = roundOf(value)!;
  assert.equal(adoptRound(null, second)?.key, first.key);
  assert.equal(roundHeadline(first), '本轮 全库 · 更新 89 · 跳过 1 · 失败 0');
  assert.equal(roundHeadline(roundOf(status({ last_run: run({ dry_run: true }) }))!), '本轮试运行 增量 · 更新 2 · 跳过 1 · 失败 0');
});

void test('progress logs start at this round instead of the previous run tail', () => {
  const logs = [
    '23:34:10 [INFO] 同步结束（全库/全库）：成功 89（补简介 0），跳过 0，失败 0，用时 6.20 秒',
    '23:40:00 [INFO] 开始手动增量同步（范围：增量）媒体目录 /video',
    '23:40:01 [INFO] 本次处理 2 条',
  ];
  assert.deepEqual(roundLogs(logs), logs.slice(1));
  assert.deepEqual(roundLogs(logs.slice(0, 1)), []);
  assert.deepEqual(roundLogs([]), []);
  const longRun = ['23:50:00 [INFO] 本次处理 12 条', '23:50:01 [INFO] [完成] A → 已更新', '23:50:02 [INFO] [完成] B → 已更新'];
  assert.deepEqual(roundLogs(longRun), longRun, 'a long run without its start marker is all this round');
  assert.deepEqual(roundLogs(['23:34:10 [INFO] 同步结束（全库/全库）：成功 89', ...longRun]), longRun);
});