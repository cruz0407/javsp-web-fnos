const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

// Real integration for #134: the fixture server owns a real 90 second video and
// an undecodable one, so every request below reaches local_preview.py. No preview
// route is mocked; the assertions use the JPEG bytes and status JSON the backend
// actually returns.
const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_FILM_PREVIEW_REAL_SCREENSHOTS && path.resolve(root, process.env.NEXT_FILM_PREVIEW_REAL_SCREENSHOTS);
const measurements = process.env.NEXT_FILM_PREVIEW_REAL_MEASUREMENTS;
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const fourColumns = [1280, 1932];
const twoColumns = [640, 3732];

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
  const child = spawn(process.env.PYTHON?.trim() || 'python',
    ['scripts/next_preview.py', '--port', String(port), '--task-detail', '--film-preview'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 600; attempt++) {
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

async function shot(page, name, fullPage = false) {
  if (!output) return;
  await mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, name), fullPage, animations: 'disabled' });
}

async function previewStatus(page, id) {
  return page.evaluate(async taskId => {
    const response = await fetch(`/api/tasks/${encodeURIComponent(taskId)}/preview/status`, { credentials: 'same-origin' });
    return { code: response.status, body: await response.json().catch(() => null) };
  }, id);
}

async function waitStatus(page, id, predicate, timeout = 90000) {
  const deadline = Date.now() + timeout;
  let last;
  while (Date.now() < deadline) {
    last = await previewStatus(page, id);
    if (last.code === 200 && predicate(last.body)) return last.body;
    await page.waitForTimeout(300);
  }
  throw Error(`preview status for ${id} never matched: ${JSON.stringify(last)}`);
}

async function generatePreview(page, id, columns) {
  return page.evaluate(async ({ taskId, cols }) => {
    const query = cols ? `?columns=${cols}` : '';
    const response = await fetch(`/api/tasks/${encodeURIComponent(taskId)}/preview${query}`,
      { method: 'POST', credentials: 'same-origin' });
    return { code: response.status, body: await response.json().catch(() => null) };
  }, { taskId: id, cols: columns });
}

async function waitForPreviewImage(page) {
  await page.waitForFunction(() => {
    const image = document.querySelector('.film-preview-viewport img');
    return Boolean(image && image.complete && image.naturalWidth > 0);
  }, null, { timeout: 30000 });
}

