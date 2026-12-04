import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  blockingIssues, bridgeCanRun, bridgeIssues, bridgeState, settingsDraft, settingsPayload, selectedRun,
} from '../src/features/fnos/model.ts';
import type { BridgeRun, BridgeSettings, BridgeStatus } from '../src/features/fnos/model.ts';

const settings: BridgeSettings = {
  media_dirs: ['C:/NAS/视频', '/mnt/backup'], path_map: { 'C:/NAS/视频': '/vol1/剧集' },
  trim_db: '/trim/trimmedia.db', trim_img_dir: '/trim/img', cron: '5 2 * * *', http_timeout: 25, proxy: '',
  enabled: false, auto_sync_after_scrape: true, backup_db: true, overwrite: false,
  sync_artwork: true, sync_subtitles: true, download_actor_images: false,
};

void test('saving settings keeps Windows drive letters and sends directories separately', () => {
  assert.deepEqual(settingsPayload({ ...settingsDraft(settings), media_dirs: ' C:/NAS/视频\n\n/mnt/backup ' }), settings);
});

void test('malformed and duplicate path mappings are blocked before settings are written', () => {
  const draft = settingsDraft(settings);
  assert.throws(() => settingsPayload({ ...draft, path_map: '/video' }), /映射/);
  assert.throws(() => settingsPayload({ ...draft, path_map: '/video=/vol1/a\n/video/=/vol1/b' }), /重复/);
});

void test('an evicted history selection falls back to the latest run', () => {
  const latest: BridgeRun = { id: 'new', dry_run: false, updated: 1, skipped: 0, failed: 0, results: [] };
  const historical: BridgeRun = { id: 'old', dry_run: true, updated: 1, skipped: 0, failed: 0, results: [] };
  assert.equal(selectedRun('old', [historical], latest), historical);
  assert.equal(selectedRun('old', [], latest), latest);
  assert.equal(selectedRun('', [historical], latest), latest);
  assert.equal(selectedRun('', [historical], null), historical);
});

function status(overrides: Partial<BridgeStatus> = {}): BridgeStatus {
  return {
    settings, preflight: {
      media_dirs: [{ path: '/video', exists: true }],
      trim_db: { path: '/trim/trimmedia.db', exists: true },
      trim_img_dir: { path: '/trim/img', exists: true },
    },
    running: false, syncing: false, enabled: false, auto_sync_pending: false,
    auto_sync_due_ts: null, next_run: null, next_run_tz: 'Asia/Shanghai',
    next_run_ts: null, logs_tail: [], last_run: null, ...overrides,
  };
}

void test('missing database and all missing media directories block a full-library run', () => {
  const missingDb = status({ preflight: { ...status().preflight, trim_db: { path: '/trim/trimmedia.db', exists: false } } });
  assert.deepEqual(blockingIssues(missingDb).map(issue => issue.key), ['/trim/trimmedia.db']);
  assert.equal(bridgeCanRun(missingDb, false, false), false);
  assert.equal(bridgeState(missingDb).label, '需要检查');
  const missingMedia = status({ preflight: { ...status().preflight, media_dirs: [{ path: '/video', exists: false }] } });
  assert.deepEqual(blockingIssues(missingMedia).map(issue => issue.key), ['media-dirs']);
  assert.equal(bridgeCanRun(status(), false, false), true);
});

void test('partial media misses and a missing artwork directory stay warnings', () => {
  const warnings = bridgeIssues(status({
    preflight: {
      media_dirs: [{ path: '/video', exists: true }, { path: '/backup', exists: false }],
      trim_db: { path: '/trim/trimmedia.db', exists: true },
      trim_img_dir: { path: '/trim/img', exists: false },
    },
  }));
  assert.deepEqual(warnings.map(issue => [issue.key, issue.level]), [
    ['media-dirs-partial', 'warn'], ['trim-img-dir', 'warn'],
  ]);
  assert.equal(bridgeCanRun(status({ preflight: { ...status().preflight, trim_img_dir: { path: '/trim/img', exists: false } } }), false, false), true);
});

void test('state prioritizes a running sync, then pending merges and the last failure', () => {
  const failed: BridgeRun = { dry_run: false, updated: 0, skipped: 0, failed: 2, results: [] };
  assert.equal(bridgeState(status({ syncing: true, auto_sync_pending: true })).label, '同步中');
  assert.equal(bridgeState(status({ auto_sync_pending: true })).label, '等待合并同步');
  assert.equal(bridgeState(status({ last_run: { ...failed, error: '数据库不存在' } })).label, '上次同步异常');
  assert.equal(bridgeState(status({ last_run: failed })).label, '上次同步有失败');
  assert.equal(bridgeState(status()).label, '空闲');
});
