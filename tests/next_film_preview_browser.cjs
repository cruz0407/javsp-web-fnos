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
    const image = document.querySelector('.film-preview-viewport img');
    return Boolean(image && image.complete && image.naturalWidth > 0);
  });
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
    const buttons = Array.from(toolbar.querySelectorAll('button'));
    return {
      stage: {
        ...rect(stage), clientWidth: stage.clientWidth, clientHeight: stage.clientHeight,
        scrollWidth: stage.scrollWidth, scrollHeight: stage.scrollHeight, overflow: getComputedStyle(stage).overflow,
        offsetWidth: stage.offsetWidth, offsetHeight: stage.offsetHeight,
        borders: ['top', 'right', 'bottom', 'left'].map(side => parseFloat(getComputedStyle(stage)[`border${side[0].toUpperCase()}${side.slice(1)}Width`]) || 0),
      },
      viewport: {
        ...rect(viewport), clientWidth: viewport.clientWidth, clientHeight: viewport.clientHeight,
        scrollWidth: viewport.scrollWidth, scrollHeight: viewport.scrollHeight,
        offsetWidth: viewport.offsetWidth, offsetHeight: viewport.offsetHeight,
        contentWidth: viewport.clientWidth - padX, contentHeight: viewport.clientHeight - padY,
        overflow: viewportStyle.overflow, touchAction: viewportStyle.touchAction,
        fit: viewport.dataset.fit,
      },
      toolbar: { ...rect(toolbar), text: toolbar.innerText.replace(/\s+/g, ' ').trim() },
      image: {
        ...rect(image), natural: [image.naturalWidth, image.naturalHeight],
        styleWidth: image.style.width, styleHeight: image.style.height,
      },
      scale, label: text, pan: translate ? { x: Number(translate[1]), y: Number(translate[2]) } : { x: 0, y: 0 },
      filter: getComputedStyle(image).filter,
      buttons: buttons.map(button => button.getAttribute('aria-label') || button.textContent.replace(/\s+/g, ' ').trim()),
      disabled: buttons.map(button => button.disabled),
      regenerate: document.querySelector('.film-preview-head .film-preview-regenerate')?.textContent.replace(/\s+/g, ' ').trim() || '',
      regenerateInHead: Boolean(document.querySelector('.film-preview-head .film-preview-regenerate')),
      regenerateInToolbar: Boolean(toolbar.querySelector('.film-preview-regenerate')),
      hint: document.querySelector('.film-preview-head p')?.textContent.trim() || '',
      previewBeforeSummary: preview && summary
        ? Boolean(preview.compareDocumentPosition(summary) & Node.DOCUMENT_POSITION_FOLLOWING) : false,
      documentScrollWidth: document.documentElement.scrollWidth,
      pageY: window.scrollY,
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
  const viewport = page.locator('.film-preview-viewport');
  await viewport.scrollIntoViewIfNeeded();
  const box = await viewport.boundingBox();
  const viewportSize = page.viewportSize();
  const x = box.x + box.width / 2;
  const y = Math.max(box.y + 30, Math.min(box.y + box.height - 30, Math.min(box.y + 120, viewportSize.height - 60)));
  const dx = Math.min(360, box.width * 0.4) * xDirection;
  const dy = Math.min(160, box.height * 0.35) * yDirection;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x + dx, y + dy, { steps: 8 });
  await page.mouse.up();
}

async function pinchStage(page, spread) {
  const viewport = page.locator('.film-preview-viewport');
  const box = await viewport.boundingBox();
  const cx = box.x + box.width / 2;
  const cy = box.y + box.height / 2;
  const cdp = await page.context().newCDPSession(page);
  const send = (type, points) => cdp.send('Input.dispatchTouchEvent', {
    type, touchPoints: points.map((point, index) => ({ x: point.x, y: point.y, id: index + 1 })),
  });
  await send('touchStart', [{ x: cx - 24, y: cy }, { x: cx + 24, y: cy }]);
  for (let step = 1; step <= 5; step++) {
    await send('touchMove', [{ x: cx - 24 - step * spread, y: cy }, { x: cx + 24 + step * spread, y: cy }]);
  }
  await send('touchEnd', []);
  await cdp.detach();
}

