const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.LIBRARY_SCREENSHOTS && path.resolve(root, process.env.LIBRARY_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const targetScroll = 900;
const filteredHash = '#/library?q=mp4&by=producer&group=DEMO&sort=publish_date%3Aasc';

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port)],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  let spawnError;
  child.once('error', error => { spawnError = error; });
  try {
    for (let attempt = 0; attempt < 200; attempt++) {
      if (spawnError) throw spawnError;
      if ((await fetch(url + '/health').catch(() => null))?.ok) return { url, stop: () => child.kill() };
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
  await page.getByRole('link', { name: /远山回声/ }).waitFor();
}

async function loadRange(page, count) {
  await page.waitForFunction(value => {
    window.scrollTo(0, document.scrollingElement.scrollHeight);
    return document.querySelectorAll('[aria-label="影片结果"] .poster-card').length >= value;
  }, count, { timeout: 15000, polling: 100 });
}

async function scrollRestored(page, position) {
  await page.waitForFunction(value => {
    const cards = document.querySelectorAll('[aria-label="影片结果"] .poster-card').length;
    return cards >= value.cards && Math.abs(scrollY - value.y) <= 2;
  }, position, { timeout: 15000, polling: 50 });
}

async function shot(page, viewport, name) {
  if (!output) return;
  await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]')].every(image => {
    const bounds = image.getBoundingClientRect();
    const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight && bounds.right > 0 && bounds.left < innerWidth;
    return !visible || (image.complete && image.naturalWidth > 0);
  }));
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows`);
  await page.screenshot({ path: path.join(output, `${name}.png`), animations: 'disabled' });
}

async function verify(browser, live, size, viewport) {
  const context = await browser.newContext({ viewport });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  try {
    await login(page, live.url);
    await page.getByLabel('搜索影片').fill('mp4');
    await page.getByLabel('搜索影片').press('Enter');
    await page.getByRole('link', { name: '片商', exact: true }).click();
    await page.getByRole('link', { name: 'DEMO，45 部影片' }).click();
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    await page.getByRole('combobox', { name: '排序', exact: true }).selectOption('publish_date:asc');
    await page.waitForTimeout(300);
    await loadRange(page, 36);
    await page.evaluate(target => window.scrollTo(0, target), targetScroll);
    await page.waitForTimeout(300);
    const before = await page.evaluate(() => ({
      cards: document.querySelectorAll('[aria-label="影片结果"] .poster-card').length,
      hash: location.hash,
      search: document.querySelector('input[name="query"]')?.value,
      sort: document.querySelectorAll('select')[1]?.value,
      y: scrollY,
    }));
    assert.equal(before.hash, filteredHash);
    assert.ok(before.cards >= 36 && before.y === targetScroll, `${size} prepared a scrolled, continued list`);

    // Click a card without scrolling it into view so the saved position is the measured one.
    const title = await page.evaluate(() => {
      const link = [...document.querySelectorAll('.poster-card a')].find(anchor => {
        const rect = anchor.getBoundingClientRect();
        return rect.top > 120 && rect.bottom < innerHeight - 60;
      });
      if (!(link instanceof HTMLAnchorElement)) throw Error('No visible poster card');
      link.click();
      return link.getAttribute('aria-label');
    });
    assert.ok(title);
    await page.waitForURL(/\/film\//);
    await page.getByRole('heading', { level: 1 }).waitFor();
    await page.waitForFunction(() => scrollY === 0);
    assert.equal(await page.evaluate(() => scrollY), 0, `${size} detail starts at the top`);

    await page.goBack();
    await page.waitForURL(/#\/library/);
    await scrollRestored(page, before);
    const returned = await page.evaluate(() => ({
      cards: document.querySelectorAll('[aria-label="影片结果"] .poster-card').length,
      hash: location.hash,
      search: document.querySelector('input[name="query"]')?.value,
      sort: document.querySelectorAll('select')[1]?.value,
      y: scrollY,
    }));
    assert.equal(returned.hash, before.hash, `${size} browser back preserves the filter URL`);
    assert.equal(returned.search, before.search, `${size} browser back preserves the search`);
    assert.equal(returned.sort, before.sort, `${size} browser back preserves the sort`);
    assert.ok(returned.cards >= before.cards, `${size} browser back restores the loaded range`);
    assert.equal(returned.y, before.y, `${size} browser back restores the scroll position`);
    await shot(page, viewport, `${size}-library-restored`);

    await page.reload();
    await page.locator('.poster-card').first().waitFor();
    await scrollRestored(page, before);
    const refreshed = await page.evaluate(() => ({
      cards: document.querySelectorAll('[aria-label="影片结果"] .poster-card').length,
      hash: location.hash,
      search: document.querySelector('input[name="query"]')?.value,
      sort: document.querySelectorAll('select')[1]?.value,
      y: scrollY,
    }));
    assert.equal(refreshed.hash, before.hash, `${size} refresh preserves the filter URL`);
    assert.equal(refreshed.search, before.search, `${size} refresh preserves the search`);
    assert.equal(refreshed.sort, before.sort, `${size} refresh preserves the sort`);
    assert.ok(refreshed.cards >= before.cards, `${size} refresh restores the loaded range`);
    assert.equal(refreshed.y, before.y, `${size} refresh restores the scroll position`);

    // Sort replacement reuses the history entry but must still start a fresh query at the top.
    const sort = page.getByRole('combobox', { name: '排序', exact: true });
    await sort.selectOption('publish_date:desc');
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    await page.waitForFunction(() => scrollY === 0);
    await sort.selectOption('publish_date:asc');
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    await page.waitForFunction(() => scrollY === 0);
    assert.equal(await page.evaluate(() => location.hash), filteredHash, `${size} sort toggle returns to the same filter URL at the top`);

    const shared = await context.newPage();
    try {
      await shared.goto(`${live.url}/next${filteredHash}`);
      await shared.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
      await shared.waitForTimeout(500);
      const linked = await shared.evaluate(() => ({
        cards: document.querySelectorAll('[aria-label="影片结果"] .poster-card').length,
        hash: location.hash,
        search: document.querySelector('input[name="query"]')?.value,
        sort: document.querySelectorAll('select')[1]?.value,
        y: scrollY,
      }));
      assert.deepEqual(linked, { cards: 12, hash: filteredHash, search: 'mp4', sort: 'publish_date:asc', y: 0 },
        `${size} shared link starts with the first page at the top`);
      await shot(shared, viewport, `${size}-library-direct-link`);
    } finally {
      await shared.close();
    }
    assert.deepEqual(errors, [], `${size} page errors`);
  } finally {
    await context.close();
  }
}

(async () => {
  const port = Number(process.env.LIBRARY_TEST_PORT || 18896);
  const live = await start(port);
  const browser = await chromium.launch();
  try {
    if (output) await mkdir(output, { recursive: true });
    await verify(browser, live, 'desktop', sizing.desktop);
    await verify(browser, live, 'mobile', sizing.mobile);
    console.log('library restore: filtered, continued, scrolled list survives detail back and refresh; direct links start fresh');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
