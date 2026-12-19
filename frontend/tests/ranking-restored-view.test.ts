import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  boardCount,
  boardHeading,
  completeTabLabel,
  importScopeLabel,
  rankInfoView,
  showsImportChip,
  snapshotTabLabel,
  verificationRestored,
} from '../src/features/discovery/ranking-view.ts';

// The board 8092 served after the 13:00:35 manual verification on the NAS:
// 40 rows restored by verification, later marked stale by a failed refresh.
const restoredBoard = {
  source: 'javlibrary_top', period: 'monthly',
  fetched_at: '2026-12-19T04:57:42+00:00', imported_at: '2026-12-19T04:57:42+00:00',
  failed_at: '2026-12-19T05:00:54+00:00',
  import_origin: 'verification', import_scope: 'full', is_complete: true,
  imported_count: 40, total_items: 40, items: new Array(40).fill(null),
  stale: true, error: 'www.f101w.com 返回 HTTP 403：Cloudflare 人机验证', error_code: 'challenge',
};

// A normal board that really is old cache after a failed refresh.
const staleBoard = {
  source: 'javdb', period: 'weekly',
  fetched_at: '2026-12-19T03:00:00+00:00', failed_at: '2026-12-19T05:00:00+00:00',
  import_origin: '', import_scope: '', is_complete: true,
  total_items: 12, items: new Array(12).fill(null),
  stale: true, error: '来源站要求人机验证', error_code: 'challenge',
};

const snapshotBoard = {
  source: 'javlibrary_top', period: 'monthly',
  fetched_at: '2026-12-19T05:00:35+00:00', imported_at: '2026-12-19T05:00:35+00:00',
  import_origin: 'verification', import_scope: 'first_page', is_complete: false,
  imported_page: 1, imported_count: 20, total_items: 20, items: new Array(20).fill(null),
  stale: false, error: '', error_code: '',
};

void test('a board restored by verification is not old cache', () => {
  assert.equal(verificationRestored(restoredBoard), true);
  assert.equal(verificationRestored(snapshotBoard), false, 'a first-page snapshot is not the restored board');
  assert.equal(verificationRestored({ ...restoredBoard, import_origin: 'browser' }), false);
  assert.equal(verificationRestored({ ...restoredBoard, is_complete: false }), false);
  assert.equal(verificationRestored(null), false);
});

void test('the restored board drops the old-cache chip, failure badge and stale wording', () => {
  const info = rankInfoView(restoredBoard);
  assert.equal(info.restored, true);
  assert.equal(info.stale, false, 'the pre-verification challenge failure is not current state');
  assert.equal(info.timeLabel, '更新时间');
  assert.equal(info.importLabel, '人工验证恢复（40 条）');
  assert.equal(info.showCode, false, 'no challenge badge on the restored board');
  assert.equal(info.showNotice, false, 'no 「本次更新失败…当前显示上次成功榜单」 banner');
});

void test('a genuinely stale board keeps every warning', () => {
  const info = rankInfoView(staleBoard);
  assert.equal(info.restored, false);
  assert.equal(info.stale, true);
  assert.equal(info.timeLabel, '最后成功更新时间');
  assert.equal(info.showCode, true);
  assert.equal(info.showNotice, true);
});

void test('the snapshot view keeps its own label and waits for its own import time', () => {
  const info = rankInfoView(snapshotBoard);
  assert.equal(info.restored, false);
  assert.equal(info.timeLabel, '快照导入时间');
  assert.equal(info.importLabel, '人工验证恢复 · 首页快照（20 条）');
  assert.equal(info.showCode, false);
  assert.equal(info.showNotice, false);
});

void test('an automatic verification challenge keeps the refresh banner hidden', () => {
  const info = rankInfoView({ ...staleBoard, verification: { available: true, auto: true } });
  assert.equal(info.showNotice, false);
  assert.equal(info.stale, true, 'the chip still warns that the shown board is old');
});

void test('the tab labels call a restored board 完整榜单 and only name 上次 for old cache', () => {
  assert.equal(completeTabLabel(restoredBoard, true), '完整榜单 · 40 条');
  assert.equal(completeTabLabel(staleBoard, true), '上次完整榜单 · 12 条');
  assert.equal(completeTabLabel({ ...staleBoard, import_origin: 'verification', import_scope: 'full' }, true),
    '完整榜单 · 12 条', 'a verification-restored board is never labelled as the previous one');
  assert.equal(completeTabLabel({ ...snapshotBoard, is_complete: false }, false), '完整榜单（部分）· 20 条');
  assert.equal(completeTabLabel(null, false), '完整榜单 · 实时读取');
  assert.equal(snapshotTabLabel(snapshotBoard), '首页快照 · 20 条');
});

void test('board headings and import chips follow the same rules', () => {
  assert.equal(boardCount(restoredBoard), 40);
  assert.equal(boardCount(snapshotBoard), 20);
  assert.equal(boardCount(null), 0);
  assert.equal(showsImportChip(restoredBoard), true);
  assert.equal(showsImportChip(staleBoard), false);
  assert.equal(importScopeLabel(restoredBoard), '人工验证恢复（40 条）');
  assert.equal(importScopeLabel({ ...staleBoard, import_origin: 'browser', import_scope: 'first_page', imported_page: 2, is_complete: false }),
    '榜单导入 · 第2页（部分，共 12 条）');
  assert.equal(boardHeading('JavLibrary · 高评价', '月榜', false), 'JavLibrary · 高评价 · 月榜');
  assert.equal(boardHeading('JavLibrary · 高评价', '月榜', true), 'JavLibrary · 高评价 · 月榜 · 首页快照');
});