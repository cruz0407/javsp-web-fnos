// Route E behaviour checks. Run explicitly against the isolated preview:
//   node frontend/tests/nasv2-e-behavior.browser.cjs --scenario stale-chunk
//   node frontend/tests/nasv2-e-behavior.browser.cjs --scenario prefetch
//   node frontend/tests/nasv2-e-behavior.browser.cjs --scenario filter-race
//   node frontend/tests/nasv2-e-behavior.browser.cjs --scenario visibility
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

const root = path.resolve(__dirname, '../..');
const argv = process.argv.slice(2);
const arg = (name, fallback) => {
  const index = argv.indexOf(`--${name}`);
  return index >= 0 ? argv[index + 1] : fallback;
};
const port = Number(arg('port', 8394));
const scenario = arg('scenario', 'stale-chunk');
const login = argv.includes('--login');

function start() {
  const args = ['scripts/next_preview.py', '--port', String(port), '--task-detail'];
  if (!login) args.push('--login-free');
  const handle = spawn(process.env.PYTHON?.trim() || 'python', args,
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  handle.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  handle.stderr.setEncoding('utf8').on('data', data => { stdout += data; });
  return new Promise((resolve, reject) => {
    const timer = setInterval(async () => {
      if (handle.exitCode !== null) { clearInterval(timer); reject(Error(stdout)); return; }
      if ((await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
        clearInterval(timer);
        resolve({ url: `http://127.0.0.1:${port}`, stop: () => handle.kill() });
      }
    }, 150);
    setTimeout(() => { clearInterval(timer); handle.kill(); reject(Error(`preview timeout\n${stdout}`)); }, 60_000);
  });
}

async function ready(page) {
  await page.goto(`http://127.0.0.1:${port}/next`, { waitUntil: 'domcontentloaded' });
  if (login && await page.getByLabel('用户名').count()) {
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录' }).click();
  }
  await page.waitForSelector('#main-content', { timeout: 15_000 });
}

async function staleChunk(page) {
  const errors = [];
  page.on('pageerror', error => errors.push(String(error)));
  await ready(page);
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
  let failed = 0;
  await page.route(/\/assets\/next\/assets\/Discover-[^/]+\.js$/, async route => {
    if (!failed++) return route.fulfill({ status: 404, body: 'gone' });
    return route.continue();
  });
  await page.evaluate(() => { window.location.hash = '#/discover'; });
  // Recovery is a reload of the same hash; the retried request succeeds.
  const heading = await page.getByRole('heading', { name: '发现', exact: true })
    .waitFor({ timeout: 15_000 }).then(() => true, () => false);
  return { heading, failedChunkRequests: failed, blank: await page.evaluate(() => !document.querySelector('#main-content')?.textContent?.trim()), errors };
}

async function prefetch(page) {
  let authDone = 0;
  let chunkStart = 0;
  const origin = `http://127.0.0.1:${port}`;
  await page.route('**/api/auth/me', async route => {
    await new Promise(resolve => setTimeout(resolve, 400));
    const response = await route.fetch();
    authDone = Date.now();
    await route.fulfill({ response });
  });
  page.on('request', request => {
    if (!chunkStart && /\/assets\/next\/assets\/Library-[^/]+\.js$/.test(new URL(request.url()).pathname)) chunkStart = Date.now();
  });
  const started = Date.now();
  await page.goto(`${origin}/next#/library`, { waitUntil: 'domcontentloaded' });
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor({ timeout: 15_000 });
  return { chunkStart, authDone, chunkBeforeAuth: Boolean(chunkStart && authDone && chunkStart < authDone), headingMs: Date.now() - started };
}

async function filterRace(page) {
  await ready(page);
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
  const first = [];
  let requests = 0;
  await page.route('**/api/tasks?*', async route => {
    requests += 1;
    first.push(new URL(route.request().url()).search);
    if (requests === 1) await new Promise(resolve => setTimeout(resolve, 600));
    await route.continue();
  });
  await page.getByLabel('搜索影片').fill('CJOD');
  await page.getByRole('button', { name: '搜索' }).click();
  await page.locator('select').first().selectOption('collection');
  await page.waitForTimeout(1200);
  const result = await page.evaluate(() => ({
    url: location.hash,
    meta: document.querySelector('.results-meta')?.textContent?.replace(/\s+/g, ' ').trim() || '',
    cards: document.querySelectorAll('.poster-card').length,
    empty: document.querySelector('.state-title, .state h2')?.textContent || '',
  }));
  return { requests, first, result };
}

async function hoverDedupe(page) {
  await ready(page);
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
  const requests = [];
  page.on('request', request => { if (/\/assets\/Discover-[^/]+\.js$/.test(new URL(request.url()).pathname)) requests.push(request.url()); });
  const link = page.getByRole('link', { name: '发现' }).first();
  await link.hover();
  await page.waitForTimeout(600);
  await link.click();
  await page.getByRole('heading', { name: '发现', exact: true }).waitFor({ timeout: 15_000 });
  await page.waitForTimeout(300);
  return { discoverChunkRequests: requests.length, heading: await page.locator('h1').textContent() };
}

async function legacyBookmarks(page) {
  await ready(page);
  const redirects = {};
  for (const [from, expected] of [['#/rankings', '#/discover?tab=rankings'], ['#/subscriptions', '#/discover?tab=subscriptions'],
    ['#/dashboard', '#/scrape?tab=tasks'], ['#/maintenance', '#/settings?tab=maintenance'], ['#/overview', '#/library']]) {
    await page.evaluate(hash => { window.location.hash = hash; }, from);
    await page.waitForTimeout(500);
    redirects[from] = { hash: await page.evaluate(() => location.hash), expected };
  }
  const classic = await page.goto(`http://127.0.0.1:${port}/classic#/library`, { waitUntil: 'domcontentloaded' });
  await page.waitForSelector('#main-content', { timeout: 15_000 });
  await page.waitForTimeout(400);
  const classicHash = await page.evaluate(() => location.hash);
  const toggle = page.getByRole('switch', { name: '隐私模式' }).first();
  const before = await page.evaluate(() => document.documentElement.dataset.privacyMode);
  await toggle.check();
  const on = await page.evaluate(() => document.documentElement.dataset.privacyMode);
  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.waitForSelector('#main-content', { timeout: 15_000 });
  const persisted = await page.evaluate(() => document.documentElement.dataset.privacyMode);
  await page.getByRole('switch', { name: '隐私模式' }).first().uncheck();
  const off = await page.evaluate(() => document.documentElement.dataset.privacyMode);
  return { redirects, classic: { status: classic.status(), hash: classicHash }, privacy: { before, on, persisted, off } };
}

async function taskRoute(page) {
  const errors = [];
  page.on('pageerror', error => errors.push(String(error)));
  await ready(page);
  await page.evaluate(() => { window.location.hash = '#/task/preview-001'; });
  await page.getByRole('heading', { name: '整理任务', exact: true }).waitFor({ timeout: 15_000 });
  await page.waitForTimeout(800);
  const detail = await page.evaluate(() => ({
    heading: document.querySelector('h1')?.textContent,
    inspector: Boolean(document.querySelector('.task-inspector, .task-detail')),
    records: Boolean(document.querySelector('.records')),
    state: [...document.querySelectorAll('.state h2')].map(node => node.textContent),
  }));
  await page.evaluate(() => { window.location.hash = '#/organize'; });
  await page.getByRole('heading', { name: '整理任务', exact: true }).waitFor({ timeout: 15_000 });
  await page.waitForTimeout(500);
  const form = await page.evaluate(() => Boolean(document.querySelector('#workbench-new, .organize-form, .scrape-new-panel')));
  return { detail, form, errors };
}

async function permissions(page) {
  await ready(page);
  const nav = await page.evaluate(() => [...document.querySelectorAll('.sidebar nav a')].map(link => link.textContent.trim()));
  const checks = {};
  await page.evaluate(() => { window.location.hash = '#/settings'; });
  await page.waitForTimeout(600);
  checks.settings = await page.locator('#main-content .state h2').first().textContent();
  await page.evaluate(() => { window.location.hash = '#/scrape?tab=automation'; });
  await page.waitForTimeout(600);
  checks.automation = await page.locator('#main-content .state h2').first().textContent();
  await page.evaluate(() => { window.location.hash = '#/downloads?tab=settings'; });
  await page.waitForTimeout(600);
  checks.downloadSettings = await page.locator('#main-content .state h2').first().textContent();
  return { nav, checks };
}

async function stalePersistent(page) {
  await ready(page);
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
  let failed = 0;
  await page.route(/\/assets\/next\/assets\/Discover-[^/]+\.js$/, route => { failed += 1; return route.fulfill({ status: 404, body: 'gone' }); });
  await page.evaluate(() => { window.location.hash = '#/discover'; });
  const message = await page.getByRole('heading', { name: '页面加载失败' }).waitFor({ timeout: 15_000 }).then(() => true, () => false);
  return { message, requests: failed, blank: await page.evaluate(() => !document.querySelector('#main-content')?.textContent?.trim()),
    shell: await page.evaluate(() => Boolean(document.querySelector('.sidebar, .mobile-header'))) };
}

function setVisibility(page, state) {
  return page.evaluate(next => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => next });
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => next !== 'visible' });
    document.dispatchEvent(new Event('visibilitychange'));
    if (next === 'visible') window.dispatchEvent(new Event('focus'));
    else window.dispatchEvent(new Event('blur'));
  }, state);
}

async function visibility(page) {
  await ready(page);
  const count = { value: 0 };
  page.on('request', request => {
    if (new URL(request.url()).pathname === '/api/image-search/status') count.value += 1;
  });
  await page.evaluate(() => { window.location.hash = '#/image-search'; });
  await page.getByRole('heading', { name: '图搜', exact: true }).waitFor();
  await page.waitForTimeout(5200);
  const idle = count.value;
  await setVisibility(page, 'hidden');
  const before = count.value;
  await page.waitForTimeout(6000);
  const hiddenRequests = count.value - before;
  const focusBefore = count.value;
  await setVisibility(page, 'visible');
  await page.waitForTimeout(1500);
  return { idlePollsInFiveSeconds: idle, hiddenRequests, focusRequests: count.value - focusBefore };
}

(async () => {
  const live = await start();
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    const result = await ({ 'stale-chunk': staleChunk, 'stale-persistent': stalePersistent, prefetch,
      'filter-race': filterRace, visibility, 'hover-dedupe': hoverDedupe, permissions, 'task-route': taskRoute, 'legacy-bookmarks': legacyBookmarks })[scenario](page);
    console.log(JSON.stringify(result, null, 2));
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });