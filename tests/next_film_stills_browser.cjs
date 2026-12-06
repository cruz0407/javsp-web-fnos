const assert = require('node:assert/strict');
const { mkdir, mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const frontend = path.join(root, 'frontend');
const screenshots = process.env.NEXT_FILM_STILLS_SCREENSHOTS;
const measurements = process.env.NEXT_FILM_STILLS_MEASUREMENTS;
const dimensions = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const entry = '/tests/film-stills-preview.html';

const palette = ['#21415c', '#553354', '#2c4c3d', '#5a3d27', '#293d63', '#4a2a38', '#1f4e52', '#493b56', '#3d4a24'];

function stillSvg(index, total) {
  const background = palette[index % palette.length];
  const accent = palette[(index + 3) % palette.length];
  return `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360" viewBox="0 0 640 360">
    <rect width="640" height="360" fill="${background}"/>
    <path d="M0 260 L140 160 L270 245 L430 130 L640 255 L640 360 L0 360Z" fill="${accent}" opacity=".85"/>
    <circle cx="${120 + index * 41 % 400}" cy="105" r="46" fill="${accent}"/>
    <rect y="292" width="640" height="68" fill="${background}" opacity=".92"/>
    <text x="34" y="334" fill="#ffffff" font-family="Arial, sans-serif" font-size="26">STILL ${String(index + 1).padStart(2, '0')} / ${total}</text>
  </svg>`;
}

async function startVite(cacheDir) {
  const viteModule = require.resolve('vite', { paths: [frontend] });
  const { createServer } = await import(pathToFileURL(viteModule));
  const vite = await createServer({
    root: frontend, configFile: false, esbuild: { jsx: 'automatic' }, cacheDir,
    optimizeDeps: { entries: [entry.slice(1)] },
    server: { host: '127.0.0.1', port: 0, hmr: false },
  });
  await vite.listen();
  return { vite, url: `http://127.0.0.1:${vite.httpServer.address().port}${entry}` };
}

async function routeStills(page, { total, failures = [] }) {
  const requests = [];
  await page.route(/\/api\/tasks\/stills-test\/fanart\/(\d+)/, async route => {
    const requestUrl = new URL(route.request().url());
    const index = Number(requestUrl.pathname.match(/\/fanart\/(\d+)$/)[1]);
    requests.push({ index, width: requestUrl.searchParams.get('width') });
    if (failures.includes(index)) {
      await route.fulfill({ status: 404, contentType: 'text/plain', body: 'still missing' });
      return;
    }
    await route.fulfill({ status: 200, contentType: 'image/svg+xml', body: stillSvg(index, total) });
  });
  return requests;
}

async function layout(page) {
  return page.evaluate(() => {
    const grid = document.querySelector('.stills');
    const cards = [...grid.children];
    const rects = cards.map(card => card.getBoundingClientRect());
    const image = cards[0]?.querySelector('img');
    return {
      viewport: [innerWidth, innerHeight],
      documentScrollWidth: document.documentElement.scrollWidth,
      gridClientWidth: grid.clientWidth,
      gridScrollWidth: grid.scrollWidth,
      cardCount: cards.length,
      columns: new Set(rects.map(rect => Math.round(rect.x))).size,
      cardWidths: rects.map(rect => Number(rect.width.toFixed(1))),
      cardHeights: rects.map(rect => Number(rect.height.toFixed(1))),
      gap: Number.parseFloat(getComputedStyle(grid).gap),
      objectFit: image && getComputedStyle(image).objectFit,
    };
  });
}

function assertNoOverflow(metrics, label) {
  assert.equal(metrics.documentScrollWidth, metrics.viewport[0], `${label}: page has no horizontal overflow`);
  assert.equal(metrics.gridScrollWidth, metrics.gridClientWidth, `${label}: stills grid has no horizontal overflow`);
}

async function waitForStills(page, count) {
  await page.waitForFunction(value => document.querySelectorAll('.stills .still').length === value, count);
  await page.waitForFunction(() => [...document.querySelectorAll('.stills .still img')].every(image => image.complete));
}

async function waitForCards(page, count) {
  await page.waitForFunction(value => document.querySelectorAll('.stills .still').length === value, count);
}

async function shot(page, size, name) {
  if (!screenshots) return;
  await page.screenshot({ path: path.join(screenshots, `${size}-${name}.png`), animations: 'disabled' });
}

async function verifySize(browser, base, size, records) {
  const page = await browser.newPage({ viewport: dimensions[size] });
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.stack));
  try {
    const requests = await routeStills(page, { total: 9 });
    await page.goto(`${base}&count=9`);
    await waitForStills(page, 6);
    await page.getByRole('heading', { name: '剧照', exact: true }).waitFor();
    await page.getByText('9 张', { exact: true }).waitFor();

    const collapsed = await layout(page);
    assertNoOverflow(collapsed, `${size} collapsed`);
    assert.equal(collapsed.cardCount, 6);
    assert.equal(collapsed.objectFit, 'contain', `${size}: thumbnails show the complete frame`);
    if (size === 'desktop') {
      assert.ok(collapsed.columns >= 4, `desktop: ${collapsed.columns} columns`);
      assert.ok(collapsed.cardWidths.every(width => width >= 220 && width <= 260), `desktop card widths ${collapsed.cardWidths}`);
    } else {
      assert.equal(collapsed.columns, 2);
      assert.ok(collapsed.cardWidths.every(width => width > 150), `mobile card widths ${collapsed.cardWidths}`);
    }
    assert.deepEqual(requests.map(item => item.index).sort((a, b) => a - b), [0, 1, 2, 3, 4, 5],
      `${size}: collapsed grid loads six thumbnails`);
    assert.ok(requests.every(item => item.width === '320'), `${size}: grid cards request the 320px derivative`);
    await shot(page, size, 'stills-collapsed');

    const more = page.getByRole('button', { name: '展开其余 3 张', exact: true });
    assert.equal(await more.getAttribute('aria-expanded'), 'false');
    await more.click();
    await waitForStills(page, 9);
    assert.equal(await page.getByRole('button', { name: '收起剧照', exact: true }).getAttribute('aria-expanded'), 'true');
    const expanded = await layout(page);
    assertNoOverflow(expanded, `${size} expanded`);
    assert.equal(expanded.cardCount, 9);
    assert.deepEqual(requests.map(item => item.index).sort((a, b) => a - b), [0, 1, 2, 3, 4, 5, 6, 7, 8]);
    assert.ok(requests.every(item => item.width === '320'), `${size}: expanded grid requests 320px derivatives`);
    await shot(page, size, 'stills-expanded');

    const second = page.getByRole('button', { name: '查看剧照 2 / 9', exact: true });
    await second.click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('heading', { name: '剧照 2 / 9', exact: true }).waitFor();
    assert.equal(await page.evaluate(() => {
      const open = document.querySelector('dialog[open]');
      return Boolean(open && open.contains(document.activeElement));
    }), true, `${size}: focus enters the lightbox`);
    await page.keyboard.press('ArrowRight');
    await dialog.getByRole('heading', { name: '剧照 3 / 9', exact: true }).waitFor();
    await page.keyboard.press('ArrowLeft');
    await dialog.getByRole('heading', { name: '剧照 2 / 9', exact: true }).waitFor();
    await dialog.getByRole('button', { name: '下一张', exact: true }).click();
    await dialog.getByRole('heading', { name: '剧照 3 / 9', exact: true }).waitFor();
    await dialog.getByRole('button', { name: '上一张', exact: true }).click();
    await dialog.getByRole('heading', { name: '剧照 2 / 9', exact: true }).waitFor();
    await shot(page, size, 'stills-lightbox');

    await page.evaluate(() => { document.documentElement.dataset.privacyMode = '1'; });
    assert.match(await page.locator('.stills .still img').first().evaluate(image => getComputedStyle(image).filter), /blur\(18px\)/);
    assert.match(await page.locator('.lightbox img').evaluate(image => getComputedStyle(image).filter), /blur\(22px\)/);
    await shot(page, size, 'stills-lightbox-privacy');
    await page.evaluate(() => { document.documentElement.dataset.privacyMode = '0'; });
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached' });
    assert.equal(await second.evaluate(element => element === document.activeElement), true, `${size}: focus returns to the thumbnail`);
    assert.deepEqual(errors, []);
    records.push({ size, collapsed, expanded });
    console.log(`${size}: ${collapsed.columns} columns, ${collapsed.cardWidths[0]}px still, ${expanded.cardCount} expanded, no horizontal overflow`);
  } finally {
    await page.close();
  }
}

