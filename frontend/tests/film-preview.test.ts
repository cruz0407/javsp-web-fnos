import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  clampPreviewPan, previewFrameValue, previewPhase, previewProgress, previewScaleStep,
  previewWheelScale, previewPanLimit,
} from '../src/features/film/preview.ts';

const stage = { width: 800, height: 450 };
const wide = { width: 1600, height: 900 };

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

void test('zoom buttons step through bounded levels and stop at the ends', () => {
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

void test('pan limits follow the width-fitted long image, not a fixed aspect ratio', () => {
  assert.deepEqual(previewPanLimit(1, stage, wide), { x: 0, y: 0 });
  assert.deepEqual(previewPanLimit(2, stage, wide), { x: 400, y: 225 });
  // A 4x10 collage is much taller than the scroller: zooming exposes vertical
  // travel while the fitted width stays the pan origin.
  assert.deepEqual(previewPanLimit(2, stage, { width: 400, height: 900 }), { x: 400, y: 1575 });
  assert.deepEqual(previewPanLimit(1.25, stage, { width: 400, height: 900 }), { x: 100, y: 900 });
  assert.deepEqual(previewPanLimit(4, stage, { width: 0, height: 0 }), { x: 0, y: 0 });
});

void test('pan limits accept two-column and wide sheets without column assumptions', () => {
  // 2 columns x 20 rows: the sheet is taller than the stage but still fits width.
  assert.deepEqual(previewPanLimit(2, stage, { width: 800, height: 5000 }), { x: 400, y: 4775 });
  // A short, very wide sheet has no default vertical scroll; zooming adds travel.
  assert.deepEqual(previewPanLimit(2, stage, { width: 3000, height: 1200 }), { x: 400, y: 95 });
});

void test('pan clamps to the current content without drifting when already inside', () => {
  assert.deepEqual(clampPreviewPan({ x: 120, y: -80 }, 2, stage, wide), { x: 120, y: -80 });
  assert.deepEqual(clampPreviewPan({ x: 900, y: -900 }, 2, stage, wide), { x: 400, y: -225 });
  assert.deepEqual(clampPreviewPan({ x: 900, y: -900 }, 1, stage, wide), { x: 0, y: 0 });
  const inside = { x: 0, y: 0 };
  assert.equal(clampPreviewPan(inside, 2, stage, wide), inside, 'an already valid pan keeps identity so effects do not loop');
});
