// Run from frontend: node tests/ui303.browser.mjs. No network or saved session.
import assert from 'node:assert/strict';
import { chromium } from 'playwright';
import { build } from 'vite';

const result = await build({ logLevel: 'error', build: { write: false } });
const assets = new Map(result.output.map(file => [ `/assets/next/${file.fileName}`, file ]));
const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  page.setDefaultTimeout(5000);
  const origin = 'http://127.0.0.1:3030';
  await page.route('**/*', route => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname === '/') return route.fulfill({ contentType: 'text/html', body:
      '<!doctype html><meta charset="utf-8"><link rel="stylesheet" href="/assets/next/app.css"><div id="app"></div><script type="module" src="/assets/next/app.js"></script>' });
    const file = assets.get(url.pathname);
    if (file?.type === 'chunk') return route.fulfill({ contentType: 'text/javascript', body: file.code });
    if (file) return route.fulfill({ contentType: 'text/css', body: file.source });
    if (url.pathname === '/api/auth/me') return route.fulfill({ json: { role: 'admin', username: 'demo' } });
    if (url.pathname === '/api/tasks/demo') return route.fulfill({ json: { id: 'demo', task_type: 'scrape', status: 'succeeded', progress: { metadata: { title: 'Demo' } } } });
    if (url.pathname === '/api/presets') return route.fulfill({ json: [] });
    if (url.pathname === '/api/copy-crawlers') return route.fulfill({ json: { sources: [], defaults: [] } });
    if (url.pathname === '/api/tasks/demo/children') return route.fulfill({ json: { items: [], total: 0 } });
    if (url.pathname === '/api/tasks') return route.fulfill({ json: { items: [], total: 0, metrics: {} } });
    if (url.pathname.startsWith('/api/memory-monitor')) return route.fulfill({ json: { lines: [] } });
    return route.fulfill({ status: 404, json: {} });
  });
  const rows = locator => locator.evaluateAll(nodes => new Set(nodes.map(node => node.offsetTop)).size);
  for (const width of [320, 390, 768, 1024, 1440]) {
    await page.setViewportSize({ width, height: 844 });
    await page.goto(`${origin}/#/library`);
    await page.locator('.library-categories').waitFor();
    assert.equal(await rows(page.locator('.library-categories a')), 1, `orphan category at ${width}`);
    assert.equal(await rows(page.locator('.library-view .filter-bar > :not(form)')), 1, `orphan refresh at ${width}`);
    await page.goto(`${origin}/#/settings?tab=memory-monitor`);
    await page.locator('.memory-monitor-actions').waitFor();
    assert.ok(await rows(page.locator('.memory-monitor-actions .button')) <= 2, `stacked actions at ${width}`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width);
  }
  await page.setViewportSize({ width: 768, height: 1024 });
  await page.goto(`${origin}/#/task/demo`);
  const graph = page.locator('.workflow-scroller').first();
  await graph.waitFor();
  assert.ok(await graph.evaluate(node => node.scrollWidth <= node.clientWidth), 'last workflow node is clipped');
  await page.goto(`${origin}/#/presets`);
  const emptyState = page.locator('.preset-layout .state');
  await emptyState.waitFor();
  assert.ok(await emptyState.evaluate(node => node.clientWidth > 0.9 * node.parentElement.clientWidth), 'empty list reserves a blank column');
} finally {
  await browser.close();
}
