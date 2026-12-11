const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_FFMPEG_SETTINGS_SCREENSHOTS && path.resolve(root, process.env.NEXT_FFMPEG_SETTINGS_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port)],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 250; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) { child.kill(); throw error; }
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview-admin');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

async function verify(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const status = async () => page.evaluate(async () => (await fetch('/api/ffmpeg/settings')).json());
  async function shot(name) {
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows ${size}`);
    if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
  }
  try {
    await login(page, live.url);
    const initial = await status();
    await page.goto(`${live.url}/#/settings?tab=ffmpeg`);
    await page.getByRole('heading', { name: 'FFmpeg 视频处理', exact: true }).waitFor();

    const select = page.getByLabel('硬件解码策略');
    await select.locator('option').first().waitFor({ state: 'attached' });
    const options = await select.locator('option').evaluateAll(nodes => nodes.map(node => ({
      value: node.value, label: node.textContent.trim() })));
    assert.deepEqual(options.map(option => option.value), initial.modes, 'every saved strategy is selectable');
    assert.ok(options.every(option => option.label), 'every strategy has a user label');
    assert.equal(await page.getByText('保存的策略', { exact: true }).count(), 1);
    assert.equal(await page.getByText('实际生效', { exact: true }).count(), 1);
    const fact = label => page.locator('.ffmpeg-fact').filter({ hasText: label }).locator('strong');
    const savedMode = async () => (await status()).mode;

    if (initial.mode !== 'none') {
      await select.selectOption('none');
      await page.getByRole('button', { name: '保存设置', exact: true }).click();
      await page.getByText(/已保存：关闭/).waitFor();
      assert.equal(await savedMode(), 'none');
      await page.reload();
      await page.getByRole('heading', { name: 'FFmpeg 视频处理', exact: true }).waitFor();
      assert.equal((await fact('保存的策略').innerText()).trim(), '关闭（纯软件解码）');
    }

    await select.selectOption('auto');
    await page.getByRole('button', { name: '保存设置', exact: true }).click();
    await page.getByText(/已保存：自动/).waitFor();
    assert.equal(await savedMode(), 'auto');
    await page.reload();
    await page.getByRole('heading', { name: 'FFmpeg 视频处理', exact: true }).waitFor();
    assert.equal((await fact('保存的策略').innerText()).trim(), '自动（推荐，探测到可用设备才启用）');
    assert.match(await page.locator('.ffmpeg-facts').innerText(), /实际生效\s*(软件解码|vaapi|qsv|cuda|d3d11va)/i);

    await page.getByRole('button', { name: '验证硬解', exact: true }).click();
    const result = page.locator('.ffmpeg-result');
    await result.waitFor();
    const text = await result.innerText();
    assert.match(text, /策略：自动/);
    assert.match(text, /实际后端：(软件解码|vaapi|qsv|cuda|d3d11va)/);
    assert.match(text, /(硬件解码可用|硬件解码不可用，将回退软件解码)/);
    if (text.includes('已将保存的策略切换为关闭')) {
      assert.equal(await savedMode(), 'none');
      await page.reload();
      await page.getByRole('heading', { name: 'FFmpeg 视频处理', exact: true }).waitFor();
      assert.equal((await fact('保存的策略').innerText()).trim(), '关闭（纯软件解码）');
    }

    const backends = (await status()).backends;
    const unavailable = backends.find(backend => !backend.ready);
    if (unavailable) {
      await select.selectOption(unavailable.name);
      await page.getByRole('button', { name: '保存设置', exact: true }).click();
      await page.getByText(/已保存：/).waitFor();
      await page.getByRole('button', { name: '验证硬解', exact: true }).click();
      await result.waitFor();
      const failed = await result.innerText();
      assert.ok(failed.includes(`策略：${options.find(option => option.value === unavailable.name).label}`));
      assert.match(failed, /硬件解码不可用，将回退软件解码/);
      assert.match(failed, /已将保存的策略切换为关闭（软件解码）/);
      assert.equal(await savedMode(), 'none');
      await shot('ffmpeg-fallback');
      await page.reload();
      await page.getByRole('heading', { name: 'FFmpeg 视频处理', exact: true }).waitFor();
      assert.equal((await fact('保存的策略').innerText()).trim(), '关闭（纯软件解码）');
      await page.getByRole('button', { name: '验证硬解', exact: true }).click();
      await result.waitFor();
      assert.match(await result.innerText(), /软件解码始终可用/);
    }
    await shot('ffmpeg-settings');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function main() {
  if (output) await mkdir(output, { recursive: true });
  const port = 18000 + Math.floor(Math.random() * 1000);
  const live = await start(port);
  const browser = await chromium.launch();
  try {
    for (const [size, viewport] of Object.entries(sizing)) await verify(browser, live, size, viewport);
  } finally {
    await browser.close();
    live.stop();
  }
  console.log('ffmpeg settings: save, reload persistence, verify outcome and software fallback on desktop/mobile passed');
}

main().catch(error => { console.error(error); process.exit(1); });
