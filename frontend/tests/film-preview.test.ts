import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  clampPreviewPan, previewCanPan, previewFitScale, previewFrameValue, previewHeaderHeight, previewPanLimit,
  previewPhase, previewProgress, previewScaleLabel, previewScaleStep, previewSheetSize, previewTileHeight,
  previewTileWidth, previewWheelScale, previewZoomPan,
} from '../src/features/film/preview.ts';

const stage = { width: 800, height: 450 };
const wide = { width: 1600, height: 900 };
const tall = { width: 400, height: 900 };

void test('preview status names map to the four render states', () => {
  for (const status of ['ready', 'done', 'completed', 'succeeded']) assert.equal(previewPhase(status), 'ready', status);
  for (const status of ['queued', 'pending', 'running', 'generating', 'processing']) assert.equal(previewPhase(status), 'running', status);
  for (const status of ['failed', 'error']) assert.equal(previewPhase(status), 'failed', status);
  for (const status of ['', undefined, null, 'missing', 'none', 'unknown']) assert.equal(previewPhase(status), 'missing', String(status));
});

void test('frame counters ignore invalid values and keep totals sane', () => {
  assert.equal(previewFrameValue(12), 12);
  assert.equal(previewFrameValue(12.9), 12);
  assert.equal(previewFrameValue(-3), 0);
  assert.equal(previewFrameValue(Number.NaN), 0);
  assert.equal(previewFrameValue(undefined), 0);
});

void test('progress text shows extracted frames only while running', () => {
  assert.equal(previewProgress({ status: 'queued' }), '正在排队生成预览…');
  assert.equal(previewProgress({ status: 'running', frames_done: 12, frames_total: 40 }), '抽帧中 12 / 40');
  assert.equal(previewProgress({ status: 'running', frames_done: 0, frames_total: 40 }), '正在生成 40 帧拼图…');
  assert.equal(previewProgress({ status: 'running', frames_done: 55, frames_total: 40 }), '抽帧中 40 / 40');
  assert.equal(previewProgress({ status: 'running', frames_done: 3 }), '抽帧中 3 / 40');
  assert.equal(previewProgress({ status: 'ready', frames_done: 40, frames_total: 40 }), '');
  assert.equal(previewProgress({ status: 'failed', error: '抽帧失败' }), '');
});

void test('fit scale contains the whole sheet in both axes, upscaling small images', () => {
  assert.equal(previewFitScale(stage, wide), 0.5);
  assert.equal(previewFitScale(stage, tall), 0.5);
  assert.equal(previewFitScale(stage, { width: 3000, height: 1200 }), 800 / 3000);
  assert.equal(previewFitScale(stage, { width: 100, height: 100 }), 4.5);
  assert.equal(previewFitScale({ width: 0, height: 0 }, wide), 0);
  assert.equal(previewFitScale(stage, { width: 0, height: 0 }), 0);
});

void test('sheet size reserves the backend collage box before onLoad reports natural size', () => {
  // local_preview.collage_size parity: columns*320 wide, 132 + rows*180 high.
  assert.deepEqual(previewSheetSize(4, 40), { width: 1280, height: 1932 });
  assert.deepEqual(previewSheetSize(4, 1), { width: 1280, height: 132 + 180 });
  assert.deepEqual(previewSheetSize(2, 5), { width: 640, height: 132 + 3 * 180 });
  assert.deepEqual(previewSheetSize(1, 40), { width: 320, height: 132 + 40 * 180 });
  assert.deepEqual(previewSheetSize(40, 40), { width: 40 * 320, height: 132 + 180 });
  // Missing/invalid status fields fall back to the 4-column 40-frame sheet.
  assert.deepEqual(previewSheetSize(undefined, 0), { width: 1280, height: 1932 });
  assert.deepEqual(previewSheetSize(null, null), { width: 1280, height: 1932 });
  // Out-of-range values clamp exactly like the backend layout.
  assert.deepEqual(previewSheetSize(99, 40), { width: 40 * previewTileWidth, height: previewHeaderHeight + previewTileHeight });
  assert.deepEqual(previewSheetSize(0, 99), { width: 4 * previewTileWidth, height: 1932 });
});

void test('zoom label reports 适应 at fit instead of raw pixels, then relative percent', () => {
  assert.equal(previewScaleLabel(1), '适应');
  assert.equal(previewScaleLabel(0.8), '适应');
  assert.equal(previewScaleLabel(1.25), '125%');
  assert.equal(previewScaleLabel(2), '200%');
  assert.equal(previewScaleLabel(3), '300%');
  assert.equal(previewScaleLabel(1.126), '113%');
});

