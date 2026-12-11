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
  items_total: 1,
  total: 1,
  submit_total: 0,
  skip_total: 1,
  gap_counts: {},
  counts: { complete: 1 },
  items: [gapPlan.items[2]],
};

const scanTask = {
  id: 'smart-gap-scan', task_type: 'scan', status: 'succeeded', name: '扫描：gap-fixture',
  input_directory: source, preset_id: 'default', preset_name: '默认配置',
  created_at: '2026-12-12T09:00:00+08:00', finished_at: '2026-12-12T09:01:00+08:00',
  scan: {
    message: '扫描完成，已创建 3 个处理任务', created_tasks: 3, discovered_files: 4, skipped_active: 0,
    decisions_total: 4, incremental_counts: { copy: 1, preview: 1, complete: 1, review: 1 },
    gap_counts: { 简介: 2, 预览: 2 },
    availability_counts: {
      nfo: { present: 4, missing: 0, unknown: 0 }, title: { present: 4, missing: 0, unknown: 0 },
      plot: { present: 2, missing: 2, unknown: 0 }, poster: { present: 4, missing: 0, unknown: 0 },
      fanart: { present: 4, missing: 0, unknown: 0 }, stills: { present: 4, missing: 0, unknown: 0 },
      preview: { present: 0, missing: 4, unknown: 0 },
    },
    decisions: [
      { path: `${source}/ABC-001.mp4`, name: 'ABC-001.mp4', state: 'copy', label: '补简介',
        reason: 'NFO 缺少简介，按预设补抓简介（DMM/FANZA）', gaps: ['简介', '预览'],
        actions: ['补抓简介（DMM/FANZA）', '本地生成预览（不联网）'] },
      { path: `${source}/ABC-002.mp4`, name: 'ABC-002.mp4', state: 'preview', label: '补预览',
        reason: '缺少 preview.jpg；使用本地 FFmpeg 生成预览（不联网）', gaps: ['预览'],
        actions: ['本地生成预览（不联网）'] },
      { path: `${source}/ABC-003.mp4`, name: 'ABC-003.mp4', state: 'complete', label: '已完成',
        reason: 'NFO 有效且对应影片，所需图片完整，跳过', gaps: [], actions: ['跳过'] },
      { path: `${source}/ABC-004.mp4`, name: 'ABC-004.mp4', state: 'review', label: '待检查',
        reason: '目录只读，无法写入简介', gaps: ['简介'], actions: ['不自动处理，请查看原因'], readonly: true },
    ],
  },
};

async function mockApi(page, state) {
  await page.route('**/api/tasks/plan', async route => {
    state.planCalls += 1;
    await route.fulfill({ json: state.planMode === 'complete' ? completePlan : gapPlan });
  });
  await page.route('**/api/tasks', async route => {
    if (route.request().method() !== 'POST') return route.continue();
    state.posts.push(route.request().postDataJSON());
    await route.fulfill({
      status: 202,
      json: { tasks: [{ id: 'smart-gap-scan', status: 'queued', task_type: 'scan', name: '扫描：gap-fixture' }], count: 1, scan: true },
    });
  });
  await page.route('**/api/tasks/smart-gap-scan', async route => {
    if (route.request().method() !== 'GET') return route.continue();
    await route.fulfill({ json: scanTask });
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
    assert.equal(state.posts[0].skip_scraped, true, 'desktop: smart submission keeps skip_scraped');
    assert.equal(state.posts[0].input_directory, source, 'desktop: submission uses the checked path');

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
    await detailPage.goto(`${live.url}/next#/task/smart-gap-scan`);
    await detailPage.getByRole('heading', { name: '扫描：gap-fixture', exact: true }).waitFor();
    const detail = await detailPage.locator('.task-detail').innerText();
    assert.match(detail, /缺口分类：简介 2 · 预览 2/, 'desktop: scan detail classifies gaps');
    assert.match(detail, /缺口：简介 · 预览/, 'desktop: decision lists its gaps');
    assert.match(detail, /预计：补抓简介（DMM\/FANZA） · 本地生成预览（不联网）/, 'desktop: decision lists planned repairs');
    assert.ok((await detailPage.locator('.task-detail').getByText('只读', { exact: true }).count()) >= 1, 'desktop: scan detail keeps read-only explicit');
    await shot(detailPage, 'desktop-03-scan-detail');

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
