// Verifies the landscape ranking cover frame in a real Chromium session.
// Run from frontend/: node tests/ranking-aspect.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { existsSync } = require('node:fs');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/next-ranking-aspect');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      server.close(() => resolve(port));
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
    if (stdout.includes('Fixture root:') && (await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
      return { url: `http://127.0.0.1:${port}`, stop: () => handle.kill() };
    }
    if (handle.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  handle.kill();
  throw Error(`Preview did not start: ${stdout}`);
}

function coverSvg(width, height, label, from, to) {
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}">
    <defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0" stop-color="${from}"/><stop offset="1" stop-color="${to}"/>
    </linearGradient></defs>
    <rect width="${width}" height="${height}" fill="url(#g)"/>
    <circle cx="${width * .72}" cy="${height * .34}" r="${Math.min(width, height) * .16}" fill="#ffffff26"/>
    <path d="M0 ${height * .72} L${width * .3} ${height * .48} L${width * .56} ${height * .7} L${width} ${height * .42} V${height} H0Z" fill="#191b3fbb"/>
    <text x="${width * .94}" y="${height * .16}" text-anchor="end" fill="#fff" font-family="sans-serif" font-size="${Math.min(width, height) * .075}" font-weight="700">${label}</text>
  </svg>`;
}

async function verify(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const landscape = `http://127.0.0.1:${new URL(server.url).port}/ranking-fixture/landscape.svg`;
  const portrait = `http://127.0.0.1:${new URL(server.url).port}/ranking-fixture/portrait.svg`;
  await page.route('**/ranking-fixture/*.svg', route => {
    const landscapeCover = route.request().url().endsWith('landscape.svg');
    return route.fulfill({
      status: 200, contentType: 'image/svg+xml',
      body: landscapeCover ? coverSvg(800, 538, '横版 800×538', '#191b3f', '#ad81d9')
        : coverSvg(420, 600, '竖版 420×600', '#0b3a40', '#6bc2a5'),
    });
  });
  await page.route('**/api/discovery/rankings?*', async route => {
    const response = await route.fetch();
    const json = await response.json();
    json.items = json.items.map((item, index) => ({
      ...item, cover: index % 3 === 0 ? landscape : index % 3 === 1 ? portrait : '',
      owned: false, film_id: null, source_cover: '',
    }));
    await route.fulfill({ response, json });
  });
  try {
    await page.goto(`${server.url}/next`);
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await page.getByRole('link', { name: '发现', exact: true }).click();
    await page.getByRole('heading', { name: '发现', exact: true }).waitFor();
    await page.getByText('#1', { exact: true }).waitFor();
    await page.waitForFunction(() => [...document.querySelectorAll('.ranking-grid img')]
      .every(image => image.complete && image.naturalWidth > 0));
    const cards = await page.evaluate(() => [...document.querySelectorAll('.ranking-grid .poster-card')].slice(0, 6).map(card => {
      const surface = card.querySelector(':scope > a, :scope > .poster-static');
      const image = card.querySelector('img');
      const box = surface.getBoundingClientRect();
      const imageBox = image?.getBoundingClientRect();
      return {
        rank: card.querySelector('.media-badge')?.textContent || '',
        card: { width: box.width, height: box.height, ratio: box.width / box.height },
        image: image ? {
          natural: [image.naturalWidth, image.naturalHeight],
          box: { width: imageBox.width, height: imageBox.height },
          fit: getComputedStyle(image).objectFit,
        } : null,
        missing: !!card.querySelector('.artwork-missing'),
      };
    }));
    assert.equal(cards.length, 6);
    for (const card of cards) {
      assert.ok(Math.abs(card.card.ratio - 1.5) < 0.02, `${name} ${card.rank} keeps a 3:2 frame`);
      assert.ok(card.card.width > (name === 'desktop' ? 200 : 350), `${name} ${card.rank} uses the ranking grid`);
    }
    const [landscapeCard, portraitCard, missingCard] = cards;
    assert.deepEqual(landscapeCard.image.natural, [800, 538]);
    assert.equal(landscapeCard.image.fit, 'contain');
    const contain = (box, [width, height]) => {
      const scale = Math.min(box.width / width, box.height / height);
      return { width: width * scale, height: height * scale };
    };
    const landscapeContent = contain(landscapeCard.image.box, landscapeCard.image.natural);
    assert.ok(landscapeContent.width <= landscapeCard.image.box.width + 0.5);
    assert.ok(landscapeContent.height <= landscapeCard.image.box.height + 0.5);
    assert.ok(landscapeContent.width > landscapeCard.image.box.width * 0.98, 'landscape cover keeps both sides');
    assert.deepEqual(portraitCard.image.natural, [420, 600]);
    assert.equal(portraitCard.image.fit, 'contain');
    const portraitContent = contain(portraitCard.image.box, portraitCard.image.natural);
    assert.ok(portraitContent.height >= portraitCard.image.box.height - 0.5, 'portrait cover uses the full height');
    assert.ok(portraitContent.width < portraitCard.image.box.width * 0.6, 'portrait cover is not stretched wide');
    assert.equal(portraitCard.missing, false);
    assert.equal(landscapeCard.missing, false);
    assert.equal(missingCard.image, null);
    assert.equal(missingCard.missing, true);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width);
    assert.deepEqual(errors, []);
    await page.screenshot({ path: path.join(shots, `${name}-rankings-aspect.png`), animations: 'disabled' });
    return { viewport, cards };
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
    const report = [];
    for (const [name, viewport] of Object.entries(viewports)) {
      report.push(await verify(browser, server, name, viewport));
      console.log(`${name}: ranking covers keep 3:2 landscape, portrait contained, missing placeholder passed`);
    }
    await writeFile(path.join(shots, 'measurements.json'), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });
