// Regression: multi-page library return (button + browser back) and the fixed detail back control.
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir, writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.LIBRARY_DETAIL_RETURN_SCREENSHOTS && path.resolve(root, process.env.LIBRARY_DETAIL_RETURN_SCREENSHOTS);
const reportPath = process.env.LIBRARY_DETAIL_RETURN_REPORT && path.resolve(root, process.env.LIBRARY_DETAIL_RETURN_REPORT);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const targetScroll = 900;
const filteredHash = '#/library?q=mp4&by=producer&group=DEMO&sort=publish_date%3Aasc';
const mobileSafeArea = { top: 24, bottom: 20, left: 12, right: 12 };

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
      if ((await fetch(`${url}/health`).catch(() => null))?.ok) return { url, stop: () => child.kill() };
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

async function loadRange(page, count) {
  await page.waitForFunction(value => {
    window.scrollTo(0, document.scrollingElement.scrollHeight);
    return document.querySelectorAll('[aria-label="影片结果"] .poster-card').length >= value;
  }, count, { timeout: 15000, polling: 100 });
}

async function scrollRestored(page, position) {
  await page.waitForFunction(value => {
    const cards = document.querySelectorAll('[aria-label="影片结果"] .poster-card').length;
    const card = [...document.querySelectorAll('[aria-label="影片结果"] .poster-card[data-film-id]')]
      .find(element => element.dataset.filmId === value.id);
    const top = card ? card.getBoundingClientRect().top : Number.NaN;
    return cards >= value.cards && Math.abs(scrollY - value.y) <= 2 && Math.abs(top - value.cardTop) <= 2;
  }, position, { timeout: 15000, polling: 50 });
}

async function readLibrary(page) {
  return page.evaluate(() => ({
    cards: document.querySelectorAll('[aria-label="影片结果"] .poster-card').length,
    hash: location.hash,
    search: document.querySelector('input[name="query"]')?.value,
    sort: document.querySelectorAll('select')[1]?.value,
    y: Math.round(scrollY),
  }));
}

