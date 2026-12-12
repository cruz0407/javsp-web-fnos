/* Task detail: cover editing belongs to film tasks only. Scan parents, gap plans
 * and empty task ids must render no cover card and issue no cover-edit request. */
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const shots = process.env.NEXT_TASK_COVER_SCOPE_SCREENSHOTS && path.resolve(root, process.env.NEXT_TASK_COVER_SCOPE_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const planId = 'cover-plan-157';
const emptyId = 'cover-empty-157';

async function shot(page, size, name) {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, `${size}-${name}.png`), animations: 'disabled' });
}

async function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => { const { port } = server.address(); server.close(() => resolve(port)); });
  });
}

async function start() {
  const port = await freePort();
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python',
    ['scripts/next_preview.py', '--port', String(port), '--task-detail', '--cover-edit'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 300; attempt++) {
      if (spawnError) throw spawnError;
      if ((await fetch(`${url}/health`).catch(() => null))?.ok) return { url, stop: () => child.kill() };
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

const planTask = {
  id: planId, task_type: 'gap', status: 'succeeded', source: 'manual',
  name: '智能补漏：cover-157', file_name: '智能补漏：cover-157',
  input_directory: '/media/cover-plan-157', preset_id: 'default', preset_name: '默认配置',
  created_at: '2026-12-13T09:00:00+08:00', finished_at: '2026-12-13T09:00:10+08:00',
  gap_plan: {
    phase: 'done', message: '本地缺口计划完成', checked: 2, total: 2, items_total: 1, items: [],
    counts: {}, gap_counts: { 简介: 1 }, gap_total: 1, created: 0, skipped_complete: 1,
    skipped_attention: 0, skipped_active: 0, failed: 0, failures: [],
  },
  gap_batch: {
    total_films: 2, gap_total: 1, gap_counts: { 简介: 1 }, created_tasks: 0,
    skipped_complete: 1, skipped_attention: 0, skipped_active: 0, failed: 0, failures: [],
    message: '本地缺口计划完成',
  },
};

function watch(page) {
  const requests = [];
  page.on('request', request => {
    const url = request.url();
    if (url.includes('/api/tasks/')) requests.push({ url, method: request.method() });
  });
  const coverRequests = id => requests.filter(item => item.url.includes(`/api/tasks/${id}/cover`));
  const editRequests = id => coverRequests(id).filter(item => item.url.includes('/cover/edit'));
  const writes = id => editRequests(id).filter(item => item.method !== 'GET');
  const taskReads = id => requests.filter(item => item.method === 'GET' && item.url.endsWith(`/api/tasks/${id}`));
  return { requests, coverRequests, editRequests, writes, taskReads };
}

async function editorState(page) {
  return {
    editors: await page.locator('.cover-edit').count(),
    asidePanels: await page.locator('.organize-layout > aside > *').count(),
  };
}

async function openTask(page, url, id, heading) {
  await page.evaluate(hash => { location.hash = `#/task/${hash}`; }, id);
  await page.getByRole('heading', { name: heading, exact: true }).first().waitFor();
  await page.waitForTimeout(250);
}

async function verifySize(browser, url, size, viewport, errors) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  await page.route(`**/api/tasks/${planId}`, route => route.fulfill({ json: planTask }));
  await page.route(`**/api/tasks/${planId}/children`, route => route.fulfill({ json: { items: [], total: 0 } }));
  try {
    await login(page, url);
    const net = watch(page);

    // Scan parent (also an editable-child batch): no card, no cover request at all.
    await openTask(page, url, 'preview-scan', '整理任务');
    await page.getByText('扫描：DEMO-DETAIL').first().waitFor();
    assert.deepEqual(await editorState(page), { editors: 0, asidePanels: 2 }, `${size}: scan parent has no cover card or slot`);
    assert.deepEqual(net.coverRequests('preview-scan'), [], `${size}: scan parent issues no cover request`);
    await shot(page, size, 'scan-parent');

    // Running parent stays equally free of the editor.
    await openTask(page, url, 'preview-scan-running', '整理任务');
    await page.getByText('扫描：DEMO-IMAGES-FAILED').first().waitFor();
    assert.deepEqual(await editorState(page), { editors: 0, asidePanels: 2 }, `${size}: running scan parent has no cover card`);
    assert.deepEqual(net.coverRequests('preview-scan-running'), [], `${size}: running scan parent issues no cover request`);

    // Gap plan: its own summary screen has no artwork to edit.
    await openTask(page, url, planId, '智能补漏：cover-157');
    assert.deepEqual(await editorState(page), { editors: 0, asidePanels: 2 }, `${size}: gap plan has no cover card`);
    assert.deepEqual(net.coverRequests(planId), [], `${size}: gap plan issues no cover request`);
    await shot(page, size, 'gap-plan');

    // Missing task: only the inspector failure remains.
    net.requests.length = 0;
    await page.evaluate(id => { location.hash = `#/task/${id}`; }, emptyId);
    await page.getByText('任务加载失败', { exact: true }).waitFor();
    await page.waitForTimeout(250);
    assert.deepEqual(await editorState(page), { editors: 0, asidePanels: 2 }, `${size}: empty task has no cover card`);
    assert.deepEqual(net.coverRequests(emptyId), [], `${size}: empty task issues no cover request`);

    // Single film task: the editor remains, one info read, no write.
    net.requests.length = 0;
    await openTask(page, url, 'preview-cover-edit', '整理任务');
    await page.locator('.cover-edit').waitFor();
    await page.locator('.cover-edit-current img').waitFor();
    assert.deepEqual(await editorState(page), { editors: 1, asidePanels: 3 }, `${size}: single task keeps one cover card`);
    assert.equal(await page.locator('.cover-edit').getAttribute('data-cover-editable'), 'true',
      `${size}: single task keeps an editable cover`);
    const singleInfo = net.editRequests('preview-cover-edit').filter(item => item.url.endsWith('/cover/edit'));
    assert.equal(singleInfo.length, 1, `${size}: single task reads cover info once`);
    assert.equal(net.taskReads('preview-cover-edit').length, 1, `${size}: single task reuses the inspector query`);
    assert.deepEqual(net.writes('preview-cover-edit'), [], `${size}: opening the editor writes nothing`);
    assert.ok(await page.locator('.cover-edit-current img').getAttribute('src')
      .then(src => src.includes('/api/tasks/preview-cover-edit/cover/0')), `${size}: single task shows its own poster`);
    await page.locator('.cover-edit').scrollIntoViewIfNeeded();
    await shot(page, size, 'single-film');

    // Editable child of the scan parent: same editor behavior, still its own poster.
    net.requests.length = 0;
    await openTask(page, url, 'preview-classic', '整理任务');
    await page.locator('.cover-edit').waitFor();
    await page.locator('.cover-edit-current img').waitFor();
    assert.deepEqual(await editorState(page), { editors: 1, asidePanels: 3 }, `${size}: editable child keeps one cover card`);
    assert.equal(await page.locator('.cover-edit').getAttribute('data-cover-editable'), 'true',
      `${size}: editable child keeps an editable cover`);
    assert.equal(net.editRequests('preview-classic').filter(item => item.url.endsWith('/cover/edit')).length, 1,
      `${size}: editable child reads cover info once`);
    assert.equal(net.taskReads('preview-classic').length, 1, `${size}: editable child reuses the inspector query`);
    assert.deepEqual(net.writes('preview-classic'), [], `${size}: editable child opening writes nothing`);
    assert.ok(await page.locator('.cover-edit-current img').getAttribute('src')
      .then(src => src.includes('/api/tasks/preview-classic/cover/0')), `${size}: editable child shows its own poster`);
    await page.locator('.cover-edit').scrollIntoViewIfNeeded();
    await shot(page, size, 'editable-child');
  } finally { await page.close(); }
}

async function verifySwitching(browser, url, errors) {
  const page = await browser.newPage({ viewport: sizing.desktop });
  page.setDefaultTimeout(15000);
  page.on('pageerror', error => errors.push(`switch: ${error.message}`));
  try {
    await login(page, url);
    const net = watch(page);
    await openTask(page, url, 'preview-cover-edit', '整理任务');
    await page.locator('.cover-edit-current img').waitFor();

    // A film-to-scan switch must clear the old editor while the new task loads.
    const scanGate = Promise.withResolvers();
    await page.route('**/api/tasks/preview-scan', async route => {
      await scanGate.promise;
      await route.continue();
    });
    net.requests.length = 0;
    const scanRequest = page.waitForRequest(request => request.url().endsWith('/api/tasks/preview-scan'));
    await page.evaluate(() => { location.hash = '#/task/preview-scan'; });
    await scanRequest;
    assert.equal(await page.locator('.cover-edit').count(), 0, 'switch: old plot editor is gone before the scan task lands');
    assert.equal(await page.locator('img[src*="/api/tasks/preview-cover-edit/"]').count(), 0,
      'switch: no previous-task artwork remains during loading');
    scanGate.resolve();
    await page.getByText('扫描：DEMO-DETAIL').first().waitFor();
    await page.unroute('**/api/tasks/preview-scan');
    assert.equal(await page.locator('.cover-edit').count(), 0, 'switch: scan task never mounts the editor');
    await shot(page, 'desktop', 'switch-scan-loaded');
    assert.deepEqual(net.coverRequests('preview-scan'), [], 'switch: scan task issues no cover request');

    // A film-to-film switch also never paints the previous poster while pending.
    const filmGate = Promise.withResolvers();
    await page.route('**/api/tasks/preview-cover-landscape', async route => {
      await filmGate.promise;
      await route.continue();
    });
    net.requests.length = 0;
    const filmRequest = page.waitForRequest(request => request.url().endsWith('/api/tasks/preview-cover-landscape'));
    await page.evaluate(() => { location.hash = '#/task/preview-cover-landscape'; });
    await filmRequest;
    assert.equal(await page.locator('.cover-edit').count(), 0, 'switch: previous editor unmounts while the next film loads');
    filmGate.resolve();
    await page.locator('.cover-edit-current img').waitFor();
    await page.unroute('**/api/tasks/preview-cover-landscape');
    await page.waitForFunction(() => document.querySelector('.cover-edit-current img')?.src.includes('preview-cover-landscape'));
    await shot(page, 'desktop', 'switch-film-loaded');
    const filmWrites = net.writes('preview-cover-landscape');
    assert.deepEqual(filmWrites, [], 'switch: film-to-film switch writes nothing');
    assert.ok(net.editRequests('preview-cover-edit').every(item => item.url.includes('preview-cover-edit')),
      'switch: no cover-edit request is sent for the previous film after leaving it');
  } finally { await page.close(); }
}

(async () => {
  const live = await start();
  const browser = await chromium.launch();
  const errors = [];
  try {
    for (const [size, viewport] of Object.entries(sizing)) await verifySize(browser, live.url, size, viewport, errors);
    await verifySwitching(browser, live.url, errors);
    assert.deepEqual(errors, [], 'browser emitted no page errors');
    console.log('task cover scope: desktop/mobile parent, plan, empty, single, child and switching passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});