void test('zoom buttons step through bounded relative levels and stop at the ends', () => {
  assert.equal(previewScaleStep(1, 1), 1.25);
  assert.equal(previewScaleStep(1.25, 1), 1.5);
  assert.equal(previewScaleStep(3, 1), 4);
  assert.equal(previewScaleStep(4, 1), 4);
  assert.equal(previewScaleStep(1, -1), 1);
  assert.equal(previewScaleStep(1.25, -1), 1);
  assert.equal(previewScaleStep(2.2, -1), 2);
});

void test('wheel zoom is bounded and leaves the scale at rest on zero delta', () => {
  assert.equal(previewWheelScale(2, 0), 2);
  assert.ok(previewWheelScale(2, -120) > 2);
  assert.ok(previewWheelScale(2, 120) < 2);
  assert.equal(previewWheelScale(3.9, -1000), 4);
  assert.equal(previewWheelScale(1.1, 1000), 1);
});

void test('pan limits are zero at fit and follow the contained render box afterwards', () => {
  assert.deepEqual(previewPanLimit(1, stage, wide), { x: 0, y: 0 });
  assert.deepEqual(previewPanLimit(2, stage, wide), { x: 400, y: 225 });
  // A tall 4x10 collage is contained by height: at 1.25x it only overflows vertically.
  assert.deepEqual(previewPanLimit(1.25, stage, tall), { x: 0, y: 56.25 });
  assert.deepEqual(previewPanLimit(2, stage, tall), { x: 0, y: 225 });
  // A 2x20 sheet is contained by width here and zooms out to a small column.
  assert.deepEqual(previewPanLimit(1, stage, { width: 800, height: 5000 }), { x: 0, y: 0 });
  assert.deepEqual(previewPanLimit(2, stage, { width: 800, height: 5000 }), { x: 0, y: 225 });
  // A short, wide sheet.
  assert.deepEqual(previewPanLimit(2, stage, { width: 3000, height: 1200 }), { x: 400, y: 95 });
  assert.deepEqual(previewPanLimit(4, stage, { width: 0, height: 0 }), { x: 0, y: 0 });
});

void test('fit state cannot be panned and zoomed overflow can', () => {
  assert.equal(previewCanPan(1, stage, tall), false);
  assert.equal(previewCanPan(0.8, stage, tall), false);
  assert.equal(previewCanPan(1.25, stage, tall), true);
  assert.equal(previewCanPan(1.25, stage, wide), true);
  assert.equal(previewCanPan(1, { width: 0, height: 0 }, wide), false);
});

void test('pan clamps to the current content without drifting when already inside', () => {
  assert.deepEqual(clampPreviewPan({ x: 120, y: -80 }, 2, stage, wide), { x: 120, y: -80 });
  assert.deepEqual(clampPreviewPan({ x: 900, y: -900 }, 2, stage, wide), { x: 400, y: -225 });
  assert.deepEqual(clampPreviewPan({ x: 900, y: -900 }, 1, stage, wide), { x: 0, y: 0 });
  const inside = { x: 0, y: 0 };
  assert.equal(clampPreviewPan(inside, 2, stage, wide), inside, 'an already valid pan keeps identity so effects do not loop');
});

void test('pointer zoom keeps the image point under the pointer', () => {
  const point = { x: 200, y: 100 };
  const pan = previewZoomPan({ x: 0, y: 0 }, 1, 2, point, stage, wide);
  assert.equal((point.x - pan.x) / 2, (point.x - 0) / 1);
  assert.equal((point.y - pan.y) / 2, (point.y - 0) / 1);
  assert.deepEqual(pan, { x: -200, y: -100 });
});

void test('zoom through the middle keeps the sheet centered and clamps off-stage anchors', () => {
  assert.deepEqual(previewZoomPan({ x: 0, y: 0 }, 1, 2, { x: 0, y: 0 }, stage, wide), { x: 0, y: 0 });
  assert.deepEqual(previewZoomPan({ x: 900, y: -900 }, 1, 4, { x: 900, y: 900 }, stage, wide), { x: 900, y: -675 });
  assert.deepEqual(previewZoomPan({ x: 2000, y: -2000 }, 1, 4, { x: 2000, y: 2000 }, stage, wide), { x: 1200, y: -675 });
  assert.deepEqual(previewZoomPan({ x: 100, y: 100 }, 2, 0.5, { x: 0, y: 0 }, stage, wide), { x: 0, y: 0 },
    'zooming back to fit recenters');
  const same = { x: 40, y: -20 };
  assert.equal(previewZoomPan(same, 2, 2, { x: 10, y: 10 }, stage, wide), same);
});