async function cardState(page, id) {
  return page.evaluate(filmId => {
    const card = [...document.querySelectorAll('[aria-label="影片结果"] .poster-card[data-film-id]')]
      .find(element => element.dataset.filmId === filmId);
    if (!card) return null;
    const rect = card.getBoundingClientRect();
    return { top: Math.round(rect.top), bottom: Math.round(rect.bottom), y: Math.round(scrollY) };
  }, id);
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

async function backControl(page, size) {
  const count = await page.locator('.film-back').count();
  assert.equal(count, 1, `${size}: exactly one existing return control`);
  return page.locator('.film-back').evaluate(element => {
    const rect = element.getBoundingClientRect();
    const style = getComputedStyle(element);
    const header = document.querySelector('.mobile-header')?.getBoundingClientRect();
    const sidebar = document.querySelector('.sidebar')?.getBoundingClientRect();
    return {
      position: style.position,
      visibility: style.visibility,
      left: Math.round(rect.left), top: Math.round(rect.top),
      right: Math.round(rect.right), bottom: Math.round(rect.bottom),
      width: Math.round(rect.width), height: Math.round(rect.height),
      headerBottom: header ? Math.round(header.bottom) : 0,
      sidebarRight: sidebar && style.display !== 'none' ? Math.round(sidebar.right) : 0,
      hit: (() => {
        const node = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
        return node ? Boolean(node.closest('.film-back')) : false;
      })(),
      scrollY: Math.round(scrollY),
    };
  });
}

function assertBackUsable(box, size, safeArea, viewport) {
  assert.equal(box.position, 'fixed', `${size}: return control is fixed`);
  assert.equal(box.visibility, 'visible', `${size}: return control is visible`);
  assert.ok(box.width >= 36 && box.height >= 36, `${size}: return target is ${box.width}x${box.height}`);
  assert.ok(box.left >= 0 && box.top >= 0 && box.right <= viewport.width && box.bottom <= viewport.height, `${size}: return control stays inside the viewport`);
  assert.ok(box.hit, `${size}: return control receives the click at its center`);
  if (size === 'mobile') {
    assert.ok(box.headerBottom > 0 && box.top > box.headerBottom, `${size}: back control sits below the sticky header (${box.top} > ${box.headerBottom})`);
    assert.ok(box.left >= safeArea.left + 8, `${size}: back control respects the left safe area (${box.left})`);
  } else {
    assert.ok(box.left > box.sidebarRight, `${size}: back control sits inside the content area (${box.left} > ${box.sidebarRight})`);
  }
}

async function setMobileSafeArea(page) {
  const session = await page.context().newCDPSession(page);
  await session.send('Emulation.setSafeAreaInsetsOverride', { insets: mobileSafeArea });
}

async function clickVisibleCard(page) {
  return page.evaluate(() => {
    const link = [...document.querySelectorAll('.poster-card a')].find(anchor => {
      const rect = anchor.getBoundingClientRect();
      return rect.top > 120 && rect.bottom < innerHeight - 60;
    });
    if (!(link instanceof HTMLAnchorElement)) throw Error('No visible poster card to click');
    const card = link.closest('.poster-card');
    const result = { id: card?.dataset.filmId, top: Math.round(card.getBoundingClientRect().top) };
    link.click();
    return result;
  });
}

async function verify(browser, live, size, viewport) {
  const context = await browser.newContext({ viewport });
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(String(error)));
  const evidence = { size, viewport, steps: [] };
  if (size === 'mobile') evidence.safeArea = mobileSafeArea;
  try {
    if (size === 'mobile') await setMobileSafeArea(page);
    await login(page, live.url);
    await page.getByLabel('搜索影片').fill('mp4');
    await page.getByLabel('搜索影片').press('Enter');
    await page.getByRole('link', { name: '片商', exact: true }).click();
    await page.getByRole('link', { name: 'DEMO，45 部影片' }).click();
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    await page.getByRole('combobox', { name: '排序', exact: true }).selectOption('publish_date:asc');
    await page.waitForTimeout(250);
    await loadRange(page, 36);
    await page.evaluate(target => window.scrollTo(0, target), targetScroll);
    await page.waitForTimeout(300);
    const before = await readLibrary(page);
    assert.equal(before.hash, filteredHash);
    assert.ok(before.cards >= 36 && before.y === targetScroll, `${size}: prepared a continued scrolled list`);

    // Delay card images after entering the detail so returning rebuilds with async artwork.
    const target = await clickVisibleCard(page);
    assert.ok(target.id, `${size}: clicked a visible card`);
    evidence.before = { ...before, cardId: target.id, cardTop: target.top };
    await page.waitForURL(/\/film\//);
    await page.getByRole('heading', { level: 1 }).waitFor();
    await page.waitForFunction(() => scrollY === 0);

    await page.route('**/api/tasks/*/cover/*', async route => {
      await new Promise(resolve => setTimeout(resolve, 220));
      await route.continue().catch(() => {});
    });

    // Fixed control at the top and after scrolling to the very bottom.
    const topBox = await backControl(page, size);
    assertBackUsable(topBox, size, mobileSafeArea, viewport);
    await page.locator('.film-detail .still').first().scrollIntoViewIfNeeded();
    await page.locator('.film-detail .still').first().click();
    await page.getByRole('dialog').waitFor();
    assert.equal(await page.locator('.film-back').evaluate(element => getComputedStyle(element).visibility), 'hidden',
      `${size}: lightbox hides the fixed return control behind the top-layer dialog`);
    await page.getByRole('button', { name: '关闭', exact: true }).click();
    await page.getByRole('dialog').waitFor({ state: 'detached' });
    await page.waitForFunction(() => getComputedStyle(document.querySelector('.film-back')).visibility === 'visible');

    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    await page.waitForFunction(() => scrollY > 0 && Math.abs(scrollY - (document.scrollingElement.scrollHeight - innerHeight)) <= 2);
    const bottomBox = await backControl(page, size);
    assertBackUsable(bottomBox, size, mobileSafeArea, viewport);
    assert.ok(Math.abs(bottomBox.top - topBox.top) <= 1 && Math.abs(bottomBox.left - topBox.left) <= 1,
      `${size}: fixed return control does not move while scrolling (${topBox.top},${topBox.left} -> ${bottomBox.top},${bottomBox.left})`);
    await shot(page, viewport, `${size}-detail-bottom-back`);
    evidence.fixedControl = { top: topBox, bottom: bottomBox };
    evidence.bottomClick = { scrollY: bottomBox.scrollY, top: bottomBox.top, left: bottomBox.left, hit: bottomBox.hit };
    await page.mouse.click(bottomBox.left + bottomBox.width / 2, bottomBox.top + bottomBox.height / 2);
    await page.waitForURL(/#\/library/);
    await scrollRestored(page, { cards: before.cards, y: before.y, id: target.id, cardTop: target.top });
    const returned = await readLibrary(page);
    const returnedBeforeImages = await cardState(page, target.id);
    assert.equal(returned.hash, before.hash, `${size}: detail button keeps the filter URL`);
    assert.equal(returned.search, before.search, `${size}: detail button keeps the search`);
    assert.equal(returned.sort, before.sort, `${size}: detail button keeps the sort`);
    assert.ok(returned.cards >= before.cards, `${size}: detail button keeps the loaded range (${returned.cards}/${before.cards})`);
    assert.equal(returned.y, before.y, `${size}: detail button restores the viewport offset`);
    assert.ok(Math.abs(returnedBeforeImages.top - target.top) <= 1,
      `${size}: detail button restores the card offset (${target.top} -> ${returnedBeforeImages.top})`);
    await page.waitForTimeout(700);
    const returnedAfterImages = await cardState(page, target.id);
    assert.equal(returnedAfterImages.y, before.y, `${size}: delayed images do not jump the restored viewport`);
    assert.ok(Math.abs(returnedAfterImages.top - target.top) <= 1,
      `${size}: delayed images do not move the restored card (${returnedAfterImages.top})`);
    evidence.afterButton = {
      ...returned, yBefore: before.y, yAfterImages: returnedAfterImages.y,
      cardTopBefore: target.top, cardTopAfter: returnedBeforeImages.top, cardTopAfterImages: returnedAfterImages.top,
    };
    await shot(page, viewport, `${size}-library-restored-by-button`);

    // Repeated entries: alternately use browser back and the detail button.
    evidence.repeat = [];
    for (const mode of ['browser', 'button']) {
      const next = await clickVisibleCard(page);
      await page.waitForURL(/\/film\//);
      await page.getByRole('heading', { level: 1 }).waitFor();
      await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
      if (mode === 'browser') {
        await page.goBack();
      } else {
        const box = await backControl(page, size);
        assertBackUsable(box, size, mobileSafeArea, viewport);
        await page.mouse.click(box.left + box.width / 2, box.top + box.height / 2);
      }
      await page.waitForURL(/#\/library/);
      await scrollRestored(page, { cards: before.cards, y: before.y, id: next.id, cardTop: next.top });
      const again = await readLibrary(page);
      const againCard = await cardState(page, next.id);
      assert.equal(again.hash, before.hash, `${size}: ${mode} repeat preserves filters`);
      assert.equal(again.y, before.y, `${size}: ${mode} repeat preserves scroll`);
      assert.ok(Math.abs(againCard.top - next.top) <= 1, `${size}: ${mode} repeat preserves card offset`);
      evidence.repeat.push({ mode, cardId: next.id, cardTopBefore: next.top, cardTopAfter: againCard.top, y: again.y });
    }

    // Changing a filter replaces the history entry with a fresh top-of-list query.
    const sort = page.getByRole('combobox', { name: '排序', exact: true });
    await sort.selectOption('publish_date:desc');
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    await page.waitForFunction(() => scrollY === 0);
    const changed = await readLibrary(page);
    assert.equal(changed.y, 0, `${size}: sort change starts at the top`);
    assert.equal(changed.cards, 12, `${size}: sort change starts with the first page`);
    await page.getByLabel('搜索影片').fill('DEMO');
    const searchResponse = page.waitForResponse(response => {
      const url = new URL(response.url());
      return url.pathname === '/api/tasks' && url.searchParams.get('query') === 'DEMO';
    });
    await page.getByLabel('搜索影片').press('Enter');
    await searchResponse;
    await page.waitForTimeout(150);
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    await page.waitForFunction(() => scrollY === 0);
    const searched = await readLibrary(page);
    assert.equal(searched.y, 0, `${size}: search change starts at the top`);
    assert.equal(searched.search, 'DEMO', `${size}: search change keeps its own query`);
    evidence.filterReset = { sortChanged: changed, searchChanged: searched };

    // A fresh tab opening the filtered link starts fresh rather than reusing storage.
    const fresh = await context.newPage();
    try {
      await fresh.goto(`${live.url}/next${filteredHash}`);
      await fresh.waitForFunction(() => document.querySelectorAll('[aria-label="影片结果"] .poster-card').length === 12);
      await fresh.waitForTimeout(350);
      const freshState = await readLibrary(fresh);
      assert.deepEqual(freshState, { cards: 12, hash: filteredHash, search: 'mp4', sort: 'publish_date:asc', y: 0 },
        `${size}: fresh filtered entry starts with the first page at the top`);
      evidence.freshEntry = freshState;
    } finally {
      await fresh.close();
    }

    // Direct detail has no library source: safely fall back to the plain library.
    const direct = await context.newPage();
    try {
      if (size === 'mobile') await setMobileSafeArea(direct);
      await direct.goto(`${live.url}/next#/film/preview-001`);
      await direct.getByRole('heading', { level: 1 }).waitFor();
      const directBack = await backControl(direct, size);
      assertBackUsable(directBack, size, mobileSafeArea, viewport);
      assert.equal(await direct.locator('.film-back').getAttribute('href'), '#/library', `${size}: direct detail points at the plain library`);
      await direct.locator('.film-back').click();
      await direct.waitForURL(/#\/library$/);
      await direct.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
      const directState = await readLibrary(direct);
      assert.equal(directState.y, 0, `${size}: direct detail fallback starts at the top`);
      assert.equal(directState.hash, '#/library', `${size}: direct detail fallback drops filters`);
      evidence.directFallback = { href: '#/library', ...directState };
    } finally {
      await direct.close();
    }

    assert.deepEqual(errors, [], `${size} page errors`);
    evidence.errors = errors;
    evidence.ok = true;
  } catch (error) {
    evidence.ok = false;
    evidence.error = String(error && error.stack ? error.stack : error);
    evidence.final = await page.evaluate(() => ({
      hash: location.hash, y: scrollY, cards: document.querySelectorAll('.poster-card').length,
      back: document.querySelector('.film-back')?.getBoundingClientRect().toJSON() ?? null,
    })).catch(() => null);
    console.error('FAILED', size, JSON.stringify(evidence, null, 2));
    throw error;
  } finally {
    await context.close();
  }
  return evidence;
}

(async () => {
  const port = Number(process.env.LIBRARY_DETAIL_RETURN_PORT || 18898);
  const live = await start(port);
  const browser = await chromium.launch();
  const report = { testedAt: new Date().toISOString(), commit: process.env.TESTED_COMMIT || '', desktop: null, mobile: null };
  try {
    if (output) await mkdir(output, { recursive: true });
    for (const [size, viewport] of Object.entries(sizing)) {
      report[size] = await verify(browser, live, size, viewport);
      console.log(`${size}: library card offset, viewport restore, fixed bottom click, repeats, lightbox, direct fallback passed`);
    }
    if (reportPath) {
      await mkdir(path.dirname(reportPath), { recursive: true });
      await writeFile(reportPath, JSON.stringify(report, null, 2));
    }
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
