const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_FC2_STILLS_SCREENSHOTS && path.resolve(root, process.env.NEXT_FC2_STILLS_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port), '--fc2-stills'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 300; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) {
    child.kill();
    throw error;
  }
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

async function openManagement(page) {
  await page.locator('details.film-management summary').click();
  await page.getByText('NFO', { exact: true }).waitFor();
}

async function verifySize(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(20000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/film/indexed-fc2-stills`);
    await page.getByRole('heading', { name: 'FC2 本地剧照测试', exact: true }).waitFor();
    await openManagement(page);

    const generate = page.getByRole('button', { name: '生成本地剧照', exact: true });
    await generate.waitFor();
    assert.equal(await page.locator('.film-local-stills h3').textContent(), 'FC2 本地剧照');
    await generate.click();
    const status = page.locator('.film-local-stills [role="status"]');
    await status.waitFor();
    const message = (await status.textContent()).trim();
    if (size === 'desktop') assert.match(message, /已生成 8 张本地剧照/);
    else assert.match(message, /本地剧照已是最新/);

    await page.waitForFunction(() => document.querySelectorAll('.film-detail-stills .stills .still').length === 8);
    assert.equal(await page.locator('.film-detail-stills .stills .still').count(), 8, `${size}: eight local stills stay in the gallery`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: no horizontal overflow`);
    if (output) await page.screenshot({ path: path.join(output, `${size}-fc2-local-stills.png`), animations: 'disabled' });

    await page.goto(`${live.url}/next#/film/preview-001`);
    await page.getByRole('heading', { name: /午夜信号/ }).waitFor();
    await openManagement(page);
    assert.equal(await page.getByRole('button', { name: '生成本地剧照', exact: true }).count(), 0,
      `${size}: non-FC2 film has no local-stills entry`);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_FC2_STILLS_PORT || 18930);
  const live = await start(port);
  const browser = await chromium.launch({ headless: true });
  try {
    for (const size of ['desktop', 'mobile']) await verifySize(browser, live, size, sizing[size]);
    console.log('FC2 本地剧照：桌面/手机生成 8 张、重复执行幂等、非 FC2 无入口通过');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
