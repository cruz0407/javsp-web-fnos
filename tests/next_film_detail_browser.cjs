const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const { mkdir, readFile, writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_FILM_DETAIL_SCREENSHOTS && path.resolve(root, process.env.NEXT_FILM_DETAIL_SCREENSHOTS);
const measurements = process.env.NEXT_FILM_DETAIL_MEASUREMENTS;
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const stillSizes = [[1200, 675], [675, 1200], [320, 180]];
const longTitle = '碎片日记：我们沿着旧海岸去寻找一封没有寄出的信，在天亮之前回到车站并记下沿途每一盏灯';
const digest = value => createHash('sha256').update(value).digest('hex');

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

async function layout(page) {
  return page.evaluate(() => {
    const box = selector => {
      const element = document.querySelector(selector);
      if (!element) return null;
      const bounds = element.getBoundingClientRect();
      return {
        x: Number(bounds.x.toFixed(2)), y: Number(bounds.y.toFixed(2)),
        w: Number(bounds.width.toFixed(2)), h: Number(bounds.height.toFixed(2)),
      };
    };
    const title = document.querySelector('.film-detail-heading h1');
    return {
      viewport: [innerWidth, innerHeight],
      scrollWidth: document.documentElement.scrollWidth,
      hero: box('.film-detail-hero'),
      artwork: box('.film-artwork'),
      title: title ? { ...box('.film-detail-heading h1'), lineHeight: parseFloat(getComputedStyle(title).lineHeight) } : null,
      actions: box('.film-detail-actions'),
      meta: box('.film-detail-meta'),
      stills: box('.film-detail-stills .stills'),
      facts: box('.film-facts'),
      stillDisplay: getComputedStyle(document.querySelector('.film-detail-stills .stills')).display,
      seriesCount: document.querySelectorAll('.film-code-link').length,
      ratingCount: document.querySelectorAll('.film-rating').length,
      actorLinks: [...document.querySelectorAll('.film-actresses a')].map(link => link.textContent),
      backdropFilter: getComputedStyle(document.querySelector('.film-detail-backdrop-image')).filter,
      heroFilter: getComputedStyle(document.querySelector('.film-artwork img')).filter,
    };
  });
}

async function waitForDecoded(page, selector) {
  await page.waitForFunction(value => {
    const image = document.querySelector(value);
    return Boolean(image && image.complete && image.naturalWidth > 0);
  }, selector);
}

// naturalWidth is density-adjusted for srcset candidates; decode the selected
// resource itself to assert the derivative dimensions the server produced.
async function decodedResource(page, selector) {
  return page.evaluate(async value => {
    const image = document.querySelector(value);
    await image.decode();
    const response = await fetch(image.currentSrc);
    const bitmap = await createImageBitmap(await response.blob());
    return {
      size: [bitmap.width, bitmap.height], url: image.currentSrc,
      type: response.headers.get('content-type'),
    };
  }, selector);
}

// The blurred base is a CSS background over the hero's already decoded URL; no
// second <img> decodes the same 1280-wide JPEG.
async function waitBackdrop(page) {
  await page.waitForFunction(() => {
    const element = document.querySelector('.film-detail-backdrop-image');
    return Boolean(element && getComputedStyle(element).backgroundImage.includes('/backdrop?'));
  });
}

async function decodedBackground(page, selector) {
  return page.evaluate(async value => {
    const element = document.querySelector(value);
    const background = element ? getComputedStyle(element).backgroundImage : '';
    const url = background && background !== 'none'
      ? background.replace(/^url\(["']?/, '').replace(/["']?\)$/, '') : '';
    if (!url) throw Error(`no background image on ${value}`);
    const response = await fetch(url);
    const bitmap = await createImageBitmap(await response.blob());
    return { size: [bitmap.width, bitmap.height], url, type: response.headers.get('content-type') };
  }, selector);
}

async function shot(page, size, name, viewport) {
  await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]')].every(image => {
    const bounds = image.getBoundingClientRect();
    const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight
      && bounds.right > 0 && bounds.left < innerWidth;
    return !visible || (image.complete && image.naturalWidth > 0);
  }));
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size} ${name} overflows`);
  if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
}

async function lightboxState(page) {
  return page.evaluate(() => {
    const dialog = document.querySelector('dialog[open]');
    const stage = document.querySelector('.still-lightbox-stage');
    const image = stage.querySelector('img');
    const box = element => {
      const bounds = element.getBoundingClientRect();
      return {
        x: Number(bounds.x.toFixed(2)), y: Number(bounds.y.toFixed(2)),
        w: Number(bounds.width.toFixed(2)), h: Number(bounds.height.toFixed(2)),
      };
    };
    return {
      dialog: box(dialog),
      stage: box(stage),
      image: image ? box(image) : null,
      natural: image ? [image.naturalWidth, image.naturalHeight] : null,
      objectFit: image ? getComputedStyle(image).objectFit : null,
      buttons: [...document.querySelectorAll('.still-lightbox-actions .button')].map(button => ({
        text: button.textContent, ...box(button),
      })),
      loading: Boolean(document.querySelector('.still-lightbox-loading')),
    };
  });
}

function assertSameBox(actual, expected, label) {
  for (const key of ['x', 'y', 'w', 'h']) {
    assert.ok(Math.abs(actual[key] - expected[key]) < 0.1, `${label} ${key}: ${actual[key]} vs ${expected[key]}`);
  }
}

function assertContained(state, label) {
  const { stage, image } = state;
  assert.ok(image.x >= stage.x - 0.1 && image.y >= stage.y - 0.1, `${label}: image starts inside stage`);
  assert.ok(image.x + image.w <= stage.x + stage.w + 0.1, `${label}: image ends inside stage horizontally`);
  assert.ok(image.y + image.h <= stage.y + stage.h + 0.1, `${label}: image ends inside stage vertically`);
  assert.ok(Math.abs((image.x + image.w / 2) - (stage.x + stage.w / 2)) < 1, `${label}: image is horizontally centered`);
  assert.ok(Math.abs((image.y + image.h / 2) - (stage.y + stage.h / 2)) < 1, `${label}: image is vertically centered`);
}

async function verifyStillSwitch(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  try {
    await login(page, live.url);
    const backdropResponsePromise = page.waitForResponse(response => {
      const url = new URL(response.url());
      return url.pathname === '/api/tasks/preview-002/backdrop';
    });
    await page.goto(`${live.url}/next#/library?q=DEMO-002`);
    await page.getByRole('link', { name: /海岸放映室/ }).first().click();
    await page.getByRole('heading', { name: '海岸放映室', exact: true }).waitFor();
    const backdropResponse = await backdropResponsePromise;
    await page.locator('.film-artwork img').waitFor();
    await page.locator('.stills .still').first().waitFor();
    const desktop = size === 'desktop';
    const layoutResult = await layout(page);
    assert.equal(layoutResult.scrollWidth, viewport.width, `${size}: detail has no horizontal overflow`);
    assert.equal(layoutResult.stillDisplay, 'flex', `${size}: stills are a horizontal row`);
    assert.ok(layoutResult.hero.h >= 260, `${size}: hero is substantial`);
    assert.deepEqual(layoutResult.actorLinks, ['纪舟']);
    assert.equal(layoutResult.seriesCount, 1, `${size}: the film number prefix is the only series entry`);
    assert.equal(layoutResult.ratingCount, 1, `${size}: real score renders one rating`);
    assert.match(layoutResult.backdropFilter, /blur\(42px\)/, `${size}: fanart backdrop is blurred`);
    assert.equal(await page.locator('.film-tools').count(), 0, `${size}: film-tools bar removed`);
    assert.equal(await page.locator('.film-series-card').count(), 0, `${size}: top series card removed`);
    const backdrop = page.locator('.film-detail-backdrop-image');
    const hero = page.locator('.film-artwork img');
    await backdrop.waitFor();
    await hero.waitFor();
    await waitBackdrop(page);
    assert.equal(await hero.isVisible(), true, `${size}: the wide hero image is visible`);
    assert.equal(backdropResponse.status(), 200, `${size}: backdrop lookup succeeds`);
    assert.match(await backdrop.evaluate(element => getComputedStyle(element).backgroundImage), /\/backdrop\?/, `${size}: backdrop requests the wide fanart entry`);
    assert.doesNotMatch(await backdrop.evaluate(element => getComputedStyle(element).backgroundImage), /\/fanart\/|\/cover\//, `${size}: backdrop is not a still or poster`);
    assert.match(await hero.getAttribute('src'), /\/backdrop\?/, `${size}: the visible hero requests the wide fanart entry`);
    assert.doesNotMatch(await hero.getAttribute('src'), /\/fanart\/|\/cover\//, `${size}: the visible hero is not a still or poster`);
    assert.equal(await page.locator('.film-detail-backdrop img').count(), 0, `${size}: the blurred base decodes no second image`);
    const expectedTier = desktop ? [1280, 720] : [768, 432];
    const expectedWidth = desktop ? 1280 : 768;
    const resources = {
      backdrop: await decodedBackground(page, '.film-detail-backdrop-image'),
      hero: await decodedResource(page, '.film-artwork img'),
    };
    for (const [name, resource] of Object.entries(resources)) {
      assert.deepEqual(resource.size, expectedTier, `${size}: ${name} decodes the ${expectedWidth}px fanart derivative`);
      assert.match(resource.url, new RegExp(`[?&]width=${expectedWidth}(?:&|$)`), `${size}: ${name} requests the viewport tier`);
      assert.equal(resource.type, 'image/jpeg', `${size}: ${name} derivative is a JPEG`);
    }
    assert.equal(resources.hero.url, resources.backdrop.url, `${size}: hero and blurred base share one fanart resource`);
    const fixtureArtwork = await Promise.all(['poster.jpg', 'fanart.jpg', 'extrafanart/0.jpg'].map(name =>
      readFile(path.join(live.fixture, 'media', 'DEMO-002', name))));
    const artworkHashes = fixtureArtwork.map(digest);
    assert.equal(new Set(artworkHashes).size, 3, `${size}: poster, fanart and first still are distinct fixtures`);
    const backdropHash = digest(await backdropResponse.body());
    const heroHash = digest(await (await page.request.get(resources.hero.url)).body());
    assert.equal(backdropHash, heroHash, `${size}: blurred base and hero download the same derivative bytes`);
    for (const [label, hash] of [['poster', artworkHashes[0]], ['original fanart', artworkHashes[1]], ['first still', artworkHashes[2]]]) {
      assert.notEqual(heroHash, hash, `${size}: visible hero derivative is not the ${label} source`);
    }
    const posterThumb = page.locator('.film-poster-thumb img');
    await posterThumb.waitFor();
    assert.match(await posterThumb.getAttribute('src'), /\/cover\/0\?/, `${size}: the poster is the vertical detail thumbnail`);
    assert.equal(await page.locator('.film-poster-thumb img').count(), 1, `${size}: exactly one vertical poster thumbnail`);
    assert.equal((await decodedResource(page, '.film-poster-thumb img')).size[0], 360,
      `${size}: the detail poster thumbnail is bounded`);
    if (desktop) {
      assert.ok(layoutResult.actions.x + layoutResult.actions.w < layoutResult.meta.x, 'desktop: actions sit left of metadata');
      assert.ok(layoutResult.actions.y === layoutResult.meta.y, 'desktop: actions and metadata share a row');
    } else {
      assert.ok(layoutResult.meta.y < layoutResult.actions.y, 'mobile: metadata sits above actions');
      assert.ok(layoutResult.actions.w === layoutResult.meta.w, 'mobile: both columns use the content width');
    }
    await page.evaluate(async () => {
      const images = [...document.querySelectorAll('.stills .still img, .film-artwork img')];
      await Promise.all(images.map(image => image.decode()));
    });
    await shot(page, size, 'detail', viewport);
    if (output) await page.screenshot({ path: path.join(output, `${size}-detail-full.png`), fullPage: true, animations: 'disabled' });

    const seriesLink = page.locator('.film-code-link');
    await seriesLink.getByText('CJOD', { exact: true }).waitFor();
    assert.equal(await seriesLink.textContent(), 'CJOD', `${size}: only the letters are linked`);
    assert.match(await seriesLink.getAttribute('href'), /by=series/);
    assert.match(await seriesLink.getAttribute('href'), /group=CJOD/);
    const codeCell = page.locator('.film-facts dd').first();
    assert.equal((await codeCell.textContent()).trim(), 'CJOD-522', `${size}: the whole film number stays visible`);
    assert.equal(await page.getByRole('link', { name: 'CJOD-522', exact: true }).count(), 0, `${size}: the whole film number is not a link`);
    assert.equal(await codeCell.locator('a').count(), 1, `${size}: only the prefix is linked`);
    await seriesLink.click();
    await page.getByRole('heading', { name: 'CJOD', exact: true }).waitFor();
    await page.goBack();
    await page.getByRole('heading', { name: '海岸放映室', exact: true }).waitFor();
    const actressLink = page.locator('.film-actresses a').first();
    assert.match(await actressLink.getAttribute('href'), /by=actress/);
    await actressLink.click();
    await page.getByRole('heading', { name: '纪舟', exact: true }).waitFor();
    await page.goBack();
    await page.getByRole('heading', { name: '海岸放映室', exact: true }).waitFor();

    const management = page.locator('details.film-management');
    await management.locator('summary').click();
    await management.getByText('NFO', { exact: true }).waitFor();
    await management.getByText('整理目录', { exact: true }).waitFor();
    await management.locator('summary').click();

    const privacy = page.locator(desktop ? '.sidebar .privacy-toggle input' : '.mobile-header .privacy-toggle input');
    await privacy.check();
    assert.match(await page.locator('.film-artwork img').evaluate(image => getComputedStyle(image).filter), /blur\(18px\)/,
      `${size}: the fanart hero is masked`);
    assert.match(await page.locator('.film-detail-backdrop-image').evaluate(image => getComputedStyle(image).filter), /blur\(40px\) brightness\(0\.3\)/);
    assert.match(await page.locator('.stills .still img').first().evaluate(image => getComputedStyle(image).filter), /blur\(18px\)/);
    await shot(page, size, 'detail-privacy', viewport);
    await privacy.uncheck();

    await page.getByRole('button', { name: '查看剧照 1 / 3', exact: true }).click();
    await page.getByRole('dialog').waitFor();
    await waitForDecoded(page, '.still-lightbox-stage img');
    const states = [];
    for (let index = 0; index < stillSizes.length; index++) {
      const title = `剧照 ${index + 1} / 3`;
      await page.getByRole('heading', { name: title, exact: true }).waitFor();
      await waitForDecoded(page, '.still-lightbox-stage img');
      const state = await lightboxState(page);
      assert.deepEqual(state.natural, stillSizes[index], `${size}: still ${index + 1} natural size`);
      assert.equal(state.objectFit, 'contain', `${size}: still ${index + 1} uses contain`);
      assertContained(state, `${size} still ${index + 1}`);
      states.push(state);
      if (output) await page.screenshot({
        path: path.join(output, `${size}-lightbox-${['landscape', 'portrait', 'small'][index]}.png`),
        animations: 'disabled',
      });
      if (index < stillSizes.length - 1) {
        await page.keyboard.press('ArrowRight');
      }
    }
    for (const key of ['dialog', 'stage']) assertSameBox(states[2][key], states[0][key], `${size} ${key} stays fixed`);
    for (let index = 1; index < states.length; index++) {
      states[index].buttons.forEach((button, buttonIndex) => {
        assertSameBox(button, states[0].buttons[buttonIndex], `${size} ${button.textContent} stays fixed`);
      });
    }
    await page.getByRole('dialog').getByRole('button', { name: '上一张', exact: true }).click();
    await page.getByRole('heading', { name: '剧照 2 / 3', exact: true }).waitFor();
    await page.keyboard.press('Escape');
    await page.getByRole('dialog').waitFor({ state: 'detached' });
    assert.equal(await page.getByRole('button', { name: '查看剧照 1 / 3', exact: true }).evaluate(element => element === document.activeElement), true,
      `${size}: focus returns to the still trigger`);

    const detailWithoutStills = url => new URL(url).pathname === '/api/tasks/preview-002';
    await page.route(detailWithoutStills, async route => {
      const response = await route.fetch();
      const json = await response.json();
      json.fanart_count = 0;
      await route.fulfill({ response, json });
    });
    await page.goto(`${live.url}/next#/library?q=DEMO-002`);
    await page.reload();
    await page.getByRole('link', { name: /海岸放映室/ }).first().click();
    await page.getByRole('heading', { name: '海岸放映室', exact: true }).waitFor();
    await page.getByText('暂无剧照。').waitFor();
    const fanartOnly = page.locator('.film-detail-backdrop-image');
    await fanartOnly.waitFor();
    await waitBackdrop(page);
    assert.deepEqual((await decodedBackground(page, '.film-detail-backdrop-image')).size, expectedTier,
      `${size}: fanart derivative remains the backdrop without stills`);
    const heroWithoutStills = page.locator('.film-artwork img');
    assert.match(await heroWithoutStills.getAttribute('src'), /\/backdrop\?/, `${size}: the hero still uses fanart without stills`);
    assert.deepEqual((await decodedResource(page, '.film-artwork img')).size, expectedTier,
      `${size}: fanart derivative remains the visible hero without stills`);
    const fanartOnlyResponse = await page.request.get(`${live.url}/api/tasks/preview-002/backdrop?fresh=1`);
    assert.equal(fanartOnlyResponse.status(), 200, `${size}: fanart-only backdrop lookup succeeds`);
    assert.equal(digest(await fanartOnlyResponse.body()), artworkHashes[1], `${size}: fanart-only backdrop is still fanart.jpg`);
    await shot(page, size, 'detail-fanart-only', viewport);
    await page.unroute(detailWithoutStills);

    const missingBackdrop = '**/api/tasks/preview-002/backdrop*';
    await page.route(missingBackdrop, route => route.fulfill({ status: 404, body: '' }));
    await page.goto(`${live.url}/next#/film/preview-002`);
    await page.reload();
    await page.getByRole('heading', { name: '海岸放映室', exact: true }).waitFor();
    await page.waitForFunction(() => !document.querySelector('.film-artwork img')
      && !(document.querySelector('.film-detail-backdrop-image')?.style.backgroundImage || '').includes('/backdrop?'));
    assert.equal(await page.locator('.film-detail-backdrop-image').evaluate(element => getComputedStyle(element).backgroundImage), 'none',
      `${size}: missing fanart leaves the blurred base as the base colour`);
    assert.equal(await page.locator('.film-artwork').evaluate(element => getComputedStyle(element).backgroundColor),
      'rgb(38, 35, 36)', `${size}: missing fanart keeps the hero base color`);
    assert.equal(await page.locator('.film-artwork img').count(), 0,
      `${size}: a missing fanart hero does not fall back to the poster`);
    await page.locator('.film-poster-thumb img').waitFor();
    assert.match(await page.locator('.film-poster-thumb img').getAttribute('src'), /\/cover\/0\?/,
      `${size}: the poster remains visible in its vertical thumbnail`);
    await shot(page, size, 'detail-missing-fanart', viewport);
    await page.unroute(missingBackdrop);

    records.push({ size, layout: layoutResult, lightbox: states });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyLoadingAndContent(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  const delayed = '**/api/tasks/preview-002/fanart/0*';
  try {
    await login(page, live.url);
    await page.route(delayed, async route => {
      await new Promise(resolve => setTimeout(resolve, 1200));
      await route.continue();
    });
    await page.goto(`${live.url}/next#/film/preview-002`);
    await page.getByRole('heading', { name: '海岸放映室', exact: true }).waitFor();
    await page.getByRole('button', { name: '查看剧照 1 / 3', exact: true }).click();
    const loading = page.locator('.still-lightbox-loading');
    await loading.waitFor();
    const loadingState = await lightboxState(page);
    assert.equal(loadingState.loading, true, `${size}: loading placeholder is visible`);
    if (output) await page.screenshot({ path: path.join(output, `${size}-lightbox-loading.png`), animations: 'disabled' });
    await waitForDecoded(page, '.still-lightbox-stage img');
    await loading.waitFor({ state: 'detached' });
    const loadedState = await lightboxState(page);
    assertSameBox(loadedState.stage, loadingState.stage, `${size} stage does not move while loading`);
    loadedState.buttons.forEach((button, index) => {
      assertSameBox(button, loadingState.buttons[index], `${size} ${button.textContent} does not move while loading`);
    });
    await page.keyboard.press('Escape');
    await page.getByRole('dialog').waitFor({ state: 'detached' });
    await page.unroute(delayed);

    await page.route('**/api/tasks/preview-001*', async route => {
      const response = await route.fetch();
      const json = await response.json();
      json.progress.metadata.title = longTitle;
      json.progress.metadata.series = '';
      json.progress.metadata.dvdid = '123-456';
      json.progress.metadata.actress = Array.from({ length: 12 }, (_, index) => `演员${index + 1}`);
      await route.fulfill({ response, json });
    });
    await page.goto(`${live.url}/next#/film/preview-001`);
    await page.getByRole('heading', { name: longTitle, exact: true }).waitFor();
    const content = await layout(page);
    assert.equal(content.scrollWidth, viewport.width, `${size}: long title with 12 actors and no series does not overflow`);
    assert.ok(content.title.h <= content.title.lineHeight * 2 + 1, `${size}: long title is clamped to two lines`);
    assert.equal(content.actorLinks.length, 12, `${size}: every actress stays linked`);
    assert.equal(content.seriesCount, 0, `${size}: a number without leading letters renders no series link`);
    assert.equal((await page.locator('.film-facts dd').first().textContent()).trim(), '123-456',
      `${size}: a number without a prefix stays plain text`);
    assert.equal(await page.getByRole('link', { name: '123-456', exact: true }).count(), 0,
      `${size}: a number without a prefix is not clickable`);
    assert.equal(content.ratingCount, 0, `${size}: missing score renders no rating`);
    records.push({ size, loading: { before: loadingState, after: loadedState }, content });
    await shot(page, size, 'detail-long-title', viewport);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_FILM_DETAIL_PORT || 18920);
  const live = await start(port);
  const browser = await chromium.launch({ headless: true });
  const records = [];
  try {
    for (const size of ['desktop', 'mobile']) {
      await verifyStillSwitch(browser, live, size, sizing[size], records);
      await verifyLoadingAndContent(browser, live, size, sizing[size], records);
    }
    if (measurements) await writeFile(measurements, JSON.stringify(records, null, 2) + '\n');
    console.log(JSON.stringify(records, null, 2));
    console.log('详情整页布局、长标题/多演员/缺系列、真实混合尺寸灯箱固定按钮、加载占位与隐私通过');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
