/* /next 智能刮削缺口计划：本地检查、只提交缺口、桌面与窄屏回归。 */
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
    for (let attempt = 0; attempt < 200; attempt++) {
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

const source = '/media/gap-fixture';

const gapPlan = {
  plan_id: 'gap-plan-1',
  input_directory: source,
  algorithm: 'smart-gap-plan-v1',
  items_total: 4,
  total: 4,
  submit_total: 2,
  skip_total: 2,
  gap_counts: { 简介: 2, 预览: 2 },
  counts: { copy: 1, preview: 1, complete: 1, review: 1 },
  items: [
    {
      path: `${source}/ABC-001.mp4`, name: 'ABC-001.mp4', state: 'copy', label: '补简介',
      reason: 'NFO 有效且对应影片，所需图片完整；NFO 缺少简介，按预设补抓简介（DMM/FANZA）',
      gaps: ['简介', '预览'], actions: ['补抓简介（DMM/FANZA）', '本地生成预览（不联网）'],
      preview_missing: true, submit: true,
    },
    {
      path: `${source}/ABC-002.mp4`, name: 'ABC-002.mp4', state: 'preview', label: '补预览',
      reason: 'NFO 有效且图片完整，缺少 preview.jpg；使用本地 FFmpeg 生成预览（不联网）',
      gaps: ['预览'], actions: ['本地生成预览（不联网）'], preview_missing: true, submit: true,
    },
    {
      path: `${source}/ABC-003.mp4`, name: 'ABC-003.mp4', state: 'complete', label: '已完成',
      reason: 'NFO 有效且对应影片，所需图片完整，跳过', gaps: [], actions: ['跳过'], submit: false,
    },
    {
      path: `${source}/ABC-004.mp4`, name: 'ABC-004.mp4', state: 'review', label: '待检查',
      reason: '智能跳过：NFO 缺少简介；目录只读，无法写入', gaps: ['简介'],
      actions: ['不自动处理，请查看原因'], readonly: true, manual_plot: true, submit: false,
    },
  ],
};

const completePlan = {
  ...gapPlan,
  plan_id: 'gap-plan-complete',
  items_total: 1,
  total: 1,
  submit_total: 0,
  skip_total: 1,
  gap_counts: {},
  counts: { complete: 1 },
  items: [gapPlan.items[2]],
};

const batchTask = {
  id: 'smart-gap-batch', task_type: 'gap', status: 'succeeded', name: '智能补漏：gap-fixture',
  input_directory: source, preset_id: 'default', preset_name: '默认配置',
  created_at: '2026-12-12T09:00:00+08:00', finished_at: '2026-12-12T09:00:05+08:00',
  gap_batch: {
    total_films: 4, gap_total: 3, gap_counts: { 简介: 1, 预览: 2 }, created_tasks: 3,
    skipped_complete: 1, skipped_attention: 0, skipped_active: 0, failed: 0, failures: [],
    message: '本地缺口计划完成：检查 4 部，发现 3 项缺口；直接创建 3 个修复子任务，跳过完整片 1 部。',
    child_ids: ['gap-copy-1', 'gap-preview-2', 'gap-artwork-3'],
  },
};

const batchChildren = {
  items: [
    { id: 'gap-copy-1', task_type: 'copy', status: 'queued', name: '补简介：ABC-001.mp4', preset_id: 'default' },
    { id: 'gap-preview-2', task_type: 'preview', status: 'running', name: '补预览：ABC-002.mp4', preset_id: 'default' },
    { id: 'gap-artwork-3', task_type: 'artwork_repair', status: 'failed', name: '补图：ABC-003.mp4', preset_id: 'default' },
  ],
  total: 3,
};

async function mockApi(page, state) {
  await page.route('**/api/tasks/plan', async route => {
    state.planCalls += 1;
    await route.fulfill({ json: state.planMode === 'complete' ? completePlan : gapPlan });
  });
  await page.route('**/api/tasks/smart', async route => {
    state.posts.push(route.request().postDataJSON());
    await route.fulfill({ status: 202, json: {
      tasks: [batchTask], count: 3, reused: false, plan_id: 'gap-plan-1',
      batch_id: 'smart-gap-batch', skipped_active: 0, child_ids: batchTask.gap_batch.child_ids,
    } });
  });
  await page.route('**/api/tasks', async route => {
    if (route.request().method() !== 'POST') return route.continue();
    await route.fulfill({ status: 202, json: { tasks: [], count: 0, scan: true } });
  });
  await page.route('**/api/tasks/smart-gap-batch/children', async route => {
    if (route.request().method() !== 'GET') return route.continue();
    await route.fulfill({ json: batchChildren });
  });
  await page.route('**/api/tasks/smart-gap-batch', async route => {
    if (route.request().method() !== 'GET') return route.continue();
    await route.fulfill({ json: batchTask });
  });
}

async function fillSource(page) {
  await page.getByLabel('源路径').fill(source);
}

(async () => {
  const live = await start();
  const browser = await chromium.launch();
  try {
    const state = { planMode: 'gap', planCalls: 0, posts: [] };
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(12000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await mockApi(page, state);
    await login(page, live.url);
    await fillSource(page);

    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await page.getByRole('heading', { name: '智能刮削缺口计划', exact: true }).waitFor();
    assert.equal(state.planCalls, 1, 'desktop: one local plan request');
    assert.equal(state.posts.length, 0, 'desktop: no task submitted before confirmation');
    await page.waitForFunction(() => document.querySelectorAll('.smart-plan-list > li').length === 4);
    assert.equal(await page.locator('.smart-plan-list > li').count(), 4, 'desktop: every film is listed');
    const modal = await page.locator('.smart-plan-modal').innerText();
    assert.match(modal, /需修复\s*2 部/, 'desktop: repair count');
    assert.match(modal, /跳过\s*2 部/, 'desktop: skip count');
    assert.match(modal, /缺口：简介 2 · 预览 2/, 'desktop: gap classification');
    assert.match(modal, /人工简介保护/, 'desktop: manual protection is explicit');
    assert.match(modal, /只读/, 'desktop: read-only folder is explicit');
    assert.match(modal, /本地生成预览（不联网）/, 'desktop: preview action is local only');
    await shot(page, 'desktop-01-gap-plan');

    await page.getByRole('button', { name: /只提交需修复项（2）/ }).click();
    await page.waitForFunction(() => !document.querySelector('.smart-plan-modal'));
    assert.equal(state.posts.length, 1, 'desktop: exactly one smart submission after confirmation');
    assert.equal(state.posts[0].plan_id, 'gap-plan-1', 'desktop: submission reuses the checked plan id');
    assert.equal('skip_scraped' in state.posts[0], false, 'desktop: confirmation never creates another scan');

    state.planMode = 'complete';
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await page.getByRole('button', { name: '全部完整，无需处理', exact: true }).waitFor();
    const completeText = await page.locator('.smart-plan-modal').innerText();
    assert.match(completeText, /需修复\s*0 部/, 'desktop: complete plan reports zero repairs');
    assert.equal(state.posts.length, 1, 'desktop: complete plan cannot submit a task');
    await shot(page, 'desktop-02-complete-plan');
    await page.getByRole('button', { name: '全部完整，无需处理', exact: true }).click();

    const detailPage = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    detailPage.setDefaultTimeout(12000);
    detailPage.on('pageerror', error => errors.push(error.message));
    await mockApi(detailPage, { planMode: 'gap', planCalls: 0, posts: [] });
    await login(detailPage, live.url);
    await detailPage.goto(`${live.url}/next#/task/smart-gap-batch`);
    await detailPage.getByRole('heading', { name: '智能补漏：gap-fixture', exact: true }).waitFor();
    const detail = await detailPage.locator('.task-detail').innerText();
    assert.match(detail, /直接创建子任务[\s\S]*3/, 'desktop: batch detail counts direct children');
    assert.match(detail, /跳过完整片[\s\S]*1/, 'desktop: batch detail counts complete skips');
    assert.match(detail, /总缺口[\s\S]*3/, 'desktop: batch detail counts gaps');
    assert.match(detail, /修复子任务[\s\S]*3 个/, 'desktop: batch detail lists repair children only');
    assert.match(detail, /补简介/, 'desktop: copy child type is visible');
    assert.match(detail, /补预览/, 'desktop: preview child type is visible');
    assert.match(detail, /重试失败子任务（1）/, 'desktop: failed child can be retried');
    assert.equal(await detailPage.locator('.task-detail').getByText('扫描', { exact: true }).count(), 0, 'desktop: no per-film scan list');
    await shot(detailPage, 'desktop-03-batch-detail');

    const mobileState = { planMode: 'gap', planCalls: 0, posts: [] };
    const mobile = await browser.newPage({ viewport: { width: 390, height: 844 } });
    mobile.setDefaultTimeout(12000);
    mobile.on('pageerror', error => errors.push(error.message));
    await mockApi(mobile, mobileState);
    await login(mobile, live.url);
    await fillSource(mobile);
    await mobile.getByRole('button', { name: '智能刮削', exact: true }).click();
    await mobile.getByRole('heading', { name: '智能刮削缺口计划', exact: true }).waitFor();
    assert.equal(await mobile.evaluate(() => document.documentElement.scrollWidth), 390, 'mobile: plan dialog never widens the page');
    await mobile.waitForFunction(() => document.querySelectorAll('.smart-plan-list > li').length === 4);
    assert.equal(await mobile.locator('.smart-plan-list > li').count(), 4, 'mobile: every film is listed');
    await shot(mobile, 'mobile-01-gap-plan');
    await mobile.getByRole('button', { name: /只提交需修复项（2）/ }).click();
    await mobile.waitForFunction(() => !document.querySelector('.smart-plan-modal'));
    assert.equal(mobileState.posts.length, 1, 'mobile: exactly one smart submission');

    assert.deepEqual(errors, [], 'browser emitted no page errors');
    console.log('smart gap plan desktop/mobile passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
