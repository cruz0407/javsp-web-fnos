import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ApiError } from '../src/api.ts';
import {
  canConfirmImageSearchCleanup,
  imageSearchEnabled,
  imageSearchNavigationVisible,
  imageSearchPageMode,
  navigationLinks,
} from '../src/image-search.ts';

void test('image search is enabled only by an explicit persisted true', () => {
  assert.equal(imageSearchEnabled(undefined), false);
  assert.equal(imageSearchEnabled(null), false);
  assert.equal(imageSearchEnabled({}), false);
  assert.equal(imageSearchEnabled({ enabled: false }), false);
  assert.equal(imageSearchEnabled({ enabled: 'true' as unknown as boolean }), false);
  assert.equal(imageSearchEnabled({ enabled: true }), true);
});

void test('navigation hides the image-search entry when disabled and keeps legacy 404 backends', () => {
  assert.equal(imageSearchNavigationVisible({ enabled: false }, undefined), false);
  assert.equal(imageSearchNavigationVisible({ enabled: true }, undefined), true);
  // While loading or on non-404 errors the safe default hides the entry.
  assert.equal(imageSearchNavigationVisible(undefined, undefined), false);
  assert.equal(imageSearchNavigationVisible(undefined, new ApiError(500, 'boom')), false);
  // A legacy backend without the settings endpoint keeps the original entry.
  assert.equal(imageSearchNavigationVisible(undefined, new ApiError(404, 'Not Found')), true);
});

void test('deep-linked page mode distinguishes loading, error, disabled and enabled', () => {
  assert.equal(imageSearchPageMode(undefined, undefined, true), 'loading');
  assert.equal(imageSearchPageMode({ enabled: false }, undefined, false), 'disabled');
  assert.equal(imageSearchPageMode({ enabled: true }, undefined, false), 'enabled');
  assert.equal(imageSearchPageMode(undefined, new ApiError(500, 'boom'), false), 'error');
  assert.equal(imageSearchPageMode(undefined, new ApiError(404, 'Not Found'), false), 'enabled');
});

void test('navigation filters role and image-search visibility for desktop and mobile', () => {
  const links = [
    { to: '/library', name: '影片库' },
    { to: '/image-search', name: '图搜' },
    { to: '/ai-scrape', name: 'AI 助手', admin: true },
    { to: '/settings', name: '系统设置', admin: true },
  ];
  assert.deepEqual(navigationLinks(links, 'admin', false).map(link => link.to), ['/library', '/ai-scrape', '/settings']);
  assert.deepEqual(navigationLinks(links, 'admin', true).map(link => link.to), ['/library', '/image-search', '/ai-scrape', '/settings']);
  assert.deepEqual(navigationLinks(links, 'operator', false).map(link => link.to), ['/library']);
  assert.deepEqual(navigationLinks(links, 'operator', true).map(link => link.to), ['/library', '/image-search']);
  assert.equal(links.length, 4, 'the source link table is not mutated');
});

void test('manual cleanup requires the disabled state and explicit second confirmation', () => {
  assert.equal(canConfirmImageSearchCleanup(true, true), false, 'enabled feature blocks cleanup');
  assert.equal(canConfirmImageSearchCleanup(false, false), false, 'confirmation checkbox is required');
  assert.equal(canConfirmImageSearchCleanup(false, true), true);
  assert.equal(canConfirmImageSearchCleanup(false, true, true), false, 'busy blocks double submit');
});