function assertNoInnerScroll(box, size) {
  assert.equal(box.stage.overflow, 'hidden', `${size}: preview card never scrolls`);
  assert.equal(box.viewport.overflow, 'hidden', `${size}: viewport never scrolls`);
  const stageBorders = box.stage.borders.reduce((sum, value) => sum + value, 0);
  assert.ok(box.stage.offsetWidth - box.stage.clientWidth <= stageBorders + 0.5,
    `${size}: preview card reserves no scrollbar width`);
  assert.equal(box.viewport.offsetWidth, box.viewport.clientWidth, `${size}: viewport reserves no scrollbar width`);
  assert.equal(box.viewport.offsetHeight, box.viewport.clientHeight, `${size}: viewport reserves no scrollbar height`);
  if (box.viewport.fit === 'fit') {
    assert.equal(box.stage.scrollWidth, box.stage.clientWidth, `${size}: fitted card has no horizontal scroll`);
    assert.equal(box.stage.scrollHeight, box.stage.clientHeight, `${size}: fitted card has no vertical scroll`);
    assert.equal(box.viewport.scrollWidth, box.viewport.clientWidth, `${size}: fitted viewport has no horizontal scroll`);
    assert.equal(box.viewport.scrollHeight, box.viewport.clientHeight, `${size}: fitted viewport has no vertical scroll`);
  }
  assert.equal(box.viewport.touchAction, 'none', `${size}: preview gestures do not scroll the page`);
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
    assert.equal(ready.label, '适应', `${size}: default is fit, not a fake pixel 100%`);
    assert.equal(ready.scale, 1);
    assert.ok(ready.image.w <= ready.viewport.contentWidth + 1, `${size}: fitted sheet is inside the viewport width`);
    assert.ok(ready.image.h <= ready.viewport.contentHeight + 1, `${size}: fitted sheet is inside the viewport height`);
    assert.ok(Math.abs(ready.image.w - ready.viewport.contentWidth) < 1
      || Math.abs(ready.image.h - ready.viewport.contentHeight) < 1, `${size}: the sheet fills one axis of the fitted box`);
    assert.ok(ready.image.x >= ready.viewport.x - 1 && ready.image.y >= ready.viewport.y - 1
      && ready.image.x + ready.image.w <= ready.viewport.x + ready.viewport.w + 1
      && ready.image.y + ready.image.h <= ready.viewport.y + ready.viewport.h + 1, `${size}: the whole sheet is visible`);
    assert.ok(ready.stage.h >= 260 && ready.stage.h <= 620, `${size}: preview card keeps a bounded fixed height (${ready.stage.h})`);
    assert.ok(ready.viewport.h > 0 && ready.viewport.h < ready.stage.h, `${size}: the toolbar is part of the card`);
    assertNoInnerScroll(ready, size);
    assert.equal(ready.viewport.fit, 'fit', `${size}: fit state is not draggable`);
    assert.equal(ready.pan.x, 0, `${size}: fitted sheet starts centered`);
    assert.equal(ready.pan.y, 0, `${size}: fitted sheet starts centered`);
    assert.deepEqual(ready.buttons, ['缩小预览', '放大预览', '重置'], `${size}: toolbar order is shrink / label / enlarge / reset`);
    assert.deepEqual(ready.disabled, [true, false, true], `${size}: fit disables shrink and reset, not enlarge`);
    assert.equal(ready.regenerate, '重新生成', `${size}: regenerate is present`);
    assert.equal(size === 'desktop' ? ready.regenerateInHead : true, true, `${size}: regenerate sits in the head, not the toolbar`);
    assert.equal(ready.regenerateInToolbar, false, `${size}: tool zoom controls stay uncluttered`);
    assert.match(ready.hint, /滚轮或双指缩放/, `${size}: short gesture hint`);
    assert.match(ready.hint, /双击切换适应/, `${size}: double-click hint`);
    assert.equal(ready.documentScrollWidth, viewport.width, `${size}: fitted preview does not widen the page`);
    await page.locator('.film-preview').evaluate(element => element.scrollIntoView({ block: 'center' }));
    await page.waitForTimeout(100);
    await shot(page, `${size}-film-preview-fit.png`);
    await shot(page, `${size}-film-preview-fit-page.png`, true);

    // Fit state ignores drags entirely.
    await dragStage(page, -1, -1);
    const fitDrag = await previewBox(page);
    assert.deepEqual(fitDrag.pan, { x: 0, y: 0 }, `${size}: dragging at fit does nothing`);
    assert.equal(fitDrag.label, '适应');

    await page.getByRole('button', { name: '放大预览' }).click();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '125%');
    const zoomed = await previewBox(page);
    assert.equal(zoomed.label, '125%', `${size}: first step is 125% of fit`);
    assert.ok(Math.abs(zoomed.image.w - ready.image.w * 1.25) < 1.5, `${size}: 125% scales the fitted sheet, not the bitmap`);
    assert.ok(Math.abs(zoomed.image.h - ready.image.h * 1.25) < 1.5);
    assert.equal(zoomed.viewport.fit, 'pannable', `${size}: zoom enables drag`);
    assertNoInnerScroll(zoomed, size);
    assert.deepEqual(zoomed.pan, { x: 0, y: 0 }, `${size}: button zoom keeps the center anchored`);
    assert.equal(zoomed.documentScrollWidth, viewport.width, `${size}: zoom does not widen the page`);

    const limit = panLimit(zoomed);
    await dragStage(page, -1, -1);
    const draggedLeft = await previewBox(page);
    assert.ok(Math.abs(draggedLeft.pan.x + limit.x) < 1.5, `${size}: drag clamps to the horizontal edge (${limit.x})`);
    assert.ok(Math.abs(draggedLeft.pan.y + limit.y) < 1.5, `${size}: drag clamps to the vertical edge (${limit.y})`);
    await dragStage(page, 1, 1);
    const draggedRight = await previewBox(page);
    assert.ok(Math.abs(draggedRight.pan.x - limit.x) < 1.5, `${size}: the opposite edge uses the same bound`);
    assert.ok(Math.abs(draggedRight.pan.y - limit.y) < 1.5);
    assertNoInnerScroll(draggedRight, size);
    assert.equal(draggedRight.documentScrollWidth, viewport.width, `${size}: dragging does not widen the page`);
    await shot(page, `${size}-film-preview-zoom.png`);

    await page.locator('.film-preview-viewport').focus();
    await page.keyboard.press('+');
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '150%');
    assert.equal((await previewBox(page)).label, '150%', `${size}: keyboard zoom steps from the current level`);
    await page.keyboard.press('0');
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '适应');
    const reset = await previewBox(page);
    assert.deepEqual(reset.pan, { x: 0, y: 0 }, `${size}: keyboard reset returns to fit and recenters`);

    await page.locator('.film-preview-viewport').scrollIntoViewIfNeeded();
    const beforeWheel = await previewBox(page);
    const viewportBox = await page.locator('.film-preview-viewport').boundingBox();
    const wheelOffset = Math.min(120, viewportBox.height * 0.25);
    await page.mouse.move(viewportBox.x + viewportBox.width / 2, viewportBox.y + viewportBox.height / 2 - wheelOffset);
    await page.mouse.wheel(0, -320);
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent !== '适应');
    const wheeled = await previewBox(page);
    assert.ok(wheeled.scale > 1, `${size}: wheel zooms in`);
    assert.ok(wheeled.pan.y > 0, `${size}: wheel zoom shifts the sheet so the pointer keeps its pixel`);
    const wheelPoint = { y: -wheelOffset };
    assert.ok(Math.abs((wheelPoint.y - wheeled.pan.y) / wheeled.scale - wheelPoint.y) < 1,
      `${size}: the pixel under the wheel stays under the pointer`);
    assert.equal(wheeled.pageY, beforeWheel.pageY, `${size}: wheel over the preview does not scroll the page`);
    assertNoInnerScroll(wheeled, size);
    await page.getByRole('button', { name: '重置', exact: true }).click();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '适应');

    await page.locator('.film-preview-viewport').dblclick();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '200%');
    assert.equal((await previewBox(page)).label, '200%', `${size}: double-click toggles fit to 2x`);
    await page.locator('.film-preview-viewport').dblclick();
    await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '适应');
    const doubleReset = await previewBox(page);
    assert.deepEqual(doubleReset.pan, { x: 0, y: 0 }, `${size}: double-click again returns to fit`);

    if (size === 'mobile') {
      await pinchStage(page, 18);
      await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent !== '适应');
      const pinched = await previewBox(page);
      assert.ok(pinched.scale > 1, `${size}: two-finger pinch zooms`);
      assertNoInnerScroll(pinched, size);
      await page.getByRole('button', { name: '重置', exact: true }).click();
      await page.waitForFunction(() => document.querySelector('.film-preview-zoom')?.textContent === '适应');
    }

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

    records.push({ size, filmReady: { ready, zoomed, draggedLeft, draggedRight, reset, wheeled, doubleReset } });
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
    await page.locator('.film-preview').scrollIntoViewIfNeeded();
    await shot(page, `${size}-film-preview-missing.png`);
    await page.getByRole('button', { name: '生成预览', exact: true }).click();
    await page.getByText('抽帧中 12 / 40', { exact: true }).waitFor();
    assert.equal(counters.posts, 1, `${size}: generate posts once`);
    // The detail payload now settles "missing", so the job poll starts with the
    // click instead of a mount-time read; the transition below proves it keeps polling.
    assert.ok(counters.status >= 1, `${size}: running status is polled`);
    const pendingHeight = await page.locator('.film-preview-stage').evaluate(element => element.getBoundingClientRect().height);
    assert.ok(pendingHeight >= 260, `${size}: generating state keeps the preview card height (${pendingHeight})`);
    await page.locator('.film-preview').scrollIntoViewIfNeeded();
    await shot(page, `${size}-film-preview-progress.png`);
    await waitForPreviewImage(page);
    assert.equal(await page.getByText('抽帧中 12 / 40', { exact: true }).count(), 0, `${size}: progress clears when frames finish`);
    const readyHeight = await page.locator('.film-preview-stage').evaluate(element => element.getBoundingClientRect().height);
    assert.ok(Math.abs(readyHeight - pendingHeight) < 1, `${size}: ready card keeps the generating card height`);
    assert.equal(await page.locator('.film-preview-zoom').innerText(), '适应', `${size}: finished preview starts fitted`);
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

    records.push({ size, filmStates: { counters, pendingHeight, readyHeight, failedReason: await alert.innerText() } });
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
    await page.waitForFunction(() => Boolean(document.querySelector('.film-preview-viewport img')?.complete));
    assert.ok(taskGets >= 2, `${size}: completed preview refreshes the task detail (got ${taskGets})`);
    const compact = await previewBox(page);
    assert.equal(compact.label, '适应', `${size}: task preview also starts fitted`);
    assertNoInnerScroll(compact, size);
    assert.ok(compact.stage.h <= 420, `${size}: compact preview card stays short (${compact.stage.h})`);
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
    console.log('影片预览：适应容器、相对倍率、指针滚轮/双指缩放、放大拖动边界、固定预览卡、状态与桌面手机布局通过');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
