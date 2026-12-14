import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  thumbAuditCategories, thumbAuditCounts, thumbAuditItems, thumbAuditRequirements, thumbAuditUndetectable, thumbAuditView,
} from '../src/features/fnos/thumb-audit.ts';
import type { BridgeWithThumbAudit, ThumbAuditResult } from '../src/features/fnos/thumb-audit.ts';
import type { BridgeRun, BridgeSettings } from '../src/features/fnos/model.ts';
import type { Round } from '../src/features/fnos/status.ts';

const settings: BridgeSettings = {
  media_dirs: ['/video'], path_map: {}, trim_db: '/trim/db/trimmedia.db', trim_img_dir: '/trim/img',
  cron: '5 2 * * *', schedule_mode: 'incremental', http_timeout: 25, proxy: '', enabled: false,
  auto_sync_after_scrape: false, plot_backfill_enabled: false, backup_db: true, overwrite: false,
  sync_artwork: true, sync_subtitles: false, download_actor_images: false,
};

function bridgeStatus(overrides: Partial<BridgeWithThumbAudit> = {}): BridgeWithThumbAudit {
  return {
    settings, preflight: { media_dirs: [], trim_db: { path: '', exists: false }, trim_img_dir: { path: '', exists: false } },
    running: false, syncing: false, enabled: false, auto_sync_pending: false, auto_sync_due_ts: null,
    resume_pending: false, current_mode: null,
    incremental: { known: 0, pending: 0, retry: 0, baseline_at: 0, baseline_entries: 0, last_batch: null },
    next_run: null, next_run_tz: 'Asia/Shanghai', next_run_ts: null, logs_tail: [], last_run: null,
    ...overrides,
  };
}

function run(overrides: Partial<BridgeRun & { thumb_audit?: ThumbAuditResult }> = {}): BridgeRun {
  return { id: 'run-1', dry_run: false, mode: 'manual', scope: 'incremental', updated: 0, skipped: 0, failed: 0,
    results: [], started_at: 100, finished_at: 110, ...overrides } as BridgeRun;
}

function round(overrides: Partial<Round> = {}): Round {
  return {
    key: 'run:run-1', mode: 'incremental', label: '增量', scope: 'incremental', scopeLabel: '增量',
    dryRun: false, running: false, startedAt: 100, finishedAt: 110,
    counts: { found: 0, checked: 0, unchanged: 0, updated: 0, skipped: 0, failed: 0 },
    images: { written: 0, missing: 0, failed: 0, seen: 0, incomplete: false },
    artworkEnabled: true, autoFull: false, noChange: false, ...overrides,
  };
}

const item = (status: string, reason: string, name = '示例影片') => ({ guid: 'g', name, status, reason });

const audit = (overrides: Partial<ThumbAuditResult> = {}): ThumbAuditResult => ({
  scope: 'full', dry_run: false, disabled: false, checked: 0, fresh: 0, detected: 0, planned: 0,
  refreshed: 0, failed: 0, unverified: 0, protected: 0, items: [], reasons: {},
  cache: { mounted: true, checked: [{ path: '/trim/cache', exists: true }], files: 1, errors: [], unreadable: false, note: '' },
  ...overrides,
});

void test('this round shows the five audit counts and distinguishes compression, permission, unreadable and concurrent skip', () => {
  const result = audit({
    checked: 8, fresh: 3, detected: 1, refreshed: 1, failed: 0, unverified: 4,
    items: [
      item('refreshed', '展示图与当前源图/目标不一致（差异 45.0）'),
      item('unverified', '无法检测：展示图不可读（权限不足）：permission denied'),
      item('unverified', '无法检测：展示图无法解码：cannot identify image file'),
      item('unverified', '无法检测：目标 WebP 与源图差异不足以确证（10.0）'),
      item('unverified', '无法检测：展示图无法解码：[Errno 2] No such file or directory'),
    ],
  });
  assert.deepEqual(thumbAuditCounts(result), { checked: 8, detected: 1, refreshed: 1, failed: 0, unverified: 4, fresh: 3, protected: 0, planned: 0 });
  assert.deepEqual(thumbAuditCategories(result), { normal_compression: 3, permission_denied: 1, unreadable: 2, concurrent_skip: 1 });
  const view = thumbAuditView(bridgeStatus({ last_run: run({ thumb_audit: result }) }), round(), false);
  assert.equal(view.kind, 'result');
  assert.equal(view.counts?.checked, 8);
  assert.equal(view.counts?.detected, 1);
  assert.equal(view.counts?.unverified, 4);
  assert.equal(view.undetectable, false);
  assert.equal(view.state.success, false);
  assert.equal(view.state.label, '未能全部验证');
  assert.deepEqual(thumbAuditItems(result).map(entry => entry.categoryLabel), ['已刷新', '无权限', '不可读', '不可读', '并发跳过']);
});

void test('a refreshed stale display is success and a normal-compression round reports zero writes', () => {
  const polished = audit({ checked: 12, fresh: 8, detected: 2, refreshed: 2 });
  const refreshed = thumbAuditView(bridgeStatus({ last_run: run({ thumb_audit: polished }) }), round(), false);
  assert.equal(refreshed.state.success, true);
  assert.equal(refreshed.state.label, '已刷新');
  assert.match(refreshed.state.headline, /2/);
  assert.equal(refreshed.state.canRetry, false);

  const normal = audit({ checked: 4, fresh: 4, items: [item('fresh', '展示图与当前源图/目标一致')] });
  const view = thumbAuditView(bridgeStatus({ last_run: run({ id: 'run-2', thumb_audit: normal }) }),
    round({ key: 'run:run-2' }), false);
  assert.equal(view.state.success, true);
  assert.equal(view.state.label, '未发现旧图');
  assert.match(view.state.headline, /检查 4/);
  assert.deepEqual(view.categories, { normal_compression: 4, permission_denied: 0, unreadable: 0, concurrent_skip: 0 });
});

void test('an address-only refresh never reports the unread new display as verified success', () => {
  const changed = audit({
    checked: 1, fresh: 0, detected: 1, refreshed: 1, address_changed: 1, display_verified: 0,
    items: [{
      ...item('refreshed', '展示图与当前源图/目标不一致（差异 45.0）；地址已更换，新 400px 展示图待生成/未验证'),
      address_changed: true, display_verified: false, display_status: 'unverified',
    }],
  });
  const view = thumbAuditView(bridgeStatus({ last_run: run({ thumb_audit: changed }) }), round(), false);
  assert.equal(view.state.success, false);
  assert.equal(view.state.label, '地址已更换，展示图待验证');
  assert.match(view.state.headline, /待生成\/未验证/);
  assert.equal(view.state.canRetry, true);
});

void test('a second unchanged round shows its own zero writes instead of the previous round', () => {
  const previous = audit({ checked: 4, fresh: 3, detected: 1, refreshed: 1 });
  const current = audit({ checked: 4, fresh: 4, detected: 0, refreshed: 0 });
  const view = thumbAuditView(bridgeStatus({ last_run: run({ id: 'run-2', thumb_audit: current }) }),
    round({ key: 'run:run-2' }), false);
  assert.equal(view.state.success, true);
  assert.equal(view.counts?.detected, 0);
  assert.equal(view.counts?.refreshed, 0);
  assert.notEqual(previous.refreshed, current.refreshed);
});

void test('cannot-read-display results show the exact notice, requirements and no success', () => {
  const unmounted = audit({
    checked: 3, detected: 0, refreshed: 0, fresh: 0, unverified: 3,
    items: [item('unverified', '无法检测：未挂载飞牛缩略图缓存目录')],
    cache: {
      mounted: false, checked: [{ path: '/trim/cache', exists: false }], files: 0, errors: [], unreadable: false,
      note: '未挂载飞牛缩略图缓存目录（/trim/cache），无法检测 400px 展示图，未读取或删除任何缓存。',
    },
  });
  assert.equal(thumbAuditUndetectable(unmounted), true);
  const view = thumbAuditView(bridgeStatus({ last_run: run({ thumb_audit: unmounted }) }), round(), false);
  assert.equal(view.state.success, false);
  assert.equal(view.state.label, '无法检测');
  assert.equal(view.state.headline, '当前环境无法检测旧缩略图');
  assert.equal(view.counts?.unverified, 3, 'counts stay visible beside the blocker');
  const needs = thumbAuditRequirements(unmounted, bridgeStatus());
  assert.match(needs.api, /接口/);
  assert.match(needs.api, /\/v\/api\/v1\/sys\/img/);
  assert.match(needs.cache_mount, /JAVSP_FNOS_TRIM_CACHE_DIR/);
  assert.match(needs.cache_mount, /\/vol2\/trim\.media\/cache\/img -> \/trim\/cache:ro/);
  assert.match(needs.cache_mount, /\/trim\/cache/);
  assert.match(view.detail ?? '', /未挂载飞牛缩略图缓存目录/);

  const onlyPermission = audit({
    checked: 2, unverified: 2, fresh: 0, detected: 0, refreshed: 0,
    items: [item('unverified', '无法检测：展示图不可读（权限不足）：permission denied')],
  });
  assert.equal(thumbAuditUndetectable(onlyPermission), true);
  assert.equal(thumbAuditView(bridgeStatus({ last_run: run({ thumb_audit: onlyPermission }) }), round(), false).state.headline,
    '当前环境无法检测旧缩略图');
});

void test('pre-run cache status also blocks success when no read-only cache is mounted', () => {
  const data = bridgeStatus({
    thumb_audit_status: { cache: { mounted: false, checked: [{ path: '/trim/cache', exists: false }], note: '未挂载缓存目录' } },
  });
  const view = thumbAuditView(data, null, false);
  assert.equal(view.kind, 'no-run');
  assert.equal(view.undetectable, true);
  assert.equal(view.state.success, false);
  assert.equal(view.state.headline, '当前环境无法检测旧缩略图');
  assert.equal(thumbAuditView(bridgeStatus(), null, false).undetectable, false, 'missing field is not claimed as mounted');
});

void test('failed refresh stays retryable and audit errors are never success', () => {
  const failed = audit({
    checked: 5, fresh: 1, detected: 2, refreshed: 0, failed: 2,
    items: [item('failed', '刷新失败：数据库繁忙', '影片一'), item('failed', '刷新失败已达重试上限（3 次）：数据库繁忙', '影片二')],
  });
  const view = thumbAuditView(bridgeStatus({ last_run: run({ thumb_audit: failed }) }), round(), false);
  assert.equal(view.state.success, false);
  assert.equal(view.state.tone, 'warning');
  assert.equal(view.state.label, '巡检有失败');
  assert.equal(view.state.canRetry, true);
  assert.match(view.state.headline, /2 张刷新失败/);

  const errored = audit({ error: '展示图巡检异常', checked: 0 });
  const errorView = thumbAuditView(bridgeStatus({ last_run: run({ thumb_audit: errored }) }), round(), false);
  assert.equal(errorView.state.success, false);
  assert.equal(errorView.state.tone, 'error');
  assert.equal(errorView.state.label, '巡检失败');
  assert.equal(errorView.state.canRetry, true);
  assert.match(errorView.state.headline, /展示图巡检异常/);
});

void test('a running round hides the previous audit result, and mismatched or legacy records never report success', () => {
  const old = audit({ checked: 10, fresh: 1, detected: 3, refreshed: 3 });
  const data = bridgeStatus({ last_run: run({ id: 'old', thumb_audit: old }), syncing: true });
  const running = thumbAuditView(data, round({ key: 'live:manual', running: true }), true);
  assert.equal(running.kind, 'running');
  assert.equal(running.state.success, false);
  assert.equal(running.result, undefined, 'previous round counts are not displayed while running');

  const pending = thumbAuditView(data, round({ key: 'pending:1', running: true }), true);
  assert.equal(pending.kind, 'running');

  const mismatch = thumbAuditView(bridgeStatus({ last_run: run({ id: 'new', thumb_audit: old }) }),
    round({ key: 'run:older' }), false);
  assert.equal(mismatch.kind, 'no-record');
  assert.equal(mismatch.result, undefined);
  assert.equal(mismatch.state.success, false);

  const legacy = thumbAuditView(bridgeStatus({ last_run: run({ id: 'legacy' }) }), round({ key: 'run:legacy' }), false);
  assert.equal(legacy.kind, 'no-record');
  assert.equal(legacy.state.success, false);
  assert.match(legacy.state.headline, /没有缩略图巡检结果/);
});

void test('disabled artwork and empty batches stay neutral instead of success', () => {
  const disabled = audit({ disabled: true, cache: { mounted: false, note: '封面同步已关闭，未执行展示图巡检。' } });
  const disabledView = thumbAuditView(bridgeStatus({ last_run: run({ thumb_audit: disabled }) }), round(), false);
  assert.equal(disabledView.state.success, false);
  assert.equal(disabledView.state.label, '封面同步已关闭');

  const empty = audit({ checked: 0, fresh: 0 });
  const emptyView = thumbAuditView(bridgeStatus({ last_run: run({ thumb_audit: empty }) }), round(), false);
  assert.equal(emptyView.state.success, false);
  assert.equal(emptyView.state.label, '无巡检对象');
});

void test('a dry run reports planned stale images without claiming a write', () => {
  const dry = audit({ dry_run: true, checked: 4, detected: 2, planned: 2, refreshed: 0 });
  const view = thumbAuditView(bridgeStatus({ last_run: run({ dry_run: true, thumb_audit: dry }) }),
    round({ dryRun: true }), false);
  assert.equal(view.state.success, false);
  assert.equal(view.state.label, '试运行巡检');
  assert.match(view.state.headline, /试运行发现 2 张确认旧图/);
  assert.equal(thumbAuditCategories(dry).normal_compression, 0);
});
