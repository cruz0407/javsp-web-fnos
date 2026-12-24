const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_FILM_FIRST_OPEN_SCREENSHOTS && path.resolve(root, process.env.NEXT_FILM_FIRST_OPEN_SCREENSHOTS);
const measurements = process.env.NEXT_FILM_FIRST_OPEN_MEASUREMENTS;
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port)],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 200; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) {
    child.kill();
    throw error;
  }
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
  await page.locator('.masonry .poster-card img').first().waitFor();
}

const detailPath = id => new URL(`/api/tasks/${id}`, 'http://127.0.0.1').pathname;

/** Hold the detail response open until the test releases it, so "first paint" cannot borrow the full payload. */
const detailPattern = id => new RegExp(`${detailPath(id).replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}$`);

async function holdDetail(page, id) {
  const pending = [];
  const pattern = detailPattern(id);
  await page.route(pattern, route => { pending.push(route); });
  return {
    pending,
    async release() {
      assert.equal(pending.length, 1, `${id}: exactly one detail request is waiting`);
      await pending[0].continue();
    },
    async close() {
      for (const route of pending.splice(0)) await route.continue().catch(() => {});
      await page.unroute(pattern);
    },
  };
}

function markClick(page) {
  return page.evaluate(() => {
    window.__filmFirstOpen = { click: 0 };
    document.addEventListener('click', event => {
      if (event.target.closest('.poster-card a')) window.__filmFirstOpen.click = performance.now();
    }, { capture: true, once: true });
  });
}

async function painted(page) {
  return page.evaluate(() => new Promise(resolve => {
    requestAnimationFrame(() => requestAnimationFrame(() => resolve(performance.now())));
  }));
}

async function openFromLibrary(page, url, { query, title, filmId }) {
  await page.goto(`${url}/next#/library?q=${encodeURIComponent(query)}`);
  await page.locator('.masonry .poster-card').first().waitFor();
  await markClick(page);
  const wall = Date.now();
  const link = filmId
    ? page.locator(`.poster-card[data-film-id="${filmId}"] a`)
    : page.getByRole('link', { name: new RegExp(title) }).first();
  await link.click();
  await page.waitForFunction(value => document.querySelector('[data-testid=film-title]')?.textContent === value, title);
  const click = await page.evaluate(() => window.__filmFirstOpen.click);
  const paint = await painted(page);
  return { wall, click: Math.round(click), paint: Math.round(paint), firstPaint: Math.round(paint - click), firstPaintWall: Date.now() - wall };
}

async function waitArtwork(page) {
  await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]')].every(image => {
    const bounds = image.getBoundingClientRect();
    const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight;
    return !visible || (image.complete && image.naturalWidth > 0);
  }));
}

async function shot(page, size, name, viewport) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size} ${name} overflows`);
  if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
}

async function waitUntil(check, message, timeout = 5000) {
  const deadline = Date.now() + timeout;
  while (!check()) {
    if (Date.now() > deadline) throw Error(message);
    await new Promise(resolve => setTimeout(resolve, 10));
  }
}

async function verifyFirstPaint(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  try {
    await login(page, live.url);
    const held = await holdDetail(page, 'preview-002');
    const requestPromise = page.waitForRequest(item => new URL(item.url()).pathname === detailPath('preview-002'));
    const timing = await openFromLibrary(page, live.url, { query: 'DEMO-002', title: '海岸放映室' });
    // The summary must paint while the detail request stays unanswered.
    assert.equal(await page.locator('[data-testid=film-title]').textContent(), '海岸放映室');
    assert.equal(await page.locator('.film-detail-skeleton').count(), 0, `${size}: a library click never falls back to the skeleton`);
    assert.match(await page.locator('.film-artwork img').getAttribute('src'), /\/backdrop\?/, `${size}: summary fanart hero paints`);
    await waitArtwork(page);
    assert.ok(timing.firstPaint < 1000, `${size}: first paint ${timing.firstPaint} ms is before the held detail response`);
    const request = await requestPromise;
    const requestWall = Date.now() - timing.wall;
    await waitUntil(() => held.pending.length === 1, `${size}: detail request stayed pending`);
    await shot(page, size, 'first-paint', viewport);
    const heldAt = Date.now() - timing.wall;
    assert.ok(timing.firstPaintWall <= heldAt, `${size}: content paints while the detail response is withheld`);

    const response = page.waitForResponse(item => new URL(item.url()).pathname === detailPath('preview-002'));
    await held.release();
    const detailResponse = await response;
    const detailWall = Date.now() - timing.wall;
    await page.waitForFunction(() => !document.querySelector('.film-detail-heading p[role="status"]'));
    await waitArtwork(page);
    assert.equal(detailResponse.status(), 200, `${size}: detail response succeeds`);
    const serverTiming = detailResponse.request().timing();
    assert.ok(serverTiming.responseEnd >= serverTiming.requestStart, `${size}: detail request timing is recorded`);
    await shot(page, size, 'complete', viewport);

    // Reopening the same film keeps the instant first paint.
    await page.getByRole('link', { name: '返回影片库' }).click();
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
    const again = await openFromLibrary(page, live.url, { query: 'DEMO-002', title: '海岸放映室' });
    assert.ok(again.firstPaint < 1000, `${size}: repeated open paints in ${again.firstPaint} ms`);
    assert.equal(await page.locator('[data-testid=film-title]').textContent(), '海岸放映室');

    records.push({ size, firstOpen: timing, detailRequestWall: requestWall, heldAt, detailWall,
      serverDetailMs: Math.round(serverTiming.responseEnd - serverTiming.requestStart), repeated: again,
      detailUrl: new URL(request.url()).pathname });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyNoPreviousFilm(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(12000);
  try {
    await login(page, live.url);
    const held = await holdDetail(page, 'preview-001');
    await openFromLibrary(page, live.url, { query: 'DEMO-001', title: '午夜信号', filmId: 'preview-001' });
    await waitUntil(() => held.pending.length === 1, `${size}: another film's detail request stayed pending`);
    assert.equal(await page.locator('[data-testid=film-title]').textContent(), '午夜信号');
    assert.equal(await page.getByRole('heading', { name: '海岸放映室', exact: true }).count(), 0, `${size}: no previous film data leaks in`);
    await held.close();
  } finally {
    await page.close();
  }
}

