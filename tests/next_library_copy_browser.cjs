const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_LIBRARY_COPY_SCREENSHOTS && path.resolve(root, process.env.NEXT_LIBRARY_COPY_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const filmId = 'indexed-shkd916';
const original = { title: '濃密な接吻とSEX', plot: '濃密な接吻とSEXの紹介' };
const translationError = '标题：google: 请求超时；简介：mymemory: 服务不可用';

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python',
    ['scripts/next_preview.py', '--port', String(port), '--library-copy'],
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

async function routeFetch(page, existing) {
  await page.route(`**/api/tasks/${filmId}/copy/fetch`, async route => {
    const translate = Boolean(route.request().postDataJSON()?.translate);
    await route.fulfill({ json: {
      code: 'SHKD-916', source: 'dmm', source_url: 'https://video.dmm.co.jp/av/content/?id=shkd00916',
      original, translated: null, translation_error: translate ? translationError : '',
      existing,
    } });
  });
}

async function openCopy(page, url) {
  await page.goto(`${url}/next#/film/${filmId}`);
  await page.getByTestId('film-title').waitFor();
  await page.getByRole('button', { name: '抓取 DMM 文案' }).click();
  await page.locator('dialog.film-copy-dialog').waitFor();
  await page.getByText('预览：勾选要保存的字段').waitFor();
}

async function expectField(page, field, value) {
  await page.waitForFunction(([name, expected]) => {
    const node = document.querySelector(`.film-copy-field[data-field=${name}] span span`);
    return node?.textContent?.trim() === expected;
  }, [field, value]);
}

async function saveSelection(page, { title, plot, button = '保存到影片资料' }) {
  const dialog = page.locator('dialog.film-copy-dialog');
  await dialog.locator('[data-field=title] input').setChecked(title);
  await dialog.locator('[data-field=plot] input').setChecked(plot);
  const [response] = await Promise.all([
    page.waitForResponse(value => value.url().endsWith(`/api/tasks/${filmId}/copy`)
      && value.request().method() === 'PUT'),
    page.getByRole('button', { name: button, exact: true }).click(),
  ]);
  assert.equal(response.status(), 200, await response.text());
  await dialog.waitFor({ state: 'detached' });
  return response.json();
}

async function shot(page, size, name) {
  if (!output) return;
  await mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, `${size}-${name}.png`), fullPage: true, animations: 'disabled' });
}

async function verify(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const existing = { title: 'SHKD-916 影片', plot: '手工旧简介', manual: false };
  await routeFetch(page, existing);
  try {
    await login(page, live.url);
    await openCopy(page, live.url);
    await expectField(page, 'title', original.title);
    await expectField(page, 'plot', original.plot);
    const titleBeforePlot = (await page.getByTestId('film-title').textContent()).trim();

    await page.getByLabel('同时翻译为中文').check();
    const alert = page.getByRole('alert');
    await alert.waitFor();
    assert.match(await alert.textContent(), /google/);
    assert.match(await alert.textContent(), /mymemory/);
    await page.getByRole('button', { name: '重试翻译' }).waitFor();
    await page.getByRole('button', { name: '保存日文原文' }).waitFor();
    await shot(page, size, 'translation-error');

    // Only plot: save the untranslated Japanese plot, leaving the title untouched.
    const plotResult = await saveSelection(page, { title: false, plot: true, button: '保存日文原文' });
    assert.equal(plotResult.target, 'library');
    assert.equal(plotResult.film_id, filmId);
    assert.match(plotResult.nfo_path, /SHKD-916\.nfo$/);
    await page.getByText(new RegExp(`已保存影片文案到影片库记录（${filmId}）。.*NFO：`)).waitFor();
    await page.waitForFunction(value => document.querySelector('.film-detail-body')?.textContent?.includes(value), original.plot);
    assert.equal((await page.getByTestId('film-title').textContent()).trim(), titleBeforePlot);
    await shot(page, size, 'plot-saved');

    await openCopy(page, live.url);
    await expectField(page, 'title', original.title);
    const titleResult = await saveSelection(page, { title: true, plot: false });
    assert.equal(titleResult.target, 'library');
    await page.waitForFunction(value => document.querySelector('[data-testid=film-title]')?.textContent?.trim() === value,
      original.title);
    await shot(page, size, 'title-saved');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  const browser = await chromium.launch({ headless: true });
  try {
    for (const [index, size] of ['desktop', 'mobile'].entries()) {
      const live = await start(8132 + index);
      try {
        await verify(browser, live, size, sizing[size]);
      } finally {
        live.stop();
      }
    }
    console.log('library copy browser checks passed');
  } finally {
    await browser.close();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