async function previewBox(page) {
  return page.evaluate(() => {
    const stage = document.querySelector('.film-preview-stage');
    const viewport = stage?.querySelector('.film-preview-viewport');
    const image = viewport?.querySelector('img');
    const toolbar = stage?.querySelector('.film-preview-toolbar');
    const preview = document.querySelector('.film-preview');
    const summary = document.querySelector('#film-summary');
    if (!stage || !viewport || !image || !toolbar) return null;
    const rect = element => {
      const bounds = element.getBoundingClientRect();
      return {
        x: Number(bounds.x.toFixed(2)), y: Number(bounds.y.toFixed(2)),
        w: Number(bounds.width.toFixed(2)), h: Number(bounds.height.toFixed(2)),
      };
    };
    const text = document.querySelector('.film-preview-zoom')?.textContent?.trim() || '';
    const scale = text === '适应' ? 1 : Number(text.replace('%', '')) / 100;
    const translate = /translate3d\((-?[\d.]+)px, (-?[\d.]+)px/.exec(image.style.transform);
    const viewportStyle = getComputedStyle(viewport);
    const padX = (parseFloat(viewportStyle.paddingLeft) || 0) + (parseFloat(viewportStyle.paddingRight) || 0);
    const padY = (parseFloat(viewportStyle.paddingTop) || 0) + (parseFloat(viewportStyle.paddingBottom) || 0);
    return {
      phase: preview?.dataset.previewPhase,
      stage: {
        ...rect(stage), clientWidth: stage.clientWidth, clientHeight: stage.clientHeight,
        scrollWidth: stage.scrollWidth, scrollHeight: stage.scrollHeight, overflow: getComputedStyle(stage).overflow,
      },
      viewport: {
        ...rect(viewport), clientWidth: viewport.clientWidth, clientHeight: viewport.clientHeight,
        scrollWidth: viewport.scrollWidth, scrollHeight: viewport.scrollHeight,
        offsetWidth: viewport.offsetWidth, offsetHeight: viewport.offsetHeight,
        contentWidth: viewport.clientWidth - padX, contentHeight: viewport.clientHeight - padY,
        overflow: viewportStyle.overflow, fit: viewport.dataset.fit,
      },
      toolbar: { ...rect(toolbar), text: toolbar.innerText.replace(/\s+/g, ' ').trim() },
      image: { ...rect(image), natural: [image.naturalWidth, image.naturalHeight] },
      label: text, scale,
      pan: translate ? { x: Number(translate[1]), y: Number(translate[2]) } : { x: 0, y: 0 },
      filter: getComputedStyle(image).filter,
      previewBeforeSummary: preview && summary
        ? Boolean(preview.compareDocumentPosition(summary) & Node.DOCUMENT_POSITION_FOLLOWING) : false,
    };
  });
}

function panLimit(box) {
  return {
    x: Math.max(0, (box.image.w - box.viewport.contentWidth) / 2),
    y: Math.max(0, (box.image.h - box.viewport.contentHeight) / 2),
  };
}

async function dragStage(page, xDirection, yDirection) {
  const stage = page.locator('.film-preview-viewport');
  await stage.scrollIntoViewIfNeeded();
  const box = await stage.boundingBox();
  const viewport = page.viewportSize();
  const x = box.x + box.width / 2;
  const y = Math.max(box.y + 30, Math.min(box.y + box.height - 30, Math.min(box.y + 200, viewport.height - 60)));
  const dx = Math.min(360, box.width * 0.4) * xDirection;
  const dy = Math.min(160, box.height * 0.35) * yDirection;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x + dx, y + dy, { steps: 6 });
  await page.mouse.up();
}

async function verifyFilmReady(browser, live, size, viewport, records, fresh) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(20000);
  const errors = [];
  const requests = { status: 0, images: 0, posts: 0 };
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  page.on('request', request => {
    const parts = new URL(request.url());
    if (parts.pathname === '/api/tasks/preview-real/preview/status') requests.status += 1;
    if (parts.pathname === '/api/tasks/preview-real/preview') {
      if (request.method() === 'POST') requests.posts += 1;
      else requests.images += 1;
    }
  });
  try {
    await login(page, live.url);
    if (fresh) {
      await page.goto(`${live.url}/next#/film/preview-real`);
      await page.getByRole('heading', { name: '真实预览联调', exact: true }).waitFor();
      await page.getByText('尚未生成预览', { exact: true }).waitFor();
      assert.equal((await previewStatus(page, 'preview-real')).body.status, 'missing',
        `${size}: the real backend reports a never-generated preview as missing`);

      await page.getByRole('button', { name: '生成预览', exact: true }).click();
      await page.locator('.film-preview[data-preview-phase="running"]').waitFor();
      assert.equal(requests.posts, 1, `${size}: generate posts once to the real endpoint`);
      assert.ok(requests.status >= 1, `${size}: the real status endpoint is polled`);
    } else {
      // The desktop pass already produced a preview; prepare the 4x10 sheet so
      // the mobile pass verifies the ready layout without a second fresh state.
      const generated = await generatePreview(page, 'preview-real', 4);
      assert.equal(generated.code, 202, `${size}: ready-state setup regenerates four columns`);
      await waitStatus(page, 'preview-real', body => body.status === 'done' && body.columns === 4);
      await page.goto(`${live.url}/next#/film/preview-real`);
      await page.getByRole('heading', { name: '真实预览联调', exact: true }).waitFor();
      assert.ok(requests.status >= 1, `${size}: the real status endpoint is polled`);
    }

    await waitForPreviewImage(page);
    const ready = await previewBox(page);
    assert.deepEqual(ready.image.natural, fourColumns, `${size}: served JPEG is the real 4x10 collage`);
    assert.equal(ready.phase, 'ready', `${size}: the completed real job renders the ready state`);
    assert.equal(await page.locator('.film-preview-progress').count(), 0, `${size}: progress clears when the JPEG is ready`);
    assert.ok(requests.images >= 1, `${size}: the ready state fetches the real JPEG`);
    assert.equal(ready.label, '适应', `${size}: default is fit container, not a fake pixel 100%`);
    assert.ok(ready.image.w <= ready.viewport.contentWidth + 1 && ready.image.h <= ready.viewport.contentHeight + 1,
      `${size}: the whole real sheet is inside the viewport`);
    assert.ok(Math.abs(ready.image.w - ready.viewport.contentWidth) < 1
      || Math.abs(ready.image.h - ready.viewport.contentHeight) < 1, `${size}: the real sheet fills one fitted axis`);
    assert.equal(ready.stage.overflow, 'hidden', `${size}: the preview card never scrolls`);
    assert.equal(ready.viewport.overflow, 'hidden', `${size}: the viewport never scrolls`);
    assert.equal(ready.viewport.offsetWidth, ready.viewport.clientWidth, `${size}: no inner scrollbar width`);
    assert.equal(ready.viewport.offsetHeight, ready.viewport.clientHeight, `${size}: no inner scrollbar height`);
    assert.equal(ready.previewBeforeSummary, true, `${size}: preview sits above the summary`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: default preview does not overflow the page`);
    const done = await waitStatus(page, 'preview-real', body => body.status === 'done');
    assert.deepEqual({ frames_done: done.frames_done, frames_total: done.frames_total, columns: done.columns, stage: done.stage },
      { frames_done: 40, frames_total: 40, columns: 4, stage: 'done' }, `${size}: real status exposes 40/40 frames and columns`);
    assert.ok(requests.status >= 2, `${size}: status polling continued through the real extraction`);
    await shot(page, `${size}-film-preview.png`, true);

    assert.equal(await page.locator('.film-detail-body > .film-copy').count(), 0, `${size}: copy entry left the main column`);
    assert.equal(await page.locator('.film-management .film-copy').count(), 1, `${size}: copy entry moved into management`);

    await page.getByRole('button', { name: '放大预览' }).click();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '125%');
    const zoomed = await previewBox(page);
    assert.equal(zoomed.stage.overflow, 'hidden', `${size}: zoom keeps the card non-scrolling`);
    assert.ok(zoomed.image.w > ready.image.w + 1, `${size}: zoom enlarges the fitted sheet`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: zoom does not widen the page`);

    const expectedX = panLimit(zoomed).x;
    await dragStage(page, -1, -1);
    let draggedLeft = await previewBox(page);
    for (let attempt = 0; attempt < 20 && Math.abs(draggedLeft.pan.x + expectedX) >= 1.5; attempt++) {
      draggedLeft = await previewBox(page);
      await page.waitForTimeout(50);
    }
    assert.ok(Math.abs(draggedLeft.pan.x + expectedX) < 1.5, `${size}: horizontal drag clamps to the real sheet edge`);
    assert.ok(draggedLeft.pan.y <= 0, `${size}: vertical drag pans the tall real sheet`);
    assert.ok(Math.abs(draggedLeft.pan.y + panLimit(zoomed).y) < 1.5, `${size}: vertical drag clamps to the real sheet edge`);
    await dragStage(page, 1, 1);
    const draggedRight = await previewBox(page);
    assert.ok(Math.abs(draggedRight.pan.x - expectedX) < 1.5, `${size}: the opposite edge uses the same bound`);
    assert.ok(draggedRight.pan.y >= 0, `${size}: dragging back returns toward the top`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: dragging does not widen the page`);
    await shot(page, `${size}-film-preview-zoom.png`);

    await page.locator('.film-preview-viewport').focus();
    await page.keyboard.press('+');
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '150%');
    await page.keyboard.press('0');
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '适应');
    const reset = await previewBox(page);
    assert.deepEqual(reset.pan, { x: 0, y: 0 }, `${size}: keyboard reset recenters the sheet`);

    const stage = page.locator('.film-preview-viewport');
    await stage.scrollIntoViewIfNeeded();
    const bounds = await stage.boundingBox();
    await page.mouse.move(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2 - Math.min(120, bounds.height * 0.25));
    await page.mouse.wheel(0, -320);
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent !== '适应');
    await page.getByRole('button', { name: '重置', exact: true }).click();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '适应');

    const privacy = page.locator(size === 'desktop' ? '.sidebar .privacy-toggle input' : '.mobile-header .privacy-toggle input');
    await privacy.check();
    assert.match((await previewBox(page)).filter, /blur\(18px\)/, `${size}: privacy blurs the whole real collage`);
    await shot(page, `${size}-film-preview-privacy.png`);
    await privacy.uncheck();

    // 2 columns changes the JPEG geometry to 640x3732 without any UI code change.
    const generated = await generatePreview(page, 'preview-real', 2);
    assert.equal(generated.code, 202, `${size}: two-column regeneration is accepted`);
    const twoColumn = await waitStatus(page, 'preview-real', body => body.status === 'done' && body.columns === 2);
    assert.deepEqual([twoColumn.frames_done, twoColumn.frames_total], [40, 40],
      `${size}: two-column job still extracts 40 frames`);
    await page.reload({ waitUntil: 'domcontentloaded' });
    await page.getByRole('heading', { name: '真实预览联调', exact: true }).waitFor();
    await waitForPreviewImage(page);
    await page.waitForFunction(([width, height]) => {
      const image = document.querySelector('.film-preview-viewport img');
      return image?.naturalWidth === width && image?.naturalHeight === height;
    }, twoColumns, { timeout: 20000 });
    const narrow = await previewBox(page);
    assert.deepEqual(narrow.image.natural, twoColumns, `${size}: the UI loads the real 2x20 sheet`);
    assert.equal(narrow.label, '适应', `${size}: 2-column sheet also starts fitted`);
    assert.ok(narrow.image.w <= narrow.viewport.contentWidth + 1 && narrow.image.h <= narrow.viewport.contentHeight + 1,
      `${size}: whole 2-column sheet stays visible`);
    assert.equal(narrow.viewport.offsetWidth, narrow.viewport.clientWidth, `${size}: 2-column sheet has no inner scrollbar`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: 2-column sheet does not overflow the page`);
    await page.getByRole('button', { name: '放大预览' }).click();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '125%');
    const narrowZoomed = await previewBox(page);
    await dragStage(page, 1, 1);
    const narrowRight = await previewBox(page);
    assert.ok(Math.abs(narrowRight.pan.x - panLimit(narrowZoomed).x) < 1.5,
      `${size}: 2-column horizontal drag boundary follows the real 640px sheet`);
    assert.ok(Math.abs(narrowRight.pan.y - panLimit(narrowZoomed).y) < 1.5,
      `${size}: 2-column vertical drag boundary follows the real 40-frame sheet`);
    await page.getByRole('button', { name: '重置', exact: true }).click();
    await shot(page, `${size}-film-preview-2col.png`);

    records.push({ size, filmReady: { ready, zoomed, draggedLeft, draggedRight, reset, narrow, narrowRight, requests, status: done } });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyFilmFailure(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(20000);
  const errors = [];
  let posts = 0;
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  page.on('request', request => {
    if (request.method() === 'POST' && new URL(request.url()).pathname === '/api/tasks/preview-real-failed/preview') posts += 1;
  });
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/film/preview-real-failed`);
    await page.getByRole('heading', { name: '真实预览失败', exact: true }).waitFor();
    const before = await previewStatus(page, 'preview-real-failed');
    let clicks = 0;
    if (before.body.status === 'failed') {
      // The desktop pass already exhausted the fresh state; start from the
      // persisted failure and verify the retry path directly.
      await page.getByRole('alert').waitFor();
      assert.match(await page.getByRole('alert').innerText(), /预览生成失败[\s\S]*无法读取视频信息/,
        `${size}: the persisted real failure is visible`);
    } else {
      await page.getByRole('button', { name: '生成预览', exact: true }).click();
      clicks += 1;
    }
    let alert = page.getByRole('alert');
    await alert.waitFor();
    assert.match(await alert.innerText(), /预览生成失败[\s\S]*无法读取视频信息/, `${size}: the real ffprobe error reaches the UI`);
    assert.equal(await page.getByRole('button', { name: '重新生成', exact: true }).count(), 1, `${size}: a real failure can be retried`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: failure does not overflow`);
    await page.locator('.film-preview').scrollIntoViewIfNeeded();
    await shot(page, `${size}-film-preview-failed.png`);

    await page.getByRole('button', { name: '重新生成', exact: true }).click();
    clicks += 1;
    await page.waitForTimeout(300);
    alert = page.getByRole('alert');
    await alert.waitFor();
    assert.match(await alert.innerText(), /预览生成失败[\s\S]*无法读取视频信息/, `${size}: retry reports the same real failure`);
    assert.equal(posts, clicks, `${size}: every failure attempt posts to the real endpoint`);
    const failed = await waitStatus(page, 'preview-real-failed', body => body.status === 'failed');
    assert.match(String(failed.error), /无法读取视频信息/, `${size}: failure status carries the backend error`);

    records.push({ size, filmFailure: { posts, failed } });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyTaskPreview(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(20000);
  const errors = [];
  const requests = { status: 0, images: 0 };
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  page.on('request', request => {
    const parts = new URL(request.url());
    if (parts.pathname === '/api/tasks/preview-real/preview/status') requests.status += 1;
    if (parts.pathname === '/api/tasks/preview-real/preview' && request.method() === 'GET') requests.images += 1;
  });
  try {
    await login(page, live.url);
    // Leave 4 columns installed so the task detail also shows the 4x10 sheet.
    const generated = await generatePreview(page, 'preview-real');
    assert.equal(generated.code, 202, `${size}: task-detail setup regenerates four columns`);
    await waitStatus(page, 'preview-real', body => body.status === 'done' && body.columns === 4);

    await page.goto(`${live.url}/next#/task/preview-real`);
    await page.locator('.task-detail').waitFor();
    await page.getByRole('heading', { name: '真实预览联调', exact: true }).waitFor();
    await waitForPreviewImage(page);
    const task = await previewBox(page);
    assert.deepEqual(task.image.natural, fourColumns, `${size}: task detail loads the real JPEG`);
    assert.ok(requests.status >= 1, `${size}: task detail reads the real preview status`);
    assert.ok(requests.images >= 1, `${size}: task detail fetches the real preview bytes`);
    assert.ok(await page.locator('.task-detail').innerText().then(text => /任务日志/.test(text)),
      `${size}: preview does not block task logs`);
    await page.locator('.film-preview-stage').scrollIntoViewIfNeeded();
    await shot(page, `${size}-task-preview-ready.png`);

    const status = await previewStatus(page, 'preview-real');
    assert.deepEqual([status.body.status, status.body.frames_done, status.body.frames_total, status.body.columns],
      ['done', 40, 40, 4], `${size}: task detail polls the same real contract`);
    records.push({ size, taskPreview: { task, requests, status: status.body } });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  const live = await start(Number(process.env.NEXT_FILM_PREVIEW_REAL_PORT) || await freePort());
  const browser = await chromium.launch({ headless: true });
  const records = [];
  try {
    for (const size of ['desktop', 'mobile']) {
      await verifyFilmReady(browser, live, size, sizing[size], records, size === 'desktop');
      await verifyFilmFailure(browser, live, size, sizing[size], records);
      await verifyTaskPreview(browser, live, size, sizing[size], records);
    }
    if (measurements) await writeFile(measurements, JSON.stringify(records, null, 2) + '\n');
    console.log(JSON.stringify(records, null, 2));
    console.log('真实影片预览：真实 JPEG/状态端点、40 帧 4 列与 2 列、轮询、失败重试、缩放拖动、隐私与任务详情通过');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
