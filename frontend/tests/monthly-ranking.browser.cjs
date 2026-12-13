// Verifies the JavRanking DMM monthly picker against mock boards only.
// Run from frontend/: node tests/monthly-ranking.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/next-monthly-ranking');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const sourceId = 'javranking_dmm_monthly';
const weeklyId = 'javranking_dmm_weekly';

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

const covers = {
  '2026-11': ['ABC-123', '月度样本 十一月', '2026-11-30T12:00:00+00:00'],
  '2026-10': ['XYZ-456', '月度样本 十月', '2026-10-31T12:00:00+00:00'],
  '2026-02': ['ABC-789', '月度样本 二月', '2026-02-28T12:00:00+00:00'],
  '2025-12': ['XYZ-789', '月度样本 十二月', '2025-12-31T12:00:00+00:00'],
};

function board(source, period, [code, title, fetchedAt], origin) {
  return {
    source, period,
    source_url: source === sourceId ? `https://example.test/board/${period}` : 'https://example.test/board/weekly',
    fetched_at: source === sourceId ? fetchedAt : '2026-11-29T12:00:00+00:00',
    failed_at: null, ttl_seconds: 3600, stale: false, error: null,
    imported_at: null, import_origin: '', import_scope: '', imported_page: null,
    imported_count: null, total_items: 1, is_complete: true,
    items: [{
      code, title, cover: `${origin}/ranking-fixture/cover.svg?code=${code}`,
      source, source_url: source === sourceId ? `https://example.test/source/${period}` : 'https://example.test/source/weekly',
      released_at: '', rank: 1, owned: false, film_id: null,
    }],
  };
}

function coverSvg(code) {
  return `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="420" viewBox="0 0 640 420">
    <rect width="640" height="420" fill="#243746"/>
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
  const failed = [];
  const state = { delayFebruary: false, failRefresh: false, febStarted: Promise.withResolvers() };
  page.on('pageerror', error => errors.push(error.message));
  page.on('requestfailed', request => {
    if (request.url().includes('period=2026-02')) failed.push(request.url());
  });

  await page.route('**/api/discovery/sources', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ sources: [
      { id: sourceId, name: 'JavRanking · DMM 月度热销', periods: ['2026-02', '2025-12', '2026-11', '2026-10'], default_period: '2026-11' },
      { id: weeklyId, name: 'JavRanking · DMM 本周热销', periods: ['all'], default_period: 'all' },
    ] }),
  }));
  await page.route('**/ranking-fixture/cover.svg*', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml',
    body: coverSvg(new URL(route.request().url()).searchParams.get('code') || 'ABC-000'),
  }));
  await page.route('**/api/discovery/rankings/first-page?*', async route => {
    const period = new URL(route.request().url()).searchParams.get('period');
    if (state.delayFebruary && period === '2026-02') {
      state.febStarted.resolve();
      await new Promise(resolve => setTimeout(resolve, 2500));
    }
    try {
      await route.fulfill({ status: 200, contentType: 'application/json',
        body: JSON.stringify({ snapshot: null, complete: null }) });
    } catch { /* the month switch aborted this request */ }
  });
  await page.route('**/api/discovery/rankings?*', async route => {
    const url = new URL(route.request().url());
    if (url.pathname !== '/api/discovery/rankings') return route.continue();
    const source = url.searchParams.get('source');
    const period = url.searchParams.get('period');
    const refresh = url.searchParams.get('refresh') === 'true';
    requests.push({ source, period, refresh });
    if (source === sourceId && period === '2025-12') {
      return route.fulfill({ status: 502, contentType: 'application/json',
        body: JSON.stringify({ detail: '月度样本暂不可用' }) });
    }
    if (state.failRefresh && refresh) {
      return route.fulfill({ status: 502, contentType: 'application/json',
        body: JSON.stringify({ detail: '月度样本刷新失败' }) });
    }
    if (source === weeklyId) {
      return route.fulfill({ status: 200, contentType: 'application/json',
        body: JSON.stringify(board(weeklyId, 'all', ['ABC-000', '周榜样本', ''], server.url)) });
    }
    const spec = covers[period];
    if (!spec) return route.fulfill({ status: 404, contentType: 'application/json', body: '{}' });
    return route.fulfill({ status: 200, contentType: 'application/json',
      body: JSON.stringify(board(source, period, spec, server.url)) });
  });
  await page.route('**/api/subscriptions', route => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ refreshing: false, items: [] }),
  }));

  const heading = title => page.getByRole('heading', { name: title, exact: true }).first();
  const monthSelect = () => page.getByRole('combobox', { name: '月份' });
  const sourceSelect = () => page.getByRole('combobox', { name: '来源' });
  const code = text => page.getByText(text, { exact: true });
  const hashParams = () => new URLSearchParams(new URL(page.url()).hash.split('?')[1] || '');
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
    await page.goto(`${server.url}/next#/discover?source=${sourceId}`);
    await heading('发现').waitFor();

    assert.equal(await monthSelect().inputValue(), '2026-11', 'the newest published month is the default');
    assert.deepEqual(await monthSelect().locator('option').allTextContents(), ['2026年11月', '2026年10月', '2026年2月', '2025年12月']);
    await code('ABC-123').waitFor();
    assert.match(await page.locator('.rank-info').first().innerText(), /2026[\/-]11/);
    assert.match(await page.getByRole('link', { name: /来源页面/ }).getAttribute('href'), /board\/2026-11$/);
    await shot('default');

    await sourceSelect().selectOption(weeklyId);
    await code('ABC-000').waitFor();
    assert.equal(hashParams().get('period'), 'all');
    await sourceSelect().selectOption(sourceId);
    await code('ABC-123').waitFor();
    assert.equal(await monthSelect().inputValue(), '2026-11', 'returning to the monthly source picks the newest month');
    assert.equal(hashParams().get('period'), '2026-11');

    // A fast switch aborts the previous month's first-page/board request.
    state.delayFebruary = true;
    state.febStarted = Promise.withResolvers();
    await monthSelect().selectOption('2026-02');
    await state.febStarted.promise;
    const aborted = page.waitForEvent('requestfailed', request => request.url().includes('period=2026-02'));
    await monthSelect().selectOption('2026-11');
    await aborted;
    assert.ok(failed.some(url => url.includes('period=2026-02')), 'the old month was aborted');
    await code('ABC-123').waitFor();
    assert.equal(await code('XYZ-456').count(), 0, 'the aborted month never paints');
    state.delayFebruary = false;

    // Chrome back restores the month that was open before the switch.
    await page.goBack();
    await code('ABC-789').waitFor();
    assert.equal(hashParams().get('period'), '2026-02');
    assert.equal(await monthSelect().inputValue(), '2026-02');

    // Native select keyboard navigation changes the month and its board.
    await monthSelect().focus();
    await page.keyboard.press('ArrowUp');
    await code('XYZ-456').waitFor();
    assert.equal(hashParams().get('period'), '2026-10');
    await page.keyboard.press('ArrowUp');
    await code('ABC-123').waitFor();
    assert.equal(hashParams().get('period'), '2026-11');

    await monthSelect().selectOption('2026-10');
    await code('XYZ-456').waitFor();
    assert.equal(hashParams().get('period'), '2026-10');
    assert.match(await page.locator('.rank-info').first().innerText(), /2026[\/-]10/);
    assert.match(await page.getByRole('link', { name: /来源页面/ }).getAttribute('href'), /board\/2026-10$/);
    assert.match(await page.locator('.ranking-grid .poster-card a').first().getAttribute('href'), /source\/2026-10$/);
    await shot('october');

    // A failed month shows that month's error, never the previous month's rows.
    await monthSelect().selectOption('2025-12');
    await heading('榜单加载失败').waitFor();
    assert.match(await page.getByRole('alert').or(page.locator('.error-text')).first().innerText(), /月度样本暂不可用/);
    assert.equal(await code('XYZ-456').count(), 0, 'the failed month does not borrow October rows');
    await shot('failure');
    await monthSelect().selectOption('2026-10');
    await code('XYZ-456').waitFor();
    assert.equal(await code('XYZ-789').count(), 0);

    // The subscriptions tab keeps the selected month, and ranking refresh uses it.
    await page.getByRole('button', { name: '订阅', exact: true }).click();
    await heading('订阅管理').waitFor();
    await page.getByRole('button', { name: '排行榜', exact: true }).click();
    await code('XYZ-456').waitFor();
    assert.equal(await monthSelect().inputValue(), '2026-10');
    assert.equal(hashParams().get('period'), '2026-10');
    const refreshed = page.waitForResponse(response => response.url().includes('/api/discovery/rankings?')
      && response.url().includes('period=2026-10') && response.url().includes('refresh=true'));
    await page.getByRole('button', { name: /更新榜单|更新中/ }).click();
    assert.equal((await refreshed).status(), 200);
    assert.ok(requests.some(request => request.period === '2026-10' && request.refresh));

    // A failed refresh keeps this month's rows and shows the error.
    state.failRefresh = true;
    await page.getByRole('button', { name: /更新榜单|更新中/ }).click();
    await page.getByText('月度样本刷新失败', { exact: false }).waitFor();
    await code('XYZ-456').waitFor();
    state.failRefresh = false;

    // Privacy mode blurs the monthly covers without changing the selected month.
    const image = page.locator('.ranking-grid img[data-artwork]').first();
    await image.waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.dataset.privacyMode), '0');
    await page.getByRole('switch', { name: '隐私模式' }).first().click();
    await page.waitForFunction(() => document.documentElement.dataset.privacyMode === '1');
    assert.match(await image.evaluate(element => getComputedStyle(element).filter), /blur\((18px|1[0-9]px)\)/);
    assert.equal(await monthSelect().inputValue(), '2026-10');
    await shot('privacy');

    assert.deepEqual(errors, []);
    return { viewport, monthOptions: ['2026年11月', '2026年10月', '2026年2月', '2025年12月'], requests, abortedRequests: failed };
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
      console.log(`${name}: monthly picker, cancellation, same-month fallback, tabs, keyboard and privacy passed`);
    }
    await writeFile(path.join(shots, 'measurements.json'), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });
