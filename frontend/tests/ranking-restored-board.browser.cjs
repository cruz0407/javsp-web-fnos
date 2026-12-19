// Real-browser acceptance for a board restored by manual verification:
// the owner must see the whole 40-row board with no 「上次完整榜单 / 旧缓存 /
// 本次更新失败」 old-state wording, and the first-page snapshot may only appear
// as an explicit switch while a whole complete board already stands.
// Run from frontend/: node tests/ranking-restored-board.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/next-restored-board');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const SOURCE = 'javlibrary_top';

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

function items(prefix, count, origin) {
  return Array.from({ length: count }, (_, index) => ({
    code: `${prefix}-${String(index + 1).padStart(3, '0')}`,
    title: `${prefix} 样本 ${index + 1}`,
    cover: `${origin}/ranking-fixture/cover.svg?code=${prefix}-${index + 1}`,
    source: SOURCE, source_url: 'https://www.f101w.com/cn/vl_bestrated.php', released_at: '',
    rank: index + 1, owned: false, film_id: null,
  }));
}

function board(origin, overrides) {
  return {
    source: SOURCE, period: 'monthly', source_url: 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1',
    ttl_seconds: 3600, stale: false, error: null, error_code: '', failed_at: null,
    ...overrides,
  };
}

const fullRestored = origin => board(origin, {
  fetched_at: '2026-12-19T04:57:42+00:00', imported_at: '2026-12-19T04:57:42+00:00',
  import_origin: 'verification', import_scope: 'full', imported_page: 1,
  imported_count: 40, total_items: 40, is_complete: true,
  items: items('FULL', 40, origin),
});

// The exact 8092 state: the verification restored only the first page (20)
// while the 40-row board stayed and carried the challenge of the 13:00:54 refresh.
const partialRestored = (origin, withVerification) => board(origin, {
  fetched_at: '2026-12-19T04:57:42+00:00', imported_at: '2026-12-19T04:57:42+00:00',
  failed_at: '2026-12-19T05:00:54+00:00',
  import_origin: 'verification', import_scope: 'full', imported_page: 1,
  imported_count: 40, total_items: 40, is_complete: true,
  stale: true, error_code: 'challenge',
  error: 'www.f101w.com 返回 HTTP 403：Cloudflare 人机验证，未自动通过',
  ...(withVerification ? { verification: { available: true, source: SOURCE, period: 'monthly', host: 'www.f101w.com' } } : {}),
  items: items('FULL', 40, origin),
});
const firstPageSnapshot = origin => board(origin, {
  fetched_at: '2026-12-19T05:00:35+00:00', imported_at: '2026-12-19T05:00:35+00:00',
  import_origin: 'verification', import_scope: 'first_page', imported_page: 1,
  imported_count: 20, total_items: 20, is_complete: false,
  items: items('SNAP', 20, origin),
});

// A board that really is old cache after a failed refresh keeps every warning.
const staleBoard = origin => board(origin, {
  fetched_at: '2026-12-19T03:00:00+00:00', failed_at: '2026-12-19T05:00:00+00:00',
  import_origin: '', import_scope: '', is_complete: true, total_items: 40,
  stale: true, error_code: 'challenge', error: '来源站要求人机验证',
  items: items('OLD', 40, origin),
});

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
  page.setDefaultTimeout(15000);
  const errors = [];
  const snapshots = { snapshot: null, complete: null };
  const kept = { alive: true };
  page.on('pageerror', error => errors.push(error.message));

  await page.route('**/api/discovery/sources', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ sources: [
      { id: SOURCE, name: 'JavLibrary · 高评价', periods: ['monthly', 'all'], default_period: 'monthly' },
    ] }),
  }));
  await page.route('**/ranking-fixture/cover.svg*', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml',
    body: coverSvg(new URL(route.request().url()).searchParams.get('code') || 'FULL-1'),
  }));
  await page.route('**/api/discovery/rankings/first-page?*', route => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify(snapshots),
  }));
  await page.route('**/api/discovery/rankings?*', route => {
    const url = new URL(route.request().url());
    if (url.pathname !== '/api/discovery/rankings') return route.continue();
    return route.fulfill({ status: 200, contentType: 'application/json',
      body: JSON.stringify(kept.alive ? snapshots.complete ?? fullRestored(server.url) : staleBoard(server.url)) });
  });
  await page.route('**/api/subscriptions', route => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ refreshing: false, items: [] }),
  }));

  const cards = () => page.locator('.catalog-section .ranking-grid .poster-card');
  const tabButtons = () => page.locator('.segments[aria-label="榜单快照"] button');
  const json = () => page.locator('div.rank-info').first().innerText();
  const oldState = async () => ({
    previousBoard: await page.getByText(/上次完整榜单/).count(),
    oldCache: await page.getByText('旧缓存', { exact: true }).count(),
    refreshFailed: await page.getByText(/本次更新失败/).count(),
    snapshotCopy: await page.getByText(/当前显示首页快照/).count(),
    snapshotImportTime: await page.getByText(/快照导入时间/).count(),
  });
  async function shot(title) {
    await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]:not([hidden])')].every(image => {
      const bounds = image.getBoundingClientRect();
      const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight && bounds.right > 0 && bounds.left < innerWidth;
      return !visible || (image.complete && image.naturalWidth > 0);
    }));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${title} overflows ${name}`);
    await page.screenshot({ path: path.join(shots, `${name}-${title}.png`), animations: 'disabled' });
  }
  async function open() {
    await page.goto(`${server.url}/next`);
    await page.waitForLoadState('networkidle');
    const login = page.getByLabel('用户名');
    if (await login.isVisible().catch(() => false)) {
      await login.fill('preview');
      await page.getByLabel('密码').fill('javsp-local-preview');
      await page.getByRole('button', { name: '登录', exact: true }).click();
      await page.getByRole('heading', { name: '影片库', exact: true }).first().waitFor();
    }
    await page.goto(`${server.url}/next#/discover?source=${SOURCE}&period=monthly`);
    await page.getByRole('heading', { name: '发现', exact: true }).first().waitFor();
  }

  try {
    // 1. A completed verification: 40 rows, no snapshot, no switch, no old state.
    snapshots.snapshot = null;
    snapshots.complete = fullRestored(server.url);
    await open();
    await page.getByText('FULL-001', { exact: true }).waitFor();
    assert.equal(await cards().count(), 40, 'the restored complete board shows every row');
    assert.equal(await tabButtons().count(), 0, 'no tabs when there is nothing to switch to');
    assert.deepEqual(await oldState(), { previousBoard: 0, oldCache: 0, refreshFailed: 0, snapshotCopy: 0, snapshotImportTime: 0 });
    assert.match(await page.locator('.catalog-section .section-heading h2').innerText(), /40 部/);
    assert.match(await json(), /人工验证恢复（40 条）/);
    assert.match(await json(), /更新时间/);
    await shot('restored-40');

    // 2. The observed partial restore: 20-row snapshot newer than the 40-row board.
    snapshots.snapshot = firstPageSnapshot(server.url);
    snapshots.complete = partialRestored(server.url, true);
    await open();
    await page.getByText('FULL-001', { exact: true }).waitFor();
    assert.equal(await cards().count(), 40, 'the whole board stays the default view');
    assert.equal(await page.getByText('SNAP-001', { exact: true }).count(), 0, 'the 20-row snapshot is not painted');
    assert.equal(await tabButtons().count(), 2, 'the switch exists so the snapshot stays reachable');
    assert.equal(await tabButtons().first().innerText(), '首页快照 · 20 条');
    assert.match(await tabButtons().nth(1).innerText(), /^完整榜单 · 40 条/);
    assert.equal(await tabButtons().nth(1).getAttribute('aria-pressed'), 'true');
    assert.deepEqual(await oldState(), { previousBoard: 0, oldCache: 0, refreshFailed: 0, snapshotCopy: 0, snapshotImportTime: 0 });
    assert.match(await json(), /人工验证恢复（40 条）/);
    assert.match(await json(), /更新时间/);
    await shot('partial-restored-default');

    // 3. The snapshot is only an explicit choice, and it says whose 20 rows it is.
    await tabButtons().first().click();
    await page.getByText('SNAP-001', { exact: true }).waitFor();
    assert.equal(await cards().count(), 20, 'the chosen snapshot shows its own 20 rows');
    assert.equal(await page.getByText('FULL-001', { exact: true }).count(), 0);
    await page.getByText(/当前显示首页快照；完整榜单独立保存/).waitFor();
    assert.match(await json(), /人工验证恢复 · 首页快照（20 条）/);
    await shot('partial-restored-snapshot-chosen');

    // 4. Switching back restores the 40-row board without any old-state wording.
    await tabButtons().nth(1).click();
    await page.getByText('FULL-001', { exact: true }).waitFor();
    assert.equal(await cards().count(), 40);
    assert.equal((await oldState()).previousBoard, 0);
    assert.equal((await oldState()).oldCache, 0);

    // 5. A board that really is old cache still warns: the rule is not a blanket hide.
    kept.alive = false;
    snapshots.snapshot = null;
    snapshots.complete = staleBoard(server.url);
    await open();
    await page.getByText('OLD-001', { exact: true }).waitFor();
    await page.getByText('旧缓存', { exact: true }).waitFor();
    await page.getByText(/本次更新失败/).waitFor();
    await page.getByRole('button', { name: '重试榜单' }).waitFor();
    await shot('stale-board-warns');

    assert.deepEqual(errors, []);
    return { viewport, rows: 40, snapshotRows: 20 };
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
      console.log(`${name}: restored board shows 40 rows with no old-state wording; snapshot only as an explicit switch passed`);
    }
    await writeFile(path.join(shots, 'measurements.json'), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });