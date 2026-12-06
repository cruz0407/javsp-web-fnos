// Verifies the JavRanking cards render the upstream cover URL, prefer the
// owned film's local thumbnail, and show the placeholder when an image fails.
// Run from frontend/: node tests/ranking-covers.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { existsSync } = require('node:fs');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/next-javranking-covers');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const sources = ['javranking_dmm_weekly', 'javranking_weekly_hot', 'javranking_javlibrary', 'javranking_awarded'];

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
    const line = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
    if (line && (await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
      return { url: `http://127.0.0.1:${port}`, stop: () => handle.kill() };
    }
    if (handle.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  handle.kill();
  throw Error(`Preview did not start: ${stdout}`);
}

function coverSvg() {
  return `<svg xmlns="http://www.w3.org/2000/svg" width="800" height="538" viewBox="0 0 800 538">
    <rect width="800" height="538" fill="#1b2440"/><text x="400" y="275" fill="#e8ecff"
      font-family="sans-serif" font-size="42" text-anchor="middle">上游封面 800×538</text></svg>`;
}

async function verify(browser, server, name, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const external = `${server.url}/ranking-cover/external.svg`;
  const broken = `${server.url}/ranking-cover/broken.svg`;
  const local = '/api/tasks/preview-001/cover/0?thumbnail=true';
  await page.route('**/ranking-cover/external.svg', route => route.fulfill({
    status: 200, contentType: 'image/svg+xml', body: coverSvg(),
  }));
  await page.route('**/ranking-cover/broken.svg', route => route.fulfill({ status: 404, body: '' }));
  const requested = [];
  await page.route('**/api/discovery/rankings?*', async route => {
    requested.push(new URL(route.request().url()).searchParams.get('source'));
    const response = await route.fetch();
    const json = await response.json();
    const base = { source: json.source, source_url: '', released_at: '' };
    json.items = [
      { ...base, rank: 1, code: 'COVER-001', title: '上游封面', cover: external, owned: false, film_id: null },
      { ...base, rank: 2, code: 'COVER-002', title: '本地海报', cover: local, owned: true, film_id: 'preview-001' },
      { ...base, rank: 3, code: 'COVER-003', title: '封面失败', cover: broken, owned: false, film_id: null },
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
        const images = [...document.querySelectorAll('.ranking-grid img')];
        return images.length === 2 && images.every(image => image.complete);
      });
      const cards = await page.evaluate(() => [...document.querySelectorAll('.ranking-grid .poster-card')].map(card => {
        const image = card.querySelector('img');
        return {
          src: image?.getAttribute('src') || '',
          loaded: !!image && image.complete && image.naturalWidth > 0,
          lazy: image?.getAttribute('loading'),
          missing: !!card.querySelector('.artwork-missing'),
          missingText: card.querySelector('.artwork-missing')?.textContent.trim() || '',
        };
      }));
      assert.equal(cards.length, 3, `${name} ${source} renders three cards`);
      assert.equal(cards[0].src, external);
      assert.equal(cards[0].loaded, true, `${name} ${source} loads the upstream cover`);
      assert.equal(cards[0].lazy, 'lazy', `${name} ${source} defers off-screen covers`);
      assert.equal(cards[0].missing, false);
      assert.equal(cards[1].src, local);
      assert.equal(cards[1].loaded, true, `${name} ${source} prefers the owned local thumbnail`);
      assert.equal(cards[1].missing, false);
      assert.equal(cards[2].missing, true, `${name} ${source} shows the placeholder for a failed image`);
      assert.equal(cards[2].missingText, '暂无封面');
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width);
    }
    assert.deepEqual(requested.filter(source => source.startsWith('javranking_')), sources);
    assert.deepEqual(errors, []);
    await page.screenshot({ path: path.join(shots, `${name}-javranking-covers.png`), animations: 'disabled' });
    return { viewport, sources, requested };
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
      console.log(`${name}: upstream cover, owned local thumbnail, failed-image placeholder and four boards passed`);
    }
    await writeFile(path.join(shots, 'measurements.json'), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });
