const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir, readFile, writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_FILM_PREVIEW_SCREENSHOTS && path.resolve(root, process.env.NEXT_FILM_PREVIEW_SCREENSHOTS);
const measurements = process.env.NEXT_FILM_PREVIEW_MEASUREMENTS;
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const collage = path.join(root, 'tests', 'fixtures', 'preview-collage.jpg');

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port), '--task-detail'],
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

async function shot(page, name, fullPage = false) {
  if (!output) return;
  await mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, name), fullPage, animations: 'disabled' });
}

function taskPattern(id) {
  return new RegExp(`/api/tasks/${id}$`);
}

async function taskFields(page, id, fields) {
  await page.route(taskPattern(id), async route => {
    const response = await route.fetch();
    const json = await response.json();
    Object.assign(json, fields);
    await route.fulfill({ response, json });
  });
}

async function previewContract(page, id, { status, onPost } = {}) {
  const body = await readFile(collage);
  const counters = { images: 0, posts: 0, status: 0 };
  await page.route(new RegExp(`/api/tasks/${id}/preview(\\?.*)?$`), async route => {
    if (route.request().method() === 'POST') {
      counters.posts += 1;
      onPost?.();
      await route.fulfill({ status: 202, json: { status: 'queued' } });
      return;
    }
    counters.images += 1;
    await route.fulfill({ status: 200, contentType: 'image/jpeg', body });
  });
  if (status) await page.route(new RegExp(`/api/tasks/${id}/preview/status$`), async route => {
    counters.status += 1;
    await route.fulfill({ json: status() });
  });
  return counters;
}

async function waitForPreviewImage(page) {
  await page.waitForFunction(() => {
    const image = document.querySelector('.film-preview-stage img');
    return Boolean(image && image.complete && image.naturalWidth > 0);
  });
}

async function previewBox(page) {
  return page.evaluate(() => {
    const stage = document.querySelector('.film-preview-stage');
    const image = stage?.querySelector('img');
    const preview = document.querySelector('.film-preview');
    const summary = document.querySelector('#film-summary');
    if (!stage || !image) return null;
    const bounds = stage.getBoundingClientRect();
    const imageBounds = image.getBoundingClientRect();
    const scale = Number(document.querySelector('.film-preview-zoom')?.textContent?.replace('%', '') || 100) / 100;
    const transform = image.style.transform;
    const translate = /translate3d\((-?[\d.]+)px, (-?[\d.]+)px/.exec(transform);
    return {
      stage: {
        x: Number(bounds.x.toFixed(2)), y: Number(bounds.y.toFixed(2)),
        w: Number(bounds.width.toFixed(2)), h: Number(bounds.height.toFixed(2)),
        clientWidth: stage.clientWidth, clientHeight: stage.clientHeight,
        scrollHeight: stage.scrollHeight, overflow: getComputedStyle(stage).overflow,
      },
      image: { w: Number(imageBounds.width.toFixed(2)), h: Number(imageBounds.height.toFixed(2)), natural: [image.naturalWidth, image.naturalHeight] },
      scale, pan: translate ? { x: Number(translate[1]), y: Number(translate[2]) } : { x: 0, y: 0 },
      filter: getComputedStyle(image).filter,
      previewBeforeSummary: preview && summary
        ? Boolean(preview.compareDocumentPosition(summary) & Node.DOCUMENT_POSITION_FOLLOWING) : false,
    };
  });
}

async function dragStage(page, xDirection, yDirection) {
  const stage = page.locator('.film-preview-stage');
  await stage.scrollIntoViewIfNeeded();
  const box = await stage.boundingBox();
  const viewport = page.viewportSize();
  const x = box.x + box.width / 2;
  const y = Math.max(box.y + 30, Math.min(box.y + box.height - 30, Math.min(box.y + 200, viewport.height - 60)));
  const dx = Math.min(360, box.width * 0.34) * xDirection;
  const dy = Math.min(160, box.height * 0.34) * yDirection;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x + dx, y + dy, { steps: 6 });
  await page.mouse.up();
}

async function verifyFilmReady(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  try {
    await login(page, live.url);
    await taskFields(page, 'preview-002', { preview_status: 'done', frames_done: 40, frames_total: 40 });
    // The backend reports a finished preview as `done`; the task detail fields
    // stay the fallback, but the real status endpoint is always queried too.
    const counters = await previewContract(page, 'preview-002', {
      status: () => ({ status: 'done', frames_done: 40, frames_total: 40, columns: 4 }),
    });
    await page.goto(`${live.url}/next#/film/preview-002`);
    await page.getByRole('heading', { name: '海岸放映室', exact: true }).waitFor();
    await waitForPreviewImage(page);
    assert.ok(counters.images >= 1, `${size}: the done status renders the ready preview`);

    assert.equal(await page.getByRole('heading', { name: '影片预览', exact: true }).count(), 1, `${size}: one preview section`);
    assert.equal(await page.locator('.film-detail-body > .film-copy').count(), 0, `${size}: copy entry left the main column`);
    assert.equal(await page.locator('.film-management .film-copy').count(), 1, `${size}: copy entry moved into management`);
    const ready = await previewBox(page);
    assert.equal(ready.previewBeforeSummary, true, `${size}: preview sits above the summary`);
    assert.deepEqual(ready.image.natural, [1280, 1932], `${size}: collage JPEG is the backend 4x10 sheet`);
    assert.ok(Math.abs(ready.image.w - ready.stage.clientWidth) < 1, `${size}: the long sheet fits the stage width by default`);
    assert.ok(ready.stage.scrollHeight > ready.stage.clientHeight, `${size}: the long sheet scrolls inside the bounded stage`);
    assert.equal(ready.stage.overflow, 'auto', `${size}: default state scrolls the column`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: default preview does not overflow the page`);
    await shot(page, `${size}-film-preview.png`, true);

    await page.getByRole('button', { name: '放大预览' }).click();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '125%');
    const zoomed = await previewBox(page);
    assert.equal(zoomed.stage.overflow, 'hidden', `${size}: zoom locks the stage to pan gestures`);
    assert.ok(zoomed.image.w > zoomed.stage.clientWidth, `${size}: zoom enlarges the sheet`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: zoom does not widen the page`);

    const expectedX = (zoomed.stage.clientWidth * 0.25) / 2;
    await dragStage(page, -1, -1);
    const draggedLeft = await previewBox(page);
    assert.ok(Math.abs(draggedLeft.pan.x + expectedX) < 1.5, `${size}: horizontal drag clamps to the sheet edge`);
    assert.ok(draggedLeft.pan.y < 0, `${size}: vertical drag pans the long sheet`);
    await dragStage(page, 1, 1);
    const draggedRight = await previewBox(page);
    assert.ok(Math.abs(draggedRight.pan.x - expectedX) < 1.5, `${size}: the opposite edge uses the same bound`);
    assert.ok(draggedRight.pan.y >= 0, `${size}: dragging back returns toward the top`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: dragging does not widen the page`);
    await shot(page, `${size}-film-preview-zoom.png`);

    await page.locator('.film-preview-stage').focus();
    await page.keyboard.press('+');
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '150%');
    await page.keyboard.press('0');
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '100%');
    const reset = await previewBox(page);
    assert.deepEqual(reset.pan, { x: 0, y: 0 }, `${size}: keyboard reset recenters the sheet`);

    const stage = page.locator('.film-preview-stage');
    const bounds = await stage.boundingBox();
    await page.mouse.move(bounds.x + bounds.width / 2, bounds.y + Math.min(bounds.height / 2, 160));
    await page.mouse.wheel(0, -320);
    await page.waitForFunction(() => Number(document.querySelector('.film-preview-zoom')?.textContent?.replace('%', '') || 100) > 100);
    await page.getByRole('button', { name: '重置', exact: true }).click();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '100%');

    const privacy = page.locator(size === 'desktop' ? '.sidebar .privacy-toggle input' : '.mobile-header .privacy-toggle input');
    await privacy.check();
    const masked = await previewBox(page);
    assert.match(masked.filter, /blur\(18px\)/, `${size}: privacy blurs the whole collage`);
    await shot(page, `${size}-film-preview-privacy.png`);
    await privacy.uncheck();

    const management = page.locator('details.film-management');
    const copyButton = management.getByRole('button', { name: '抓取影片文案', exact: true });
    assert.equal(await copyButton.isVisible(), false, `${size}: the copy entry is folded away by default`);
    await management.locator('summary').click();
    await copyButton.waitFor();
    assert.equal(await management.getByRole('heading', { name: '影片文案', exact: true }).count(), 1, `${size}: copy heading stays inside management`);
    await copyButton.click();
    await page.locator('dialog.film-copy-dialog').waitFor();
    await page.keyboard.press('Escape');
    await page.locator('dialog.film-copy-dialog').waitFor({ state: 'detached' });

    records.push({ size, filmReady: { ready, zoomed, draggedLeft, draggedRight, reset } });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyFilmStates(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  let mode = 'missing';
  let servedRunning = false;
  try {
    await login(page, live.url);
    const counters = await previewContract(page, 'preview-006', {
      status: () => {
        if (mode === 'missing') return { status: 'missing' };
        if (mode === 'generating') {
          if (!servedRunning) {
            servedRunning = true;
            return { status: 'running', frames_done: 12, frames_total: 40 };
          }
          return { status: 'done', frames_done: 40, frames_total: 40 };
        }
        return { status: 'failed', frames_done: 9, frames_total: 40, error: '源视频缺少可抽帧片段。' };
      },
      onPost: () => { if (mode === 'missing') mode = 'generating'; },
    });
    await page.goto(`${live.url}/next#/film/preview-006`);
    await page.getByRole('heading', { name: '落日观测站', exact: true }).waitFor();
    await page.getByText('尚未生成预览', { exact: true }).waitFor();
    await page.getByRole('button', { name: '生成预览', exact: true }).click();
    await page.getByText('抽帧中 12 / 40', { exact: true }).waitFor();
    assert.equal(counters.posts, 1, `${size}: generate posts once`);
    assert.ok(counters.status >= 2, `${size}: running status is polled`);
    await page.locator('.film-preview').scrollIntoViewIfNeeded();
    await shot(page, `${size}-film-preview-progress.png`);
    await waitForPreviewImage(page);
    assert.equal(await page.getByText('抽帧中 12 / 40', { exact: true }).count(), 0, `${size}: progress clears when frames finish`);
    await page.locator('.film-preview').scrollIntoViewIfNeeded();
    await shot(page, `${size}-film-preview-ready.png`);

    mode = 'failed';
    await page.getByRole('button', { name: '重新生成', exact: true }).click();
    const alert = page.getByRole('alert');
    await alert.waitFor();
    assert.match(await alert.innerText(), /预览生成失败[\s\S]*源视频缺少可抽帧片段/, `${size}: failure reason is visible`);
    assert.equal(await page.getByRole('button', { name: '重新生成', exact: true }).count(), 1, `${size}: failed preview can be retried`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: progress and failure states do not overflow`);
    await page.locator('.film-preview').scrollIntoViewIfNeeded();
    await shot(page, `${size}-film-preview-failed.png`);

    records.push({ size, filmStates: { counters, failedReason: await alert.innerText() } });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyTaskPreview(browser, live, size, viewport, records) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  let taskGets = 0;
  page.on('request', request => {
    if (request.method() !== 'GET') return;
    if (new URL(request.url()).pathname === '/api/tasks/preview-001') taskGets += 1;
  });
  let mode = 'running';
  let servedRunning = false;
  try {
    await login(page, live.url);
    const counters = await previewContract(page, 'preview-001', {
      status: () => {
        if (mode === 'running') {
          if (!servedRunning) {
            servedRunning = true;
            return { status: 'running', frames_done: 12, frames_total: 40 };
          }
          return { status: 'done', frames_done: 40, frames_total: 40 };
        }
        return { status: 'failed', frames_done: 3, frames_total: 40, error: '无法读取视频时长。' };
      },
    });
    await page.goto(`${live.url}/next#/task/preview-001`);
    await page.locator('.task-detail').waitFor();
    await page.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();
    await page.getByText('抽帧中 12 / 40', { exact: true }).waitFor();
    assert.ok(await page.locator('.task-detail').innerText().then(text => /任务日志/.test(text)), `${size}: preview does not block task logs`);
    assert.equal(await page.locator('.task-stills .still').count(), 3, `${size}: preview does not block stills`);
    assert.ok(counters.status >= 1, `${size}: task detail reads preview status`);
    await shot(page, `${size}-task-preview-running.png`);

    await waitForPreviewImage(page);
    assert.equal(await page.getByText('抽帧中 12 / 40', { exact: true }).count(), 0, `${size}: task preview progress clears`);
    await page.waitForFunction(() => document.querySelectorAll('.task-detail .task-stills .still').length === 3);
    await page.waitForFunction(() => Boolean(document.querySelector('.film-preview-stage img')?.complete));
    assert.ok(taskGets >= 2, `${size}: completed preview refreshes the task detail (got ${taskGets})`);
    await page.locator('.film-preview-stage').scrollIntoViewIfNeeded();
    await shot(page, `${size}-task-preview-ready.png`);

    mode = 'failed';
    await page.getByRole('button', { name: '重新生成', exact: true }).click();
    await page.getByRole('alert').waitFor();
    assert.match(await page.getByRole('alert').innerText(), /预览生成失败[\s\S]*无法读取视频时长/, `${size}: task preview failure reason`);
    assert.ok(await page.locator('.task-detail').innerText().then(text => /任务日志/.test(text)), `${size}: failure still leaves logs readable`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size}: task preview failure does not overflow`);
    await page.locator('.film-preview').scrollIntoViewIfNeeded();
    await shot(page, `${size}-task-preview-failed.png`);

    records.push({ size, taskPreview: { counters, taskGets, ...(await page.locator('.film-preview').evaluate(element => ({
      phase: element.dataset.previewPhase, width: element.getBoundingClientRect().width,
    }))) } });
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const live = await start(Number(process.env.NEXT_FILM_PREVIEW_PORT || 18940));
  const browser = await chromium.launch({ headless: true });
  const records = [];
  try {
    for (const size of ['desktop', 'mobile']) {
      await verifyFilmReady(browser, live, size, sizing[size], records);
      await verifyTaskPreview(browser, live, size, sizing[size], records);
    }
    await verifyFilmStates(browser, live, 'mobile', sizing.mobile, records);
    if (measurements) await writeFile(measurements, JSON.stringify(records, null, 2) + '\n');
    console.log(JSON.stringify(records, null, 2));
    console.log('影片预览：任务字段/状态轮询、长图适配、缩放拖动边界、键盘滚轮、隐私、文案入口收纳与桌面手机布局通过');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
