// Verifies ranking cards: owned films load the wide fanart derivative first,
// fall back to the ranking source image, and only then show the placeholder.
// Run from frontend/: node tests/ranking-covers.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const { existsSync } = require('node:fs');
const { mkdir, readFile, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/next-ranking-fanart');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const sources = ['javranking_dmm_weekly', 'javranking_weekly_hot', 'javranking_javlibrary', 'javranking_awarded'];
const digest = buffer => createHash('sha256').update(buffer).digest('hex');

function freePort() {
  return new Promise((resolve, reject) => {
    const probe = net.createServer();
    probe.once('error', reject);
    probe.listen(0, '127.0.0.1', () => {
      const { port } = probe.address();
      probe.close(() => resolve(port));
    });
  });
}

async function start(port) {
  const configured = process.env.PYTHON?.trim();
  const handle = spawn(configured && existsSync(configured) ? configured : 'python',
    ['scripts/next_preview.py', '--port', String(port)], {
    cwd: root, stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stdout = '';
  let spawnError;
  handle.once('error', error => { spawnError = error; });
  handle.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  handle.stderr.on('data', data => process.stderr.write(data));
  for (let attempt = 0; attempt < 200; attempt++) {
    if (spawnError) throw spawnError;
    const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
    if (fixture && (await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
      return { url: `http://127.0.0.1:${port}`, fixture, stop: () => handle.kill() };
    }
    if (handle.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  handle.kill();
  throw Error(`Preview did not start: ${stdout}`);
}

function coverSvg(width, height, label, fill) {
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}">
    <rect width="${width}" height="${height}" fill="${fill}"/><text x="${width / 2}" y="${height / 2}"
      fill="#ffffff" font-family="sans-serif" font-size="${Math.min(width, height) * .1}" text-anchor="middle">${label}</text></svg>`;
}

async function verify(browser, server, name, viewport, fixtureArtwork) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const external = `${server.url}/ranking-cover/external.svg`;
  const sourceFallback = `${server.url}/ranking-cover/source.svg`;
  const wideFanart = `${server.url}/ranking-cover/wide.svg`;
  const portraitPoster = `${server.url}/ranking-cover/poster.svg`;
  const broken = `${server.url}/ranking-cover/broken.svg`;
  const localPoster = '/api/tasks/preview-001/cover/0?thumbnail=true';
  await page.route('**/ranking-cover/external.svg', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml', body: coverSvg(800, 538, '上游 800×538', '#1b2440'),
  }));
  await page.route('**/ranking-cover/source.svg', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml', body: coverSvg(800, 600, '来源图 800×600', '#4a2c52'),
  }));
  await page.route('**/ranking-cover/wide.svg', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml', body: coverSvg(800, 538, '横版 fanart 800×538', '#20404a'),
  }));
  await page.route('**/ranking-cover/poster.svg', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml', body: coverSvg(147, 200, '竖版 poster 147×200', '#4a2c2c'),
  }));
  await page.route('**/ranking-cover/broken.svg', route => route.fulfill({ status: 404, body: '' }));
  const requested = [];
  const backdrops = [];
  page.on('request', request => {
    try {
      const url = new URL(request.url());
      if (url.pathname === '/api/tasks/preview-001/backdrop') backdrops.push(url);
      if (url.pathname === '/api/tasks/preview-001/cover/0') requested.push(url.pathname);
    } catch { /* non-URL request */ }
  });
  const subscriptionItem = {
    code: 'COVER-002', title: '已入库 fanart', cover: localPoster, source_cover: sourceFallback,
    source: 'javranking_dmm_weekly', owned: true, film_id: 'preview-001',
    backdrop: '/api/tasks/preview-001/backdrop', released_at: '',
  };
  await page.route('**/api/subscriptions', route => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({
      refreshing: false,
      items: [{
        id: 'preview-actor', kind: 'actor', name: '林遥', value: 'DemoActor1', source_url: '', paused: false,
        last_checked_at: null, last_result: 'ok', last_error: '', refreshing: false, items: [subscriptionItem],
      }],
    }),
  }));
  await page.route('**/api/discovery/rankings?*', async route => {
    requested.push(new URL(route.request().url()).searchParams.get('source'));
    const response = await route.fetch();
    const json = await response.json();
    const base = { source: json.source, source_url: '', released_at: '' };
    json.items = [
      { ...base, rank: 1, code: 'COVER-001', title: '未入库来源图', cover: external, source_cover: external, owned: false, film_id: null },
      { ...base, rank: 2, code: 'COVER-002', title: '已入库 fanart', cover: localPoster, source_cover: sourceFallback,
        owned: true, film_id: 'preview-001', backdrop: '/api/tasks/preview-001/backdrop' },
      { ...base, rank: 3, code: 'COVER-003', title: '缺 fanart 回退来源图', cover: '', source_cover: sourceFallback,
        owned: true, film_id: 'preview-conflict', backdrop: '/api/tasks/preview-conflict/backdrop' },
      { ...base, rank: 4, code: 'COVER-004', title: '来源图失败', cover: broken, source_cover: broken, owned: false, film_id: null },
      { ...base, rank: 5, code: 'COVER-005', title: '全部失败', cover: '', source_cover: broken,
        owned: true, film_id: 'preview-conflict', backdrop: '/api/tasks/preview-conflict/backdrop' },
      // JavLibrary's ranking feed only carries the portrait DMM poster; the
      // server derives the wide sibling jacket and the wide card shows it.
      { ...base, rank: 6, code: 'COVER-006', title: '未入库横版 fanart', cover: portraitPoster,
        source_cover: portraitPoster, source_fanart: wideFanart, owned: false, film_id: null },
      { ...base, rank: 7, code: 'COVER-007', title: '横版失败回退竖版来源图', cover: portraitPoster,
        source_cover: portraitPoster, source_fanart: broken, owned: false, film_id: null },
    ];
    await route.fulfill({ response, json });
  });
  try {
    await page.goto(`${server.url}/next`);
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await page.getByRole('link', { name: '发现', exact: true }).click();
    await page.getByRole('heading', { name: '发现', exact: true }).waitFor();
    for (const source of sources) {
      await page.getByLabel('来源').selectOption(source);
      await page.getByText('COVER-001', { exact: true }).waitFor();
      await page.waitForFunction(() => {
        const cards = [...document.querySelectorAll('.ranking-grid .poster-card')];
        return cards.length === 7
          && cards.every(card => card.querySelector('.artwork-missing') || [...card.querySelectorAll('img')]
            .every(image => image.complete && image.naturalWidth > 0));
      });
      const cards = await page.evaluate(() => [...document.querySelectorAll('.ranking-grid .poster-card')].map(card => {
        const image = card.querySelector('img');
        const box = card.querySelector(':scope > a, :scope > .poster-static').getBoundingClientRect();
        return {
          src: image?.getAttribute('src') || '',
          currentSrc: image?.currentSrc || '',
          natural: image ? [image.naturalWidth, image.naturalHeight] : null,
          lazy: image?.getAttribute('loading'),
          missing: !!card.querySelector('.artwork-missing'),
          missingText: card.querySelector('.artwork-missing')?.textContent.trim() || '',
          card: { width: box.width, height: box.height, ratio: box.width / box.height },
        };
      }));
      assert.equal(cards.length, 7, `${name} ${source} renders seven cards`);
      assert.equal(cards[0].src, external);
      assert.equal(cards[0].natural[0], 800, `${name} ${source} keeps the upstream ranking image`);
      assert.equal(cards[0].lazy, 'lazy', `${name} ${source} defers off-screen covers`);

      const backdropUrl = new URL(cards[1].currentSrc);
      assert.equal(backdropUrl.pathname, '/api/tasks/preview-001/backdrop', `${name} ${source} owned card requests fanart`);
      assert.match(cards[1].currentSrc, /[?&]width=(480|768)(?:&|$)/, `${name} ${source} uses a bounded derivative`);
      assert.ok(Math.abs(cards[1].natural[0] / cards[1].natural[1] - 16 / 9) < 0.02,
        `${name} ${source} displays 16:9 fanart, not the portrait poster`);
      assert.equal(cards[1].missing, false);

      assert.equal(cards[2].src, sourceFallback, `${name} ${source} falls back to the ranking source image`);
      assert.ok(cards[2].natural[0] > 0, `${name} ${source} loads the source fallback image, not a poster`);
      assert.equal(cards[2].missing, false);
      assert.equal(cards[3].missing, true, `${name} ${source} shows the placeholder for a failed source image`);
      assert.equal(cards[3].missingText, '暂无封面');
      assert.equal(cards[4].missing, true, `${name} ${source} shows the placeholder when fanart and source fail`);
      assert.equal(cards[5].src, wideFanart, `${name} ${source} unowned wide card shows the derived wide fanart`);
      assert.deepEqual(cards[5].natural, [800, 538], `${name} ${source} keeps the wide fanart image`);
      assert.equal(cards[6].src, portraitPoster, `${name} ${source} falls back to the portrait source poster when wide fanart fails`);
      assert.deepEqual(cards[6].natural, [147, 200], `${name} ${source} paints the real source poster after the fallback`);

      for (const card of cards) assert.ok(Math.abs(card.card.ratio - 1.5) < 0.02, `${name} ${source} keeps the 3:2 frame`);
      const grid = await page.evaluate(() => ({
        columns: getComputedStyle(document.querySelector('.ranking-grid')).gridTemplateColumns.split(' ').length,
        overflow: document.documentElement.scrollWidth - innerWidth,
      }));
      assert.equal(grid.overflow, 0, `${name} ${source} has no horizontal overflow`);
      assert.equal(grid.columns, name === 'desktop' ? 3 : 1, `${name} ${source} keeps the ranking column layout`);

      const fanartResource = await page.evaluate(async () => {
        const image = document.querySelectorAll('.ranking-grid .poster-card')[1].querySelector('img');
        await image.decode();
        const response = await fetch(image.currentSrc);
        const blob = await response.blob();
        const bitmap = await createImageBitmap(blob);
        return { size: [bitmap.width, bitmap.height], type: response.headers.get('content-type'),
          bytes: [...new Uint8Array(await blob.arrayBuffer())] };
      });
      assert.deepEqual(fanartResource.size, [480, 270], `${name} ${source} fanart derivative has wide dimensions`);
      assert.equal(fanartResource.type, 'image/jpeg', `${name} ${source} fanart derivative is a JPEG`);
      const fanartHash = digest(Buffer.from(fanartResource.bytes));
      for (const [label, hash] of Object.entries(fixtureArtwork)) {
        assert.notEqual(fanartHash, hash, `${name} ${source} visible card is not the ${label} source`);
      }

      await page.screenshot({ path: path.join(shots, `${name}-${source}.png`), animations: 'disabled' });
    }
    // Each image load is counted once by the browser; the test's own hash fetch adds another.
    assert.ok(backdrops.length >= sources.length, 'each board requests fanart for the owned card');
    for (const url of backdrops) assert.match(url.search, /[?&]width=(480|768)(?:&|$)/);
    assert.equal(requested.filter(item => item === '/api/tasks/preview-001/cover/0').length, 0,
      'owned cards never request their portrait poster');
    assert.deepEqual(requested.filter(source => source.startsWith('javranking_')), sources);
    assert.equal(await page.evaluate(() => document.documentElement.dataset.privacyMode), '0');

    await page.evaluate(() => { document.documentElement.dataset.privacyMode = '1'; });
    assert.equal(await page.locator('.ranking-grid .poster-card').nth(1).locator('img')
      .evaluate(image => getComputedStyle(image).filter), 'blur(18px)', 'privacy mode still blurs fanart');
    await page.evaluate(() => { document.documentElement.dataset.privacyMode = '0'; });
    await page.screenshot({ path: path.join(shots, `${name}-javranking-fanart.png`), animations: 'disabled' });

    await page.locator('.ranking-grid .poster-card').nth(1).locator('a').click();
    await page.waitForURL(/\/film\/preview-001$/, { timeout: 10000 });
    await page.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();

    const backdropsBeforeSubscriptions = backdrops.length;
    await page.goto(`${server.url}/next#/discover?tab=subscriptions`);
    await page.getByText('COVER-002', { exact: true }).waitFor();
    const subscriptionCard = page.locator('.subscription-results .poster-card').filter({ hasText: 'COVER-002' });
    await subscriptionCard.locator('img').waitFor();
    await subscriptionCard.locator('img').evaluate(image => image.decode());
    assert.equal(await subscriptionCard.locator('img').getAttribute('src'), localPoster,
      'subscription cards keep the owned local poster');
    assert.deepEqual(await subscriptionCard.locator('img').evaluate(image => [image.naturalWidth, image.naturalHeight]),
      [360, 514], 'subscription portrait card keeps its poster thumbnail, not wide fanart');
    assert.equal(backdrops.length, backdropsBeforeSubscriptions, 'subscription cards never request fanart');
    await page.screenshot({ path: path.join(shots, `${name}-subscriptions-poster.png`), animations: 'disabled' });

    await page.goto(`${server.url}/next#/task/preview-001`);
    await page.locator('.task-cover img').waitFor();
    const portrait = await page.locator('.task-cover img').getAttribute('src');
    assert.match(portrait, /\/api\/tasks\/preview-001\/cover\/0\?/, 'task detail portrait still uses the poster');
    assert.doesNotMatch(portrait, /\/backdrop/, 'task detail portrait does not switch to fanart');

    assert.deepEqual(errors, []);
    return { viewport, sources, requested, backdrops: backdrops.map(url => url.search) };
  } finally {
    await page.close();
  }
}

(async () => {
  const port = await freePort();
  const server = await start(port);
  const browser = await chromium.launch();
  try {
    await mkdir(shots, { recursive: true });
    const fixtureArtwork = {
      poster: digest(await readFile(path.join(server.fixture, 'media', 'DEMO-001', 'poster.jpg'))),
      'original fanart': digest(await readFile(path.join(server.fixture, 'media', 'DEMO-001', 'fanart.jpg'))),
    };
    const report = [];
    for (const [name, viewport] of Object.entries(viewports)) {
      report.push(await verify(browser, server, name, viewport, fixtureArtwork));
      console.log(`${name}: fanart-first owned cards, source-image fallback, placeholder, blur, detail jump and four boards passed`);
    }
    await writeFile(path.join(shots, 'measurements.json'), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });
