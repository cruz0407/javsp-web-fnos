// Verifies the persisted ranking snapshot switch against mock JavLibrary boards.
// The switch only exists while a first-page snapshot is newer than a whole
// complete board; without an explicit choice the complete board is the default.
// Run from frontend/: node tests/ranking-snapshot-toggle.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/next-snapshot-toggle');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const STORAGE_KEY = 'javsp-web.ranking-snapshot';
const boards = { top: 'javlibrary_top', wanted: 'javlibrary_wanted' };

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      server.close(() => resolve(port));
    });
  });
}

async function start(port) {
  const configured = process.env.PYTHON?.trim();
  const handle = spawn(configured || 'python', ['scripts/next_preview.py', '--port', String(port)], {
    cwd: root, stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stdout = '';
  let spawnError;
  handle.once('error', error => { spawnError = error; });
  handle.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  handle.stderr.on('data', data => process.stderr.write(data));
  for (let attempt = 0; attempt < 200; attempt++) {
    if (spawnError) throw spawnError;
    if (stdout.includes('Fixture root:') && (await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
      return { url: `http://127.0.0.1:${port}`, stop: () => handle.kill() };
    }
    if (handle.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  handle.kill();
  throw Error(`Preview did not start: ${stdout}`);
}

const labels = { top: { monthly: 'TOP-M', all: 'TOP-A' }, wanted: { monthly: 'WANT-M', all: 'WANT-A' } };

function board(key, period, scope, origin, importOrigin = 'browser') {
  const tag = labels[key][period];
  const snapshot = scope === 'first_page';
  // A verified first page is always the newest data: only then is the switch useful.
  const imported = snapshot ? '2026-12-03T08:00:00+00:00' : '2026-12-02T08:00:00+00:00';
  return {
    source: boards[key], period,
    source_url: `https://example.test/${key}/${period}`,
    fetched_at: imported,
    failed_at: null, ttl_seconds: 3600, stale: false, error: null, error_code: '',
    imported_at: imported, import_origin: importOrigin, import_scope: scope,
    imported_page: snapshot ? 1 : null, imported_count: 1, total_items: 1, is_complete: !snapshot,
    items: [{
      code: `${snapshot ? 'SNAP' : 'FULL'}-${tag}`,
      title: `${snapshot ? '首页快照' : '完整榜单'}样本 ${tag}`,
      cover: `${origin}/ranking-fixture/cover.svg?code=${tag}-${scope}`,
      source: boards[key], source_url: `https://example.test/${key}/${period}`,
      released_at: '', rank: 1, owned: false, film_id: null,
    }],
  };
}

function coverSvg(code) {
  return `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="420" viewBox="0 0 640 420">
    <rect width="640" height="420" fill="#2b3f4f"/>
    <circle cx="470" cy="130" r="62" fill="#8fb7c9"/>
    <path d="M0 310 L180 210 L340 300 L640 170 V420 H0Z" fill="#101923"/>
    <text x="600" y="70" text-anchor="end" fill="#fff" font-family="sans-serif" font-size="34" font-weight="700">${code}</text>
  </svg>`;
}

async function verify(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(12000);
  const errors = [];
  const requests = [];
  const firstPageRequests = [];
  const state = { delayKey: null, delayed: Promise.withResolvers(), verified: new Set() };
  page.on('pageerror', error => errors.push(error.message));

  await page.route('**/api/discovery/sources', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ sources: [
      { id: boards.top, name: 'JavLibrary · 高评价', periods: ['monthly', 'all'], default_period: 'monthly' },
      { id: boards.wanted, name: 'JavLibrary · 最想要', periods: ['monthly', 'all'], default_period: 'monthly' },
    ] }),
  }));
  await page.route('**/ranking-fixture/cover.svg*', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml',
    body: coverSvg(new URL(route.request().url()).searchParams.get('code') || 'TOP-M'),
  }));
  await page.route('**/api/discovery/rankings/first-page?*', async route => {
    const params = new URL(route.request().url()).searchParams;
    const source = params.get('source');
    const period = params.get('period');
    const key = Object.keys(boards).find(item => boards[item] === source);
    firstPageRequests.push(`${source}:${period}`);
    if (state.delayKey === `${source}:${period}`) {
      state.delayKey = null;
      state.delayed.resolve();
      await new Promise(resolve => setTimeout(resolve, 1500));
    }
    try {
      const verified = state.verified.has(`${source}:${period}`) ? 'verification' : 'browser';
      await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
        snapshot: board(key, period, 'first_page', server.url, verified),
        complete: board(key, period, 'full', server.url),
      }) });
    } catch { /* a remount may abort this probe */ }
  });
  await page.route('**/api/discovery/rankings?*', route => {
    const url = new URL(route.request().url());
    if (url.pathname !== '/api/discovery/rankings') return route.continue();
    const source = url.searchParams.get('source');
    const period = url.searchParams.get('period');
    const key = Object.keys(boards).find(item => boards[item] === source);
    requests.push({ source, period, refresh: url.searchParams.get('refresh') === 'true' });
    return route.fulfill({ status: 200, contentType: 'application/json',
      body: JSON.stringify(board(key, period, 'full', server.url)) });
  });
  await page.route('**/api/subscriptions', route => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ refreshing: false, items: [] }),
  }));

  const heading = title => page.getByRole('heading', { name: title, exact: true }).first();
  const code = text => page.getByText(text, { exact: true });
  const snapshotButton = () => page.getByRole('button', { name: /首页快照/ });
  const completeButton = () => page.getByRole('button', { name: /^完整榜单 ·/ });
  const sourceSelect = () => page.getByRole('combobox', { name: '来源' });
  const stored = () => page.evaluate(key => JSON.parse(localStorage.getItem(key) || '{}'), STORAGE_KEY);
  const hashParams = () => new URLSearchParams(new URL(page.url()).hash.split('?')[1] || '');
  const urls = () => requests.map(item => `${item.period}${item.refresh ? '!refresh' : ''}`);
  async function shot(title) {
    await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]:not([hidden])')].every(image => {
      const bounds = image.getBoundingClientRect();
      const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight && bounds.right > 0 && bounds.left < innerWidth;
      return !visible || (image.complete && image.naturalWidth > 0);
    }));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${title} overflows ${name}`);
    await page.screenshot({ path: path.join(shots, `${name}-${title}.png`), animations: 'disabled' });
  }

  try {
    await page.goto(`${server.url}/next`);
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await heading('影片库').waitFor();
    await page.goto(`${server.url}/next#/discover?source=${boards.top}&period=monthly`);
    await heading('发现').waitFor();

    // Default: the whole complete board paints; the newer snapshot only offers a switch.
    await code('FULL-TOP-M').waitFor();
    assert.equal(await code('SNAP-TOP-M').count(), 0, 'the snapshot never becomes the default view');
    assert.equal(await completeButton().getAttribute('aria-pressed'), 'true');
    assert.equal(await snapshotButton().getAttribute('aria-pressed'), 'false');
    assert.equal(await snapshotButton().innerText(), '首页快照 · 1 条');
    assert.match(await completeButton().innerText(), /^完整榜单 · 1 条/, 'a fresh whole board is not 「上次」');
    assert.deepEqual(urls(), ['monthly'], 'one immediate non-refresh live request');
    assert.deepEqual(await stored(), {});
    await shot('complete-default');

    // Choosing the snapshot is an explicit choice and paints the old first page.
    await snapshotButton().click();
    await code('SNAP-TOP-M').waitFor();
    assert.equal(await code('FULL-TOP-M').count(), 0, 'the board never mixes the two captures');
    assert.equal(await snapshotButton().getAttribute('aria-pressed'), 'true');
    assert.deepEqual(urls(), ['monthly'], 'the snapshot needs no extra live request');
    assert.deepEqual(await stored(), { 'javlibrary_top:monthly': true });
    await page.getByText(/当前显示首页快照；完整榜单独立保存/).waitFor();
    await shot('snapshot-chosen');

    // Switching back to the complete board keeps the stored choice.
    await completeButton().click();
    await code('FULL-TOP-M').waitFor();
    assert.equal(await code('SNAP-TOP-M').count(), 0, 'the snapshot no longer paints');
    assert.equal(await completeButton().getAttribute('aria-pressed'), 'true');
    assert.deepEqual(await stored(), { 'javlibrary_top:monthly': false });
    await shot('complete-chosen');

    // The other period keeps its own default until it is switched too.
    await page.getByRole('button', { name: '总榜', exact: true }).click();
    await code('FULL-TOP-A').waitFor();
    assert.equal(await snapshotButton().getAttribute('aria-pressed'), 'false');
    assert.deepEqual(await stored(), { 'javlibrary_top:monthly': false });
    await snapshotButton().click();
    await code('SNAP-TOP-A').waitFor();
    assert.deepEqual(await stored(), { 'javlibrary_top:monthly': false, 'javlibrary_top:all': true });

    // Returning to monthly honours the stored choice and keeps the fetched board.
    await page.getByRole('button', { name: '月榜', exact: true }).click();
    await code('FULL-TOP-M').waitFor();
    assert.equal(await completeButton().getAttribute('aria-pressed'), 'true');
    assert.equal(await code('SNAP-TOP-M').count(), 0);

    // The other JavLibrary board has its own switch, defaulting to its complete board.
    await sourceSelect().selectOption(boards.wanted);
    await code('FULL-WANT-M').waitFor();
    assert.equal(await completeButton().getAttribute('aria-pressed'), 'true');
    assert.equal(await stored()[`${boards.wanted}:monthly`], undefined);
    await shot('second-board');

    // A late first-page probe after a reload cannot take the complete view back.
    await sourceSelect().selectOption(boards.top);
    await code('FULL-TOP-M').waitFor();
    assert.equal(hashParams().get('period'), 'monthly');
    state.delayKey = `${boards.top}:monthly`;
    state.delayed = Promise.withResolvers();
    const lateProbe = page.waitForResponse(response => response.url().includes('/first-page?')
      && response.url().includes('period=monthly') && response.url().includes('source=javlibrary_top'));
    await page.reload();
    await code('FULL-TOP-M').waitFor();
    await state.delayed.promise;
    await lateProbe;
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert.equal(await code('SNAP-TOP-M').count(), 0, 'the late probe never steals the view back');
    assert.equal(await completeButton().getAttribute('aria-pressed'), 'true');
    assert.deepEqual(await stored(), { 'javlibrary_top:monthly': false, 'javlibrary_top:all': true });
    await shot('reload-complete');

    // The verified snapshot is still reachable on its own board, and only there.
    state.verified.add(`${boards.top}:monthly`);
    await page.reload();
    await code('FULL-TOP-M').waitFor();
    assert.equal(await page.getByText(/人工验证恢复 · 首页快照/).count(), 0,
      'the default complete view never advertises a snapshot chip');
    await snapshotButton().click();
    await code('SNAP-TOP-M').waitFor();
    await page.getByText(/人工验证恢复 · 首页快照/).waitFor();
    await sourceSelect().selectOption(boards.wanted);
    await code('FULL-WANT-M').waitFor();
    assert.equal(await page.getByText(/人工验证恢复 · 首页快照/).count(), 0,
      'the verified snapshot never appears on another JavLibrary board');
    await page.getByRole('button', { name: '总榜', exact: true }).click();
    await code('FULL-WANT-A').waitFor();
    assert.equal(await page.getByText(/人工验证恢复 · 首页快照/).count(), 0,
      'the verified snapshot never appears on another period');

    assert.deepEqual(errors, []);
    return { viewport, stored: await stored(), requests, firstPageRequests };
  } finally {
    await page.close();
  }
}

(async () => {
  const server = await start(await freePort());
  const browser = await chromium.launch();
  try {
    await mkdir(shots, { recursive: true });
    const report = [];
    for (const [name, viewport] of Object.entries(viewports)) {
      report.push(await verify(browser, server, name, viewport));
      console.log(`${name}: complete board default, explicit snapshot switch, per-board persistence, reload and late probe passed`);
    }
    await writeFile(path.join(shots, 'measurements.json'), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });