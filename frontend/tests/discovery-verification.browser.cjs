// Verifies the discovery challenge hand-off: explicit verification entry only,
// admin takeover, same-source/page recovery, and no entry for operators.
// Run from frontend/: node tests/discovery-verification.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { existsSync } = require('node:fs');
const { mkdir } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/manual-verification-C');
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

async function start(port, mode = 'challenge', result = 'auto') {
  const configured = process.env.PYTHON?.trim();
  const python = configured && existsSync(configured) ? configured : 'python';
  const handle = spawn(python, ['tests/discovery_verification_preview.py', '--port', String(port),
    '--mode', mode, '--result', result], {
    cwd: root, stdio: ['ignore', 'pipe', 'pipe'],
  });
  let output = '';
  let spawnError;
  handle.once('error', error => { spawnError = error; });
  handle.stdout.setEncoding('utf8').on('data', data => { output += data; });
  handle.stderr.setEncoding('utf8').on('data', data => { output += data; });
  for (let attempt = 0; attempt < 200; attempt++) {
    if (spawnError) throw spawnError;
    if ((await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
      return { url: `http://127.0.0.1:${port}`, stop: () => handle.kill() };
    }
    if (handle.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  handle.kill();
  throw Error(`Preview did not start: ${output}`);
}

async function control(server, pathname, body) {
  const response = await fetch(server.url + pathname, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body ?? {}),
  });
  assert(response.ok, `${pathname} -> ${response.status}`);
  return response.json();
}

async function previewState(server) {
  const response = await fetch(server.url + '/__preview/state');
  assert(response.ok, `/__preview/state -> ${response.status}`);
  return response.json();
}

async function waitFor(predicate, message, timeout = 10000) {
  const started = Date.now();
  while (Date.now() - started < timeout) {
    if (await predicate()) return;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  throw Error(`timed out: ${message}`);
}

async function login(page, server, username, period = 'weekly', notice = true) {
  await page.goto(`${server.url}/next#/discover?source=javdb&period=${period}`);
  await page.getByLabel('用户名').fill(username);
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  if (notice) await page.locator('.verification-notice').waitFor();
}

async function verifyAdmin(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, 'preview-admin');
    await page.getByRole('button', { name: '人工接管验证' }).waitFor();
    await page.getByText('不是登录、限流或断网').waitFor();
    await page.screenshot({ path: path.join(shots, `${name}-challenge.png`), animations: 'disabled' });
    await page.getByRole('button', { name: '人工接管验证' }).click();
    await page.getByRole('button', { name: '确认启动' }).click();
    await page.getByText('验证窗口已就绪').waitFor();
    await page.getByRole('button', { name: '在验证中心打开' }).waitFor();
    await page.getByText('人工验证后恢复').waitFor({ timeout: 20000 });
    await page.getByText('ABC-001', { exact: false }).first().waitFor();
    const { hash } = new URL(page.url());
    const params = new URLSearchParams(hash.slice(hash.indexOf('?') + 1));
    assert.equal(params.get('source'), 'javdb', 'source filter survives recovery');
    assert.equal(params.get('period'), 'weekly', 'period filter survives recovery');
    assert.equal(await page.locator('.verification-notice').count(), 0, 'challenge entry disappears after recovery');
    await page.screenshot({ path: path.join(shots, `${name}-recovered.png`), animations: 'disabled' });
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

async function verifyOperator(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  try {
    await login(page, server, 'preview', 'monthly');
    await page.getByText('需要管理员在验证中心人工接管').waitFor();
    assert.equal(await page.getByRole('button', { name: '人工接管验证' }).count(), 0,
      'operator must not see the takeover entry');
    await page.screenshot({ path: path.join(shots, `${name}-operator.png`), animations: 'disabled' });
  } finally {
    await page.close();
  }
}

async function verifyCachedBoard(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, 'preview-admin', 'daily', false);
    await page.getByText('CACHE-001', { exact: false }).first().waitFor();
    await page.locator('.rank-verification-inline').waitFor();
    assert.equal(await page.locator('.verification-notice').count(), 0,
      'a board on screen must not show the blocking notice');
    assert.equal(await page.locator('.manual-verification-dialog').isVisible().catch(() => false), false,
      'a cached board must not open the verification center');
    assert.equal(await page.locator('.manual-verification-badge').count(), 0,
      'no session is waiting for the operator');
    await page.getByRole('button', { name: '人工接管验证' }).waitFor();
    const state = await previewState(server);
    assert.equal(state.sessions.length, 0, 'viewing a cached board starts no wait');
    await page.screenshot({ path: path.join(shots, `${name}-cached.png`), animations: 'disabled' });
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

async function verifyRecoveryRetiresWait(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, 'preview-admin', 'daily');
    await page.getByRole('button', { name: '人工接管验证' }).click();
    await page.getByRole('button', { name: '确认启动' }).click();
    await page.getByText('验证窗口已就绪').waitFor();
    await page.getByRole('button', { name: '在验证中心打开' }).waitFor();
    assert.equal((await previewState(server)).sessions.length, 1, 'one waiting session exists');
    await control(server, '/__preview/mode', { mode: 'normal', result: 'pending' });
    await page.getByRole('button', { name: /更新榜单/ }).click();
    await page.getByText('ABC-001', { exact: false }).first().waitFor();
    await page.locator('.verification-notice').waitFor({ state: 'detached' });
    await waitFor(async () => {
      const state = await previewState(server);
      return state.cancels.length === 1 && state.sessions.length === 0;
    }, 'the recovered board retires the stale wait once');
    const state = await previewState(server);
    assert.equal(state.starts, 1, 'recovery never submits a second verification');
    assert.deepEqual(state.cancels, ['preview-session'], 'exactly one session was retired');
    assert.equal(await page.locator('.manual-verification-badge').count(), 0, 'no wait is left to count down');
    assert.equal(await page.locator('.manual-verification-dialog').isVisible().catch(() => false), false,
      'recovery does not pop the center open');
    const { hash } = new URL(page.url());
    const params = new URLSearchParams(hash.slice(hash.indexOf('?') + 1));
    assert.equal(params.get('source'), 'javdb');
    assert.equal(params.get('period'), 'daily');
    await page.waitForTimeout(1200);
    assert.equal(await page.locator('.verification-notice').count(), 0,
      'a late response must not bring the notice back');
    await page.getByText('ABC-001', { exact: false }).first().waitFor();
    await page.screenshot({ path: path.join(shots, `${name}-recovered-wait.png`), animations: 'disabled' });
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

async function verifyQueuedRestore(browser, server, name, viewport) {
  await control(server, '/__preview/sessions', { sessions: [{
    id: 'session-queue', scope: 'task-demo', host: 'javdb.com', status: 'queued',
    expires_at: Math.floor(Date.now() / 1000) + 300,
  }] });
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await page.addInitScript(() => localStorage.setItem('javsp-web.manual-verification.open', '1'));
  try {
    await login(page, server, 'preview-admin', 'daily', false);
    await page.getByText('ABC-001', { exact: false }).first().waitFor();
    await page.locator('.manual-verification-badge').waitFor();
    await page.waitForTimeout(1200);
    assert.equal(await page.locator('.manual-verification-dialog').isVisible().catch(() => false), false,
      'a queued browser is not a reason to pop the center open');
    assert.equal(await page.locator('.manual-verification-badge strong').innerText(), '1',
      'the queued session stays visible as a count');
    assert.deepEqual(errors, [], `${name} page errors`);
  } finally {
    await page.close();
  }
}

(async () => {
  await mkdir(shots, { recursive: true });
  const browser = await chromium.launch({ headless: true });
  try {
    for (const [name, viewport] of Object.entries(viewports)) {
      let server = await start(await freePort());
      try {
        await verifyAdmin(browser, server, name, viewport);
        await verifyOperator(browser, server, name, viewport);
      } finally {
        server.stop();
      }
      server = await start(await freePort(), 'cached');
      try {
        await verifyCachedBoard(browser, server, name, viewport);
      } finally {
        server.stop();
      }
      server = await start(await freePort(), 'challenge', 'pending');
      try {
        await verifyRecoveryRetiresWait(browser, server, name, viewport);
      } finally {
        server.stop();
      }
      server = await start(await freePort(), 'normal');
      try {
        await verifyQueuedRestore(browser, server, name, viewport);
      } finally {
        server.stop();
      }
    }
    console.log('discovery verification browser test passed');
  } finally {
    await browser.close();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});