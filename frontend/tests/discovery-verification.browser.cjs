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

async function start(port) {
  const configured = process.env.PYTHON?.trim();
  const python = configured && existsSync(configured) ? configured : 'python';
  const handle = spawn(python, ['tests/discovery_verification_preview.py', '--port', String(port)], {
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

async function login(page, server, username, period = 'weekly') {
  await page.goto(`${server.url}/next#/discover?source=javdb&period=${period}`);
  await page.getByLabel('用户名').fill(username);
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.locator('.verification-notice').waitFor();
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

(async () => {
  await mkdir(shots, { recursive: true });
  const browser = await chromium.launch({ headless: true });
  try {
    for (const [name, viewport] of Object.entries(viewports)) {
      const server = await start(await freePort());
      try {
        await verifyAdmin(browser, server, name, viewport);
        await verifyOperator(browser, server, name, viewport);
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