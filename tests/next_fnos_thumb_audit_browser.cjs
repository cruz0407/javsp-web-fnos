const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { once } = require('node:events');
const { mkdir, mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { setTimeout: delay } = require('node:timers/promises');
const { chromium } = require('../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const frontend = path.join(root, 'frontend');
const screenshots = process.env.NEXT_FNOS_THUMB_AUDIT_SCREENSHOTS;
const entry = '/tests/fnos-thumb-audit-preview.html';
const dimensions = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

const mountedCache = {
  mounted: true, checked: [{ path: '/trim/cache', exists: true }], files: 3, errors: [], unreadable: false, note: '',
};
const unmountedCache = {
  mounted: false, checked: [{ path: '/trim/cache', exists: false }], files: 0, errors: [], unreadable: false,
  note: '未挂载飞牛缩略图缓存目录（/trim/cache），无法检测 400px 展示图，未读取或删除任何缓存。',
};

const audit = (overrides = {}) => ({
  scope: 'full', dry_run: false, disabled: false, checked: 0, fresh: 0, detected: 0, planned: 0,
  refreshed: 0, failed: 0, unverified: 0, protected: 0, items: [], reasons: {}, cache: mountedCache, ...overrides,
});

const runBase = (id, overrides = {}) => {
  const now = Math.floor(Date.now() / 1000);
  return {
    id, dry_run: false, mode: 'manual', scope: 'full', found: 0, checked: 0, unchanged: 0,
    updated: 0, skipped: 0, failed: 0, results: [], started_at: now - 12, finished_at: now, ...overrides,
  };
};

async function startFixture() {
  const folder = await mkdtemp(path.join(tmpdir(), 'javsp-fnos-thumb-'));
  const child = spawn(process.env.PYTHON || 'python', ['tests/next_fnos_thumb_audit_fixture.py', folder],
    { cwd: root, stdio: ['ignore', 'pipe', 'inherit'] });
  const exited = once(child, 'close');
  async function stop() {
    child.kill();
    await exited.catch(() => undefined);
    await rm(folder, { recursive: true, force: true, maxRetries: 3 });
  }
  let buffer = '';
  let vite;
  try {
    const port = await new Promise((resolve, reject) => {
      const timeout = setTimeout(() => reject(new Error('Fixture did not start')), 12000);
      function ready(error, result) {
        clearTimeout(timeout);
        if (error) reject(error);
        else resolve(result);
      }
      child.once('error', ready);
      child.once('exit', code => ready(new Error(`Fixture exited (${code})`)));
      child.stdout.setEncoding('utf8').on('data', chunk => {
        buffer += chunk;
        const match = buffer.match(/Fixture port: (\d+)\r?\n/);
        if (match) ready(null, Number(match[1]));
      });
    });
    const target = `http://127.0.0.1:${port}`;
    let healthy = false;
    for (let attempt = 0; attempt < 35 && !healthy; attempt++) {
      healthy = await fetch(`${target}/health`).then(response => response.ok).catch(() => false);
      if (!healthy) await delay(100);
    }
    assert(healthy, 'fixture health check');
    const viteModule = require.resolve('vite', { paths: [frontend] });
    const { createServer } = await import(pathToFileURL(viteModule));
    vite = await createServer({ root: frontend, configFile: false, esbuild: { jsx: 'automatic' },
      cacheDir: path.join(folder, 'vite-cache'), optimizeDeps: { entries: [entry.slice(1)] },
      server: { host: '127.0.0.1', port: 0, hmr: false, proxy: { '/api': target } } });
    await vite.listen();
    return { folder, backend: target, url: `http://127.0.0.1:${vite.httpServer.address().port}${entry}`,
      stop: async () => { try { await vite.close(); } finally { await stop(); } } };
  } catch (error) {
    try { await vite?.close(); } finally { await stop(); }
    throw error;
  }
}

async function fixtureCall(fixture, pathname, body) {
  const response = await fetch(`${fixture.backend}${pathname}`, body === undefined ? undefined : {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
  });
  assert(response.ok, `${pathname} -> ${response.status}`);
  return response.json();
}

async function authenticate(page, fixture) {
  const response = await page.request.post(new URL('/api/auth/login', fixture.url).href, {
    data: { username: 'preview-admin', password: 'javsp-local-preview' },
  });
  assert.equal(response.status(), 200);
}

async function setScenario(fixture, overlay, onRun = {}) {
  await fixtureCall(fixture, '/__fixture/scenario', { overlay, on_run: onRun });
}

async function shot(page, size, name, panel) {
  await panel.evaluate(element => element.scrollIntoView({ block: 'start' }));
  await page.waitForTimeout(80);
  if (size === 'mobile') await page.evaluate(() => scrollBy(0, -80));
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), dimensions[size].width, `${size}-${name} overflows`);
  if (screenshots) await page.screenshot({ path: path.join(screenshots, `${size}-${name}.png`), animations: 'disabled' });
}

async function verify(browser, fixture, size) {
  const page = await browser.newPage({ viewport: dimensions[size] });
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const nonExistingAuditRequests = [];
  const statusRequests = [];
  page.on('request', request => {
    const url = new URL(request.url());
    if (url.pathname.startsWith('/api/fnos-bridge/thumb-audit')) nonExistingAuditRequests.push(url.pathname);
    if (url.pathname === '/api/fnos-bridge/status') statusRequests.push(Date.now());
  });
  const panel = page.locator('.fnos-thumb-audit');
  const counts = page.getByLabel('本轮巡检结果');
  const breakdown = page.getByLabel('巡检结果分类');
  async function open() {
    await page.goto(`${fixture.url}#/fnos-bridge`);
    await page.reload();
    await page.getByRole('heading', { name: '缩略图巡检', exact: true }).waitFor();
  }
  try {
    const anonymous = await fetch(`${fixture.backend}/api/fnos-bridge/status`);
    assert.equal(anonymous.status, 401, 'status interface keeps the existing auth boundary');
    await authenticate(page, fixture);

    // Default real fixture: no audit field or run yet -> neutral note, no invented success and no new request.
    await fixtureCall(fixture, '/__fixture/reset', {});
    await setScenario(fixture, { last_run: null, syncing: false });
    await open();
    await page.getByText(/缩略图巡检随同步执行/).waitFor();
    assert.equal(await panel.getByRole('status').count(), 0, 'idle audit panel adds no live status');
    assert.equal(await panel.getByText(/本轮巡检完成|未发现旧缩略图|已刷新 [1-9]\d* 张确认旧图/).count(), 0);
    const emptyStatus = await page.request.get(new URL('/api/fnos-bridge/status', fixture.url).href);
    assert.equal(emptyStatus.status(), 200);
    assert.equal((await emptyStatus.json()).thumb_audit_status, null, 'no run means no thumb_audit_status');

    // Integrated E wiring: thumb_audit_status is read from last_run.thumb_audit, without a new endpoint.
    const wiredRun = runBase('run-wired', {
      thumb_audit: audit({ checked: 1, fresh: 1 }),
    });
    await setScenario(fixture, { last_run: wiredRun, syncing: false });
    const wiredStatus = await (await page.request.get(new URL('/api/fnos-bridge/status', fixture.url).href)).json();
    assert.equal(wiredStatus.thumb_audit_status?.checked, 1);
    assert.equal(wiredStatus.thumb_audit_status?.fresh, 1);
    assert.equal(wiredStatus.thumb_audit_status?.cache?.mounted, true);

    // Old-image round: counts and categories.
    const oldRun = runBase('run-old', {
      thumb_audit: audit({
        checked: 10, fresh: 6, detected: 2, refreshed: 2,
        items: [
          { guid: 'g1', name: '示例影片一', status: 'refreshed', reason: '展示图与当前源图/目标不一致（差异 45.0）' },
          { guid: 'g2', name: '示例影片二', status: 'refreshed', reason: '展示图与当前源图/目标不一致（差异 40.0）' },
        ],
      }),
    });
    await setScenario(fixture, { last_run: oldRun, syncing: false });
    await open();
    await page.getByText('已刷新 2 张确认旧图。').waitFor();
    assert.match(await counts.innerText(), /检测数\s*10/);
    assert.match(await counts.innerText(), /确认旧图\s*2/);
    assert.match(await counts.innerText(), /已刷新\s*2/);
    assert.match(await counts.innerText(), /失败\s*0/);
    assert.match(await counts.innerText(), /未能验证\s*0/);
    assert.match(await breakdown.innerText(), /正常压缩\s*6/);
    assert.equal(await panel.locator('.fnos-thumb-state').innerText(), '已刷新');
    assert.equal(await panel.getByRole('button', { name: '重试同步', exact: true }).count(), 0);
    await shot(page, size, 'refreshed', panel);

    // Start a sync: running state hides old audit counts, disables repeated submission and reuses the status poll.
    const newRun = runBase('run-new', {
      thumb_audit: audit({
        checked: 12, fresh: 9, detected: 1, refreshed: 1,
        items: [{ guid: 'g3', name: '示例影片三', status: 'refreshed', reason: '展示图与当前源图/目标不一致（差异 51.0）' }],
      }),
    });
    await setScenario(fixture,
      { last_run: oldRun, syncing: false, current_mode: null },
      { last_run: oldRun, syncing: true, current_mode: 'manual' });
    await page.getByRole('button', { name: /立即同步/ }).click();
    await page.getByRole('dialog').getByRole('button', { name: '确认同步' }).click();
    await panel.getByText(/正在同步并巡检缩略图/).waitFor();
    assert.equal(await counts.count(), 0, 'old audit counts disappear while the new round runs');
    assert.equal(await page.getByRole('button', { name: /同步中/ }).isDisabled(), true);
    assert.equal(await page.getByRole('button', { name: '全库同步', exact: true }).isDisabled(), true);
    assert.equal(await page.getByRole('button', { name: '试运行', exact: true }).isDisabled(), true);
    await page.evaluate(() => {
      const button = [...document.querySelectorAll('button')].find(item => item.textContent?.includes('同步中'));
      button.click();
    });
    const whileRunning = await fixtureCall(fixture, '/__fixture/state', {});
    assert.equal(whileRunning.runs.length, 1, 'duplicate submit while syncing/refreshing must not POST');
    await shot(page, size, 'running', panel);

    // The existing status query (1s while syncing) picks up the finished round; new counts replace old ones.
    await setScenario(fixture, { last_run: newRun, syncing: false, current_mode: null });
    await page.getByText('已刷新 1 张确认旧图。').waitFor({ timeout: 5000 });
    assert.match(await counts.innerText(), /检测数\s*12/);
    assert.match(await counts.innerText(), /确认旧图\s*1/);
    assert.match(await counts.innerText(), /已刷新\s*1/);
    assert.equal((await fixtureCall(fixture, '/__fixture/state', {})).runs.length, 1);
    await shot(page, size, 'new-round', panel);

    // Normal compression fresh round and a second unchanged round: zero stale/refreshed, no retry, no success reuse.
    const normalRun = runBase('run-normal', {
      thumb_audit: audit({
        checked: 4, fresh: 4,
        items: [{ guid: 'g4', name: '正常压缩影片', status: 'fresh', reason: '展示图与当前源图/目标一致' }],
      }),
    });
    await setScenario(fixture, { last_run: normalRun, syncing: false });
    await open();
    await page.getByText('本轮巡检完成，未发现旧缩略图（检查 4 部）。').waitFor();
    assert.match(await counts.innerText(), /确认旧图\s*0/);
    assert.match(await counts.innerText(), /已刷新\s*0/);
    assert.match(await breakdown.innerText(), /正常压缩\s*4/);
    assert.equal(await panel.getByRole('button', { name: '重试同步', exact: true }).count(), 0);
    await shot(page, size, 'normal', panel);

    // Failure round: explicit failure summary, counts and retry path.
    const failedRun = runBase('run-failed', {
      thumb_audit: audit({
        checked: 5, fresh: 1, detected: 2, refreshed: 0, failed: 2,
        items: [
          { guid: 'g5', name: '失败影片一', status: 'failed', reason: '刷新失败：数据库繁忙' },
          { guid: 'g6', name: '失败影片二', status: 'failed', reason: '刷新失败已达重试上限（3 次）：数据库繁忙' },
        ],
      }),
    });
    await setScenario(fixture, { last_run: failedRun, syncing: false });
    await open();
    await page.getByText(/本轮发现 2 张确认旧图，已刷新 0 张，2 张刷新失败；再次同步会自动重试。/).waitFor();
    assert.match(await counts.innerText(), /确认旧图\s*2/);
    assert.match(await counts.innerText(), /失败\s*2/);
    const retryButton = panel.getByRole('button', { name: '重试同步', exact: true });
    assert.equal(await retryButton.isEnabled(), true);
    assert.equal(await panel.getByText(/本轮巡检完成|未发现旧缩略图|已刷新 [1-9]\d* 张确认旧图/).count(), 0);
    await shot(page, size, 'failure', panel);

    // Keyboard retry opens the existing confirmation, and confirming starts exactly one new run.
    await setScenario(fixture,
      { last_run: failedRun, syncing: false },
      { last_run: failedRun, syncing: true, current_mode: 'manual' });
    await retryButton.focus();
    await page.keyboard.press('Enter');
    await page.getByRole('dialog').getByText('确认增量同步', { exact: true }).waitFor();
    await page.getByRole('dialog').getByRole('button', { name: '确认同步' }).click();
    await panel.getByText(/正在同步并巡检缩略图/).waitFor();
    await page.waitForTimeout(200);
    assert.equal((await fixtureCall(fixture, '/__fixture/state', {})).runs.length, 2, 'retry starts one sync and disables repeat');
    assert.equal(await counts.count(), 0, 'failed round counts are not reused while retry runs');

    // Permission / unreadable / concurrent-skip classification.
    const mixedRun = runBase('run-mixed', {
      thumb_audit: audit({
        checked: 8, fresh: 3, detected: 1, refreshed: 1, unverified: 4,
        items: [
          { guid: 'm1', name: '已刷新影片', status: 'refreshed', reason: '展示图与当前源图/目标不一致（差异 45.0）' },
          { guid: 'm2', name: '无权限影片', status: 'unverified', reason: '无法检测：展示图不可读（权限不足）：permission denied' },
          { guid: 'm3', name: '损坏图影片', status: 'unverified', reason: '无法检测：展示图无法解码：cannot identify image file' },
          { guid: 'm4', name: '差异不足影片', status: 'unverified', reason: '无法检测：目标 WebP 与源图差异不足以确证（10.0）' },
          { guid: 'm5', name: '并发影片', status: 'unverified', reason: '无法检测：展示图无法解码：[Errno 2] No such file or directory' },
        ],
      }),
    });
    await setScenario(fixture, { last_run: mixedRun, syncing: false });
    await open();
    await page.getByText('已刷新 1 张确认旧图，另有 4 项未能验证。').waitFor();
    assert.match(await breakdown.innerText(), /正常压缩\s*3/);
    assert.match(await breakdown.innerText(), /无权限\s*1/);
    assert.match(await breakdown.innerText(), /不可读\s*2/);
    assert.match(await breakdown.innerText(), /并发跳过\s*1/);
    assert.equal(await panel.locator('.fnos-thumb-state').innerText(), '未能全部验证');
    const details = panel.locator('details.fnos-thumb-items');
    await details.locator('summary').focus();
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.querySelector('.fnos-thumb-items')?.hasAttribute('open'));
    const itemList = panel.getByLabel('缩略图巡检明细');
    assert.match(await itemList.innerText(), /无权限影片[\s\S]*无权限/);
    assert.match(await itemList.innerText(), /损坏图影片[\s\S]*不可读/);
    assert.match(await itemList.innerText(), /并发影片[\s\S]*并发跳过/);
    await shot(page, size, 'categories', panel);

    // Unmounted cache in this round's result: explicit notice, config hints, counts visible, never success.
    const unavailable = panel.getByRole('alert').filter({ hasText: '当前环境无法检测旧缩略图' });
    const unmountedRun = runBase('run-unmounted', {
      thumb_audit: audit({
        checked: 3, unverified: 3, cache: unmountedCache,
        items: [
          { guid: 'u1', name: '影片一', status: 'unverified', reason: '无法检测：未挂载飞牛缩略图缓存目录' },
          { guid: 'u2', name: '影片二', status: 'unverified', reason: '无法检测：未挂载飞牛缩略图缓存目录' },
          { guid: 'u3', name: '影片三', status: 'unverified', reason: '无法检测：未挂载飞牛缩略图缓存目录' },
        ],
      }),
    });
    await setScenario(fixture, { last_run: unmountedRun, syncing: false });
    const unmountedStatus = await (await page.request.get(new URL('/api/fnos-bridge/status', fixture.url).href)).json();
    assert.equal(unmountedStatus.thumb_audit_status?.checked, 3);
    assert.equal(unmountedStatus.thumb_audit_status?.cache?.mounted, false);
    await setScenario(fixture, { last_run: unmountedRun, syncing: false });
    await open();
    await unavailable.waitFor();
    const roundUnavailable = await unavailable.innerText();
    assert.match(roundUnavailable, /当前环境无法检测旧缩略图/);
    assert.match(roundUnavailable, /\/trim\/cache/);
    assert.match(roundUnavailable, /JAVSP_FNOS_TRIM_CACHE_DIR/);
    assert.match(roundUnavailable, /接口/);
    assert.match(roundUnavailable, /只读缓存挂载/);
    assert.match(roundUnavailable, /\/trim\/cache（未找到）/);
    assert.match(await counts.innerText(), /检测数\s*3/);
    assert.match(await counts.innerText(), /未能验证\s*3/);
    assert.equal(await panel.locator('.fnos-thumb-state').innerText(), '无法检测');
    assert.equal(await panel.getByText(/本轮巡检完成|未发现旧缩略图|已刷新 [1-9]\d* 张确认旧图/).count(), 0);
    await shot(page, size, 'unavailable-round', panel);

    // Legacy record without thumb_audit never reports success or adds a live status.
    const legacyRun = runBase('run-legacy');
    await setScenario(fixture, { last_run: legacyRun, syncing: false });
    await open();
    await panel.getByText(/本轮同步记录没有缩略图巡检结果/).waitFor();
    assert.equal(await panel.getByRole('status').count(), 0);
    assert.equal(await panel.getByText(/本轮巡检完成|未发现旧缩略图|已刷新 [1-9]\d* 张确认旧图/).count(), 0);

    // Privacy mode: no artwork or raw image paths render, layout stays within the viewport.
    await setScenario(fixture, { last_run: oldRun, syncing: false });
    await open();
    const privacy = page.locator(size === 'mobile' ? '.mobile-header .privacy-toggle input' : '.sidebar .privacy-toggle input');
    await privacy.check();
    assert.equal(await panel.locator('img').count(), 0, 'audit panel never renders artwork');
    assert.equal(await panel.getByRole('heading', { name: '缩略图巡检', exact: true }).isVisible(), true);
    await shot(page, size, 'privacy', panel);
    await privacy.uncheck();

    assert.equal(nonExistingAuditRequests.length, 0, 'no new polling/query endpoint was added');
    assert.equal(statusRequests.length > 0, true, 'the existing status query is reused');
    assert.deepEqual(errors, []);
    console.log(`${size} ${dimensions[size].width}×${dimensions[size].height} 缩略图巡检通过（不可检测/旧图/正常/分类/失败重试/进行中防重/二次无变化/隐私/键盘）`);
  } finally {
    await page.close();
  }
}

(async () => {
  if (screenshots) await mkdir(screenshots, { recursive: true });
  const browser = await chromium.launch();
  let fixture;
  try {
    fixture = await startFixture();
    await verify(browser, fixture, 'desktop');
    await verify(browser, fixture, 'mobile');
  } finally {
    try { await browser.close(); }
    finally { await fixture?.stop(); }
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