async function verifyDirectLinkSkeleton(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(12000);
  try {
    await login(page, live.url);
    const held = await holdDetail(page, 'preview-001');
    const response = page.waitForResponse(item => new URL(item.url()).pathname === detailPath('preview-001'));
    await page.goto(`${live.url}/next#/film/preview-001`);
    await page.locator('.film-detail-skeleton').waitFor();
    assert.equal(await page.getByText('正在加载影片详情…').isVisible(), true, `${size}: direct link shows the skeleton while waiting`);
    assert.equal(held.pending.length, 1, `${size}: direct link waits for its own detail request`);
    await shot(page, size, 'skeleton', viewport);
    await held.release();
    await response;
    await page.waitForFunction(() => document.querySelector('[data-testid=film-title]')?.textContent === '午夜信号');
    assert.equal(await page.locator('.film-detail-skeleton').count(), 0);
  } finally {
    await page.close();
  }
}

async function verifyFailure(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(12000);
  try {
    await login(page, live.url);
    const fail = route => route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ detail: '详情暂不可用' }) });
    await page.route(detailPattern('preview-002'), fail);
    await openFromLibrary(page, live.url, { query: 'DEMO-002', title: '海岸放映室' });
    const alert = page.locator('.film-detail-alert');
    await alert.waitFor();
    assert.match(await alert.textContent(), /完整资料加载失败：详情暂不可用/);
    assert.equal(await page.locator('[data-testid=film-title]').textContent(), '海岸放映室', `${size}: summary stays readable on detail failure`);
    await shot(page, size, 'detail-error', viewport);
    await page.unroute(detailPattern('preview-002'), fail);
    await alert.getByRole('button', { name: '重试', exact: true }).click();
    await alert.waitFor({ state: 'detached' });
    await page.waitForFunction(() => !document.querySelector('.film-detail-heading p[role="status"]'));
    assert.equal(await page.locator('[data-testid=film-title]').textContent(), '海岸放映室');

    const direct = await browser.newPage({ viewport });
    try {
      await login(direct, live.url);
      await direct.route(detailPattern('preview-001'), fail);
      await direct.goto(`${live.url}/next#/film/preview-001`);
      await direct.getByRole('heading', { name: '影片详情加载失败', exact: true }).waitFor();
      await direct.unroute(detailPattern('preview-001'), fail);
      await direct.getByRole('button', { name: '重试', exact: true }).click();
      await direct.waitForFunction(() => document.querySelector('[data-testid=film-title]')?.textContent === '午夜信号');
    } finally { await direct.close(); }
  } finally {
    await page.close();
  }
}

async function verifyPrivacyFirstPaint(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(12000);
  try {
    await login(page, live.url);
    const toggle = page.locator(size === 'mobile' ? '.mobile-header .privacy-toggle input' : '.sidebar .privacy-toggle input');
    await toggle.check();
    assert.equal(await page.evaluate(() => document.documentElement.dataset.privacyMode), '1');
    const held = await holdDetail(page, 'preview-002');
    const timing = await openFromLibrary(page, live.url, { query: 'DEMO-002', title: '海岸放映室' });
    await waitUntil(() => held.pending.length === 1, `${size}: privacy first paint kept the detail response pending`);
    assert.match(await page.locator('.film-artwork img').evaluate(image => getComputedStyle(image).filter), /blur\(18px\)/,
      `${size}: summary fanart hero stays masked at first paint`);
    assert.match(await page.locator('.film-detail-backdrop-image').evaluate(image => getComputedStyle(image).filter), /blur\(40px\) brightness\(0\.3\)/,
      `${size}: summary backdrop stays masked at first paint`);
    await waitArtwork(page);
    await shot(page, size, 'privacy-first-paint', viewport);
    records.push({ size, privacyFirstPaint: timing.firstPaint });
    await held.close();
  } finally {
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_FILM_FIRST_OPEN_PORT || 18941);
  const live = await start(port);
  const browser = await chromium.launch({ headless: true });
  const records = [];
  const privacy = [];
  try {
    for (const size of ['desktop', 'mobile']) {
      const viewport = sizing[size];
      await verifyFirstPaint(browser, live, size, viewport, records);
      await verifyNoPreviousFilm(browser, live, size, viewport);
      await verifyDirectLinkSkeleton(browser, live, size, viewport);
      await verifyFailure(browser, live, size, viewport);
      await verifyPrivacyFirstPaint(browser, live, size, viewport, privacy);
    }
    if (measurements) {
      const { writeFile } = require('node:fs/promises');
      await writeFile(measurements, JSON.stringify({ firstPaint: records, privacy }, null, 2) + '\n');
    }
    console.log(JSON.stringify({ firstPaint: records, privacy }, null, 2));
    console.log('影片详情首屏复用列表摘要：详情响应前出现、直接链接骨架、失败重试、切换影片不串数据、隐私首屏遮罩通过');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
