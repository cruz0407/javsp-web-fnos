// Verifies JavLibrary 403 cache fallback and the explicit no-cache error state.
// Run from frontend/: node tests/javlibrary-fallback.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/reports/javlibrary-403-fallback');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const failedAt = '2026-12-07T03:00:00+00:00';
const fetchedAt = '2026-12-06T10:00:00+00:00';
const reason = 'www.f101w.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）';
const cached = {
  code: 'DEMO-001', title: '缓存中的高评价作品', cover: '', source: 'javlibrary_top',
  source_url: '', released_at: '', rank: 1, owned: true, film_id: 'preview-001',
};
const fresh = { ...cached, code: 'DEMO-002', title: '刷新后的总榜作品', film_id: null, owned: false, rank: 2 };
const monthlyFresh = { ...cached, code: 'DEMO-003', title: '重试后的月榜作品', film_id: null, owned: false, rank: 3 };
const stale = {
  source: 'javlibrary_top', period: 'all', source_url: 'https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1',
  fetched_at: fetchedAt, failed_at: failedAt, ttl_seconds: 3600, stale: true, error: reason, items: [cached],
};
const refreshed = { ...stale, fetched_at: '2026-12-07T03:05:00+00:00', failed_at: null, stale: false, error: null, items: [fresh] };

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

async function verify(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  const rankingRequests = [];
  page.on('pageerror', error => errors.push(error.message));
  await page.route('**/api/discovery/rankings?*', async route => {
    const url = new URL(route.request().url());
    const source = url.searchParams.get('source');
    const period = url.searchParams.get('period');
    const refresh = url.searchParams.get('refresh') === 'true';
    if (source !== 'javlibrary_top') return route.continue();
    rankingRequests.push({ source, period, refresh });
    if (period === 'all') {
      return route.fulfill({ status: 200, contentType: 'application/json',
        body: JSON.stringify(refresh ? refreshed : stale) });
    }
    if (period === 'monthly') {
      if (refresh) {
        return route.fulfill({ status: 200, contentType: 'application/json',
          body: JSON.stringify({ ...refreshed, period: 'monthly', items: [monthlyFresh] }) });
      }
      return route.fulfill({
        status: 502, contentType: 'application/json', body: JSON.stringify({ detail: reason }),
      });
    }
    return route.continue();
  });
  try {
    await page.goto(`${server.url}/next`);
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();

    await page.goto(`${server.url}/next#/rankings?source=javlibrary_top&period=all`);
    await page.getByRole('heading', { name: '发现', exact: true }).waitFor();
    await page.getByText('最后成功更新时间', { exact: false }).waitFor();
    await page.getByText('旧缓存', { exact: true }).waitFor();
    await page.getByText(reason, { exact: false }).waitFor();
    await page.getByText('当前显示上次成功榜单', { exact: false }).waitFor();
    assert.equal(await page.locator('.ranking-grid .poster-card').count(), 1, `${name} keeps the cached board`);
    assert.equal(await page.getByRole('button', { name: '浏览器刷新', exact: true }).count(), 1,
      `${name} keeps the browser fallback entry beside the 403 failure`);
    assert.equal(await page.getByRole('link', { name: '下载浏览器扩展', exact: true }).count(), 1,
      `${name} keeps the extension download beside the 403 failure`);
    const ownedLink = page.locator('.ranking-grid .poster-card a').first();
    assert.match(await ownedLink.getAttribute('href'), /#\/film\/preview-001$/, `${name} keeps the owned jump`);
    await ownedLink.click();
    await page.waitForURL(/\/film\/preview-001$/, { timeout: 10000 });
    await page.goBack();
    await page.getByText('旧缓存', { exact: true }).waitFor();
    await page.screenshot({ path: path.join(shots, `${name}-stale.png`), animations: 'disabled' });

    const retryRank = page.waitForResponse(response => {
      const url = new URL(response.url());
      return url.pathname === '/api/discovery/rankings' && url.searchParams.get('refresh') === 'true';
    });
    await page.getByRole('button', { name: '重试榜单', exact: true }).click();
    assert.equal((await retryRank).status(), 200);
    await page.getByText('DEMO-002', { exact: true }).waitFor();
    assert.equal(await page.getByText('旧缓存', { exact: true }).count(), 0, `${name} clears the stale marker`);
    assert.equal(await page.getByText(reason, { exact: false }).count(), 0);

    await page.goto(`${server.url}/next#/rankings?source=javlibrary_top&period=monthly`);
    await page.getByRole('heading', { name: '榜单加载失败', exact: true }).waitFor();
    const detail = await page.getByRole('alert').innerText();
    assert.match(detail, /JavLibrary · 高评价 · 月榜/);
    assert.match(detail, /403/);
    assert.match(detail, /Cloudflare 人机验证/);
    assert.match(detail, /当前没有可用的旧榜单缓存/);
    assert.equal(await page.locator('.ranking-grid .poster-card').count(), 0, `${name} never fakes an empty board`);
    await page.screenshot({ path: path.join(shots, `${name}-no-cache.png`), animations: 'disabled' });

    const retryMissing = page.waitForResponse(response => {
      const url = new URL(response.url());
      return url.pathname === '/api/discovery/rankings'
        && url.searchParams.get('period') === 'monthly' && url.searchParams.get('refresh') === 'true';
    });
    await page.getByRole('button', { name: '重试', exact: true }).click();
    assert.equal((await retryMissing).status(), 200);
    await page.getByText('DEMO-003', { exact: true }).waitFor();
    assert.equal(await page.getByText('榜单加载失败', { exact: true }).count(), 0);

    assert.deepEqual(errors, []);
    return { viewport, rankingRequests };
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
    const requests = [];
    for (const [name, viewport] of Object.entries(viewports)) {
      requests.push(await verify(browser, server, name, viewport));
    }
    console.log('desktop/mobile: JavLibrary 403 keeps the last month board, exposes no-cache error and retries passed');
    console.log(JSON.stringify(requests));
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });
