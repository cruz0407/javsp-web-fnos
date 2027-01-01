import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  compatFilterCount,
  compatibilityFilmIds,
  compatibilityFilmPath,
  compatibilityFilters,
  compatibilityOtherCount,
  compatCodecLabel,
  compatItemReason,
  compatMethodLabel,
  compatItemFilmId,
  compatRiskSummary,
  compatStateLabel,
  compatTimeLabel,
  filterRiskyCompatItems,
  matchesCompatFilter,
  riskyCompatItems,
  sortCompatItems,
  type VideoCompatItem,
  type VideoCompatSnapshot,
} from '../src/video-compat.ts';

function item(overrides: Partial<VideoCompatItem>): VideoCompatItem {
  return {
    film_id: 'film-1', film_ids: ['film-1'], title: '示例影片', dvdid: 'DEMO-001',
    state: 'ok', reason: '', missing_ctts: false, has_b_frames: false, risk: false, risk_label: '',
    container: 'mp4', video_codec: 'h264', detect_method: 'h264_sps_vui_max_num_reorder_frames',
    checked_at: '2026-12-31T10:00:00+08:00', size: 1024, mtime_ns: 1,
    ...overrides,
  };
}

const risky = item({
  film_id: 'film-risky', film_ids: ['film-risky', 'film-merged'],
  title: '风险影片', risk: true, missing_ctts: true, has_b_frames: true,
  risk_label: '直放兼容性：缺 ctts + B 帧，可能抽搐；建议转码或修复 ctts',
  detect_method: 'h264_sps_vui_max_num_reorder_frames+slice_scan_b',
});
const missingOnly = item({
  film_id: 'film-missing', film_ids: ['film-missing'], title: '仅缺 ctts',
  missing_ctts: true, has_b_frames: false,
  reason: '缺少 ctts 但未检测到 B 帧，通常可正常播放',
});
const safe = item({ film_id: 'film-safe', film_ids: ['film-safe'], title: '正常影片' });
const unsupported = item({
  film_id: 'film-mkv', film_ids: ['film-mkv'], title: '其他容器', state: 'unsupported',
  container: 'mkv', video_codec: '', missing_ctts: false, has_b_frames: false,
  reason: '非 MP4/MOV 视频，已跳过检测',
});

const snapshot: VideoCompatSnapshot = {
  summary: {
    total: 4, checked: 4, risky: 1, missing_ctts_only: 1, safe: 2,
    missing_paths: 0, unsupported: 1, errors: 0, b_frames: 1,
  },
  scan: {
    running: false, total: 4, checked: 4, scanned: 4, reused: 0,
    missing: 0, unsupported: 1, errors: 0, risky: 1,
  },
  generated_at: '2026-12-31T10:00:00+08:00',
  items: [risky, missingOnly, safe, unsupported],
};

test('compatibilityFilmIds maps risky items to every merged film id only', () => {
  const ids = compatibilityFilmIds(snapshot);
  assert.deepEqual([...ids].sort(), ['film-merged', 'film-risky']);
  assert.equal(ids.has('film-safe'), false);
  assert.equal(ids.has('film-missing'), false);
  assert.equal(compatibilityFilmIds(undefined).size, 0);
  assert.equal(compatibilityFilmIds({ ...snapshot, items: undefined as unknown as VideoCompatItem[] }).size, 0);
});

test('filters and counts split risky, missing-ctts-only, skipped and all', () => {
  const counts = Object.fromEntries(compatibilityFilters.map(option =>
    [option.key, snapshot.items.filter(entry => matchesCompatFilter(entry, option.key)).length]));
  assert.deepEqual(counts, { risky: 1, missing: 1, other: 1, all: 4 });
  for (const option of compatibilityFilters) {
    assert.equal(compatFilterCount(snapshot, option.key), counts[option.key], option.key);
  }
  assert.equal(compatFilterCount(undefined, 'all'), 0);
  // Missing ctts without B frames is never classified as risky.
  assert.equal(matchesCompatFilter(missingOnly, 'risky'), false);
  assert.equal(matchesCompatFilter(missingOnly, 'missing'), true);
  assert.equal(compatibilityOtherCount(snapshot.summary), 1);
});

test('labels describe codec, method, state and fallback reason', () => {
  assert.equal(compatCodecLabel('h264'), 'H.264');
  assert.equal(compatCodecLabel('hevc'), 'HEVC');
  assert.equal(compatCodecLabel('mp4v'), 'MP4V');
  assert.equal(compatCodecLabel(''), '未知编码');
  assert.equal(compatMethodLabel('h264_sps_vui_max_num_reorder_frames+slice_scan_b'),
    'H.264 SPS VUI（max_num_reorder_frames） + 样本切片扫描（发现 B 帧）');
  assert.equal(compatMethodLabel('hevc_sps_max_num_reorder_pics'), 'HEVC SPS（sps_max_num_reorder_pics）');
  assert.equal(compatMethodLabel(''), '未判定');
  assert.equal(compatStateLabel(risky), '高风险');
  assert.equal(compatStateLabel(missingOnly), '已检测');
  assert.equal(compatStateLabel(unsupported), '已跳过');
  assert.equal(compatStateLabel(item({ state: 'missing' })), '路径不存在');
  assert.equal(compatStateLabel(item({ state: 'error' })), '读取失败');
  assert.equal(compatItemReason(risky), risky.risk_label);
  assert.equal(compatItemReason(missingOnly), missingOnly.reason);
  assert.equal(compatItemReason(item({ risk_label: '', reason: '' })), '未发现直放兼容性问题');
  assert.equal(compatTimeLabel(''), '未记录');
  assert.equal(compatTimeLabel('not-a-date'), 'not-a-date');
  assert.match(compatTimeLabel('2026-12-31T10:00:00+08:00'), /2026/);
});

test('film compatibility path encodes the film id', () => {
  assert.equal(compatibilityFilmPath('media-abc/01'), '/api/library/video-compatibility?film_id=media-abc%2F01');
});

test('high-risk list only surfaces risky items with search and sort helpers', () => {
  assert.deepEqual(riskyCompatItems(snapshot).map(item => item.film_id), ['film-risky']);
  assert.deepEqual(filterRiskyCompatItems(snapshot.items, '').map(item => item.film_id), ['film-risky']);
  assert.equal(filterRiskyCompatItems(snapshot.items, 'DEMO-001').length, 1);
  assert.equal(filterRiskyCompatItems(snapshot.items, '正常影片').length, 0);
  assert.equal(filterRiskyCompatItems(snapshot.items, '风险').length, 1);
  assert.equal(compatItemFilmId(risky), 'film-risky');
  assert.equal(compatItemFilmId(item({ film_id: '', film_ids: ['alias-only'] })), 'alias-only');
  assert.match(compatRiskSummary(risky), /缺少 ctts 且含 B 帧/);
  const unsorted = [item({ film_id: 'b', title: '乙', checked_at: '2026-01-01T00:00:00Z' }),
    item({ film_id: 'a', title: '甲', checked_at: '2026-02-01T00:00:00Z' })];
  assert.deepEqual(sortCompatItems(unsorted, 'risk').map(entry => entry.film_id), ['b', 'a']);
  assert.deepEqual(sortCompatItems(unsorted, 'recent').map(entry => entry.film_id), ['a', 'b']);
  assert.deepEqual(sortCompatItems([...unsorted].reverse(), 'title').map(entry => entry.film_id), ['a', 'b']);
});
