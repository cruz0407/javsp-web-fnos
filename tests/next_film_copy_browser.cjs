const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_FILM_COPY_SCREENSHOTS && path.resolve(root, process.env.NEXT_FILM_COPY_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const original = { plot: '日本語の紹介文です。' };
const translated = { plot: '中文简介内容。' };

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
    for (let attempt = 0; attempt < 200; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, stop: () => child.kill() };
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

function payload(translate, existing = false) {
  return {
    code: 'DEMO-002', source: 'dmm', source_url: 'https://video.dmm.co.jp/av/content/?id=demo00002',
    original, translated: translate ? translated : null, translation_error: '',
    existing: { plot: existing ? '手工简介' : '海岸简介', manual: existing },
  };
}

async function routePreview(page, code, { failFirst = false, existing = false } = {}) {
  let attempts = 0;
  await page.route(`**/api/tasks/${code}/copy/fetch`, async route => {
    attempts += 1;
    const translate = Boolean(route.request().postDataJSON()?.translate);
    if (failFirst && attempts === 1) {
      await route.fulfill({ status: 502, json: { detail: 'DMM/FANZA 暂时拒绝访问，请稍后重试。' } });
      return;
    }
    await route.fulfill({ json: payload(translate, existing) });
  });
}

async function openCopy(page, url, code) {
  await page.goto(`${url}/film/${code}`);
  await page.locator('[data-testid=film-title]').waitFor();
  await page.locator('details.film-management summary').click();
  await page.getByRole('button', { name: '抓取影片文案' }).click();
  await page.locator('dialog.film-copy-dialog').waitFor();
}

async function noOverflow(page, size, label) {
  const value = await page.evaluate(() => document.documentElement.scrollWidth);
  assert.equal(value, sizing[size].width, `${size} ${label}: no horizontal overflow`);
  const dialog = await page.locator('dialog.film-copy-dialog').boundingBox();
  assert.ok(dialog && dialog.width <= sizing[size].width, `${size} ${label}: dialog fits viewport`);
}

async function shot(page, name) {
  if (!output) return;
  await mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, name), fullPage: true, animations: 'disabled' });
}

async function expectField(page, field, value) {
  await page.waitForFunction(([name, expected]) => {
    const node = document.querySelector(`.film-copy-field[data-field=${name}] span span`);
    return node?.textContent?.trim() === expected;
  }, [field, value]);
}

async function desktop(browser, url) {
  const page = await browser.newPage({ viewport: sizing.desktop });
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await routePreview(page, 'preview-002');
  try {
    await login(page, url);
    await openCopy(page, url, 'preview-002');
    await expectField(page, 'plot', original.plot);
    const titleBefore = (await page.getByTestId('film-title').textContent()).trim();
    await noOverflow(page, 'desktop', 'original');

    await page.getByLabel('同时翻译为中文').check();
    await expectField(page, 'plot', translated.plot);
    await page.locator('.film-copy-original summary').click();
    const originals = await page.locator('.film-copy-original dd').allTextContents();
    assert.deepEqual(originals.map(value => value.trim()), [original.plot]);
    await noOverflow(page, 'desktop', 'translated');
    await shot(page, 'desktop-translated-preview.png');

    const [response] = await Promise.all([
      page.waitForResponse(value => value.url().endsWith('/api/tasks/preview-002/copy')
        && value.request().method() === 'PUT'),
      page.getByRole('button', { name: '保存到影片资料' }).click(),
    ]);
    assert.equal(response.status(), 200);
    assert.deepEqual(response.request().postDataJSON(), { plot: translated.plot, original_plot: original.plot });
    await page.locator('dialog.film-copy-dialog').waitFor({ state: 'detached' });
    await page.waitForFunction(value => document.querySelector('[data-testid=film-title]')?.textContent?.trim() === value,
      titleBefore);
    await page.getByText(/已保存影片文案到任务资料/).waitFor();

    await page.goto(`${url}/next#task/preview-001`);
    const taskCopy = page.locator('.task-detail .task-copy');
    await taskCopy.waitFor();
    assert.match(await taskCopy.innerText(), /影片简介/);
    assert.match(await taskCopy.innerText(), /已写入中文简介/);
    assert.match(await taskCopy.innerText(), /深夜の紹介/);
    assert.match(await taskCopy.innerText(), /打开 DMM\/FANZA 页面/);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function mobile(browser, url) {
  const page = await browser.newPage({ viewport: sizing.mobile });
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await routePreview(page, 'preview-006', { failFirst: true, existing: true });
  try {
    await login(page, url);
    await openCopy(page, url, 'preview-006');
    const alert = page.getByRole('alert');
    await alert.waitFor();
    assert.match(await alert.textContent(), /DMM\/FANZA 暂时拒绝访问/);
    await page.getByRole('button', { name: '重试抓取' }).click();
    await expectField(page, 'plot', original.plot);
    await page.getByText(/已有手工简介/).waitFor();
    await noOverflow(page, 'mobile', 'retried');
    await page.getByLabel('同时翻译为中文').check();
    await expectField(page, 'plot', translated.plot);
    await noOverflow(page, 'mobile', 'translated');
    await shot(page, 'mobile-translated-preview.png');
    await page.getByRole('button', { name: '取消' }).click();
    await page.locator('dialog.film-copy-dialog').waitFor({ state: 'detached' });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  const live = await start(8131);
  const browser = await chromium.launch({ headless: true });
  try {
    await desktop(browser, live.url);
    await mobile(browser, live.url);
    console.log('film copy browser checks passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
