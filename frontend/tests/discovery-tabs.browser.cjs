// Verifies the merged discovery page, its two sub-tabs, and legacy URLs.
// Run from frontend/: node tests/discovery-tabs.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/next-discovery-tabs');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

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

function hashQuery(url) {
  const { hash } = new URL(url);
  const index = hash.indexOf('?');
  return { hash, params: new URLSearchParams(index === -1 ? '' : hash.slice(index + 1)) };
}

async function verify(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  const discoveryRequests = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('request', request => {
    try {
      const pathname = new URL(request.url()).pathname;
      if (pathname.startsWith('/api/discovery')) discoveryRequests.push(pathname);
    } catch { /* non-URL request */ }
  });

  const heading = title => page.getByRole('heading', { name: title, exact: true }).first();
  const rankingTab = () => page.getByRole('button', { name: '排行榜', exact: true });
  const subscriptionTab = () => page.getByRole('button', { name: '订阅', exact: true });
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

    await page.goto(`${server.url}/next#/discover`);
    await heading('发现').waitFor();
    await page.getByText('#1', { exact: true }).waitFor();
    assert.equal(await rankingTab().getAttribute('aria-pressed'), 'true', 'rankings is the default tab');
    assert.equal(await subscriptionTab().getAttribute('aria-pressed'), 'false');
    assert.ok(discoveryRequests.includes('/api/discovery/sources'));
    assert.ok(discoveryRequests.some(pathname => pathname === '/api/discovery/rankings'));
    assert.equal(discoveryRequests.filter(pathname => pathname === '/api/discovery').length, 0, 'the old discovery feed is not requested');
    assert.equal(await page.locator('nav a[href="#/rankings"], nav a[href="#/subscriptions"]').count(), 0, 'no standalone ranking or subscription entry remains');
    await shot('discover-rankings');

    await subscriptionTab().click();
    await heading('订阅管理').waitFor();
    await heading('林遥').waitFor();
    assert.equal(hashQuery(page.url()).params.get('tab'), 'subscriptions');
    assert.equal(await subscriptionTab().getAttribute('aria-pressed'), 'true');
    assert.equal(await rankingTab().getAttribute('aria-pressed'), 'false');
    await shot('discover-subscriptions');

    await page.goBack();
    await page.getByText('#1', { exact: true }).waitFor();
    assert.equal(hashQuery(page.url()).params.get('tab'), null, 'back returns to the default rankings entry');
    assert.equal(await rankingTab().getAttribute('aria-pressed'), 'true');
    await page.goForward();
    await heading('订阅管理').waitFor();
    assert.equal(await subscriptionTab().getAttribute('aria-pressed'), 'true');

    await page.goto(`${server.url}/next#/rankings?source=fc2&period=monthly`);
    await heading('发现').waitFor();
    await page.getByText('FC2-1234567', { exact: true }).waitFor();
    const legacyRanking = hashQuery(page.url());
    assert.match(legacyRanking.hash, /^#\/discover\?/);
    assert.equal(legacyRanking.params.get('tab'), 'rankings');
    assert.equal(legacyRanking.params.get('source'), 'fc2');
    assert.equal(legacyRanking.params.get('period'), 'monthly');
    assert.equal(await rankingTab().getAttribute('aria-pressed'), 'true');
    const sourceSelect = page.getByRole('combobox', { name: '来源' });
    assert.equal(await sourceSelect.inputValue(), 'fc2');
    await sourceSelect.selectOption('more_hot');
    await page.getByRole('group', { name: '周期' }).getByRole('button', { name: '日榜', exact: true }).click();
    await page.getByText('DEMO-001', { exact: true }).waitFor();
    assert.equal(hashQuery(page.url()).params.get('source'), 'more_hot');
    assert.equal(hashQuery(page.url()).params.get('period'), 'daily');
    await sourceSelect.selectOption('javlibrary_top');
    await page.getByText('DEMO-003', { exact: true }).waitFor();
    assert.equal(hashQuery(page.url()).params.get('source'), 'javlibrary_top');
    assert.equal(hashQuery(page.url()).params.get('period'), 'monthly');
    assert.deepEqual(await page.getByRole('group', { name: '周期' }).getByRole('button').allTextContents(), ['月榜', '总榜']);
    await sourceSelect.selectOption('javlibrary_wanted');
    await page.getByText('DEMO-005', { exact: true }).waitFor();
    await page.getByRole('group', { name: '周期' }).getByRole('button', { name: '总榜', exact: true }).click();
    await page.getByText('DEMO-004', { exact: true }).waitFor();
    assert.equal(hashQuery(page.url()).params.get('source'), 'javlibrary_wanted');
    assert.equal(hashQuery(page.url()).params.get('period'), 'all');

    for (const [source, code] of [['javranking_dmm_weekly', 'DEMO-010'],
                                  ['javranking_weekly_hot', 'DEMO-012'],
                                  ['javranking_javlibrary', 'DEMO-014'],
                                  ['javranking_awarded', 'DEMO-016']]) {
      await sourceSelect.selectOption(source);
      await page.getByText(code, { exact: true }).waitFor();
      assert.equal(hashQuery(page.url()).params.get('source'), source);
      assert.equal(hashQuery(page.url()).params.get('period'), 'all');
      assert.deepEqual(await page.getByRole('group', { name: '周期' }).getByRole('button').allTextContents(), ['总榜']);
      if (source === 'javranking_dmm_weekly') await shot('discover-javranking-dmm');
    }
    const refreshed = page.waitForResponse(response => response.url().includes('/api/discovery/rankings')
      && response.url().includes('source=javranking_awarded') && response.url().includes('refresh=true'));
    await page.getByRole('button', { name: /更新榜单|更新中/ }).click();
    assert.equal((await refreshed).status(), 200);
    await page.getByText('DEMO-016', { exact: true }).waitFor();
    await shot('discover-javranking-awarded');

    await page.goto(`${server.url}/next#/discover?tab=subscriptions`);
    await heading('订阅管理').waitFor();
    await heading('林遥').waitFor();
    assert.equal(hashQuery(page.url()).params.get('tab'), 'subscriptions');

    await page.goto(`${server.url}/next#/subscriptions`);
    await heading('订阅管理').waitFor();
    await heading('林遥').waitFor();
    const legacySubscriptions = hashQuery(page.url());
    assert.match(legacySubscriptions.hash, /^#\/discover\?/);
    assert.equal(legacySubscriptions.params.get('tab'), 'subscriptions');
    assert.equal(await subscriptionTab().getAttribute('aria-pressed'), 'true');

    const directRankings = await page.request.get(`${server.url}/rankings?source=fc2`, { maxRedirects: 0 });
    assert.equal(directRankings.status(), 307);
    assert.equal(directRankings.headers().location, '/#/rankings?source=fc2');
    const directSubscriptions = await page.request.get(`${server.url}/subscriptions`, { maxRedirects: 0 });
    assert.equal(directSubscriptions.status(), 307);
    assert.equal(directSubscriptions.headers().location, '/#/subscriptions');

    for (const pathname of ['/presets', '/crawlers', '/next']) {
      const response = await page.request.get(`${server.url}${pathname}`);
      assert.equal(response.status(), 200, `${pathname} still responds`);
    }
    assert.equal(discoveryRequests.filter(pathname => pathname === '/api/discovery').length, 0, 'legacy links never load the old discovery module');
    assert.deepEqual(errors, []);
    return { viewport, discoveryRequests: [...new Set(discoveryRequests)] };
  } finally {
    await page.close();
  }
}

(async () => {
  const port = await freePort();
  const server = await start(port);
  const browser = await chromium.launch();
  try {
    await mkdir(shots, { recursive: true });
    const report = [];
    for (const [name, viewport] of Object.entries(viewports)) {
      report.push(await verify(browser, server, name, viewport));
      console.log(`${name}: discovery defaults to rankings, subscriptions switch, legacy links and back/forward passed`);
    }
    await writeFile(path.join(shots, 'measurements.json'), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });
