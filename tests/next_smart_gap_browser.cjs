/* /next 智能计划：任务行立即出现、后台进度、复用、取消与详情子任务刷新。 */
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const shots = process.env.NEXT_SMART_GAP_SCREENSHOTS && path.resolve(root, process.env.NEXT_SMART_GAP_SCREENSHOTS);

async function shot(page, name) {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, `${name}.png`), animations: 'disabled' });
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
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port)],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 600; attempt++) {
      if (spawnError) throw spawnError;
      if ((await fetch(`${url}/health`).catch(() => null))?.ok) return { url, stop: () => child.kill() };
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
  await page.goto(`${url}/next#/scrape`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '新建刮削', exact: true }).waitFor();
}

const source = '/media/plan-fixture';
const planId = 'smart-plan-1';
const decision = {
  path: `${source}/ABC-001.mp4`, name: 'ABC-001.mp4', state: 'copy', label: '补简介',
  reason: 'NFO 有效且对应影片，缺少简介', gaps: ['简介'], actions: ['补抓简介（DMM/FANZA）'], submit: true,
};

function planTask(phase, status, values = {}) {
  return {
    id: planId, task_type: 'gap', status, name: '智能补漏：plan-fixture',
    input_directory: source, preset_id: 'default', preset_name: '默认配置',
    created_at: '2026-12-12T09:00:00+08:00', updated_at: '2026-12-12T09:00:02+08:00',
    gap_plan: {
      phase, message: phase === 'scanning' ? '本地检查：2/4' : phase === 'creating' ? '正在创建修复任务' : '已完成',
      checked: 0, total: 0, items_total: 0, items: [], counts: {}, gap_counts: {}, gap_total: 0,
      created: 0, skipped_complete: 0, skipped_attention: 0, skipped_active: 0, failed: 0, failures: [],
      ...values,
    },
  };
}

const queued = planTask('queued', 'queued');
const running = planTask('scanning', 'running', {
  checked: 2, total: 4, items_total: 2, items: [decision], gap_total: 3,
  skipped_complete: 1, gap_counts: { 简介: 2, 预览: 1 }, message: '正在检查影片 3/4',
});
const cancelled = planTask('done', 'cancelled', { message: '已取消，未创建修复子任务' });
const done = planTask('done', 'succeeded', {
  checked: 4, total: 4, items_total: 4, items: [decision], gap_total: 3,
  created: 2, skipped_complete: 1, skipped_attention: 1, gap_counts: { 简介: 2, 预览: 1 },
  message: '本地缺口计划完成：检查 4 部，发现 3 项缺口；直接创建 2 个修复子任务，跳过完整片 1 部。',
});
done.gap_batch = {
  total_films: 4, gap_total: 3, gap_counts: { 简介: 2, 预览: 1 }, created_tasks: 2,
  skipped_complete: 1, skipped_attention: 1, skipped_active: 0, failed: 0, failures: [],
  message: done.gap_plan.message, child_ids: ['plan-copy-1', 'plan-preview-2'],
};
const children = {
  items: [
    { id: 'plan-copy-1', task_type: 'copy', status: 'queued', name: '补简介：ABC-001.mp4', preset_id: 'default' },
    { id: 'plan-preview-2', task_type: 'preview', status: 'running', name: '补预览：ABC-002.mp4', preset_id: 'default' },
  ],
  total: 2,
};

function metrics(items) {
  return {
    total: items.length, running: items.filter(item => ['queued', 'running'].includes(item.status)).length,
    executing: items.filter(item => item.status === 'running').length,
    queued: items.filter(item => item.status === 'queued').length,
    failed: items.filter(item => item.status === 'failed').length,
    succeeded: items.filter(item => item.status === 'succeeded').length,
    cancelled: items.filter(item => item.status === 'cancelled').length,
  };
}

async function mockApi(page, state) {
  await page.route('**/api/tasks/plan', async route => {
    state.planCalls += 1;
    state.reused = state.planCalls > 1;
    if (state.planCalls === 1) state.row = queued;
    state.items = [state.row];
    await route.fulfill({ status: 202, json: {
      tasks: [state.row], count: 0, scan: false, plan: true, plan_id: planId, reused: state.reused,
    } });
  });
  await page.route(`**/api/tasks/${planId}/cancel`, async route => {
    state.row = cancelled;
    state.items = [cancelled];
    await route.fulfill({ json: { ok: true } });
  });
  await page.route(`**/api/tasks/${planId}/children`, async route => {
    await route.fulfill({ json: state.children });
  });
  await page.route(`**/api/tasks/${planId}`, async route => {
    await route.fulfill({ json: state.detail || state.row });
  });
  await page.route('**/api/tasks?*', async route => {
    if (route.request().method() !== 'GET') return route.continue();
    await route.fulfill({ json: {
      items: state.items, total: state.items.length, offset: 0, limit: 12, metrics: metrics(state.items),
    } });
  });
}

async function fillSource(page) {
  await page.getByLabel('源路径').fill(source);
}

