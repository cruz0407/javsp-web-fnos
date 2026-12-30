import assert from 'node:assert/strict';
import { test } from 'node:test';
import { groupTailPosition, nextGroupOffset, showGroupLoadMore, uniqueGroupEntries } from '../src/library-categories.ts';
import type { GroupList } from '../src/types.ts';

const group = (index: number) => ({ key: `g-${index}`, name: `女优${index}`, count: 1, covers: [] });

// Mirrors the backend slice (`start`/`end` over `total`) for one directory page.
const page = (offset: number, total: number, limit = 24): GroupList => {
  const start = Math.min(offset, total);
  return {
    groups: Array.from({ length: Math.max(0, Math.min(limit, total - start)) }, (_, index) => group(start + index)),
    offset: start, total,
  };
};

const chain = (total: number, limit = 24) => {
  const offsets: number[] = [];
  const pages: GroupList[] = [];
  let requested: number | undefined = 0;
  while (requested !== undefined) {
    offsets.push(requested);
    const next = page(requested, total, limit);
    pages.push(next);
    requested = nextGroupOffset(next, requested, pages);
    assert.ok(offsets.length < 100, 'pagination terminates');
  }
  return { offsets, pages };
};

void test('a full directory paginates through every page and stops on the partial last page', () => {
  const { offsets, pages } = chain(100);
  assert.deepEqual(offsets, [0, 24, 48, 72, 96]);
  assert.equal(uniqueGroupEntries(pages).length, 100);
  assert.equal(nextGroupOffset(pages.at(-1)!, 96, pages), undefined);
});

void test('an exact multiple ends without a trailing empty page', () => {
  assert.deepEqual(chain(48).offsets, [0, 24]);
  assert.deepEqual(chain(24).offsets, [0]);
  assert.deepEqual(chain(0).offsets, [0]);
  assert.equal(chain(48).pages.at(-1)!.groups.length, 24);
});

void test('a single short page has no next page and therefore no load-more button', () => {
  const first = page(0, 10);
  assert.equal(first.groups.length, 10);
  assert.equal(nextGroupOffset(first, 0, [first]), undefined);
  const last = page(24, 25);
  assert.equal(last.groups.length, 1);
  assert.equal(nextGroupOffset(last, 24, [page(0, 25), last]), undefined);
});

void test('a clamped backend offset is never continued as if it were the requested window', () => {
  // Data shrank between pages: the backend answered offset=24 for a request at 48.
  const shifted = page(24, 30);
  assert.equal(nextGroupOffset(shifted, 48, [page(0, 30), shifted]), undefined);
  // An empty page never advances the cursor even if total still looks larger.
  assert.equal(nextGroupOffset({ groups: [], offset: 0, total: 100 }, 0, []), undefined);
});

void test('total <= loaded ends the directory even when offset + length looks short', () => {
  const loaded = { groups: Array.from({ length: 30 }, (_, index) => group(index)), offset: 0, total: 30 };
  const window = { groups: [group(24), group(25), group(26), group(27)], offset: 24, total: 30 };
  assert.equal(window.offset + window.groups.length < window.total, true);
  assert.equal(nextGroupOffset(window, 24, [loaded, window]), undefined,
    'all 30 unique groups are already rendered, so no extra page or button is offered');
});

void test('duplicate keys across pages are rendered once in first-seen order', () => {
  const pages = [
    { groups: [group(0), group(1), group(2)] },
    { groups: [group(1), group(3), group(0), group(4)] },
  ];
  assert.deepEqual(uniqueGroupEntries(pages).map(entry => entry.key), ['g-0', 'g-1', 'g-2', 'g-3', 'g-4']);
  assert.deepEqual(uniqueGroupEntries([]), []);
});

void test('the tail is near while the directory does not reach the viewport bottom plus margin', () => {
  assert.equal(groupTailPosition(900, 900, 160), 'near', 'sentinel exactly at the viewport bottom prefetches');
  assert.equal(groupTailPosition(1060, 900, 160), 'near', 'sentinel at the prefetch boundary prefetches');
  assert.equal(groupTailPosition(1061, 900, 160), 'far', 'content beyond the margin marks the page filled');
  assert.equal(groupTailPosition(100, 900, 160), 'near', 'a short page keeps loading');
  assert.equal(groupTailPosition(-20, 900, 0), 'near', 'scrolled past the sentinel still prefetches');
});

void test('the manual load-more button is offered only once the tail is far and more pages exist', () => {
  const base = { tail: 'far' as const, hasNextPage: true, isError: false, hasEntries: true };
  assert.equal(showGroupLoadMore(base), true);
  assert.equal(showGroupLoadMore({ ...base, tail: 'near' }), false, 'unfilled viewport auto-loads instead');
  assert.equal(showGroupLoadMore({ ...base, tail: 'unknown' }), false, 'no button before the first measurement');
  assert.equal(showGroupLoadMore({ ...base, hasNextPage: false }), false, 'no button after the last page');
  assert.equal(showGroupLoadMore({ ...base, isError: true }), false, 'errors use the retry row');
  assert.equal(showGroupLoadMore({ ...base, hasEntries: false }), false, 'empty directories show their state');
});
