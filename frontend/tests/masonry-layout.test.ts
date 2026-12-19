import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  MASONRY_COLUMN_DEADBAND, masonryColumns, masonryGap, masonryLayout, resolveMasonryLayout,
} from '../src/masonry-layout.ts';

// Content width = viewport minus the fixed sidebar and #main-content gutters
// (style.css: sidebar 216px, gutter 24px; sidebar hidden below 700px).
const contentWidth = (viewport: number) => viewport <= 700 ? viewport - 24 : viewport <= 960 ? viewport - 172 - 34 : viewport - 216 - 48;
const cardWidth = (width: number) => {
  const { columns, gap } = masonryLayout(width);
  return (width - (columns - 1) * gap) / columns;
};

void test('masonry columns hit the target buckets for phones, 1080p, 2K and 4K', () => {
  assert.equal(masonryColumns(contentWidth(390)), 2);
  assert.equal(masonryColumns(contentWidth(1280)), 5);
  assert.equal(masonryColumns(contentWidth(1920)), 6);
  assert.equal(masonryColumns(contentWidth(2560)), 9);
  assert.equal(masonryColumns(contentWidth(3840)), 13);
});

void test('cards stay in the 180-260px target range at the reference viewports', () => {
  for (const viewport of [390, 1280, 1440, 1920, 2560, 3840]) {
    const width = contentWidth(viewport);
    const card = cardWidth(width);
    assert.ok(card >= 179 && card <= 260, `${viewport}: card ${card.toFixed(1)}px outside 179-260`);
  }
});

void test('gap grows slightly with the content area and columns are monotonic', () => {
  assert.equal(masonryGap(contentWidth(390)), 8);
  assert.equal(masonryGap(contentWidth(1280)), 12);
  assert.equal(masonryGap(contentWidth(1920)), 20);
  assert.equal(masonryGap(contentWidth(3840)), 20);
  let previous = 2;
  for (let width = 300; width <= 5000; width += 7) {
    const columns = masonryColumns(width);
    assert.ok(columns >= previous, `columns dropped at ${width}: ${previous} -> ${columns}`);
    assert.ok(columns >= 2 && columns <= 32, `columns out of bounds at ${width}: ${columns}`);
    const card = cardWidth(width);
    assert.ok(card <= 260.01, `card ${card.toFixed(1)}px exceeds the 260px ceiling at ${width}`);
    previous = columns;
  }
});

void test('narrow phones get 2-3 columns and desktop cards never collapse below 160px', () => {
  for (const viewport of [320, 360, 390, 430, 480, 599]) {
    const width = contentWidth(viewport);
    const columns = masonryColumns(width);
    assert.ok(columns >= 2 && columns <= 3, `phone ${viewport}: ${columns} columns`);
  }
  for (let width = 700; width <= 5000; width += 1) {
    const card = cardWidth(width);
    assert.ok(card >= 159, `card ${card.toFixed(1)}px too narrow at ${width}`);
  }
});

void test('small width changes (scrollbar toggle) do not flip columns until the deadband is crossed', () => {
  // 972 -> 4 columns, 973 -> 5 columns (gap 12); a 15px scrollbar change must keep 4.
  assert.equal(masonryColumns(972), 4);
  assert.equal(masonryColumns(973), 5);
  const first = resolveMasonryLayout(undefined, 972);
  assert.deepEqual(first, { columns: 4, gap: 12, width: 972 });
  const jittered = resolveMasonryLayout(first, 987);
  assert.equal(jittered.columns, 4);
  assert.equal(jittered.width, 972);
  const settled = resolveMasonryLayout(jittered, 997);
  assert.equal(settled.columns, 5);
  assert.equal(settled.width, 997);
  assert.ok(MASONRY_COLUMN_DEADBAND >= 20);
  // A resize that keeps the same columns updates the tracked width.
  const same = resolveMasonryLayout(settled, 1150);
  assert.deepEqual(same, { columns: masonryColumns(1150), gap: masonryGap(1150), width: 1150 });
});

void test('zero or missing grid width falls back to the minimum layout', () => {
  assert.deepEqual(masonryLayout(0), { columns: 2, gap: 12 });
  assert.deepEqual(masonryLayout(-1), { columns: 2, gap: 12 });
  assert.deepEqual(resolveMasonryLayout(undefined, 0), { columns: 2, gap: 12, width: 0 });
});