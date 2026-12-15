// Desktop and mobile component checks for the manual verification center.
// Run from frontend/: node tests/manual-verification.browser.cjs
const assert = require('node:assert/strict');
const path = require('node:path');
const { mkdir } = require('node:fs/promises');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');
const fixture = require('./manual-verification-fixture.cjs');

const root = path.resolve(__dirname, '../..');
const frontend = path.join(root, 'frontend');
const shots = path.join(root, 'docs/superpowers/reports/2026-12-13-manual-verification/shots-B');
const sizes = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const entry = '/tests/manual-verification-preview.html';

function session(id, scope, host, status, expiresIn) {
  return { id, scope, host, status, expires_at: Math.floor(Date.now() / 1000) + expiresIn };
}

async function startVite(api) {
  const viteModule = require.resolve('vite', { paths: [frontend] });
  const { createServer } = await import(pathToFileURL(viteModule));
  const vite = await createServer({
    root: frontend, configFile: false, esbuild: { jsx: 'automatic' },
    cacheDir: path.join(frontend, 'node_modules/.vite-manual-verification'),
    optimizeDeps: { entries: [entry.slice(1)] },
    server: {
      host: '127.0.0.1', port: 0, hmr: false,
      proxy: { '/api': { target: api.url, ws: true }, '/google-browser': api.url },
    },
  });
  await vite.listen();
  return { url: `http://127.0.0.1:${vite.httpServer.address().port}`, close: () => vite.close() };
}

async function control(api, pathname, body) {
  const response = await fetch(api.url + pathname, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body ?? {}),
  });
  assert(response.ok, `${pathname} -> ${response.status}`);
}

async function waitFor(predicate, message, timeout = 8000) {
  const start = Date.now();
  while (Date.now() - start < timeout) {
    if (await predicate()) return;
    await new Promise(resolve => setTimeout(resolve, 60));
  }
  throw Error(`timed out: ${message}`);
}

async function scene(api, sessions, fail = false) {
  await control(api, '/__reset');
  await control(api, '/__state', { sessions, fail });
}

async function open(browser, vite, size, role = 'admin') {
  const page = await browser.newPage({ viewport: sizes[size] });
  page.setDefaultTimeout(10000);
  page.setDefaultNavigationTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await page.goto(`${vite.url}${entry}?role=${role}`);
  await page.getByText('来源页面占位').waitFor();
  const badge = page.locator('.manual-verification-badge');
  const dialog = page.locator('dialog.manual-verification-dialog');
  const frame = page.locator('.manual-verification-screen iframe');
  const row = host => page.locator('.manual-verification-row').filter({ hasText: host });
  return { page, errors, badge, dialog, frame, row };
}

async function waitSockets(api, count, message = 'socket count') {
  await waitFor(() => api.state.activeSockets === count, `${message}: expected ${count}, got ${api.state.activeSockets}`);
}

async function framePath(page) {
  const src = await page.locator('.manual-verification-screen iframe').getAttribute('src');
  const url = new URL(src, 'http://preview.test');
  assert.equal(url.pathname, '/google-browser/vnc.html');
  return url.searchParams.get('path');
}

async function testCenter(browser, vite, api) {
  await scene(api, [
    session('session-A', 'task-a', 'javdb.test', 'waiting', 90),
    session('session-B', 'task-b', 'javbus.test', 'queued', 120),
    session('session-C', 'task-c', 'javdb.test', 'opening', 60),
  ]);
  const { page, errors, badge, dialog, frame, row } = await open(browser, vite, 'desktop');
  try {
    assert.equal(await badge.locator('strong').innerText(), '3');
    assert.equal(await page.locator('.manual-verification-row').first().isVisible(), false, 'closed panel shows no rows');
    assert.equal(await frame.count(), 0, 'no task selected means no desktop iframe');
    assert.equal(api.state.vncHeads, 0, 'no noVNC request before opening');
    await waitSockets(api, 0);

    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    assert.equal(await page.locator('.manual-verification-row').count(), 3, 'concurrent sessions stay separate');
    assert.match(await row('javdb.test').first().locator('time').innerText(), /^\d{2}:\d{2}$/);
    assert.match(await row('javbus.test').locator('.manual-verification-phase').innerText(), /排队中/);
    assert.equal(await row('javdb.test').first().innerText().then(text => text.includes('刮削来源 JavDB')), true, 'C/D label is shown');
    await frame.waitFor({ state: 'visible' });
    assert.equal(await framePath(page), '/api/manual-browser/session-A/desktop');
    assert.equal(await page.locator('iframe').count(), 1, 'exactly one desktop at a time');
    await waitSockets(api, 1, 'one WebSocket for the selected waiting session');
    assert.equal(api.state.socketPaths.at(-1), '/api/manual-browser/session-A/desktop');

    await row('javbus.test').getByRole('button', { name: '查看' }).click();
    await waitSockets(api, 0, 'selecting a queued session closes the previous desktop');
    assert.equal(await frame.count(), 0);
    assert.match(await page.locator('.manual-verification-placeholder').innerText(), /排队中/);

    await row('javdb.test').first().getByRole('button', { name: '打开验证' }).click();
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1);
    assert.equal(await page.locator('iframe').count(), 1);
    await page.screenshot({ path: path.join(shots, 'desktop-center.png'), animations: 'disabled' });

    await page.getByRole('button', { name: '最小化' }).click();
    await dialog.waitFor({ state: 'hidden' });
    await waitSockets(api, 0, 'minimizing disconnects the desktop');
    assert.equal(await frame.count(), 0);
    assert.equal(api.state.deletes.length, 0, 'closing the panel never cancels');
    assert.equal(await badge.locator('strong').innerText(), '3', 'minimized sessions remain');

    await page.waitForTimeout(120);
    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1, 'reopening reconnects the selected session');
    assert.equal(await framePath(page), '/api/manual-browser/session-A/desktop');

    await page.goBack();
    await dialog.waitFor({ state: 'hidden' });
    await waitSockets(api, 0, 'browser Back closes the panel');
    assert.equal(api.state.deletes.length, 0);

    await page.waitForTimeout(120);
    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    await frame.waitFor({ state: 'visible' });
    await page.reload();
    await dialog.waitFor({ state: 'visible' });
    await page.locator('.manual-verification-screen iframe').waitFor({ state: 'visible' });
    assert.equal(await framePath(page), '/api/manual-browser/session-A/desktop', 'reload restores the selected waiting session');
    await waitSockets(api, 1);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function testSkipAndEntry(browser, vite, api) {
  await scene(api, [
    session('session-A', 'task-a', 'javdb.test', 'waiting', 90),
    session('session-B', 'task-b', 'javbus.test', 'waiting', 90),
  ]);
  const { page, errors, dialog, frame, row } = await open(browser, vite, 'desktop');
  try {
    const entry = page.getByRole('button', { name: /刮削来源 JavDB/ });
    await entry.waitFor();
    assert.equal(await page.getByRole('button', { name: /刮削来源 JavDB/ }).count(), 1);
    await entry.click();
    await dialog.waitFor({ state: 'visible' });
    await frame.waitFor({ state: 'visible' });
    assert.equal(await framePath(page), '/api/manual-browser/session-A/desktop', 'scope selects its own session');
    await waitSockets(api, 1);

    await row('javbus.test').getByRole('button', { name: /跳过/ }).click();
    await row('javbus.test').getByRole('button', { name: '确认跳过' }).click();
    await waitFor(() => api.state.deletes.includes('session-B'), 'skip sends DELETE for the chosen session');
    await row('javbus.test').waitFor({ state: 'detached' });
    assert.deepEqual(api.state.deletes, ['session-B'], 'skip affects exactly one source');
    assert.equal(await row('javdb.test').count(), 1, 'other waiting session survives');
    assert.equal(await framePath(page), '/api/manual-browser/session-A/desktop');
    await waitSockets(api, 1, 'skipping another session does not drop the open desktop');

    await page.getByRole('button', { name: '最小化' }).click();
    await dialog.waitFor({ state: 'hidden' });
    assert.deepEqual(api.state.deletes, ['session-B'], 'minimize is not cancel');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function testEventOpen(browser, vite, api) {
  await scene(api, [
    session('session-A', 'task-a', 'javdb.test', 'waiting', 90),
    session('session-B', 'task-b', 'javbus.test', 'waiting', 90),
  ]);
  const { page, errors, dialog, frame } = await open(browser, vite, 'desktop');
  try {
    await page.evaluate(() => window.dispatchEvent(new CustomEvent('javsp:manual-verification:open', {
      detail: { session_id: 'session-B' },
    })));
    await dialog.waitFor({ state: 'visible' });
    await frame.waitFor({ state: 'visible' });
    assert.equal(await framePath(page), '/api/manual-browser/session-B/desktop', 'C event selects its session');
    await waitSockets(api, 1);

    await page.evaluate(() => window.dispatchEvent(new CustomEvent('javsp:manual-verification:open', {
      detail: { session_id: 'bad/id' },
    })));
    await page.waitForTimeout(200);
    assert.equal(await framePath(page), '/api/manual-browser/session-B/desktop', 'invalid event ids are ignored');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function testExpiryFailureAndIdle(browser, vite, api) {
  await scene(api, [session('session-E', 'task-e', 'javdb.test', 'waiting', 2)]);
  const { page, errors, badge, dialog, frame, row } = await open(browser, vite, 'desktop');
  try {
    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1);
    await waitFor(async () => (await row('javdb.test').locator('.manual-verification-phase').innerText()) === '已过期', 'expired phase');
    await waitSockets(api, 0, 'expired session drops the desktop');
    assert.equal(await frame.count(), 0);
    assert.equal(await badge.locator('strong').innerText(), '0', 'expired work leaves the badge count');

    await control(api, '/__state', { sessions: [] });
    await page.getByText('已过期，原操作按超时处理').waitFor();
    assert.equal(await page.locator('.manual-verification-events li').count(), 1);

    await control(api, '/__state', { fail: true });
    await page.getByRole('button', { name: '刷新' }).click();
    await page.getByRole('alert').filter({ hasText: '状态刷新失败' }).waitFor();
    await control(api, '/__state', { fail: false });
    await page.getByRole('alert').getByRole('button', { name: '重试' }).click();
    await page.getByRole('alert').filter({ hasText: '状态刷新失败' }).waitFor({ state: 'hidden' });
    assert.equal(await page.locator('.manual-verification-row').count(), 0, 'empty queue has no session rows');
    assert.equal(await page.getByText('已过期，原操作按超时处理').count(), 1);
    assert.equal(await frame.count(), 0, 'empty queue keeps the desktop closed');

    await scene(api, []);
    await page.reload();
    await page.getByText('来源页面占位').waitFor();
    await page.waitForTimeout(800);
    assert.equal(await page.locator('.manual-verification-badge').count(), 0, 'nothing pending, no badge');
    assert.equal(await page.locator('iframe').count(), 0);
    assert.equal(api.state.vncHeads, 0, 'empty queue never requests noVNC');
    assert.equal(api.state.upgrades, 0, 'empty queue never opens a desktop socket');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function testManualControls(browser, vite, api) {
  const now = Math.floor(Date.now() / 1000);
  await scene(api, [{ id: 'session-O', scope: 'task-a', host: 'javdb.test', status: 'opening',
    phase: 'opening', viewable: true, needs_interaction: false, expires_at: now + 80 }]);
  const { page, errors, badge, dialog, frame, row } = await open(browser, vite, 'desktop');
  try {
    await page.waitForTimeout(500);
    assert.equal(await dialog.isVisible().catch(() => false), false,
      'a quick auto-resolving challenge stays opening and never auto-prompts');
    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    const openingRow = row('javdb.test').first();
    await openingRow.getByRole('button', { name: '刷新页面' }).waitFor();
    await openingRow.getByRole('button', { name: '继续等待' }).waitFor();
    await openingRow.getByRole('button', { name: /跳过/ }).waitFor();

    await scene(api, [
      { id: 'session-W', scope: 'task-a', host: 'f101w.test', status: 'waiting', phase: 'waiting',
        viewable: true, needs_interaction: true, expires_at: now + 90 },
      { id: 'session-Q', scope: 'task-b', host: 'javdb.test', status: 'opening', phase: 'opening',
        viewable: true, needs_interaction: false, expires_at: now + 80 },
      { id: 'session-F', scope: 'task-c', host: 'javbus.test', status: 'failed', phase: 'failed',
        terminal_reason: 'stalled', viewable: false, needs_interaction: false, expires_at: now + 60 },
    ]);
    await page.reload();
    await page.getByText('来源页面占位').waitFor();
    await dialog.waitFor({ state: 'visible' });
    const sustained = row('f101w.test');
    assert.match(await sustained.locator('.manual-verification-phase').innerText(), /等待手动验证/,
      'sustained challenge is presented as explicit manual verification');
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1, 'sustained challenge exposes the live desktop');
    assert.equal(await row('javbus.test').getByRole('button', { name: /刷新页面|继续等待|跳过/ }).count(), 0,
      'terminal sessions never show operator controls');

    await sustained.getByRole('button', { name: '刷新页面' }).click();
    await sustained.getByRole('button', { name: '刷新中…' }).waitFor();
    await waitFor(() => api.state.refreshes.includes('session-W'), 'refresh posts for the chosen session');
    await page.getByRole('status').filter({ hasText: '已请求刷新' }).waitFor();

    const before = await sustained.locator('time').innerText();
    await sustained.getByRole('button', { name: '继续等待' }).click();
    await waitFor(() => api.state.extends.includes('session-W'), 'extend posts for the chosen session');
    await page.getByRole('status').filter({ hasText: /已延长.*当前剩余/ }).waitFor();
    const after = await sustained.locator('time').innerText();
    assert.notEqual(after, before, 'extend refreshes the remaining budget');

    await sustained.getByRole('button', { name: /跳过/ }).click();
    await sustained.getByRole('button', { name: '确认跳过' }).click();
    await waitFor(() => api.state.deletes.includes('session-W'), 'skip deletes the chosen session');
    await row('f101w.test').waitFor({ state: 'detached' });
    await page.getByRole('status').filter({ hasText: '已跳过' }).waitFor();
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function testNonAdmin(browser, vite, api) {
  await scene(api, [session('session-A', 'task-a', 'javdb.test', 'waiting', 90)]);
  const { page, errors, badge, frame } = await open(browser, vite, 'desktop', 'operator');
  try {
    await page.waitForTimeout(900);
    assert.equal(await badge.count(), 0, 'non-admin sees no badge');
    assert.equal(await page.locator('dialog.manual-verification-dialog').count(), 0);
    assert.equal(await frame.count(), 0);
    assert.equal(api.state.requests.filter(item => item.path === '/api/manual-browser').length, 0, 'non-admin never queries sessions');
    assert.equal(api.state.vncHeads, 0);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function testMobile(browser, vite, api) {
  await scene(api, [session('session-M', 'task-m', 'javdb.test', 'waiting', 90)]);
  const { page, errors, badge, dialog, frame } = await open(browser, vite, 'mobile');
  try {
    const badgeBox = await badge.boundingBox();
    assert.ok(badgeBox && badgeBox.x >= 0 && badgeBox.x + badgeBox.width <= sizes.mobile.width, 'badge fits the phone');
    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    const box = await dialog.boundingBox();
    assert.ok(box && Math.round(box.width) === sizes.mobile.width, `full-width dialog, got ${box?.width}`);
    assert.ok(box.height <= sizes.mobile.height, 'dialog fits the viewport');
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), sizes.mobile.width, 'no horizontal overflow');
    await frame.waitFor({ state: 'visible' });
    await page.frameLocator('.manual-verification-screen iframe').getByText('模拟远程浏览器桌面').waitFor();
    await page.screenshot({ path: path.join(shots, 'mobile-center.png'), animations: 'disabled' });
    await page.goBack();
    await dialog.waitFor({ state: 'hidden' });
    assert.equal(api.state.deletes.length, 0, 'phone back does not cancel');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function main() {
  await mkdir(shots, { recursive: true });
  const api = await fixture.start();
  const vite = await startVite(api);
  const browser = await chromium.launch();
  try {
    await testCenter(browser, vite, api);
    await testSkipAndEntry(browser, vite, api);
    await testEventOpen(browser, vite, api);
    await testExpiryFailureAndIdle(browser, vite, api);
    await testManualControls(browser, vite, api);
    await testNonAdmin(browser, vite, api);
    await testMobile(browser, vite, api);
    console.log('manual verification browser checks: 7 groups passed');
  } finally {
    await browser.close();
    await vite.close();
    await api.close();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });