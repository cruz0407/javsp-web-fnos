// Measures the ranking card/cover box at desktop and mobile widths in Chromium.
// Run from frontend/: MEASURE_LABEL=before|after node tests/ranking-card-size.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { existsSync } = require('node:fs');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const label = process.env.MEASURE_LABEL || 'after';
const shots = path.join(root, 'docs/previews/next-ranking-size');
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
  const origin = `http://127.0.0.1:${new URL(server.url).port}`;
  const landscape = `${origin}/ranking-fixture/landscape.svg`;
  const portrait = `${origin}/ranking-fixture/portrait.svg`;
  await page.route('**/ranking-fixture/*.svg', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml',
    body: route.request().url().endsWith('landscape.svg')
      ? coverSvg(800, 538, '横版 800×538', '#191b3f', '#ad81d9')
      : coverSvg(420, 600, '竖版 420×600', '#0b3a40', '#6bc2a5'),
  }));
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
    await page.getByText('#1', { exact: true }).waitFor();
    await page.waitForFunction(() => [...document.querySelectorAll('.ranking-grid img')]
      .every(image => image.complete && image.naturalWidth > 0));
    const metrics = await page.evaluate(() => {
      const grid = document.querySelector('.ranking-grid');
      const gridStyle = getComputedStyle(grid);
      return {
        overflow: document.documentElement.scrollWidth - innerWidth,
        page: { scrollWidth: document.documentElement.scrollWidth, innerWidth },
        grid: {
          width: grid.getBoundingClientRect().width,
          columns: gridStyle.gridTemplateColumns.split(' ').length,
          columnSizes: gridStyle.gridTemplateColumns,
          gap: parseFloat(gridStyle.columnGap),
        },
        cards: [...grid.querySelectorAll('.poster-card')].slice(0, 6).map(card => {
          const surface = card.querySelector(':scope > a, :scope > .poster-static');
          const image = card.querySelector('img');
          const alt = card.querySelector('.poster-caption h2');
          const badge = card.querySelector('.media-badge');
          const box = surface.getBoundingClientRect();
          const imageBox = image?.getBoundingClientRect();
          const altBox = alt.getBoundingClientRect();
          return {
            rank: badge?.textContent || '',
            card: { width: box.width, height: box.height, ratio: box.width / box.height },
            image: image ? {
              natural: [image.naturalWidth, image.naturalHeight],
              box: { width: imageBox.width, height: imageBox.height },
              fit: getComputedStyle(image).objectFit,
            } : null,
            missing: !!card.querySelector('.artwork-missing'),
            title: {
              width: altBox.width, height: altBox.height,
              inside: altBox.left >= box.left - 0.5 && altBox.right <= box.right + 0.5 && altBox.bottom <= box.bottom + 0.5,
              clipped: alt.scrollWidth > alt.clientWidth + 1,
            },
            badgeInside: badge ? badge.getBoundingClientRect().left >= box.left - 0.5
              && badge.getBoundingClientRect().top >= box.top - 0.5
              && badge.getBoundingClientRect().right <= box.right + 0.5 : false,
            captionFont: parseFloat(getComputedStyle(alt).fontSize),
          };
        }),
      };
    });
    for (const card of metrics.cards) {
      assert.ok(Math.abs(card.card.ratio - 1.5) < 0.02, `${label} ${name} ${card.rank} keeps a 3:2 frame`);
      assert.ok(card.title.inside, `${label} ${name} ${card.rank} title stays inside the card`);
      assert.ok(card.badgeInside, `${label} ${name} ${card.rank} rank badge stays inside the card`);
    }
    assert.equal(metrics.overflow, 0, `${label} ${name} has no horizontal page overflow`);
    assert.equal(metrics.cards.length, 6);
    assert.equal(metrics.cards[0].image.fit, 'contain');
    assert.ok(metrics.cards[0].image.box.width > metrics.cards[0].card.width * 0.98, 'landscape cover fills the frame width');
    assert.equal(metrics.cards[2].missing, true);
    assert.equal(metrics.cards[2].image, null);
    assert.deepEqual(errors, []);
    await page.screenshot({ path: path.join(shots, `${label}-${name}-rankings.png`), animations: 'disabled' });
    return { viewport, ...metrics };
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
    const report = {};
    for (const [name, viewport] of Object.entries(viewports)) {
      const metrics = await verify(browser, server, name, viewport);
      report[name] = metrics;
      const { grid, cards } = metrics;
      console.log(`${label} ${name}: ${grid.columns} cols × ${grid.columnSizes}, card ${cards[0].card.width.toFixed(1)}×${cards[0].card.height.toFixed(1)}, cover ${cards[0].image.box.width.toFixed(1)}×${cards[0].image.box.height.toFixed(1)}, overflow ${metrics.overflow}px`);
      if (label === 'after') assert.ok(cards[0].card.width >= (name === 'desktop' ? 300 : 350), `${label} ${name} cover grows to at least ${name === 'desktop' ? 300 : 350}px`);
    }
    await writeFile(path.join(shots, `${label}-measurements.json`), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });
