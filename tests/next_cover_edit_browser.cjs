const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const { mkdir, readFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_COVER_EDIT_SCREENSHOTS && path.resolve(root, process.env.NEXT_COVER_EDIT_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const digest = value => createHash('sha256').update(value).digest('hex');

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port), '--cover-edit'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 250; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) { child.kill(); throw error; }
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

async function editInfo(page, id) {
  return page.evaluate(async value => (await fetch(`/api/tasks/${value}/cover/edit`)).json(), id);
}

async function decodeSize(page, source) {
  return page.evaluate(async url => {
    const response = await fetch(url);
    const buffer = await response.arrayBuffer();
    const bitmap = await createImageBitmap(new Blob([buffer]));
    const hash = await crypto.subtle.digest('SHA-256', buffer);
    return { size: [bitmap.width, bitmap.height],
      hash: [...new Uint8Array(hash)].map(value => value.toString(16).padStart(2, '0')).join('') };
  }, source);
}

async function shot(page, size, name, viewport) {
  await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]')].every(image => {
    const bounds = image.getBoundingClientRect();
    const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight
      && bounds.right > 0 && bounds.left < innerWidth;
    return !visible || (image.complete && image.naturalWidth > 0);
  }));
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size} ${name} overflows`);
  if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
}

async function setCropPercent(page, value) {
  await page.locator('.cover-edit-range input').evaluate((element, next) => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(element, String(next));
    element.dispatchEvent(new Event('input', { bubbles: true }));
    element.dispatchEvent(new Event('change', { bubbles: true }));
  }, value);
  await page.waitForFunction(expected => document.querySelector('.cover-edit-range span')?.textContent === `${expected}%`, value);
}

async function saveAndWait(page) {
  const response = page.waitForResponse(value => value.url().includes('/cover/edit/save'));
  await page.getByRole('button', { name: '保存为新封面', exact: true }).click();
  const result = await response;
  assert.equal(result.status(), 200);
  await page.getByText(/已保存为新封面/).waitFor();
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_COVER_EDIT_PORT || 18917);
  const live = await start(port);
  const browser = await chromium.launch();
  const errors = [];
  try {
    const originalPoster = await readFile(path.join(live.fixture, 'media', 'DEMO-COVER-EDIT', 'poster.jpg'));

    {
      const page = await browser.newPage({ viewport: sizing.desktop });
      page.setDefaultTimeout(12000);
      page.on('pageerror', error => errors.push(`desktop: ${error.message}`));
      try {
        await login(page, live.url);
        const originalThumb = await decodeSize(page, '/api/tasks/preview-cover-edit/cover/0?thumbnail=true');
        await page.goto(`${live.url}/next#/task/preview-cover-edit`);
        await page.getByRole('heading', { name: '整理任务', exact: true }).waitFor();
        await page.locator('.cover-edit').waitFor();
        await page.getByText('420 × 600').waitFor();
        const syncBox = await page.locator('.sync-panel').boundingBox();
        const coverBox = await page.locator('.cover-edit').boundingBox();
        assert.ok(coverBox.y > syncBox.y, 'cover editor sits below the fnos sync card');
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), sizing.desktop.width, 'desktop has no horizontal overflow');
        await page.locator('.cover-edit').scrollIntoViewIfNeeded();
        await shot(page, 'desktop', 'task-cover-card', sizing.desktop);

        await page.getByRole('button', { name: '右旋 90°' }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const frame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(Math.abs((frame.width / frame.height) - (378 / 420)) < 0.02, `poster frame keeps actual 378x420 (${frame.width}x${frame.height})`);
        await page.locator('.cover-edit-actions').last().scrollIntoViewIfNeeded();
        await shot(page, 'desktop', 'editor-rotated', sizing.desktop);

        await setCropPercent(page, 62);
        await saveAndWait(page);
        const saved = await editInfo(page, 'preview-cover-edit');
        assert.equal(saved.manual, true);
        assert.equal(saved.backup, true);
        assert.ok(Math.abs(saved.width / saved.height - 378 / 420) < 0.01);
        assert.ok(saved.width < 378 && saved.width > 200, 'crop slider produced a smaller frame');
        assert.ok(saved.width < 400, 'crop slider produced a smaller frame');
        const savedPoster = await readFile(path.join(live.fixture, 'media', 'DEMO-COVER-EDIT', 'poster.jpg'));
        assert.notEqual(digest(savedPoster), digest(originalPoster), 'poster file changed');

        const libraryThumb = await decodeSize(page, saved.urls.thumbnail);
        assert.notEqual(libraryThumb.hash, originalThumb.hash, 'thumbnail cache is invalidated');
        assert.ok(libraryThumb.size[0] <= 360 && libraryThumb.size[1] <= 540, 'thumbnail remains bounded');
        assert.ok(Math.abs(libraryThumb.size[0] / libraryThumb.size[1] - 378 / 420) < 0.01, 'thumbnail keeps the saved aspect');

        await page.goto(`${live.url}/next#/library?q=DEMO-081`);
        await page.locator('.masonry .poster-card img[data-artwork]').first().waitFor();
        await shot(page, 'desktop', 'library-new-cover', sizing.desktop);
        await page.goto(`${live.url}/next#/film/preview-cover-edit`);
        await page.locator('.film-poster-thumb img').waitFor();
        const detailThumb = await decodeSize(page, await page.locator('.film-poster-thumb img').getAttribute('src'));
        assert.ok(detailThumb.size[0] <= 360 && detailThumb.size[1] <= 540, 'film detail poster reuses the new thumbnail');
        await shot(page, 'desktop', 'film-new-cover', sizing.desktop);

        page.once('dialog', dialog => dialog.accept());
        await page.goto(`${live.url}/next#/task/preview-cover-edit`);
        await page.locator('.cover-edit').waitFor();
        const restoreResponse = page.waitForResponse(value => value.url().includes('/cover/edit/restore'));
        await page.locator('.cover-edit').getByRole('button', { name: '恢复原图', exact: true }).click();
        assert.equal((await restoreResponse).status(), 200);
        await page.getByText(/已恢复原图/).waitFor();
        const restored = await editInfo(page, 'preview-cover-edit');
        assert.equal(restored.manual, false);
        assert.equal(restored.backup, false);
        assert.equal((restored.width, restored.height), (420, 600));
        const restoredPoster = await readFile(path.join(live.fixture, 'media', 'DEMO-COVER-EDIT', 'poster.jpg'));
        assert.equal(digest(restoredPoster), digest(originalPoster), 'restore puts the original bytes back');

        // Free crop after restore: the editor sends the normalized frame and
        // the server always emits an exact 2:3 JPEG.
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        await setCropPercent(page, 48);
        await saveAndWait(page);
        const cropped = await editInfo(page, 'preview-cover-edit');
        assert.ok(cropped.width < 200 && cropped.height < 300, 'free crop produces a smaller arbitrary size');
        assert.ok(cropped.width < 260, 'free crop narrowed the cover');

        await page.getByRole('button', { name: '横版主图', exact: true }).click();
        await page.getByRole('heading', { name: '从横版主图裁剪海报', exact: true }).waitFor();
        await page.locator('.cover-edit-meta').getByText('1280 × 720', { exact: false }).first().waitFor();
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const sourceFrame = await page.locator('.cover-crop-frame').boundingBox();
        const sourceFrameStyle = await page.locator('.cover-crop-frame').getAttribute('style');
        await page.mouse.move(sourceFrame.x + sourceFrame.width / 2, sourceFrame.y + sourceFrame.height / 2);
        await page.mouse.down();
        await page.mouse.move(sourceFrame.x + sourceFrame.width / 2 - 70, sourceFrame.y + sourceFrame.height / 2, { steps: 5 });
        await page.mouse.up();
        assert.notEqual(await page.locator('.cover-crop-frame').getAttribute('style'), sourceFrameStyle,
          'dragging changes the crop window');
        await shot(page, 'desktop', 'poster-from-fanart', sizing.desktop);
        const fromFanartSave = page.waitForResponse(value => value.url().includes('/cover/edit/save'));
        await page.getByRole('button', { name: '保存为新封面', exact: true }).click();
        assert.equal((await fromFanartSave).status(), 200);
        await page.getByText(/已从横版主图生成新封面/).waitFor();
        const fromFanart = await editInfo(page, 'preview-cover-edit');
        assert.deepEqual([fromFanart.width, fromFanart.height], [378, 720]);
        assert.equal(fromFanart.manual_cover.source, 'fanart');
        const fanartThumb = await decodeSize(page, '/api/tasks/preview-cover-edit/cover/0?thumbnail=true');
        assert.deepEqual(fanartThumb.size, [284, 540]);
        await shot(page, 'desktop', 'poster-from-fanart-saved', sizing.desktop);

        await page.reload();
        await page.locator('.cover-edit').waitFor();
        await page.locator('.cover-edit').getByText('378 × 720').waitFor();
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        page.once('dialog', dialog => dialog.accept());
        const posterRestore = page.waitForResponse(value => value.url().includes('/cover/edit/restore'));
        await page.locator('.cover-edit').getByRole('button', { name: '恢复原图', exact: true }).click();
        assert.equal((await posterRestore).status(), 200);
        const posterRestored = await editInfo(page, 'preview-cover-edit');
        assert.deepEqual([posterRestored.width, posterRestored.height], [420, 600]);
        assert.equal(posterRestored.manual, false);

        await page.goto(`${live.url}/next#/task/preview-cover-landscape`);
        await page.locator('.cover-edit').waitFor();
        await page.getByText('1600 × 900').waitFor();
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const landscapeFrame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(Math.abs((landscapeFrame.width / landscapeFrame.height) - (378 / 900)) < 0.02, 'landscape default frame keeps 378x900');
        await page.getByRole('button', { name: '左旋 90°' }).click();
        await page.getByRole('button', { name: '重置方向', exact: true }).click();
        await saveAndWait(page);
        const landscape = await editInfo(page, 'preview-cover-landscape');
        assert.deepEqual([landscape.width, landscape.height], [378, 900], 'reset direction restores the landscape frame');

        await page.goto(`${live.url}/next#/film/preview-cover-landscape`);
        await shot(page, 'desktop', 'film-fanart-standard', sizing.desktop);
        await page.goto(`${live.url}/next#/task/preview-cover-landscape`);
        await page.locator('.cover-edit').waitFor();
        await page.getByRole('tab', { name: '横版主图' }).click();
        await page.locator('.cover-edit').getByText('1280 × 720').waitFor();
        const fanartBefore = await page.evaluate(async () => (await fetch('/api/tasks/preview-cover-landscape/cover/edit/fanart')).json());
        assert.equal(fanartBefore.nonstandard, false);
        assert.equal(fanartBefore.warning, '');
        await page.locator('.cover-edit').scrollIntoViewIfNeeded();
        await shot(page, 'desktop', 'fanart-card', sizing.desktop);
        await page.getByRole('button', { name: '调整横版主图', exact: true }).click();
        await page.getByRole('button', { name: '3:2', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const fanartFrame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(Math.abs(fanartFrame.width / fanartFrame.height - 1.5) < 0.03, 'fanart frame keeps 3:2');
        const fanartSave = page.waitForResponse(value => value.url().includes('/cover/edit/fanart/save'));
        await page.getByRole('button', { name: '保存为横版主图', exact: true }).click();
        assert.equal((await fanartSave).status(), 200);
        await page.getByText(/已保存为新的横版主图/).waitFor();
        const fanartAfter = await page.evaluate(async () => (await fetch('/api/tasks/preview-cover-landscape/cover/edit/fanart')).json());
        assert.equal(fanartAfter.manual, true);
        assert.equal(fanartAfter.backup, true);
        assert.ok(Math.abs(fanartAfter.width / fanartAfter.height - 1.5) < 0.002);
        assert.ok(fanartAfter.width <= 1280 && fanartAfter.height <= 720, 'manual crop never upscales');
        await shot(page, 'desktop', 'fanart-saved', sizing.desktop);
        page.once('dialog', dialog => dialog.accept());
        const fanartRestore = page.waitForResponse(value => value.url().includes('/cover/edit/fanart/restore'));
        await page.locator('.cover-edit').getByRole('button', { name: '恢复原图', exact: true }).click();
        assert.equal((await fanartRestore).status(), 200);
        const fanartRestored = await page.evaluate(async () => (await fetch('/api/tasks/preview-cover-landscape/cover/edit/fanart')).json());
        assert.equal(fanartRestored.manual, false);
        assert.equal(fanartRestored.backup, false);
        assert.deepEqual([fanartRestored.width, fanartRestored.height], [1280, 720]);

        await page.goto(`${live.url}/next#/task/preview-cover-fc2`);
        await page.locator('.cover-edit').waitFor();
        await page.getByText('600 × 400').waitFor();
        await page.getByRole('button', { name: '左旋 90°' }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        await saveAndWait(page);
        const fc2 = await editInfo(page, 'preview-cover-fc2');
        assert.deepEqual([fc2.width, fc2.height], [378, 600]);
        assert.equal(fc2.manual, true);

        const dmmFanartPath = path.join(live.fixture, 'media', 'DEMO-COVER-DMM', 'fanart.jpg');
        const dmmFanartBefore = await readFile(dmmFanartPath);
        await page.goto(`${live.url}/next#/task/preview-cover-dmm`);
        await page.locator('.cover-edit').waitFor();
        await page.getByRole('button', { name: '横版主图', exact: true }).click();
        await page.getByRole('heading', { name: '从横版主图裁剪海报', exact: true }).waitFor();
        await page.locator('.cover-edit-meta').getByText('800 × 538', { exact: false }).first().waitFor();
        const dmmPrepared = await decodeSize(page, `${live.url}/api/tasks/preview-cover-dmm/cover/edit/prepared?source=fanart`);
        assert.deepEqual(dmmPrepared.size, [800, 538], 'DMM source is padded to the 800x538 canvas');
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const dmmFrame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(Math.abs(dmmFrame.width / dmmFrame.height - 378 / 538) < 0.02, 'DMM default frame is 378x538');
        await page.locator('.cover-edit-actions').last().scrollIntoViewIfNeeded();
        await shot(page, 'desktop', 'poster-dmm-padded', sizing.desktop);
        const dmmSave = page.waitForResponse(value => value.url().includes('/cover/edit/save'));
        await page.getByRole('button', { name: '保存为新封面', exact: true }).click();
        assert.equal((await dmmSave).status(), 200);
        await page.getByText(/已从横版主图生成新封面/).waitFor();
        const dmmPoster = await editInfo(page, 'preview-cover-dmm');
        assert.deepEqual([dmmPoster.width, dmmPoster.height], [378, 538]);
        const dmmPixels = await page.evaluate(async () => {
          const response = await fetch(`/api/tasks/preview-cover-dmm/cover/0?v=${Date.now()}`);
          const bitmap = await createImageBitmap(await response.blob());
          const canvas = document.createElement('canvas');
          canvas.width = bitmap.width;
          canvas.height = bitmap.height;
          const context = canvas.getContext('2d');
          context.drawImage(bitmap, 0, 0);
          const pixel = (x, y) => [...context.getImageData(x, y, 1, 1).data].slice(0, 3);
          return { top: pixel(10, 0), middle: pixel(10, 270), bottom: pixel(10, 537) };
        });
        assert.ok(Math.max(...dmmPixels.top) <= 8, 'top pad is black');
        assert.ok(Math.max(...dmmPixels.middle) > 8, 'subject survives the standard right crop');
        assert.ok(Math.max(...dmmPixels.bottom) <= 8, 'bottom pad is black');
        await shot(page, 'desktop', 'poster-dmm-padded-saved', sizing.desktop);
        page.once('dialog', dialog => dialog.accept());
        const dmmRestore = page.waitForResponse(value => value.url().includes('/cover/edit/restore'));
        await page.locator('.cover-edit').getByRole('button', { name: '恢复原图', exact: true }).click();
        assert.equal((await dmmRestore).status(), 200);
        assert.deepEqual(await readFile(dmmFanartPath), dmmFanartBefore, 'fanart stays 800x438 and bytes are untouched');
        const dmmRestored = await editInfo(page, 'preview-cover-dmm');
        assert.deepEqual([dmmRestored.width, dmmRestored.height], [420, 600]);

        const shortFanartPath = path.join(live.fixture, 'media', 'DEMO-COVER-SHORT', 'fanart.jpg');
        const shortFanartBefore = await readFile(shortFanartPath);
        await page.goto(`${live.url}/next#/task/preview-cover-short`);
        await page.locator('.cover-edit').waitFor();
        await page.getByRole('button', { name: '横版主图', exact: true }).click();
        await page.getByRole('heading', { name: '从横版主图裁剪海报', exact: true }).waitFor();
        await page.locator('.cover-edit-meta').getByText('800 × 538', { exact: false }).first().waitFor();
        const shortPrepared = await decodeSize(page, `${live.url}/api/tasks/preview-cover-short/cover/edit/prepared?source=fanart`);
        assert.deepEqual(shortPrepared.size, [800, 538], '1200x500 source uses the same 800x538 canvas');
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const shortFrame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(Math.abs(shortFrame.width / shortFrame.height - 378 / 538) < 0.02, '1200x500 default frame is 378x538');
        await page.locator('.cover-edit-actions').last().scrollIntoViewIfNeeded();
        await shot(page, 'desktop', 'poster-short-padded', sizing.desktop);
        const shortSave = page.waitForResponse(value => value.url().includes('/cover/edit/save'));
        await page.getByRole('button', { name: '保存为新封面', exact: true }).click();
        assert.equal((await shortSave).status(), 200);
        await page.getByText(/已从横版主图生成新封面/).waitFor();
        const shortPoster = await editInfo(page, 'preview-cover-short');
        assert.deepEqual([shortPoster.width, shortPoster.height], [378, 538]);
        const shortPixels = await page.evaluate(async () => {
          const response = await fetch(`/api/tasks/preview-cover-short/cover/0?v=${Date.now()}`);
          const bitmap = await createImageBitmap(await response.blob());
          const canvas = document.createElement('canvas');
          canvas.width = bitmap.width;
          canvas.height = bitmap.height;
          const context = canvas.getContext('2d');
          context.drawImage(bitmap, 0, 0);
          const pixel = (x, y) => [...context.getImageData(x, y, 1, 1).data].slice(0, 3);
          return { top: pixel(10, 0), middle: pixel(10, 270), bottom: pixel(10, 537) };
        });
        assert.ok(Math.max(...shortPixels.top) <= 8, '1200x500 top pad is black');
        assert.ok(Math.max(...shortPixels.middle) > 8, '1200x500 centre window keeps the subject');
        assert.ok(Math.max(...shortPixels.bottom) <= 8, '1200x500 bottom pad is black');
        await shot(page, 'desktop', 'poster-short-padded-saved', sizing.desktop);
        page.once('dialog', dialog => dialog.accept());
        const shortRestore = page.waitForResponse(value => value.url().includes('/cover/edit/restore'));
        await page.locator('.cover-edit').getByRole('button', { name: '恢复原图', exact: true }).click();
        assert.equal((await shortRestore).status(), 200);
        assert.deepEqual(await readFile(shortFanartPath), shortFanartBefore, '1200x500 fanart bytes are untouched');
        assert.deepEqual([(await editInfo(page, 'preview-cover-short')).width,
          (await editInfo(page, 'preview-cover-short')).height], [420, 600]);

        await page.goto(`${live.url}/next#/task/preview-cover-broken`);
        await page.locator('.cover-edit').waitFor();
        await page.getByText(/不是可识别的图片/).waitFor();
        assert.equal(await page.getByRole('button', { name: '调整封面', exact: true }).count(), 0, 'broken poster offers no editor');
        await shot(page, 'desktop', 'broken-cover', sizing.desktop);

        await page.goto(`${live.url}/next#/task/preview-cover-edit`);
        await page.locator('.cover-edit').waitFor();
        const beforeCancel = await editInfo(page, 'preview-cover-edit');
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.getByRole('button', { name: '右旋 90°' }).click();
        await page.getByRole('button', { name: '取消', exact: true }).click();
        assert.equal(await page.getByRole('button', { name: '保存为新封面', exact: true }).count(), 0, 'cancel closes the editor');
        const afterCancel = await editInfo(page, 'preview-cover-edit');
        assert.deepEqual([afterCancel.width, afterCancel.height], [beforeCancel.width, beforeCancel.height], 'cancel leaves the poster untouched');
        await page.locator('.sidebar .privacy-toggle input').check();
        assert.match(await page.locator('.cover-edit-current img').evaluate(image => getComputedStyle(image).filter), /blur\(16px\)/);
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        assert.match(await page.locator('.cover-edit-canvas').evaluate(canvas => getComputedStyle(canvas).filter), /blur\(16px\)/);
        await page.locator('.cover-edit-actions').last().scrollIntoViewIfNeeded();
        await shot(page, 'desktop', 'editor-privacy', sizing.desktop);
      } finally { await page.close(); }
    }

    {
      const page = await browser.newPage({ viewport: sizing.mobile });
      page.setDefaultTimeout(12000);
      page.on('pageerror', error => errors.push(`mobile: ${error.message}`));
      try {
        await login(page, live.url);
        const originalThumb = await decodeSize(page, '/api/tasks/preview-cover-edit/cover/0?thumbnail=true');
        await page.goto(`${live.url}/next#/task/preview-cover-edit`);
        await page.locator('.cover-edit').waitFor();
        const syncBox = await page.locator('.sync-panel').boundingBox();
        const coverBox = await page.locator('.cover-edit').boundingBox();
        assert.ok(coverBox.y > syncBox.y, 'mobile cover editor stacks below the fnos sync card');
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), sizing.mobile.width, 'mobile has no horizontal overflow');
        await page.locator('.cover-edit').scrollIntoViewIfNeeded();
        await shot(page, 'mobile', 'task-cover-card', sizing.mobile);
        await page.getByRole('button', { name: '右旋 90°' }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const frame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(frame.x >= 0 && frame.x + frame.width <= sizing.mobile.width + 0.5, 'crop frame stays inside the mobile viewport');
        await page.locator('.cover-edit-actions').last().scrollIntoViewIfNeeded();
        await shot(page, 'mobile', 'editor-rotated', sizing.mobile);
        await saveAndWait(page);
        const info = await editInfo(page, 'preview-cover-edit');
        assert.deepEqual([info.width, info.height], [378, 420]);

        await page.getByRole('button', { name: '横版主图', exact: true }).click();
        await page.getByRole('heading', { name: '从横版主图裁剪海报', exact: true }).waitFor();
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const mobileSourceFrame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(mobileSourceFrame.x >= 0 && mobileSourceFrame.x + mobileSourceFrame.width <= sizing.mobile.width + 0.5,
          'poster source crop frame stays inside the mobile viewport');
        await page.mouse.move(mobileSourceFrame.x + mobileSourceFrame.width / 2, mobileSourceFrame.y + mobileSourceFrame.height / 2);
        await page.mouse.down();
        await page.mouse.move(mobileSourceFrame.x + mobileSourceFrame.width / 2 - 40, mobileSourceFrame.y + mobileSourceFrame.height / 2, { steps: 5 });
        await page.mouse.up();
        await page.locator('.cover-edit-actions').last().scrollIntoViewIfNeeded();
        await shot(page, 'mobile', 'poster-from-fanart', sizing.mobile);
        const mobilePosterSave = page.waitForResponse(value => value.url().includes('/cover/edit/save'));
        await page.getByRole('button', { name: '保存为新封面', exact: true }).click();
        assert.equal((await mobilePosterSave).status(), 200);
        await page.getByText(/已从横版主图生成新封面/).waitFor();
        const mobilePoster = await editInfo(page, 'preview-cover-edit');
        assert.deepEqual([mobilePoster.width, mobilePoster.height], [378, 720]);
        await shot(page, 'mobile', 'poster-from-fanart-saved', sizing.mobile);

        await page.goto(`${live.url}/next#/task/preview-cover-dmm`);
        await page.locator('.cover-edit').waitFor();
        await page.getByRole('button', { name: '横版主图', exact: true }).click();
        await page.getByRole('heading', { name: '从横版主图裁剪海报', exact: true }).waitFor();
        await page.locator('.cover-edit-meta').getByText('800 × 538', { exact: false }).first().waitFor();
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const mobileDmmFrame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(mobileDmmFrame.x >= 0 && mobileDmmFrame.x + mobileDmmFrame.width <= sizing.mobile.width + 0.5,
          'DMM crop frame stays inside the mobile viewport');
        assert.ok(Math.abs(mobileDmmFrame.width / mobileDmmFrame.height - 378 / 538) < 0.02, 'mobile DMM frame is 378x538');
        await page.locator('.cover-edit-actions').last().scrollIntoViewIfNeeded();
        await shot(page, 'mobile', 'poster-dmm-padded', sizing.mobile);
        const mobileDmmSave = page.waitForResponse(value => value.url().includes('/cover/edit/save'));
        await page.getByRole('button', { name: '保存为新封面', exact: true }).click();
        assert.equal((await mobileDmmSave).status(), 200);
        await page.getByText(/已从横版主图生成新封面/).waitFor();
        const mobileDmmPoster = await editInfo(page, 'preview-cover-dmm');
        assert.deepEqual([mobileDmmPoster.width, mobileDmmPoster.height], [378, 538]);
        page.once('dialog', dialog => dialog.accept());
        const mobileDmmRestore = page.waitForResponse(value => value.url().includes('/cover/edit/restore'));
        await page.locator('.cover-edit').getByRole('button', { name: '恢复原图', exact: true }).click();
        assert.equal((await mobileDmmRestore).status(), 200);

        await page.goto(`${live.url}/next#/task/preview-cover-short`);
        await page.locator('.cover-edit').waitFor();
        await page.getByRole('button', { name: '横版主图', exact: true }).click();
        await page.getByRole('heading', { name: '从横版主图裁剪海报', exact: true }).waitFor();
        await page.locator('.cover-edit-meta').getByText('800 × 538', { exact: false }).first().waitFor();
        const mobileShortPrepared = await decodeSize(page, `${live.url}/api/tasks/preview-cover-short/cover/edit/prepared?source=fanart`);
        assert.deepEqual(mobileShortPrepared.size, [800, 538]);
        await page.getByRole('button', { name: '调整封面', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const mobileShortFrame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(mobileShortFrame.x >= 0 && mobileShortFrame.x + mobileShortFrame.width <= sizing.mobile.width + 0.5,
          '1200x500 crop frame stays inside the mobile viewport');
        assert.ok(Math.abs(mobileShortFrame.width / mobileShortFrame.height - 378 / 538) < 0.02);
        await page.locator('.cover-edit-actions').last().scrollIntoViewIfNeeded();
        await shot(page, 'mobile', 'poster-short-padded', sizing.mobile);
        const mobileShortSave = page.waitForResponse(value => value.url().includes('/cover/edit/save'));
        await page.getByRole('button', { name: '保存为新封面', exact: true }).click();
        assert.equal((await mobileShortSave).status(), 200);
        await page.getByText(/已从横版主图生成新封面/).waitFor();
        const mobileShortPoster = await editInfo(page, 'preview-cover-short');
        assert.deepEqual([mobileShortPoster.width, mobileShortPoster.height], [378, 538]);
        page.once('dialog', dialog => dialog.accept());
        const mobileShortRestore = page.waitForResponse(value => value.url().includes('/cover/edit/restore'));
        await page.locator('.cover-edit').getByRole('button', { name: '恢复原图', exact: true }).click();
        assert.equal((await mobileShortRestore).status(), 200);

        await page.goto(`${live.url}/next#/task/preview-cover-landscape`);
        await page.locator('.cover-edit').waitFor();
        await page.getByRole('tab', { name: '横版主图' }).click();
        await page.locator('.cover-edit').getByText('1280 × 720').waitFor();
        await page.getByRole('button', { name: '调整横版主图', exact: true }).click();
        await page.getByRole('button', { name: '3:2', exact: true }).click();
        await page.locator('.cover-edit-canvas').waitFor();
        const mobileFrame = await page.locator('.cover-crop-frame').boundingBox();
        assert.ok(mobileFrame.x >= 0 && mobileFrame.x + mobileFrame.width <= sizing.mobile.width + 0.5,
          'fanart crop frame stays inside the mobile viewport');
        assert.ok(Math.abs(mobileFrame.width / mobileFrame.height - 1.5) < 0.03, 'mobile fanart frame keeps 3:2');
        await page.locator('.cover-edit-actions').last().scrollIntoViewIfNeeded();
        await shot(page, 'mobile', 'fanart-rotated', sizing.mobile);
        const mobileSave = page.waitForResponse(value => value.url().includes('/cover/edit/fanart/save'));
        await page.getByRole('button', { name: '保存为横版主图', exact: true }).click();
        assert.equal((await mobileSave).status(), 200);
        await page.getByText(/已保存为新的横版主图/).waitFor();
      } finally { await page.close(); }
    }

    assert.deepEqual(errors, []);
    console.log('cover editor: desktop/mobile rotation, free crop, restore, landscape, FC2, broken image, privacy passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
