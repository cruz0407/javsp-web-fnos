const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_ACTOR_SERIES_SCREENSHOTS && path.resolve(root, process.env.NEXT_ACTOR_SERIES_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const avatarPng = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);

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

async function verify(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  // The bundled gfriends portrait lives on an external URL; keep the preview offline.
  await page.route('**/api/avatars/**', route => route.fulfill({ status: 200, contentType: 'image/png', body: avatarPng }));
  const libraryQ = () => page.evaluate(() => location.hash);
  async function shot(name) {
    await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]')].every(image => {
      const bounds = image.getBoundingClientRect();
      const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight && bounds.right > 0 && bounds.left < innerWidth;
      return !visible || (image.complete && image.naturalWidth > 0);
    }));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size} ${name} overflows`);
    if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
  }
  async function group(by, key) {
    const response = await page.request.get(`${live.url}/api/tasks/overview-groups?${new URLSearchParams({ by, group: key, limit: '1' })}`);
    assert.equal(response.status(), 200);
    return (await response.json()).groups[0];
  }
  async function loadPast(count) {
    await page.waitForFunction(value => {
      window.scrollTo(0, document.scrollingElement.scrollHeight);
      return document.querySelectorAll('[aria-label="影片结果"] .poster-card').length >= value;
    }, count, { timeout: 15000, polling: 100 });
  }
  async function restoreAfterDetail(before) {
    const clicked = await page.evaluate(() => {
      const links = [...document.querySelectorAll('.poster-card a')];
      const anchor = links.find(link => {
        const rect = link.getBoundingClientRect();
        return rect.top > 80 && rect.bottom < innerHeight - 40;
      }) ?? links[3];
      if (!anchor) return false;
      anchor.click();
      return true;
    });
    assert.ok(clicked, `${size} has a visible film card to open`);
    await page.waitForURL(/\/film\//);
    await page.getByRole('heading', { level: 1 }).first().waitFor();
    await page.goBack();
    await page.waitForURL(/#\/library/);
    await page.waitForFunction(value => {
      const cards = document.querySelectorAll('[aria-label="影片结果"] .poster-card').length;
      return cards >= value.cards && Math.abs(scrollY - value.y) <= 2;
    }, before, { timeout: 15000, polling: 50 });
    assert.equal(await libraryQ(), before.hash, `${size} browser back keeps the collection URL`);
  }

  try {
    await page.goto(`${live.url}/next`);
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();

    const actorName = '林遥';
    const actor = await group('actress', actorName);
    assert.ok(actor && actor.count > 12, 'fixture actress spans more than one page');
    await page.goto(`${live.url}/next#/library?by=actress&group=${encodeURIComponent(actorName)}`);
    const header = page.locator('.collection-header');
    await header.getByRole('heading', { name: actorName, exact: true }).waitFor();
    await header.getByText(`${actor.count} 部影片`, { exact: true }).waitFor();
    assert.equal(await header.locator('.collection-kind').textContent(), '女优');
    assert.equal(await header.locator('.collection-avatar').count(), 0, 'no avatar is invented for an actress without one');
    assert.equal(await page.locator('.library-selection').count(), 0, 'the old actress link upgrades to the collection header');
    await page.waitForFunction(() => document.querySelectorAll('[aria-label="影片结果"] .poster-card').length === 12);
    assert.equal(await page.locator('.poster-card').count(), 12);
    assert.equal(new URLSearchParams((await libraryQ()).split('?')[1]).get('by'), 'actress');
    await shot('actor');

    const requests = [];
    page.on('request', request => {
      if (!request.url().includes('/api/tasks?')) return;
      const params = new URL(request.url()).searchParams;
      if (params.get('view') === 'overview') requests.push(Object.fromEntries(params));
    });
    await page.getByRole('combobox', { name: '排序', exact: true }).selectOption('publish_date:asc');
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    await page.waitForTimeout(200);
    assert.ok(requests.some(params => params.group_by === 'actress' && params.group === actorName
      && params.sort === 'publish_date' && params.direction === 'asc'), 'actor list keeps its exact group and sort');
    await loadPast(actor.count);
    await header.getByText(`${actor.count} 部影片`, { exact: true }).waitFor();
    await page.evaluate(() => window.scrollTo(0, Math.min(600, document.scrollingElement.scrollHeight - innerHeight)));
    await page.waitForTimeout(250);
    const actorBefore = {
      hash: await libraryQ(), y: await page.evaluate(() => scrollY),
      cards: await page.locator('.poster-card').count(),
    };
    await restoreAfterDetail(actorBefore);
    await shot('actor-restored');

    await page.goto(`${live.url}/next#/library?by=actress&group=${encodeURIComponent('Abe Kanna')}`);
    await header.getByRole('heading', { name: 'Abe Kanna', exact: true }).waitFor();
    await header.locator('.collection-avatar img').waitFor();
    await header.getByText('1 部影片', { exact: true }).waitFor();
    const toggle = page.locator(size === 'mobile' ? '.mobile-header .privacy-toggle input' : '.sidebar .privacy-toggle input');
    await toggle.check();
    assert.match(await header.locator('.collection-avatar img').evaluate(element => getComputedStyle(element).filter), /blur\(18px\)/);
    await shot('actor-avatar-privacy');
    await toggle.uncheck();

    await page.goto(`${live.url}/next#/library?by=actress&group=${encodeURIComponent('无此预览女优')}`);
    await header.getByRole('heading', { name: '无此预览女优', exact: true }).waitFor();
    await header.getByText('0 部影片', { exact: true }).waitFor();
    await page.getByRole('heading', { name: '没有匹配的影片', exact: true }).waitFor();
    await shot('actor-empty');

    await page.goto(`${live.url}/next#/library?by=actress&group=&label=${encodeURIComponent('未知女优')}`);
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
    assert.equal(await page.locator('.collection-header').count(), 0, 'an empty actress group keeps the normal selection header');
    await page.locator('.library-selection').getByText('未知女优', { exact: true }).waitFor();
    await page.getByRole('heading', { name: '没有匹配的影片', exact: true }).waitFor();
    await shot('actor-unknown');

    const seriesA = 'CJOD';
    const seriesB = 'CJODE';
    const groupA = await group('series', seriesA);
    const groupB = await group('series', seriesB);
    assert.equal(groupA && groupA.count, 14);
    assert.equal(groupB && groupB.count, 1);
    assert.deepEqual([groupA.name, groupA.producer], [seriesA, '']);
    assert.deepEqual([groupB.name, groupB.producer], [seriesB, '']);

    await page.goto(`${live.url}/next#/film/preview-002`);
    await page.getByRole('heading', { name: '海岸放映室', exact: true }).waitFor();
    const seriesLink = page.locator('.film-code-link');
    await seriesLink.getByText('CJOD', { exact: true }).waitFor();
    assert.equal(await page.locator('.film-facts dd').first().textContent(), 'CJOD-522');
    const linkParams = new URLSearchParams((await seriesLink.getAttribute('href')).split('?')[1]);
    assert.equal(linkParams.get('by'), 'series');
    assert.equal(linkParams.get('group'), seriesA);
    await seriesLink.click();
    await page.waitForURL(/#\/library/);
    await header.getByRole('heading', { name: seriesA, exact: true }).waitFor();
    assert.equal(await header.locator('.collection-kind').textContent(), '系列');
    await header.getByText('14 部影片', { exact: true }).waitFor();
    assert.equal(await header.getByText('制作商 · 放映室', { exact: true }).count(), 0, 'series no longer splits by producer');
    await page.waitForFunction(() => document.querySelectorAll('[aria-label="影片结果"] .poster-card').length === 12);
    assert.equal(await page.locator('.poster-card').count(), 12);
    assert.equal(new URLSearchParams((await libraryQ()).split('?')[1]).get('group'), seriesA);
    await shot('series');
    await loadPast(14);
    await header.getByText('14 部影片', { exact: true }).waitFor();
    await page.getByText('没有更多影片', { exact: true }).waitFor();
    await shot('series-pagination');

    const seriesBefore = {
      hash: await libraryQ(), y: await page.evaluate(() => scrollY),
      cards: await page.locator('.poster-card').count(),
    };
    await page.evaluate(() => window.scrollTo(0, 260));
    await page.waitForTimeout(200);
    seriesBefore.y = await page.evaluate(() => scrollY);
    await restoreAfterDetail(seriesBefore);

    await page.goto(`${live.url}/next#/film/preview-003`);
    await page.getByRole('heading', { name: '纸上月球', exact: true }).waitFor();
    const similarLink = page.locator('.film-code-link');
    await similarLink.getByText('CJODE', { exact: true }).waitFor();
    assert.equal(await page.locator('.film-facts dd').first().textContent(), 'CJODE-003');
    const similarParams = new URLSearchParams((await similarLink.getAttribute('href')).split('?')[1]);
    assert.equal(similarParams.get('group'), seriesB);
    await similarLink.click();
    await page.waitForURL(/#\/library/);
    await header.getByRole('heading', { name: seriesB, exact: true }).waitFor();
    await header.getByText('1 部影片', { exact: true }).waitFor();
    await page.waitForFunction(() => document.querySelectorAll('[aria-label="影片结果"] .poster-card').length === 1);
    assert.equal(await page.locator('.poster-card').count(), 1, 'CJODE is not merged into CJOD');
    await shot('series-similar-prefix');

    await page.goto(`${live.url}/next#/library?by=series&group=cjod`);
    await header.getByRole('heading', { name: seriesA, exact: true }).waitFor();
    await header.getByText('14 部影片', { exact: true }).waitFor();
    assert.equal(await page.locator('.poster-card').count(), 12);

    await page.goto(`${live.url}/next#/library?by=series&group=${encodeURIComponent('CJODX')}`);
    await header.getByRole('heading', { name: 'CJODX', exact: true }).waitFor();
    await header.getByText('0 部影片', { exact: true }).waitFor();
    await page.getByRole('heading', { name: '没有匹配的影片', exact: true }).waitFor();
    await shot('series-empty');

    await page.goto(`${live.url}/next#/library?by=series`);
    await page.getByRole('heading', { name: '请从影片详情进入系列', exact: true }).waitFor();
    await shot('series-no-selection');

    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  const port = Number(process.env.ACTOR_SERIES_TEST_PORT || 18897);
  const live = await start(port);
  const browser = await chromium.launch();
  try {
    if (output) await mkdir(output, { recursive: true });
    await verify(browser, live, 'desktop', sizing.desktop);
    await verify(browser, live, 'mobile', sizing.mobile);
    console.log('actor and series: old links, counts, avatar, sort, pagination, return restore, prefix split, lowercase link, empty and no-selection passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
