// Verifies the JavLibrary browser-refresh entry, one-time request flow,
// status polling, import time display, period isolation, and failure keeping
// the old board. Run from frontend/: node tests/javlibrary-browser-refresh.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/reports/javlibrary-browser-refresh');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const importedAt = '2026-12-08T03:05:00+00:00';
const oldMonthly = {
  code: 'OLD-001', title: '旧月榜作品', cover: '', source: 'javlibrary_top',
  source_url: '', released_at: '', rank: 1, owned: false, film_id: null,
};
const newMonthly = {
  ...oldMonthly, code: 'NEW-002', title: '浏览器回传的月榜作品', rank: 2,
};
const oldTotal = {
  ...oldMonthly, code: 'OLD-ALL', title: '旧总榜作品', source: 'javlibrary_top', rank: 1,
};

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
  page.setDefaultTimeout(12000);
  const errors = [];
  const requests = [];
  const statusPolls = [];
  const state = { monthly: 'old', total: 'old', polls: 0 };
  page.on('pageerror', error => errors.push(error.message));
  await page.context().route('https://www.f101w.com/**', route => route.fulfill({
    status: 200, contentType: 'text/html; charset=utf-8',
    body: '<html><body><h1>JavLibrary fixture board</h1></body></html>',
  }));
  await page.route('**/api/discovery/rankings?*', async route => {
    const url = new URL(route.request().url());
    if (url.pathname !== '/api/discovery/rankings') return route.continue();
    const source = url.searchParams.get('source');
    const period = url.searchParams.get('period');
    if (source !== 'javlibrary_top') return route.continue();
    const imported = state[period] === 'imported';
    requests.push({ source, period, refresh: url.searchParams.get('refresh') === 'true' });
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
      source, period,
      source_url: `https://www.f101w.com/cn/vl_bestrated.php?&mode=${period === 'monthly' ? 1 : 2}&page=1`,
      fetched_at: imported ? importedAt : '2026-12-08T02:00:00+00:00',
      failed_at: null, ttl_seconds: 3600, stale: false, error: null,
      imported_at: imported ? importedAt : null,
      import_origin: imported ? 'browser' : '',
      items: period === 'monthly' ? (imported ? [newMonthly] : [oldMonthly]) : [oldTotal],
    }) });
  });
  await page.route('**/api/discovery/rankings/import-requests', async route => {
    if (route.request().method() !== 'POST') return route.continue();
    const body = route.request().postDataJSON();
    state.lastRequest = body;
    statusPolls.length = 0;
    state.polls = 0;
    const token = `TOKEN-${body.source}-${body.period}`;
    return route.fulfill({ status: 201, contentType: 'application/json', body: JSON.stringify({
      token, source: body.source, period: body.period,
      source_url: `https://www.f101w.com/cn/vl_bestrated.php?&mode=${body.period === 'monthly' ? 1 : 2}&page=1`,
      page_url: `https://www.f101w.com/cn/vl_bestrated.php?&mode=${body.period === 'monthly' ? 1 : 2}&page=1#javsp_import=${token}`,
      expires_at: '2026-12-08T03:10:00+00:00', ttl_seconds: 300,
    }) });
  });
  await page.route('**/api/discovery/rankings/import-requests/*', async route => {
    const url = new URL(route.request().url());
    if (url.pathname === '/api/discovery/rankings/import-requests') return route.continue();
    const period = url.pathname.endsWith('-monthly') ? 'monthly' : 'all';
    state.polls += 1;
    statusPolls.push(period);
    if (period === 'all') {
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
        state: 'expired', source: 'javlibrary_top', period, count: 0, imported_at: null,
        expires_at: '2026-12-08T03:10:00+00:00',
      }) });
    }
    if (state.polls <= 2) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
        state: 'pending', source: 'javlibrary_top', period, count: 0, imported_at: null,
        expires_at: '2026-12-08T03:10:00+00:00',
      }) });
    }
    state.monthly = 'imported';
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
      state: 'used', source: 'javlibrary_top', period, count: 2, imported_at: importedAt,
      expires_at: '2026-12-08T03:10:00+00:00',
    }) });
  });

  try {
    await page.goto(`${server.url}/next`);
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();

    await page.goto(`${server.url}/next#/rankings?source=javlibrary_top&period=monthly`);
    await page.getByRole('heading', { name: '发现', exact: true }).waitFor();
    await page.getByText('OLD-001', { exact: true }).waitFor();
    const browserButton = page.getByRole('button', { name: '浏览器刷新', exact: true });
    assert.equal(await browserButton.count(), 1, `${name} shows the browser refresh entry`);
    const popupPromise = page.waitForEvent('popup');
    await browserButton.click();
    const popup = await popupPromise;
    await popup.waitForURL(/f101w\.com/, { timeout: 10000 });
    assert.match(popup.url(), /#javsp_import=TOKEN-javlibrary_top-monthly/, `${name} forwards the one-time token`);
    await popup.close();
    assert.deepEqual(state.lastRequest, { source: 'javlibrary_top', period: 'monthly' });
    await page.getByText('回传成功', { exact: false }).waitFor({ timeout: 15000 });
    await page.getByText('浏览器回传的月榜作品', { exact: true }).waitFor();
    await page.getByText(/浏览器导入 · \d/).waitFor();
    assert.equal(await page.getByText('OLD-001', { exact: true }).count(), 0, `${name} replaced the monthly board`);
    assert.equal(requests.at(-1).refresh, false, `${name} refreshes the cache without fetching the source again`);
    await mkdir(shots, { recursive: true });
    await page.screenshot({ path: path.join(shots, `${name}-monthly-imported.png`), animations: 'disabled' });

    await page.getByRole('button', { name: '总榜', exact: true }).click();
    await page.getByText('OLD-ALL', { exact: true }).waitFor();
    assert.equal(await page.getByText('浏览器回传的月榜作品', { exact: true }).count(), 0,
      `${name} keeps monthly and total separate`);
    const totalPopupPromise = page.waitForEvent('popup');
    await page.getByRole('button', { name: '浏览器刷新', exact: true }).click();
    const totalPopup = await totalPopupPromise;
    await totalPopup.waitForURL(/f101w\.com/, { timeout: 10000 });
    assert.match(totalPopup.url(), /#javsp_import=TOKEN-javlibrary_top-all/);
    await totalPopup.close();
    assert.deepEqual(state.lastRequest, { source: 'javlibrary_top', period: 'all' });
    await page.getByText('浏览器回传请求已过期', { exact: false }).waitFor();
    assert.equal(await page.getByText('OLD-ALL', { exact: true }).count(), 1, `${name} keeps the old total board after expiry`);
    await page.screenshot({ path: path.join(shots, `${name}-total-expired.png`), animations: 'disabled' });

    await page.getByRole('button', { name: '月榜', exact: true }).click();
    await page.getByText('浏览器回传的月榜作品', { exact: true }).waitFor();
    assert.equal(errors.length, 0, `${name} page errors: ${errors.join('; ')}`);
    console.log(`${name} browser-refresh flow passed`);
  } finally {
    await page.close();
  }
}

(async () => {
  const server = await start(await freePort());
  const browser = await chromium.launch();
  try {
    for (const [name, viewport] of Object.entries(viewports)) await verify(browser, server, name, viewport);
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
