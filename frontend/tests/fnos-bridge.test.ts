import assert from 'node:assert/strict';
import { test } from 'node:test';
import { settingsDraft, settingsPayload, selectedRun } from '../src/features/fnos/model.ts';
import type { BridgeRun, BridgeSettings } from '../src/features/fnos/model.ts';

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
});
