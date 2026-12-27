// Real-browser regression for the discovery verification prompt: distinguishes
// the automatic session state from the manual entry and the actual manual
// prompt dialog on both reported sources (MissAV + JavDB) and the JavLibrary
// control, using local sanitized fixtures only.
// Run from frontend/: node tests/discovery-verify-prompt.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { existsSync } = require('node:fs');
const { mkdir } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/discovery-verify-prompt');
const viewport = { width: 1440, height: 900 };

const BOARDS = {
  more_hot: { period: 'daily', old: 'OLDM-001', fresh: 'NEWM-001', paged: true },
  javdb: { period: 'weekly', old: 'CACHE-001', fresh: 'NEWJ-001', paged: false },
  javlibrary_top: { period: 'monthly', old: 'OLDL-001', fresh: 'NEWL-001', paged: true },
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

async function start(port, source, mode) {
  const configured = process.env.PYTHON?.trim();
  const python = configured && existsSync(configured) ? configured : 'python';
  const handle = spawn(python, ['tests/discovery_verify_prompt_fixture.py', '--port', String(port),
    '--source', source, '--mode', mode], { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let output = '';
  let spawnError;
  handle.once('error', error => { spawnError = error; });
  handle.stdout.setEncoding('utf8').on('data', data => { output += data; });
  handle.stderr.setEncoding('utf8').on('data', data => { output += data; });
  for (let attempt = 0; attempt < 300; attempt++) {
    if (spawnError) throw spawnError;
    if ((await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
      return { url: `http://127.0.0.1:${port}`, stop: () => handle.kill() };
    }
    if (handle.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  handle.kill();
  throw Error(`Fixture did not start: ${output}`);
}

async function previewState(server) {
  const response = await fetch(`${server.url}/__preview/state`);
  assert(response.ok, `/__preview/state -> ${response.status}`);
  return response.json();
}

async function waitFor(predicate, message, timeout = 15000) {
  const started = Date.now();
  while (Date.now() - started < timeout) {
    if (await predicate()) return;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  throw Error(`timed out: ${message}`);
}

async function login(page, server, source, expected) {
  const board = BOARDS[source];
  await page.goto(`${server.url}/next#/discover?source=${source}&period=${board.period}`);
  await page.getByLabel('用户名').fill('preview-admin');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByText(expected ?? board.old, { exact: false }).first().waitFor();
}

async function centerOpen(page) {
  return page.locator('.manual-verification-dialog').isVisible().catch(() => false);
}

async function noManualEntry(page) {
  assert.equal(await page.getByRole('button', { name: '在验证中心打开' }).count(), 0,
    'an automatic session must not offer the manual entry while it is opening');
  assert.equal(await centerOpen(page), false,
    'an automatic session must not pop the verification center open');
}

async function refreshBoard(page) {
  await page.getByRole('button', { name: /更新榜单/ }).click();
}

async function confirmRefresh(page, server, cancelFirst = false) {
  await refreshBoard(page);
  const confirm = page.getByRole('button', { name: '确认启动' });
  await confirm.waitFor();
  assert.equal((await previewState(server)).scopes.length, 0);
  await noManualEntry(page);
  if (cancelFirst) {
    await page.getByRole('button', { name: '取消', exact: true }).click();
    await page.getByText('未启动手动验证').waitFor();
    assert.equal((await previewState(server)).scopes.length, 0);
    await page.getByRole('button', { name: '人工接管验证' }).click();
  }
  await confirm.click();
}

// The confirmed session is opening (viewable=true, needs_interaction=false):
// progress + cancel only, repeated refresh joins one session, cancel is honest.
async function verifyAutoOpening(browser, server, source, name) {
  const board = BOARDS[source];
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, source);
    // A plain read of the aged cache reports the real challenge with the old board.
    await page.locator('.rank-verification-inline').waitFor();
    await page.getByRole('button', { name: '人工接管验证' }).waitFor();
    assert.equal((await previewState(server)).scopes.length, 0, 'a plain read starts no browser session');

    await confirmRefresh(page, server, true);
    await page.getByText('正在连接远程浏览器').waitFor();
    await waitFor(async () => (await previewState(server)).scopes.length === 1, 'the automatic session started');
    await noManualEntry(page);
    assert.equal(await page.locator('.verification-notice').count(), 0,
      'a cached board keeps the compact inline entry, never the blocking notice');
    await page.getByRole('button', { name: '取消验证' }).waitFor();
    await page.getByText(board.old, { exact: false }).first().waitFor();

    // A second refresh during opening joins the same session instead of creating another.
    await refreshBoard(page);
    await page.waitForTimeout(700);
    assert.equal((await previewState(server)).scopes.length, 1, 'repeated refresh resolves to one session');
    await noManualEntry(page);

    await page.getByRole('button', { name: '取消验证' }).click();
    await page.getByText('验证已取消，旧榜单保持不变。').waitFor();
    await waitFor(async () => (await previewState(server)).cancels.length === 1, 'cancel reached the browser');
    assert.equal(await page.getByRole('button', { name: '取消验证' }).count(), 0);
    assert.equal(await centerOpen(page), false);
    await page.getByText(board.old, { exact: false }).first().waitFor();
    await page.screenshot({ path: path.join(shots, `${name}-auto-opening-cancelled.png`), animations: 'disabled' });
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

// The automatic session ends with the browser timeout: show the timeout
// honestly, keep the old board and still offer the manual path.
async function verifyAutoTimeout(browser, server, source, name) {
  const board = BOARDS[source];
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, source);
    await confirmRefresh(page, server);
    await page.getByText('验证等待超时，旧榜单保持不变。').waitFor({ timeout: 15000 });
    assert.equal(await page.getByText('正在自动尝试通过').count(), 0,
      'the timeout must not keep claiming the automatic attempt is running');
    assert.equal(await page.getByRole('button', { name: '重新验证' }).count(), 1);
    await noManualEntry(page);
    await page.getByText(board.old, { exact: false }).first().waitFor();
    assert.equal((await previewState(server)).scopes.length, 1, 'one automatic session for one refresh');
    await page.screenshot({ path: path.join(shots, `${name}-auto-timeout.png`), animations: 'disabled' });
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

// The automatic session restores the verified board: JavDB replaces the whole
// board, paged sources publish the verified first-page snapshot beside the old board.
async function verifyAutoRestore(browser, server, source, name) {
  const board = BOARDS[source];
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, source);
    await confirmRefresh(page, server);
    await page.getByText('正在连接远程浏览器').waitFor();
    await noManualEntry(page);
    if (board.paged) {
      await page.getByText('本轮验证榜单已写入首页快照', { exact: false }).waitFor({ timeout: 20000 });
      assert.equal(await page.getByRole('button', { name: '在验证中心打开' }).count(), 0);
      await page.getByRole('button', { name: '查看本轮首页快照' }).click();
      await page.getByText(board.fresh, { exact: false }).first().waitFor();
      await page.getByText('人工验证恢复 · 首页快照', { exact: false }).waitFor();
    } else {
      await page.getByText(board.fresh, { exact: false }).first().waitFor({ timeout: 20000 });
      await page.getByText(board.old, { exact: false }).first().waitFor({ state: 'detached' });
    }
    assert.equal(await page.locator('.rank-verification-inline').count(), 0,
      'the recovered round clears the verification prompt');
    assert.equal(await page.getByRole('button', { name: '取消验证' }).count(), 0);
    assert.equal(await centerOpen(page), false);
    assert.equal((await previewState(server)).scopes.length, 1);
    await page.screenshot({ path: path.join(shots, `${name}-auto-restored.png`), animations: 'disabled' });
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

// JavLibrary control: a genuine manual wait (needs_interaction=true) keeps the
// manual entry and prompts the center; the entry appears only at that moment.
async function verifyManualWaiting(browser, server, source, name) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, source);
    await page.locator('.rank-verification-inline').waitFor();
    await page.getByRole('button', { name: '人工接管验证' }).click();
    await page.getByRole('button', { name: '确认启动' }).click();
    await page.getByText('验证窗口已就绪').waitFor({ timeout: 15000 });
    await page.getByRole('button', { name: '在验证中心打开' }).waitFor();
    // needs_interaction=true is the one case allowed to prompt the manual
    // center; the session poll can take up to its idle interval from an
    // initially empty session list.
    await page.locator('.manual-verification-dialog').waitFor({ state: 'visible', timeout: 20000 });
    assert.equal((await previewState(server)).scopes.length, 1);
    await page.screenshot({ path: path.join(shots, `${name}-manual-waiting.png`), animations: 'disabled' });
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

// Ordinary network failure: keep the old board, show the failure banner, never
// offer verification and never start a browser session.
async function verifyOfflineNeverVerifies(browser, server, source, name) {
  const board = BOARDS[source];
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, source);
    await page.getByText('本次更新失败', { exact: false }).waitFor();
    assert.equal(await page.locator('.rank-verification-inline').count(), 0);
    assert.equal(await page.locator('.verification-notice').count(), 0);
    assert.equal(await page.getByRole('button', { name: '人工接管验证' }).count(), 0);
    assert.equal(await page.getByRole('button', { name: '在验证中心打开' }).count(), 0);
    await refreshBoard(page);
    await page.waitForTimeout(500);
    assert.equal(await page.getByRole('button', { name: '确认启动' }).count(), 0);
    assert.equal((await previewState(server)).scopes.length, 0, 'offline never starts a browser session');
    assert.equal(await page.locator('.rank-verification-inline').count(), 0);
    await page.getByText(board.old, { exact: false }).first().waitFor();
    await page.screenshot({ path: path.join(shots, `${name}-offline.png`), animations: 'disabled' });
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

// Normal refresh and source switching: a healthy board carries no verification
// state, and switching the board never carries an old prompt across sources.
async function verifyNormalAndSwitch(browser, server, name) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, 'more_hot', BOARDS.more_hot.fresh);
    await refreshBoard(page);
    await page.getByText(BOARDS.more_hot.fresh, { exact: false }).first().waitFor();
    assert.equal(await page.locator('.rank-verification-inline').count(), 0);
    assert.equal(await page.locator('.verification-notice').count(), 0);
    for (const source of ['javdb', 'javlibrary_top', 'more_hot']) {
      await page.getByLabel('来源').selectOption(source);
      await page.getByText(BOARDS[source].fresh, { exact: false }).first().waitFor();
      assert.equal(await page.locator('.rank-verification-inline').count(), 0, `${source} carried a prompt`);
      assert.equal(await page.locator('.verification-notice').count(), 0, `${source} carried a notice`);
      assert.equal(await page.getByRole('button', { name: '在验证中心打开' }).count(), 0);
      assert.equal(await centerOpen(page), false);
    }
    assert.equal(await page.getByRole('button', { name: '确认启动' }).count(), 0);
    assert.equal((await previewState(server)).scopes.length, 0, 'healthy boards start no browser session');
    await page.screenshot({ path: path.join(shots, `${name}-normal-switch.png`), animations: 'disabled' });
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

async function scenario(browser, source, mode, run, label) {
  const server = await start(await freePort(), source, mode);
  try {
    await run(browser, server, source, `${source}-${label}`);
  } finally {
    server.stop();
  }
}

(async () => {
  await mkdir(shots, { recursive: true });
  const browser = await chromium.launch({ headless: true });
  try {
    for (const source of ['more_hot', 'javdb', 'javlibrary_top']) {
      await scenario(browser, source, 'auto_open', verifyAutoOpening, 'auto-open');
      await scenario(browser, source, 'timeout', verifyAutoTimeout, 'timeout');
      await scenario(browser, source, 'auto_restore', verifyAutoRestore, 'restore');
    }
    await scenario(browser, 'javlibrary_top', 'manual_waiting', verifyManualWaiting, 'manual-waiting');
    await scenario(browser, 'more_hot', 'offline', verifyOfflineNeverVerifies, 'offline');
    await scenario(browser, 'more_hot', 'normal', verifyNormalAndSwitch, 'normal');
    console.log('discovery verification prompt browser regression passed');
  } finally {
    await browser.close();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});