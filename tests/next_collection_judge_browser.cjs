const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = path.resolve(root, process.env.NEXT_COLLECTION_SCREENSHOTS || 'docs/previews/next-collection-judge');
const sizes = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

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

async function assertNoOverflow(page, label, width) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width, `${label} overflows horizontally`);
}

async function shot(page, size, name) {
  await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
}

async function openFilm(page, url, query) {
  await page.goto(`${url}/next#/library?q=${encodeURIComponent(query)}`);
  await page.locator('.poster-card a').first().click();
  await page.getByTestId('film-title').waitFor();
}

async function verify(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  try {
    await login(page, live.url);
    await page.getByLabel('合集判定').selectOption('collection');
    await page.locator('.poster-card').first().waitFor();
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 4);
    const badges = await page.locator('.poster-card .media-badge').allTextContents();
    assert.equal(badges.filter(text => text === '合集').length, 4, `${size}: every filtered card is marked as a collection`);
    assert.equal(new URLSearchParams(new URL(page.url()).hash.split('?')[1] ?? '').get('collection'), 'collection', `${size}: filter is in the URL`);
    await assertNoOverflow(page, `${size} collection filter`, viewport.width);
    await shot(page, size, 'library-collection-filter');

    await openFilm(page, live.url, 'DEMO-023');
    assert.equal(await page.locator('.collection-chip').textContent(), '合集', `${size}: tag-only film is an automatic collection`);
    await page.getByText('管理与诊断', { exact: true }).click();
    const tagSection = page.locator('.film-collection');
    assert.match(await tagSection.textContent(), /合集.*自动判定.*标签命中 精选合集/, `${size}: tag rule and reason are visible`);
    await tagSection.scrollIntoViewIfNeeded();
    await shot(page, size, 'film-detail-tag');

    await openFilm(page, live.url, 'DEMO-004');
    const chip = page.locator('.collection-chip');
    assert.equal(await chip.textContent(), '合集', `${size}: detail shows the automatic collection chip`);
    await page.getByText('管理与诊断', { exact: true }).click();
    const section = page.locator('.film-collection');
    assert.match(await section.textContent(), /合集.*自动判定.*时长 360 分钟/, `${size}: rule and reason are visible`);
    await shot(page, size, 'film-detail-collection');

    await section.getByRole('button', { name: '标记非合集' }).click();
    await page.getByText('已保存人工判定。').waitFor();
    assert.equal(await chip.textContent(), '非合集 · 人工', `${size}: manual decision overrides automatic`);
    await page.reload();
    await page.getByTestId('film-title').waitFor();
    await page.waitForFunction(() => document.querySelector('.collection-chip')?.textContent === '非合集 · 人工');
    await page.getByText('管理与诊断', { exact: true }).click();
    assert.equal(await page.locator('.collection-chip').textContent(), '非合集 · 人工', `${size}: manual decision survives reload`);
    await page.locator('.film-collection').getByRole('button', { name: '重新判定' }).click();
    await page.getByText('已重新判定，人工标记保持不变。').waitFor();
    assert.equal(await page.locator('.collection-chip').textContent(), '非合集 · 人工', `${size}: recompute preserves manual`);
    await shot(page, size, 'film-detail-manual');
    await page.locator('.film-collection').getByRole('button', { name: '恢复自动' }).click();
    await page.getByText('已恢复自动判定。').waitFor();
    assert.equal(await page.locator('.collection-chip').textContent(), '合集', `${size}: restore uses the automatic result`);
    await assertNoOverflow(page, `${size} film detail`, viewport.width);
    assert.deepEqual(errors, [], `${size}: no page errors`);
  } finally {
    await page.close();
  }
}

(async () => {
  await mkdir(output, { recursive: true });
  const live = await start(8120);
  const browser = await chromium.launch();
  try {
    for (const [size, viewport] of Object.entries(sizes)) await verify(browser, live, size, viewport);
    console.log(`Collection judge screenshots: ${output}`);
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
