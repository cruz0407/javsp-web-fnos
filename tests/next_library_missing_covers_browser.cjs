const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const { mkdir, readFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_MISSING_COVERS_SCREENSHOTS && path.resolve(root, process.env.NEXT_MISSING_COVERS_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const sha256 = value => createHash('sha256').update(value).digest('hex');
const fixtureHash = (live, name) => readFile(path.join(live.fixture, name)).then(sha256);

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python',
    ['scripts/next_preview.py', '--port', String(port), '--missing-covers'],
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

const card = (page, name) => page.locator('.poster-card').filter({ hasText: name }).first();

async function imageInfo(page, locator) {
  await locator.evaluate(element => element.decode().catch(() => {}));
  const src = await locator.evaluate(element => element.currentSrc);
  const bytes = Buffer.from(await (await page.request.get(src)).body());
  const pixel = await locator.evaluate(async image => {
    const bitmap = await createImageBitmap(await (await fetch(image.currentSrc)).blob());
    const canvas = document.createElement('canvas');
    canvas.width = canvas.height = 1;
    const context = canvas.getContext('2d');
    context.drawImage(bitmap, 0, 0, 1, 1);
    return [...context.getImageData(0, 0, 1, 1).data].slice(0, 3);
  });
  return {
    url: new URL(src).pathname,
    size: await locator.evaluate(element => [element.naturalWidth, element.naturalHeight]),
    hash: sha256(bytes),
    pixel,
  };
}

async function cardImage(page, cardLocator) {
  const image = cardLocator.locator('.poster-artwork img');
  if (!(await image.count())) return null;
  return imageInfo(page, image);
}

async function detail(page, live, name) {
  const heading = page.getByRole('heading', { name, exact: true });
  await heading.waitFor();
  const hero = page.locator('.film-artwork img');
  const poster = page.locator('.film-poster-thumb img');
  const placeholder = page.locator('.film-poster-thumb .artwork-missing');
  await page.locator('.film-detail:not(.film-detail-skeleton)').waitFor();
  await page.waitForTimeout(250);
  return {
    hero: (await hero.count()) ? new URL(await hero.getAttribute('src'), live.url).pathname : null,
    poster: (await poster.count()) ? new URL(await poster.getAttribute('src'), live.url).pathname : null,
    posterPlaceholder: await placeholder.count(),
    heroInfo: (await hero.count()) ? await imageInfo(page, hero) : null,
    posterInfo: (await poster.count()) ? await imageInfo(page, poster) : null,
  };
}

async function shot(page, size, name) {
  if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
}

async function verify(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(12000);
  const errors = [];
  const responses = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('response', response => {
    const url = new URL(response.url());
    if (/\/api\/tasks\/[^/]+\/(cover\/0|backdrop)$/.test(url.pathname)) {
      responses.push({ path: url.pathname, status: response.status() });
    }
  });
  try {
    await login(page, live.url);
    const posterCard = card(page, '仅海报');
    const fanartCard = card(page, '仅横图');
    const noneCard = card(page, '无图影片');
    for (const item of [posterCard, fanartCard, noneCard]) await item.waitFor();
    await page.waitForFunction(() => !document.querySelector('.masonry')?.querySelector('.poster-skeleton'));

    const posterImage = await cardImage(page, posterCard);
    assert.equal(posterImage?.url, '/api/tasks/cover-poster-only/cover/0', `${size}: poster-only card requests its poster`);
    assert.equal(posterImage?.size[0], 360, `${size}: poster-only card decodes the bounded thumbnail`);
    const fanartImage = await cardImage(page, fanartCard);
    assert.equal(fanartImage?.url, '/api/tasks/cover-fanart-only/backdrop', `${size}: fanart-only card falls back to its own wide backdrop`);
    assert.deepEqual(fanartImage?.size, [480, 270], `${size}: fanart-only card decodes the wide backdrop derivative`);
    assert.equal(await cardImage(page, noneCard), null, `${size}: no-art card renders no image`);
    assert.match(await noneCard.locator('.artwork-missing').innerText(), /暂无封面/, `${size}: no-art card keeps a stable placeholder`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: library has no horizontal overflow`);
    await shot(page, size, 'library-missing-covers');

    // Running task: no local poster, library snapshot present, media server serves real JPEGs.
    const mediaCard = card(page, '媒体缺图运行中');
    await mediaCard.waitFor();
    const mediaPoster = await cardImage(page, mediaCard);
    const servedPoster = await fixtureHash(live, 'media-fixture/poster.jpg');
    const servedFanart = await fixtureHash(live, 'media-fixture/fanart.jpg');
    assert.equal(mediaPoster?.url, '/api/tasks/cover-media-running/cover/0', `${size}: running card requests the media Primary`);
    assert.deepEqual(mediaPoster?.size, [420, 600], `${size}: running card decodes the real served poster`);
    assert.equal(mediaPoster?.hash, servedPoster, `${size}: running card bytes are the served poster JPEG`);
    assert.notEqual(mediaPoster?.hash, servedFanart, `${size}: running card is not the served backdrop`);
    await mediaCard.click();
    const mediaDetail = await detail(page, live, '媒体缺图运行中');
    assert.equal(mediaDetail.hero, '/api/tasks/cover-media-running/backdrop', `${size}: running detail requests the media Backdrop`);
    assert.deepEqual(mediaDetail.heroInfo?.size, [1280, 720], `${size}: running detail decodes the real served fanart`);
    assert.equal(mediaDetail.heroInfo?.hash, servedFanart, `${size}: detail hero bytes are the served backdrop JPEG`);
    assert.equal(mediaDetail.poster, '/api/tasks/cover-media-running/cover/0', `${size}: running detail keeps the served poster`);
    assert.deepEqual(mediaDetail.posterInfo?.size, [420, 600], `${size}: running detail decodes the real served poster`);
    assert.equal(mediaDetail.posterInfo?.hash, servedPoster, `${size}: detail poster bytes are the served poster JPEG`);
    assert.notDeepEqual(mediaDetail.heroInfo?.pixel, mediaDetail.posterInfo?.pixel,
      `${size}: served backdrop and poster pixel features differ`);
    assert.equal((await page.request.get(`${live.url}/api/tasks/cover-media-running/cover/0?scope=task`)).status(), 404,
      `${size}: workbench scope still rejects the media fallback while running`);
    await shot(page, size, 'detail-media-running');
    await page.getByRole('link', { name: '返回影片库' }).click();

    // Normal completed film: portrait card shows poster, wide detail hero shows fanart.
    await page.goto(`${live.url}/next#/library?q=${encodeURIComponent('午夜信号')}`);
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
    const normalPosterCard = card(page, '午夜信号');
    await normalPosterCard.waitFor();
    const normalPoster = await cardImage(page, normalPosterCard);
    assert.equal(normalPoster?.url, '/api/tasks/preview-001/cover/0', `${size}: normal card uses the poster`);
    assert.ok(normalPoster.size[1] > normalPoster.size[0], `${size}: normal card is portrait`);
    await normalPosterCard.click();
    const normalDetail = await detail(page, live, '午夜信号');
    assert.match(normalDetail.hero, /^\/api\/tasks\/preview-001\/backdrop$/, `${size}: normal detail uses wide fanart`);
    assert.ok(normalDetail.heroInfo.size[0] > normalDetail.heroInfo.size[1], `${size}: normal detail hero is landscape`);
    assert.equal(normalDetail.poster, '/api/tasks/preview-001/cover/0', `${size}: normal detail keeps the poster thumbnail`);
    assert.ok(normalDetail.posterInfo.size[1] > normalDetail.posterInfo.size[0], `${size}: normal detail poster is portrait`);
    assert.notEqual(normalDetail.heroInfo.hash, normalDetail.posterInfo.hash, `${size}: hero and poster are distinct images`);
    await shot(page, size, 'detail-normal-poster-fanart');
    await page.getByRole('link', { name: '返回影片库' }).click();

    await posterCard.click();
    let state = await detail(page, live, '仅海报');
    assert.equal(state.hero, null, `${size}: poster-only detail has no wide backdrop`);
    assert.equal(state.poster, '/api/tasks/cover-poster-only/cover/0', `${size}: poster-only detail shows the vertical poster`);
    assert.equal(state.posterPlaceholder, 0);
    await shot(page, size, 'detail-poster-only');
    await page.getByRole('link', { name: '返回影片库' }).click();

    await fanartCard.click();
    state = await detail(page, live, '仅横图');
    assert.equal(state.hero, '/api/tasks/cover-fanart-only/backdrop', `${size}: fanart-only detail keeps the wide hero`);
    assert.equal(state.poster, null, `${size}: fanart-only detail never borrows the wide fanart as a poster`);
    assert.equal(state.posterPlaceholder, 1, `${size}: fanart-only detail shows a poster placeholder`);
    await shot(page, size, 'detail-fanart-only');
    await page.getByRole('link', { name: '返回影片库' }).click();

    await noneCard.click();
    state = await detail(page, live, '无图影片');
    assert.equal(state.hero, null, `${size}: no-art detail has no hero image`);
    assert.equal(state.poster, null, `${size}: no-art detail has no poster image`);
    assert.equal(state.posterPlaceholder, 1, `${size}: no-art detail keeps a poster placeholder`);
    await shot(page, size, 'detail-missing');
    await page.getByRole('link', { name: '返回影片库' }).click();

    // A failing cover API must fall back to the film's own backdrop, not blank.
    await page.route('**/api/tasks/preview-001/cover/0*', route => route.fulfill({ status: 500, body: '' }));
    await page.goto(`${live.url}/next#/library?q=${encodeURIComponent('午夜信号')}`);
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
    const normal = card(page, '午夜信号');
    await normal.waitFor();
    const fallback = await cardImage(page, normal);
    assert.equal(fallback?.url, '/api/tasks/preview-001/backdrop', `${size}: cover 500 falls back to the local backdrop`);
    assert.ok(fallback.size[0] > 0, `${size}: fallback backdrop decodes`);
    await shot(page, size, 'library-cover-500-fallback');
    await page.unroute('**/api/tasks/preview-001/cover/0*');
    await page.goto(`${live.url}/next#/library`);
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
    await posterCard.waitFor();

    await page.getByRole('switch', { name: '隐私模式' }).check();
    assert.match(await posterCard.locator('img').evaluate(image => getComputedStyle(image).filter), /blur\(18px\)/,
      `${size}: privacy blurs the poster card`);
    await posterCard.click();
    await page.getByRole('heading', { name: '仅海报', exact: true }).waitFor();
    assert.match(await page.locator('.film-poster-thumb img').evaluate(image => getComputedStyle(image).filter), /blur\(18px\)/,
      `${size}: privacy blurs the detail poster thumbnail`);
    await shot(page, size, 'detail-poster-privacy');
    assert.deepEqual(errors, [], `${size}: no page errors`);
    const byId = responses.filter(row => row.path.includes('cover-fanart-only'));
    assert.ok(byId.some(row => row.path.endsWith('/cover/0') && row.status === 404), `${size}: missing poster returns 404`);
    assert.ok(byId.some(row => row.path.endsWith('/backdrop') && row.status === 200), `${size}: own backdrop fills the card`);
  } finally {
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const live = await start(Number(process.env.NEXT_MISSING_COVERS_PORT || 18997));
  const browser = await chromium.launch();
  try {
    for (const [size, viewport] of Object.entries(sizing)) await verify(browser, live, size, viewport);
    console.log('missing-cover library/detail browser checks passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