async function verifyAllScroll(browser, base, size, records) {
  const page = await browser.newPage({ viewport: dimensions[size] });
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.stack));
  try {
    const requests = await routeStills(page, { total: 12 });
    await page.goto(`${base}&count=12&limit=6&showAll=1&layout=film&retry=1`);
    await waitForCards(page, 12);
    await page.getByRole('heading', { name: '剧照', exact: true }).waitFor();
    await page.getByText('12 张', { exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: /展开其余/ }).count(), 0, `${size}: show-all has no expander`);
    assert.equal(await page.getByRole('button', { name: '重试失败图片', exact: true }).count(), 0, `${size}: show-all hides the retry entry`);
    assert.equal(await page.locator('.stills .still img').first().getAttribute('loading'), 'lazy', `${size}: stills stay lazy-loaded`);

    const grid = page.locator('.stills');
    const metrics = await grid.evaluate(element => {
      const cards = [...element.children].map(card => card.getBoundingClientRect());
      return {
        clientWidth: element.clientWidth, scrollWidth: element.scrollWidth,
        cardWidths: cards.map(rect => Number(rect.width.toFixed(1))),
        documentScrollWidth: document.documentElement.scrollWidth,
      };
    });
    assert.ok(metrics.scrollWidth > metrics.clientWidth, `${size}: twelve stills overflow into the horizontal scroller`);
    assert.equal(metrics.documentScrollWidth, dimensions[size].width, `${size}: page keeps no horizontal overflow`);
    const cardWidth = size === 'desktop' ? 160 : 144;
    assert.ok(metrics.cardWidths.every(width => width === cardWidth), `${size} card widths ${metrics.cardWidths}`);
    await page.waitForFunction(() => {
      const image = document.querySelector('.stills .still img');
      return Boolean(image && image.complete && image.naturalWidth > 0);
    });
    assert.ok(requests.every(item => item.width === '320'), `${size}: film cards request the 320px derivative`);
    const last = page.locator('.stills .still').last();
    if (size === 'mobile') {
      assert.equal(await last.locator('img').count(), 0, 'mobile: the far off-screen still waits for the scroll window');
      assert.equal(requests.some(item => item.index === 11), false, 'mobile: no request for the far off-screen still');
    }
    await last.scrollIntoViewIfNeeded();
    await page.waitForFunction(() => {
      const image = document.querySelector('.stills .still:last-child img');
      return Boolean(image && image.complete && image.naturalWidth > 0);
    });
    assert.match(await page.locator('.stills .still:last-child img').evaluate(image => image.currentSrc), /[?&]width=320(?:&|$)/,
      `${size}: the last still loads its 320px derivative after scrolling`);
    const end = await grid.evaluate(element => ({
      scrollLeft: element.scrollLeft, maxScroll: element.scrollWidth - element.clientWidth,
    }));
    assert.ok(end.scrollLeft >= end.maxScroll - 1, `${size}: scroller reaches the last still (${end.scrollLeft}/${end.maxScroll})`);
    assert.equal(await last.evaluate(element => {
      const card = element.getBoundingClientRect();
      const view = element.parentElement.getBoundingClientRect();
      return card.left >= view.left - 1 && card.right <= view.right + 1;
    }), true, `${size}: last still is fully visible at the end`);
    await shot(page, size, 'stills-all-end');

    await last.click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('heading', { name: '剧照 12 / 12', exact: true }).waitFor();
    assert.equal(await page.evaluate(() => {
      const open = document.querySelector('dialog[open]');
      return Boolean(open && open.contains(document.activeElement));
    }), true, `${size}: focus enters the last still lightbox`);
    await page.keyboard.press('ArrowLeft');
    await dialog.getByRole('heading', { name: '剧照 11 / 12', exact: true }).waitFor();
    await page.keyboard.press('ArrowRight');
    await dialog.getByRole('heading', { name: '剧照 12 / 12', exact: true }).waitFor();
    await page.evaluate(() => { document.documentElement.dataset.privacyMode = '1'; });
    assert.match(await page.locator('.stills .still img').first().evaluate(image => getComputedStyle(image).filter), /blur\(18px\)/);
    assert.match(await page.locator('.lightbox img').evaluate(image => getComputedStyle(image).filter), /blur\(22px\)/);
    await shot(page, size, 'stills-all-lightbox-privacy');
    await page.evaluate(() => { document.documentElement.dataset.privacyMode = '0'; });
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached' });
    assert.equal(await last.evaluate(element => element === document.activeElement), true, `${size}: focus returns to the last still`);
    assert.deepEqual(errors, []);
    records.push({ size: `${size}-all`, metrics, message: 'twelve stills scroll to the last, lightbox and privacy stay wired' });
    console.log(`${size}: ${metrics.cardWidths.length} stills scroll from ${metrics.clientWidth}px to ${metrics.scrollWidth}px`);
  } finally {
    await page.close();
  }
}

async function verifyTaskDetailLimit(browser, base) {
  for (const size of ['desktop', 'mobile']) {
    const page = await browser.newPage({ viewport: dimensions[size] });
    page.setDefaultTimeout(6000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.stack));
    try {
      await routeStills(page, { total: 9 });
      await page.goto(`${base}&count=9&limit=8`);
      await waitForStills(page, 8);
      assert.equal(await page.getByRole('button', { name: '展开其余 1 张', exact: true }).count(), 1, `${size}: task detail keeps the eight-still expander`);
      await page.getByRole('button', { name: '展开其余 1 张', exact: true }).click();
      await waitForStills(page, 9);
      assert.equal(await page.getByRole('button', { name: '收起剧照', exact: true }).count(), 1);
      assert.deepEqual(errors, []);
      console.log(`${size}: task detail previews eight stills and expands to nine`);
    } finally {
      await page.close();
    }
  }
}

async function verifyEight(browser, base) {
  const page = await browser.newPage({ viewport: dimensions.mobile });
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.stack));
  try {
    const requests = await routeStills(page, { total: 8 });
    await page.goto(`${base}&count=8&limit=8`);
    await waitForStills(page, 8);
    assert.equal(await page.getByText('8 张', { exact: true }).count(), 1);
    assert.equal(await page.getByRole('button', { name: /展开其余/ }).count(), 0, 'eight stills need no expand button');
    assert.deepEqual(requests.map(item => item.index).sort((a, b) => a - b), [0, 1, 2, 3, 4, 5, 6, 7]);
    assert.ok(requests.every(item => item.width === '320'), 'task detail previews 320px derivatives');
    assert.deepEqual(errors, []);
    console.log('mobile: exactly eight stills render without an expand button');
  } finally {
    await page.close();
  }
}

async function verifyError(browser, base, records) {
  const page = await browser.newPage({ viewport: dimensions.mobile });
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.stack));
  try {
    await routeStills(page, { total: 5, failures: [1] });
    await page.goto(`${base}&count=5`);
    await waitForStills(page, 5);
    const broken = page.locator('.stills .still').nth(1);
    await broken.locator('.artwork-missing').waitFor();
    assert.match(await broken.locator('.artwork-missing').innerText(), /剧照 2 \/ 5/);
    assert.equal(await page.locator('.stills .still').nth(0).locator('img').evaluate(image => image.naturalWidth > 0), true);
    assertNoOverflow(await layout(page), 'mobile image error');
    await broken.click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('heading', { name: '剧照 2 / 5', exact: true }).waitFor();
    await dialog.locator('.lightbox .artwork-missing').waitFor();
    await shot(page, 'mobile', 'stills-error');
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached' });
    assert.deepEqual(errors, []);
    records.push({ size: 'mobile-error', message: 'index 1 renders the artwork fallback in grid and lightbox' });
  } finally {
    await page.close();
  }
}

async function verifyEmptyAndRetry(browser, base) {
  const page = await browser.newPage({ viewport: dimensions.mobile });
  page.setDefaultTimeout(6000);
  try {
    await routeStills(page, { total: 0 });
    await page.goto(`${base}&count=0`);
    await page.getByText('暂无剧照。', { exact: true }).waitFor();
    assert.equal(await page.locator('.stills').count(), 0);
    assert.equal(await page.getByText('0 张', { exact: true }).count(), 1);
    await page.goto(`${base}&count=3&retry=1`);
    await waitForStills(page, 3);
    assert.equal(await page.getByRole('button', { name: '重试失败图片', exact: true }).isVisible(), true);
    assert.equal(await page.getByRole('button', { name: /展开其余/ }).count(), 0);
  } finally {
    await page.close();
  }
}

(async () => {
  if (screenshots) await mkdir(screenshots, { recursive: true });
  const cacheDir = await mkdtemp(path.join(tmpdir(), 'javsp-film-stills-'));
  const { vite, url } = await startVite(cacheDir);
  const browser = await chromium.launch({ headless: true });
  const records = [];
  try {
    const base = `${url}?`;
    for (const size of ['desktop', 'mobile']) await verifySize(browser, base, size, records);
    for (const size of ['desktop', 'mobile']) await verifyAllScroll(browser, base, size, records);
    await verifyTaskDetailLimit(browser, base);
    await verifyEight(browser, base);
    await verifyError(browser, base, records);
    await verifyEmptyAndRetry(browser, base);
    if (measurements) {
      const { writeFile } = await import('node:fs/promises');
      await writeFile(measurements, JSON.stringify(records, null, 2) + '\n');
    }
    console.log(JSON.stringify(records, null, 2));
    console.log('剧照网格、展开、全量横滑、任务详情 8 张上限、灯箱编号与键盘、隐私模糊、错误回退、空状态与重试入口通过');
  } finally {
    await browser.close();
    await vite.close();
    await rm(cacheDir, { recursive: true, force: true });
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
