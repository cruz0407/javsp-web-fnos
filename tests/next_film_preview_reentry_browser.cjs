// Bug A regression: a film detail page entered a second time (SPA back and
// forth) must show the preview sheet instead of staying on “正在加载预览…”.
//
// Root cause (189 P17): the <img> had no layout box until onLoad reported
// naturalWidth/naturalHeight (imageSize was derived from `natural`), and was
// `visibility:hidden` + `loading=lazy` + `fetchPriority=low` until then. On a
// second SPA entry the bitmap is already complete in the browser cache, so the
// fresh element never fires onLoad: natural stayed 0 and the sheet stayed
// hidden forever. The fix reserves the backend collage box (columns x frames)
// before load, loads the preview eagerly, and hydrates an already-complete
// image from the element itself.
//
// Modes:
//   P17_BASE_URL=http://host:port   test an already-running stack (NAS preview
//                                   or local Go/Python harness) with P17_USER/
//                                   P17_PASS and P17_TASK (default preview-real)
//   NEXT_TEST_IMAGE=<image>         start the production image (CI)
//   (neither)                       start ../scripts/next_preview.py locally
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const image = process.env.NEXT_TEST_IMAGE;
const external = (process.env.P17_BASE_URL || '').replace(/\/+$/, '');
const task = process.env.P17_TASK || 'preview-real';
const user = process.env.P17_USER || (image || !external ? 'preview' : 'admin');
const password = process.env.P17_PASS || (image || !external ? 'javsp-local-preview' : '20010520Wz');
const output = process.env.P17_SCREENSHOTS && path.resolve(root, process.env.P17_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

function freePort() {
  return new Promise((resolve, reject) => {
    const probe = net.createServer();
    probe.once('error', reject);
    probe.listen(0, '127.0.0.1', () => {
      const port = probe.address().port;
      probe.close(() => resolve(port));
    });
  });
}

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const inner = 18941;
  const args = ['scripts/next_preview.py', '--port', image ? String(inner) : String(port),
    '--task-detail', '--film-preview'];
  if (image) {
    args.unshift('run', '--rm', '--publish', `127.0.0.1:${port}:${inner}`, '--entrypoint', 'python', image);
    args.push('--host', '0.0.0.0');
  }
  const child = spawn(image ? 'docker' : process.env.PYTHON?.trim() || 'python', args,
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 900; attempt++) {
      if (spawnError) throw spawnError;
      if (stdout.includes('Fixture root:') && (await fetch(`${url}/health`).catch(() => null))?.ok) {
        return { url, stop: () => child.kill() };
      }
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) {
    child.kill();
    throw error;
  }
}

async function shot(page, name, fullPage = false) {
  if (!output) return;
  await mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, name), fullPage, animations: 'disabled' });
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill(user);
  await page.getByLabel('密码').fill(password);
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

// The seed task starts with no preview; generate the real sheet once through
// the backend so the ready state is the one the user actually saw stuck.
async function ensurePreviewReady(page) {
  const status = async () => page.evaluate(async id => {
    const response = await fetch(`/api/tasks/${encodeURIComponent(id)}/preview/status`, { credentials: 'same-origin' });
    return { code: response.status, body: await response.json().catch(() => null) };
  }, task);
  const initial = await status();
  if (initial.body?.status === 'done' || initial.body?.status === 'ready') return initial.body;
  const queued = await page.evaluate(async id => {
    const response = await fetch(`/api/tasks/${encodeURIComponent(id)}/preview`, {
      method: 'POST', credentials: 'same-origin',
    });
    return { code: response.status, body: await response.json().catch(() => null) };
  }, task);
  assert.ok([200, 202].includes(queued.code), `preview generation accepted (${queued.code})`);
  const deadline = Date.now() + 120000;
  let last = initial;
  while (Date.now() < deadline) {
    last = await status();
    if (last.body?.status === 'done' || last.body?.status === 'ready') return last.body;
    if (last.body?.status === 'failed') throw Error(`preview generation failed: ${JSON.stringify(last.body)}`);
    await page.waitForTimeout(400);
  }
  throw Error(`preview never finished: ${JSON.stringify(last)}`);
}

async function enterFilm(page) {
  const link = page.locator(`a[href="#/film/${task}"]`).first();
  if (await link.count()) {
    await link.scrollIntoViewIfNeeded();
    await link.click();
  } else {
    await page.evaluate(id => { location.hash = `#/film/${id}`; }, task);
  }
  await page.getByRole('heading', { name: '影片预览', exact: true }).waitFor();
}

async function backToLibrary(page) {
  await page.getByRole('link', { name: '影片库', exact: true }).first().click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

// The assertion that fails on the old load gate: the sheet must be laid out,
// visible and free of the loading overlay without needing a user scroll, a
// reload or a new network response.
async function assertSheetVisible(page, label) {
  await page.waitForFunction(() => {
    const section = document.querySelector('.film-preview');
    const image = section?.querySelector('.film-preview-viewport img');
    if (!section || !image) return false;
    const style = getComputedStyle(image);
    const rect = image.getBoundingClientRect();
    return section.dataset.previewPhase === 'ready' && image.complete && image.naturalWidth > 0
      && style.visibility === 'visible' && rect.width > 20 && rect.height > 20
      && !section.querySelector('.film-preview-loading');
  }, null, { timeout: 15000 }).catch(async () => {
    const state = await page.evaluate(() => {
      const section = document.querySelector('.film-preview');
      const image = section?.querySelector('.film-preview-viewport img');
      const rect = image?.getBoundingClientRect();
      return {
        phase: section?.dataset.previewPhase,
        loading: section?.querySelector('.film-preview-loading')?.textContent ?? null,
        complete: image?.complete, natural: [image?.naturalWidth, image?.naturalHeight],
        visibility: image ? getComputedStyle(image).visibility : null,
        style: image ? [image.style.width, image.style.height] : null,
        rect: rect ? [Math.round(rect.width), Math.round(rect.height)] : null,
      };
    });
    throw Error(`${label}: preview sheet is not visible: ${JSON.stringify(state)}`);
  });
  const box = await page.evaluate(() => {
    const section = document.querySelector('.film-preview');
    const image = section.querySelector('.film-preview-viewport img');
    return {
      phase: section.dataset.previewPhase,
      loading: section.querySelector('.film-preview-loading')?.textContent ?? null,
      natural: [image.naturalWidth, image.naturalHeight],
      visibility: getComputedStyle(image).visibility,
      style: [image.style.width, image.style.height],
      rect: (() => { const r = image.getBoundingClientRect(); return [Math.round(r.width), Math.round(r.height)]; })(),
      zoom: section.querySelector('.film-preview-zoom')?.textContent?.trim() ?? null,
    };
  });
  return box;
}

async function verifySize(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  try {
    await login(page, live.url);
    await ensurePreviewReady(page);
    assert.equal(new URL(page.url()).hash, '#/library');

    // First entry: the detail renders the finished preview sheet.
    await enterFilm(page);
    const first = await assertSheetVisible(page, `${size}: first entry`);
    await shot(page, `${size}-reentry-first.png`);

    // Second SPA entry: the bitmap is already in the browser cache. The old
    // gate never saw onLoad and stayed hidden behind “正在加载预览…”.
    await backToLibrary(page);
    await enterFilm(page);
    const second = await assertSheetVisible(page, `${size}: second entry`);
    await shot(page, `${size}-reentry-second.png`);

    // Third entry after a reload of the route chunk (history back/forward).
    await page.goBack();
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
    await page.goForward();
    await page.getByRole('heading', { name: '影片预览', exact: true }).waitFor();
    const history = await assertSheetVisible(page, `${size}: history re-entry`);

    // Rapid double re-entry: leave and come back without waiting for the sheet.
    await backToLibrary(page);
    const link = page.locator(`a[href="#/film/${task}"]`).first();
    if (await link.count()) {
      await link.click();
    } else {
      await page.evaluate(id => { location.hash = `#/film/${id}`; }, task);
    }
    await page.getByRole('link', { name: '影片库', exact: true }).first().click();
    await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
    await enterFilm(page);
    const rapid = await assertSheetVisible(page, `${size}: rapid re-entry`);

    // Zoom controls and double-click still work on the re-entered sheet.
    await page.getByRole('button', { name: '放大预览' }).click();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '125%');
    const zoomed = await assertSheetVisible(page, `${size}: zoom 125%`);
    assert.ok(zoomed.rect[0] > rapid.rect[0] + 1, `${size}: zoom enlarges the re-entered sheet`);
    // A double-click above fit resets to fit (toggle semantics), so return to
    // fit first and then verify both directions of the 2x toggle.
    await page.getByRole('button', { name: '重置', exact: true }).click();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '适应');
    await page.locator('.film-preview-viewport').dblclick();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '200%');
    const doubleZoom = await assertSheetVisible(page, `${size}: double-click 200%`);
    assert.ok(doubleZoom.rect[0] > zoomed.rect[0] + 1, `${size}: double-click toggles to 2x`);
    await page.locator('.film-preview-viewport').dblclick();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '适应');
    const fitted = await assertSheetVisible(page, `${size}: double-click fit`);
    await shot(page, `${size}-reentry-zoomed.png`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width,
      `${size}: re-entered preview does not widen the page`);
    assert.deepEqual(errors, []);

    records.push({ size, first, second, history, rapid, zoomed: zoomed.rect, doubleZoom: doubleZoom.rect,
      fitted: fitted.rect, zoomLabel: fitted.zoom });
  } finally {
    await page.close();
  }
}

(async () => {
  const live = external ? { url: external, stop: () => {} }
    : await start(Number(process.env.P17_PORT || await freePort()));
  const browser = await chromium.launch({ headless: true });
  const records = [];
  try {
    for (const size of ['desktop', 'mobile']) {
      await verifySize(browser, live, size, sizing[size], records);
    }
    console.log(JSON.stringify(records, null, 2));
    console.log('影片预览二次进入：首击/二击/历史回退/连点/缩放（按钮与双击）均出图，加载文案清除');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });