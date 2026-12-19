// Measures masonry columns/card widths/covers at phone + 1280/1920/2560/3840
// viewports and saves screenshots + measurements to docs/reports/197-masonry/evidence.
// Run from frontend/ after `npm run build`: node tests/197-masonry.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { existsSync } = require('node:fs');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/reports/197-masonry/evidence');
const viewports = [
  { name: 'phone-390', width: 390, height: 844, columns: 2 },
  { name: 'desktop-1280', width: 1280, height: 800, columns: 5 },
  { name: 'desktop-1920', width: 1920, height: 1080, columns: 6 },
  { name: 'desktop-2560', width: 2560, height: 1440, columns: 9 },
  { name: 'desktop-3840', width: 3840, height: 2160, columns: 13 },
];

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
  for (let attempt = 0; attempt < 300; attempt++) {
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

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
}

async function waitForGrid(page) {
  await page.waitForSelector('.masonry[data-packed] > .poster-card');
  await page.waitForFunction(() => document.querySelectorAll('.masonry[data-packed] > .poster-card').length >= 10);
}

async function waitForVisibleImages(page) {
  await page.waitForFunction(() => {
    const cards = [...document.querySelectorAll('.masonry[data-packed] > .poster-card')];
    const visible = cards.filter(card => {
      const rect = card.getBoundingClientRect();
      return rect.top < innerHeight && rect.bottom > 0;
    });
    return visible.length > 0 && visible.every(card => {
      const image = card.querySelector('img[data-artwork]');
      return image && image.complete && image.naturalWidth > 0;
    });
  });
}

async function measure(page) {
  return page.evaluate(async () => {
    const grid = document.querySelector('.masonry');
    const style = getComputedStyle(grid);
    const cards = [...grid.querySelectorAll(':scope > .poster-card')];
    const boxes = cards.map(card => card.getBoundingClientRect());
    const columnLefts = [...new Set(boxes.map(box => Math.round(box.left)))].sort((a, b) => a - b);
    const visible = cards.filter(card => {
      const rect = card.getBoundingClientRect();
      return rect.top < innerHeight && rect.bottom > 0;
    });
    const images = await Promise.all(visible.map(async card => {
      const image = card.querySelector('img[data-artwork]');
      const box = card.getBoundingClientRect();
      if (!image) return { missing: true, cardWidth: box.width };
      const current = new URL(image.currentSrc || image.src, location.href);
      const natural = image.getBoundingClientRect();
      const bitmap = image.currentSrc ? await createImageBitmap(await (await fetch(image.currentSrc)).blob()) : null;
      return {
        cardWidth: box.width,
        renderedWidth: natural.width,
        renderedHeight: natural.height,
        decodedWidth: bitmap ? bitmap.width : 0,
        decodedHeight: bitmap ? bitmap.height : 0,
        currentSrc: image.currentSrc,
        widthParam: current.searchParams.get('width'),
        thumbnailParam: current.searchParams.get('thumbnail'),
        complete: image.complete,
        hasSrcSet: Boolean(image.getAttribute('srcset')),
        sizes: image.sizes,
        fit: getComputedStyle(image).objectFit,
      };
    }));
    return {
      viewport: { width: innerWidth, height: innerHeight },
      page: { scrollWidth: document.documentElement.scrollWidth, innerWidth },
      grid: {
        width: grid.getBoundingClientRect().width,
        height: grid.getBoundingClientRect().height,
        columnsVar: Number(style.getPropertyValue('--masonry-columns')),
        gapVar: parseFloat(style.getPropertyValue('--masonry-gap')),
        columnLefts,
      },
      cardCount: cards.length,
      cardWidths: [...new Set(boxes.slice(0, 20).map(box => Math.round(box.width * 10) / 10))],
      images,
    };
  });
}

async function verify(browser, server, spec) {
  const page = await browser.newPage({ viewport: { width: spec.width, height: spec.height } });
  page.setDefaultTimeout(30000);
  const errors = [];
  const coverRequests = [];
  page.on('pageerror', error => errors.push(error));
  page.on('response', response => {
    const url = response.url();
    if (url.includes('/cover/0?') && url.includes('width=')) {
      coverRequests.push({ url, status: response.status(), length: response.headers()['content-length'] || '' });
    }
  });
  try {
    await login(page, server.url);
    await waitForGrid(page);
    await waitForVisibleImages(page);
    const metrics = await measure(page);
    assert.equal(metrics.grid.columnsVar, spec.columns, `${spec.name} columns var`);
    assert.equal(metrics.grid.columnLefts.length, spec.columns, `${spec.name} packed columns`);
    assert.ok(metrics.page.scrollWidth - metrics.page.innerWidth <= 0, `${spec.name} horizontal overflow`);
    assert.ok(metrics.cardWidths.every(width => width >= 165 && width <= 262),
      `${spec.name} card widths ${metrics.cardWidths.join(',')} outside 165-262`);
    assert.ok(metrics.images.length > 0 && metrics.images.every(image => !image.missing), `${spec.name} missing cover`);
    for (const image of metrics.images) {
      assert.ok(image.complete && image.decodedWidth > 0, `${spec.name} cover not loaded: ${JSON.stringify(image)}`);
      assert.ok(image.hasSrcSet && image.sizes, `${spec.name} cover lacks srcset/sizes: ${JSON.stringify(image)}`);
      assert.ok(['320', '480', '768', '1280'].includes(image.widthParam), `${spec.name} unexpected width param ${JSON.stringify(image)}`);
      assert.ok(!image.thumbnailParam, `${spec.name} width candidate must not carry thumbnail=true: ${JSON.stringify(image)}`);
      assert.ok(image.decodedWidth >= image.renderedWidth * 0.99,
        `${spec.name} cover ${image.decodedWidth}px smaller than rendered ${image.renderedWidth.toFixed(1)}px`);
      assert.equal(image.fit, 'cover');
    }
    assert.deepEqual(errors, []);
    await page.screenshot({ path: path.join(shots, `masonry-${spec.name}.jpg`), type: 'jpeg', quality: 82, animations: 'disabled' });
    return { ...metrics, coverRequests: coverRequests.slice(0, 4) };
  } finally {
    await page.close();
  }
}

async function verifyDpr2(browser, server) {
  const page = await browser.newPage({ viewport: { width: 1920, height: 1080 }, deviceScaleFactor: 2 });
  page.setDefaultTimeout(30000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  try {
    await login(page, server.url);
    await waitForGrid(page);
    await waitForVisibleImages(page);
    const metrics = await measure(page);
    assert.equal(metrics.grid.columnsVar, 6);
    for (const image of metrics.images) {
      // 259px card at DPR2 needs ~518 device px: the browser must pick the 768w
      // candidate instead of the 320w one.
      assert.equal(image.widthParam, '768', `dpr2 picked ${JSON.stringify(image)}`);
      assert.ok(image.decodedWidth >= 400, `dpr2 decoded ${image.decodedWidth}`);
    }
    assert.deepEqual(errors, []);
    await page.screenshot({ path: path.join(shots, 'masonry-desktop-1920-dpr2.jpg'), type: 'jpeg', quality: 82, animations: 'disabled' });
    return metrics;
  } finally {
    await page.close();
  }
}

async function verifyResize(browser, server) {
  const page = await browser.newPage({ viewport: { width: 1920, height: 1080 } });
  page.setDefaultTimeout(30000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const states = [];
  try {
    await login(page, server.url);
    await waitForGrid(page);
    for (const [width, height, columns] of [[1920, 1080, 6], [1280, 800, 5], [2560, 1440, 9], [3840, 2160, 13], [1920, 1080, 6]]) {
      await page.setViewportSize({ width, height });
      await page.waitForFunction(expected => Number(getComputedStyle(document.querySelector('.masonry')).getPropertyValue('--masonry-columns')) === expected, columns);
      await page.waitForTimeout(150);
      const first = await page.evaluate(() => Number(getComputedStyle(document.querySelector('.masonry')).getPropertyValue('--masonry-columns')));
      await page.waitForTimeout(250);
      const second = await page.evaluate(() => Number(getComputedStyle(document.querySelector('.masonry')).getPropertyValue('--masonry-columns')));
      assert.equal(first, columns);
      assert.equal(second, columns, `columns unstable after resize to ${width}`);
      const box = await page.evaluate(() => {
        const card = document.querySelector('.masonry[data-packed] > .poster-card');
        const grid = document.querySelector('.masonry');
        return { card: card.getBoundingClientRect().width, grid: grid.getBoundingClientRect().width };
      });
      states.push({ viewport: width, columns, ...box });
    }
    assert.deepEqual(errors, []);
    return states;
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
    const report = { viewports: {}, resize: [] };
    for (const spec of viewports) {
      const metrics = await verify(browser, server, spec);
      report.viewports[spec.name] = metrics;
      console.log(`${spec.name}: ${metrics.grid.columnsVar} cols, gap ${metrics.grid.gapVar}px, grid ${metrics.grid.width.toFixed(1)}px, card ${metrics.cardWidths.join('/')}px, cover ?${metrics.images[0].currentSrc.split('?')[1]} decoded ${metrics.images[0].decodedWidth}×${metrics.images[0].decodedHeight}, overflow ${metrics.page.scrollWidth - metrics.page.innerWidth}px`);
    }
    report.dpr2 = await verifyDpr2(browser, server);
    console.log(`dpr2: ${report.dpr2.grid.columnsVar} cols, card ${report.dpr2.cardWidths[0]}px, picked width=${report.dpr2.images[0].widthParam} decoded ${report.dpr2.images[0].decodedWidth}×${report.dpr2.images[0].decodedHeight}`);
    report.resize = await verifyResize(browser, server);
    console.log(`resize: ${report.resize.map(state => `${state.viewport}->${state.columns}cols/card${state.card.toFixed(1)}`).join(' ')}`);
    await writeFile(path.join(shots, 'measurements.json'), JSON.stringify(report, null, 2) + '\n');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });