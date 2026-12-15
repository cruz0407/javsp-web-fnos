// Desktop/mobile checks for v2 phases, needs_interaction/viewable, real first
// frame, shared single viewer and backend terminal reasons.
// Run from frontend/: node tests/171-f-desktop.browser.cjs
const assert = require('node:assert/strict');
const path = require('node:path');
const { mkdir } = require('node:fs/promises');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');
const fixture = require('./171-f-desktop-fixture.cjs');

const root = path.resolve(__dirname, '../..');
const frontend = path.join(root, 'frontend');
const shots = path.join(root, 'docs/previews/171-F');
const sizes = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const entry = '/tests/171-f-desktop-preview.html';

function session(id, overrides = {}) {
  return {
    id, scope: 'task-preview', host: 'javdb.test', status: 'waiting',
    expires_at: Math.floor(Date.now() / 1000) + 300,
    phase: 'waiting', viewable: true, needs_interaction: false, ...overrides,
  };
}

async function startVite(api) {
  const viteModule = require.resolve('vite', { paths: [frontend] });
  const { createServer } = await import(pathToFileURL(viteModule));
  const vite = await createServer({
    root: frontend, configFile: false, esbuild: { jsx: 'automatic' },
    cacheDir: path.join(frontend, 'node_modules/.vite-171-f-desktop'),
    optimizeDeps: { entries: [entry.slice(1)] },
    server: {
      host: '127.0.0.1', port: 0, hmr: false,
      proxy: { '/api': { target: api.url, ws: true }, '/google-browser': api.url, '/__frame': api.url },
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

async function scene(api, sessions, extra = {}) {
  await control(api, '/__reset');
  await control(api, '/__state', { sessions, ...extra });
}

async function waitFor(predicate, message, timeout = 10000) {
  const started = Date.now();
  while (Date.now() - started < timeout) {
    if (await predicate()) return;
    await new Promise(resolve => setTimeout(resolve, 60));
  }
  throw Error(`timed out: ${message}`);
}

async function open(browser, vite, size = 'desktop', options = {}) {
  const context = options.context ?? await browser.newContext({ viewport: sizes[size] });
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  if (options.openKey) await page.addInitScript(() => localStorage.setItem('javsp-web.manual-verification.open', '1'));
  await page.goto(`${vite.url}${entry}`);
  await page.getByText('任务页面占位').waitFor();
  const badge = page.locator('.manual-verification-badge');
  const dialog = page.locator('dialog.manual-verification-dialog');
  const frame = page.locator('.manual-verification-screen iframe');
  const row = host => page.locator('.manual-verification-row').filter({ hasText: host });
  return { context, page, errors, badge, dialog, frame, row };
}

async function waitSockets(api, count, message = 'socket count') {
  await waitFor(() => api.state.activeSockets === count, `${message}: expected ${count}, got ${api.state.activeSockets}`);
}

async function testPhasesAutoPromptAndFirstFrame(browser, vite, api) {
  await scene(api, [
    session('session-queued', { phase: 'queued', status: 'queued', viewable: false, needs_interaction: false }),
    session('session-opening', { phase: 'opening', status: 'opening', viewable: false, needs_interaction: false }),
  ]);
  const { context, page, errors, badge, dialog, frame, row } = await open(browser, vite);
  try {
    await badge.waitFor();
    assert.equal(await dialog.isVisible().catch(() => false), false,
      'queued/opening sessions do not auto-open the center');
    assert.equal(await frame.count(), 0, 'no desktop iframe before explicit view');
    assert.equal(api.state.vncHeads, 0, 'no noVNC probe without a viewable session');
    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    // Explicitly inspecting a non-viewable session never shows a fake desktop.
    await row('javdb.test').filter({ hasText: /排队中|正在打开浏览器/ }).first()
      .getByRole('button', { name: /查看/ }).click();
    assert.equal(await frame.count(), 0, 'non-viewable session never mounts a viewer');
    await waitSockets(api, 0);
    assert.match(await page.locator('.manual-verification-placeholder').innerText(), /排队中|正在打开浏览器|加载/);

    // A viewable session opens explicitly even when interaction is not required.
    await control(api, '/__state', { sessions: [
      session('session-view', { phase: 'opening', status: 'opening', viewable: true, needs_interaction: false }),
    ] });
    await waitFor(async () => await page.locator('.manual-verification-row').count() === 1, 'session list refreshes');
    await row('javdb.test').getByRole('button', { name: /查看|打开验证/ }).click();
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1);
    // iframe onLoad fires immediately, but no canvas pixel exists yet.
    await page.waitForTimeout(700);
    assert.equal(await page.locator('.manual-verification-screen').getAttribute('data-desktop-state'), 'waiting-frame',
      'iframe load is not mistaken for a real first frame');
    await page.getByText('等待首帧').waitFor();
    await control(api, '/__state', { draw: true });
    await waitFor(async () => await page.locator('.manual-verification-screen').getAttribute('data-desktop-state') === 'ready',
      'first frame is detected only after pixels are painted');
    assert.equal(await frame.count(), 1);

    // A backend needs_interaction=true session pops the center without user action.
    await control(api, '/__state', { sessions: [
      session('session-needs', { phase: 'waiting', viewable: true, needs_interaction: true }),
    ] });
    await page.getByRole('button', { name: '最小化' }).click().catch(() => {});
    await dialog.waitFor({ state: 'hidden' });
    // Drop the old session and deliver a fresh explicit needs_interaction session.
    await control(api, '/__state', { sessions: [] });
    await page.waitForTimeout(200);
    await control(api, '/__state', { sessions: [
      session('session-needs-2', { phase: 'waiting', viewable: true, needs_interaction: true }),
    ] });
    await dialog.waitFor({ state: 'visible' });
    assert.deepEqual(errors, []);
    await page.screenshot({ path: path.join(shots, 'desktop-phase-first-frame.png'), animations: 'disabled' });
  } finally {
    await context.close();
  }
}

async function testFirstFrameMobile(browser, vite, api) {
  await scene(api, [session('session-mobile', { phase: 'waiting', viewable: true, needs_interaction: false })], { draw: false });
  const { context, page, errors, badge, dialog, frame } = await open(browser, vite, 'mobile');
  try {
    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    await page.locator('.manual-verification-row').getByRole('button', { name: /打开验证|查看/ }).click();
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1);
    await page.waitForTimeout(600);
    assert.equal(await page.locator('.manual-verification-screen').getAttribute('data-desktop-state'), 'waiting-frame');
    await control(api, '/__state', { draw: true });
    await waitFor(async () => await page.locator('.manual-verification-screen').getAttribute('data-desktop-state') === 'ready',
      'mobile first frame');
    await page.screenshot({ path: path.join(shots, 'mobile-first-frame.png'), animations: 'disabled' });
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

async function testTwoTabsSingleViewer(browser, vite, api) {
  await scene(api, [
    session('session-A', { phase: 'waiting', viewable: true, needs_interaction: false }),
    session('session-B', { phase: 'waiting', viewable: true, needs_interaction: false }),
  ], { draw: true });
  const context = await browser.newContext({ viewport: sizes.desktop });
  const first = await open(browser, vite, 'desktop', { context });
  try {
    await first.badge.click();
    await first.dialog.waitFor({ state: 'visible' });
    await first.page.locator('.manual-verification-row').filter({ hasText: 'javdb.test' }).first()
      .getByRole('button', { name: /打开验证|查看/ }).click();
    await first.frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1);
    const firstPath = api.state.socketPaths.at(-1);

    const second = await open(browser, vite, 'desktop', { context });
    await second.badge.click();
    await second.dialog.waitFor({ state: 'visible' });
    await second.page.locator('.manual-verification-row').filter({ hasText: 'javdb.test' }).first()
      .getByRole('button', { name: /打开验证|查看/ }).click();
    await second.frame.waitFor({ state: 'visible' });
    await waitFor(async () => await first.frame.count() === 0, 'the older tab releases its viewer');
    await waitSockets(api, 1, 'two tabs never hold two desktop sockets');
    assert.equal(api.state.socketPaths.at(-1), firstPath, 'the same session reconnects on one socket');
    await first.page.getByText(/其他标签|另一标签|已被接管/).first().waitFor();
    await second.page.screenshot({ path: path.join(shots, 'desktop-two-tabs.png'), animations: 'disabled' });
    assert.deepEqual(first.errors, []);
    assert.deepEqual(second.errors, []);
    await second.page.close();
  } finally {
    await context.close();
  }
}

async function testSharedCenterAndTaskViewer(browser, vite, api) {
  await scene(api, [
    session('session-task', { scope: 'task-preview', phase: 'waiting', viewable: true, needs_interaction: false }),
  ], { draw: true });
  const { context, page, errors, badge, dialog, frame } = await open(browser, vite);
  try {
    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    await page.locator('.manual-verification-row').getByRole('button', { name: /打开验证|查看/ }).click();
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1);
    const centerPath = await frame.getAttribute('src');
    // Closing the center disconnects only the viewer; the task panel reuses the
    // same shared component and one connection instead of opening a second one.
    await page.getByRole('button', { name: '最小化' }).click();
    await dialog.waitFor({ state: 'hidden' });
    await waitSockets(api, 0, 'minimizing disconnects the viewer');
    assert.equal(await frame.count(), 0);
    assert.deepEqual(api.state.deletes, [], 'minimizing never cancels the backend session');
    const taskButton = page.locator('.manual-verify').getByRole('button', { name: '打开验证窗口' });
    await taskButton.click();
    await page.locator('dialog.manual-verify-dialog').waitFor({ state: 'visible' });
    await waitFor(async () => await page.locator('dialog.manual-verify-dialog .manual-verification-screen iframe').count() === 1,
      'the task panel mounts the shared viewer');
    await page.locator('dialog.manual-verify-dialog .manual-verification-screen[data-desktop-state="waiting-frame"], dialog.manual-verify-dialog .manual-verification-screen[data-desktop-state="ready"]').first().waitFor();
    await waitSockets(api, 1);
    assert.equal(await page.locator('iframe').count(), 1, 'only one viewer iframe exists');
    assert.equal(await page.locator('dialog.manual-verify-dialog .manual-verification-screen iframe').getAttribute('src'), centerPath,
      'both entries point at the same session viewer');
    // Reconnect rebuilds the viewer without cancelling the session.
    const upgradesBefore = api.state.upgrades;
    await page.locator('dialog.manual-verify-dialog').getByRole('button', { name: '重连' }).click();
    await waitFor(() => api.state.upgrades > upgradesBefore, 'reconnect rebuilds the viewer socket');
    await waitSockets(api, 1);
    assert.deepEqual(api.state.deletes, [], 'reconnecting never cancels the backend session');
    await page.screenshot({ path: path.join(shots, 'desktop-shared-viewer.png'), animations: 'disabled' });
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

async function testDesktopFailureAndRetry(browser, vite, api) {
  await scene(api, [session('session-opening-live', {
    phase: 'opening', status: 'opening', viewable: true, needs_interaction: false,
  })], { fail: true });
  const { context, page, errors, badge, dialog, frame } = await open(browser, vite);
  try {
    await badge.click();
    await dialog.waitFor({ state: 'visible' });
    // Opening sessions that own the desktop open the viewer without waiting for
    // a click, and an unavailable noVNC page is shown as a desktop failure.
    await page.locator('.manual-verification-row').getByRole('button', { name: /查看|打开验证/ }).click();
    await frame.waitFor({ state: 'visible' });
    await page.locator('.manual-verification-desktop-failure[data-desktop-state="failed"]').waitFor();
    assert.match(await page.locator('.manual-verification-desktop-failure').innerText(),
      /远程桌面连接失败.*可重连/);
    assert.deepEqual(api.state.deletes, [], 'desktop failure never cancels the session');
    // Retrying the viewer recovers without deleting the backend session.
    await control(api, '/__state', { fail: false });
    await page.getByRole('button', { name: '重连桌面' }).click();
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1);
    await waitFor(async () => await page.locator('.manual-verification-screen').getAttribute('data-desktop-state') === 'waiting-frame',
      'viewer waits for a frame after the first reconnect');
    // A disconnect before the first frame is a desktop failure, not a site stall.
    await control(api, '/__state', { drop: true });
    await page.getByRole('button', { name: '重连', exact: true }).click();
    await page.locator('.manual-verification-desktop-failure[data-desktop-state="failed"]').waitFor();
    assert.match(await page.locator('.manual-verification-desktop-failure').innerText(), /连接|断开/);
    assert.deepEqual(api.state.deletes, [], 'premature close never cancels the session');
    // The operator can retry again and reach a real painted frame.
    await control(api, '/__state', { drop: false, draw: false });
    await page.getByRole('button', { name: '重连桌面' }).click();
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1);
    await waitFor(async () => await page.locator('.manual-verification-screen').getAttribute('data-desktop-state') === 'waiting-frame',
      'viewer waits for a frame after the second reconnect');
    await control(api, '/__state', { draw: true });
    await waitFor(async () => await page.locator('.manual-verification-screen').getAttribute('data-desktop-state') === 'ready',
      'viewer recovers to a real first frame after desktop failures');
    // A live disconnect after the first frame still surfaces as a failure and
    // can reconnect without cancelling the backend session.
    await control(api, '/__state', { killSockets: true });
    await page.locator('.manual-verification-desktop-failure[data-desktop-state="failed"]').waitFor();
    assert.deepEqual(api.state.deletes, [], 'disconnect after ready never cancels the session');
    await control(api, '/__state', { draw: true });
    await page.getByRole('button', { name: '重连桌面' }).click();
    await frame.waitFor({ state: 'visible' });
    await waitSockets(api, 1);
    await waitFor(async () => await page.locator('.manual-verification-screen').getAttribute('data-desktop-state') === 'ready',
      'viewer recovers after a post-frame disconnect');
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

async function testTerminalReasonNotDisappearance(browser, vite, api) {
  await scene(api, [session('session-T', { phase: 'waiting', viewable: true, needs_interaction: true })]);
  const { context, page, errors, badge, dialog } = await open(browser, vite);
  try {
    await dialog.waitFor({ state: 'visible' });
    const running = session('session-D', { phase: 'waiting', viewable: true, needs_interaction: false });
    await control(api, '/__state', { sessions: [running] });
    await page.getByRole('button', { name: '最小化' }).click().catch(() => {});
    await dialog.waitFor({ state: 'hidden' });
    // A row vanishing without any backend terminal reason is not labelled ended.
    await control(api, '/__state', { sessions: [] });
    await page.waitForTimeout(700);
    assert.equal(await page.locator('.manual-verification-events li').count(), 0,
      'disappearance alone must not invent a terminal event');
    // A backend terminal row carries its reason and is shown.
    await control(api, '/__state', { sessions: [
      session('session-failed', { phase: 'failed', viewable: false, needs_interaction: false,
        terminal_reason: 'stalled', terminal_at: Math.floor(Date.now() / 1000) }),
    ] });
    await page.locator('.manual-verification-badge').click();
    await dialog.waitFor({ state: 'visible' });
    await page.locator('.manual-verification-events li').waitFor();
    const events = await page.locator('.manual-verification-events').innerText();
    assert.match(events, /站点长时间停在验证页/);
    const countBefore = await page.locator('.manual-verification-events li').count();
    await control(api, '/__state', { sessions: [] });
    await page.waitForTimeout(700);
    assert.equal(await page.locator('.manual-verification-events li').count(), countBefore,
      'the terminal row disappearing adds no guessed ended event');
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

(async () => {
  await mkdir(shots, { recursive: true });
  const api = await fixture.start();
  const vite = await startVite(api);
  const browser = await chromium.launch();
  try {
    await testPhasesAutoPromptAndFirstFrame(browser, vite, api);
    await testFirstFrameMobile(browser, vite, api);
    await testTwoTabsSingleViewer(browser, vite, api);
    await testSharedCenterAndTaskViewer(browser, vite, api);
    await testDesktopFailureAndRetry(browser, vite, api);
    await testTerminalReasonNotDisappearance(browser, vite, api);
    console.log('171-F desktop phases, first frame, shared viewer and terminal test passed');
  } finally {
    await browser.close();
    await vite.close();
    await api.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