(async () => {
  const live = await start();
  const browser = await chromium.launch();
  try {
    const state = { planCalls: 0, reused: false, items: [], row: queued, children: { items: [], total: 0 } };
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(12000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await mockApi(page, state);
    await login(page, live.url);
    await fillSource(page);

    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await page.locator(`[data-task-id="${planId}"]`).waitFor();
    assert.equal(await page.locator('.smart-plan-modal').count(), 0, 'desktop: smart scan opens no dialog');
    assert.equal(await page.locator('dialog[open]').count(), 0, 'desktop: no blocking overlay is shown');
    assert.equal(state.planCalls, 1, 'desktop: one async plan request');
    const row = page.locator(`[data-task-id="${planId}"]`);
    assert.match(await row.innerText(), /排队/, 'desktop: queued row appears immediately');
    assert.match(await row.innerText(), /已检查\s*0\/—/, 'desktop: plan progress starts at zero');
    await shot(page, 'desktop-01-plan-row');

    state.row = running;
    state.items = [running];
    await page.getByRole('button', { name: '刷新任务' }).click();
    await page.waitForFunction(id => document.querySelector(`[data-task-id="${id}"]`)?.textContent?.includes('已检查 2/4'), planId);
    const runningText = await row.innerText();
    assert.match(runningText, /扫描中/, 'desktop: scanning phase is visible');
    assert.match(runningText, /已检查\s*2\/4/, 'desktop: checked/total progress updates');
    assert.match(runningText, /缺口\s*3/, 'desktop: gap count updates');
    assert.match(runningText, /已创建\s*0/, 'desktop: created count updates');
    assert.match(runningText, /跳过完整片\s*1/, 'desktop: complete skips update');
    await shot(page, 'desktop-02-plan-progress');

    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await page.waitForTimeout(250);
    assert.equal(state.planCalls, 2, 'desktop: repeated click reuses the active plan on the server');
    assert.equal(await page.locator(`[data-task-id="${planId}"]`).count(), 1, 'desktop: reuse renders one row');

    await row.getByRole('button', { name: '取消', exact: true }).click();
    state.row = cancelled;
    state.items = [cancelled];
    await page.getByRole('button', { name: '刷新任务' }).click();
    await page.waitForFunction(id => document.querySelector(`[data-task-id="${id}"]`)?.textContent?.includes('已取消'), planId);
    assert.match(await row.innerText(), /已取消/, 'desktop: cancellation is visible');
    await shot(page, 'desktop-03-plan-cancelled');

    const detailState = { planCalls: 0, reused: false, items: [], row: running, detail: running, children: { items: [], total: 0 } };
    const detailPage = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    detailPage.setDefaultTimeout(12000);
    detailPage.on('pageerror', error => errors.push(error.message));
    await mockApi(detailPage, detailState);
    await login(detailPage, live.url);
    await detailPage.goto(`${live.url}/next#/task/${planId}`);
    await detailPage.getByRole('heading', { name: '智能补漏：plan-fixture', exact: true }).waitFor();
    const detail = await detailPage.locator('.task-detail').innerText();
    assert.match(detail, /智能计划/, 'desktop: detail identifies the background plan');
    assert.match(detail, /已检查[\s\S]*2 \/ 4/, 'desktop: detail shows checked/total');
    assert.match(detail, /逐影片检查/, 'desktop: detail lists per-film gaps');
    assert.match(detail, /简介/, 'desktop: gap names are visible');
    await shot(detailPage, 'desktop-04-plan-detail-running');

    detailState.detail = done;
    detailState.children = children;
    await detailPage.waitForFunction(() => document.querySelectorAll('.task-children li').length === 2, null, { timeout: 15000 });
    const finished = await detailPage.locator('.task-detail').innerText();
    assert.match(finished, /已完成/, 'desktop: completion is visible');
    assert.match(finished, /修复子任务[\s\S]*2 个/, 'desktop: completed plan refreshes child list');
    assert.match(finished, /补简介/, 'desktop: copy child is listed');
    assert.match(finished, /补预览/, 'desktop: preview child is listed');
    await shot(detailPage, 'desktop-05-plan-detail-done');

    const mobileState = { planCalls: 0, reused: false, items: [], row: queued, children: { items: [], total: 0 } };
    const mobile = await browser.newPage({ viewport: { width: 390, height: 844 } });
    mobile.setDefaultTimeout(12000);
    mobile.on('pageerror', error => errors.push(error.message));
    await mockApi(mobile, mobileState);
    await login(mobile, live.url);
    await fillSource(mobile);
    await mobile.getByRole('button', { name: '智能刮削', exact: true }).click();
    await mobile.locator(`[data-task-id="${planId}"]`).waitFor();
    assert.equal(await mobile.locator('dialog[open]').count(), 0, 'mobile: no blocking overlay');
    assert.equal(await mobile.evaluate(() => document.documentElement.scrollWidth), 390, 'mobile: plan row never widens the page');
    mobileState.row = running;
    mobileState.items = [running];
    await mobile.getByRole('button', { name: '刷新任务' }).click();
    await mobile.waitForFunction(id => document.querySelector(`[data-task-id="${id}"]`)?.textContent?.includes('已检查 2/4'), planId);
    assert.match(await mobile.locator(`[data-task-id="${planId}"]`).innerText(), /扫描中/, 'mobile: progress is visible');
    await shot(mobile, 'mobile-01-plan-row');

    assert.deepEqual(errors, [], 'browser emitted no page errors');
    console.log('smart async plan desktop/mobile passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
