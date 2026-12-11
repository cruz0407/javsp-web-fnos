const assert = require('node:assert/strict');
const { createHash } = require('node:crypto');
const { spawn } = require('node:child_process');
const { copyFile, mkdir, readFile, utimes, writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const shots = process.env.NEXT_WORKBENCH_SCAN_SCREENSHOTS && path.resolve(root, process.env.NEXT_WORKBENCH_SCAN_SCREENSHOTS);

async function shot(page, name) {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, `${name}.png`), animations: 'disabled' });
}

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
    for (let attempt = 0; attempt < 150; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(url + '/health').catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) { child.kill(); throw error; }
}

async function login(page) {
  await page.getByLabel('用户名').fill('preview-admin');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
}

async function decoded(page, image) {
  await image.waitFor();
  const handle = await image.elementHandle();
  await page.waitForFunction(element => element.complete && element.naturalWidth > 0, handle);
}

const sha256 = buffer => createHash('sha256').update(buffer).digest('hex');

const smartGapPlan = {
  plan_id: 'gap-plan-mock',
  input_directory: '/media/empty', algorithm: 'smart-gap-plan-v1', items_total: 1, total: 1,
  submit_total: 1, skip_total: 0, gap_counts: { NFO: 1 }, counts: { new: 1 },
  items: [{
    path: '/media/empty/DEMO-NEW.mp4', name: 'DEMO-NEW.mp4', state: 'new', label: '新影片',
    reason: '没有对应 NFO，准备获取影片资料', gaps: ['NFO'], actions: ['正常刮削'], submit: true,
  }],
};

async function mockSmartPlan(page, accepted) {
  const state = { planCalls: 0, smartResponse: null };
  await page.route('**/api/tasks/plan', route => {
    state.planCalls += 1;
    return route.fulfill({ json: smartGapPlan });
  });
  await page.route('**/api/tasks/smart', route => {
    const response = state.smartResponse || { tasks: [accepted], count: 0, reused: true };
    return route.fulfill({ status: 202, json: response });
  });
  return state;
}

async function confirmSmartPlan(page) {
  await page.getByRole('button', { name: /只提交需修复项（1）/ }).click();
}

async function setMinimumSize(page, url) {
  const presets = await (await page.request.get(`${url}/api/presets`)).json();
  const preset = presets.find(item => item.id === 'default');
  const form = JSON.parse(JSON.stringify(preset.form_values));
  form.scanner = { ...form.scanner, minimum_size: '10B' };
  const response = await page.request.put(`${url}/api/presets/default`, { data: {
    name: preset.name, mode: preset.mode, content: preset.content || '',
    form, task_concurrency: preset.task_concurrency || 1,
  } });
  assert.equal(response.status(), 200, await response.text());
}


async function makeGapFolder(fixture, name) {
  const folder = path.join(fixture, 'media', name);
  await mkdir(folder, { recursive: true });
  const video = path.join(folder, `${name}.mp4`);
  await writeFile(video, 'local gap fixture');
  await writeFile(path.join(folder, `${name}.nfo`),
    `<movie><title>${name}</title><uniqueid type="num" default="true">${name}</uniqueid><plot>已有简介</plot></movie>`);
  for (const kind of ['poster', 'fanart']) {
    await copyFile(path.join(fixture, 'media', 'DEMO-001', `${kind}.jpg`), path.join(folder, `${kind}.jpg`));
  }
  const stamp = new Date(Date.now() - 3_600_000);
  await utimes(video, stamp, stamp);
  return folder;
}

async function artworkHashes(fixture, folder) {
  const names = ['poster.jpg', 'fanart.jpg', 'extrafanart/0.jpg'];
  const values = await Promise.all(names.map(name => readFile(path.join(fixture, 'media', folder, name))));
  return Object.fromEntries(names.map((name, index) => [name, sha256(values[index])]));
}

(async () => {
  const live = await start(Number(process.env.NEXT_WORKBENCH_LAYOUT_PORT || 18996));
  const browser = await chromium.launch();
  const createdIds = [];
  let createdId;
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(12000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.goto(`${live.url}/next#/scrape`);
    await login(page);

    assert.equal(await page.getByRole('heading', { name: '新建刮削', exact: true }).count(), 1);
    assert.equal(await page.getByRole('heading', { name: '定时同步', exact: true }).count(), 1);
    assert.equal(await page.getByRole('heading', { name: '任务与进度', exact: true }).count(), 1);
    assert.equal(await page.locator('#workbench-schedule .automation-manager').count(), 1);
    assert.equal(await page.locator('.scrape-tasks > li').count(), 12);
    assert.match(await page.locator('.scrape-metrics').innerText(), /执行中[\s\S]*已完成/);
    const layout = await page.evaluate(() => {
      const box = selector => document.querySelector(selector).getBoundingClientRect();
      const left = box('.scrape-workspace-left');
      const right = box('.scrape-workspace-right');
      return { left, right };
    });
    assert.ok(layout.right.left > layout.left.right - 1, 'desktop uses two columns');
    assert.ok(Math.abs(layout.left.top - layout.right.top) < 2, 'columns start together');

    // Task cards are the only entry; the detail page owns logs and results.
    const scanRow = page.locator('.scrape-tasks > li').first();
    assert.equal(await page.getByRole('button', { name: '日志', exact: true }).count(), 0, 'task cards have no log button');
    assert.equal(await page.getByRole('button', { name: '详细结果', exact: true }).count(), 0, 'task cards have no result button');
    await scanRow.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\//);
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    await page.locator('.task-log').waitFor();
    assert.match(await page.locator('.task-detail').innerText(), /任务日志/);
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);
    await page.locator('.scrape-tasks > li').first().waitFor();

    // Scan detail page: no poster column, wide facts, all per-file decisions.
    const fixtureScan = page.locator('.scrape-tasks > li[data-task-id="preview-scan"]');
    await fixtureScan.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\/preview-scan$/);
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    const scanDetail = page.locator('.task-detail');
    assert.equal(await scanDetail.locator('.task-cover').count(), 0, 'scan detail has no poster column');
    assert.match(await scanDetail.locator('.facts').innerText(), /源路径[\s\S]*发现视频[\s\S]*创建子任务/);
    assert.match(await scanDetail.innerText(), /扫描判断[\s\S]*DEMO-DETAIL-bulk-080\.mp4/);
    await shot(page, 'desktop-05-scan-detail');
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);

    // Film detail page: cover decode, stills lightbox, sources and log.
    await page.getByLabel('搜索任务').fill('海岸放映室');
    await page.getByLabel('搜索任务').press('Enter');
    const card = page.locator('.scrape-tasks > li').first();
    await card.waitFor();
    await card.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\/preview-classic$/);
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    const detail = page.locator('.task-detail');
    await decoded(page, detail.locator('.task-cover img'));
    const detailHashes = await artworkHashes(live.fixture, 'DEMO-DETAIL');
    assert.equal(new Set(Object.values(detailHashes)).size, 3, 'poster, fanart and first still are distinct fixtures');
    assert.equal(await detail.locator('.task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    const detailCover = await page.request.get(`${live.url}/api/tasks/preview-classic/cover/0`);
    const detailCoverBody = await detailCover.body();
    assert.equal(sha256(detailCoverBody), detailHashes['poster.jpg'], 'finished task cover is poster.jpg');
    assert.notEqual(sha256(detailCoverBody), detailHashes['fanart.jpg']);
    assert.notEqual(sha256(detailCoverBody), detailHashes['extrafanart/0.jpg']);
    assert.equal(await detail.locator('.task-stills .still').count(), 6, 'task detail previews six stills');
    const filmStillsMore = detail.getByRole('button', { name: '展开其余 3 张', exact: true });
    await filmStillsMore.waitFor();
    await page.waitForFunction(() => [...document.querySelectorAll('.task-detail .task-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    await shot(page, 'desktop-08-film-detail');
    await filmStillsMore.click();
    await page.waitForFunction(() => document.querySelectorAll('.task-detail .task-stills .still').length === 9);
    await page.waitForFunction(() => [...document.querySelectorAll('.task-detail .task-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    await shot(page, 'desktop-14-film-stills-expanded');
    await detail.getByRole('button', { name: '收起剧照', exact: true }).click();
    await detail.getByRole('button', { name: '编辑资料', exact: true }).click();
    const editor = page.getByRole('heading', { name: '编辑影片资料', exact: true }).locator('xpath=ancestor::dialog').last();
    await editor.waitFor();
    await editor.getByRole('button', { name: '取消', exact: true }).click();
    await detail.locator('.still').first().click();
    const lightbox = page.locator('.still-modal[open]');
    await lightbox.waitFor();
    await decoded(page, lightbox.locator('.still-lightbox-stage img'));
    await lightbox.getByRole('button', { name: '下一张', exact: true }).click();
    await page.waitForTimeout(200);
    await decoded(page, lightbox.locator('.still-lightbox-stage img'));
    await lightbox.getByRole('button', { name: '关闭', exact: true }).click();
    assert.match(await detail.innerText(), /刮削来源[\s\S]*任务日志/);
    await shot(page, 'desktop-11-film-detail-full');
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);
    await card.waitFor();

    // A poster request that fails shows the placeholder, then recovers on reopen.
    await page.route('**/api/tasks/preview-classic/cover/0*', route => route.fulfill({ status: 500, body: '' }), { times: 1 });
    await card.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\/preview-classic$/);
    await page.locator('.task-detail .task-cover.is-missing').waitFor();
    assert.equal(await page.locator('.task-detail .task-cover img').count(), 0, 'failed poster shows the placeholder');
    await shot(page, 'desktop-15-film-cover-error');
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);
    await page.unroute('**/api/tasks/preview-classic/cover/0*');
    await card.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\/preview-classic$/);
    await decoded(page, page.locator('.task-detail .task-cover img'));
    assert.equal(await page.locator('.task-detail .task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);

    // Running task before the poster exists: placeholder, never the downloaded fanart source.
    await page.getByLabel('搜索任务').fill('处理中封面');
    await page.getByLabel('搜索任务').press('Enter');
    const runningCard = page.locator('.scrape-tasks > li[data-task-id="preview-running-cover"]');
    await runningCard.waitFor();
    await runningCard.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\/preview-running-cover$/);
    await page.locator('.task-detail .task-cover.is-missing').waitFor();
    assert.match(await page.locator('.task-detail .task-cover').innerText(), /等待封面/);
    assert.equal(await page.locator('.task-detail .task-cover img').count(), 0, 'running task does not show fanart.jpg as its poster');
    assert.equal((await page.request.get(`${live.url}/api/tasks/preview-running-cover/cover/0?scope=task`)).status(), 404);
    await shot(page, 'desktop-16-running-cover-placeholder');
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);

    // Running task after the poster is published: the vertical slot serves that poster.
    await page.getByLabel('搜索任务').fill('处理中海报');
    await page.getByLabel('搜索任务').press('Enter');
    const runningPosterCard = page.locator('.scrape-tasks > li[data-task-id="preview-running-poster"]');
    await runningPosterCard.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\/preview-running-poster$/);
    await decoded(page, page.locator('.task-detail .task-cover img'));
    assert.equal(await page.locator('.task-detail .task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    const runningHashes = await artworkHashes(live.fixture, 'DEMO-RUNNING-POSTER');
    assert.equal(new Set(Object.values(runningHashes)).size, 3);
    const runningCover = await page.request.get(`${live.url}/api/tasks/preview-running-poster/cover/0`);
    assert.equal(sha256(await runningCover.body()), runningHashes['poster.jpg'], 'running task cover is its generated poster');
    await shot(page, 'desktop-17-running-poster');
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);
    await page.getByLabel('搜索任务').fill('海岸放映室');
    await page.getByLabel('搜索任务').press('Enter');
    await card.waitFor();

    await page.getByRole('switch', { name: '隐私模式' }).check();
    await card.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\/preview-classic$/);
    await decoded(page, page.locator('.task-detail .task-cover img'));
    assert.match(await page.locator('.task-detail .task-cover img').evaluate(element => getComputedStyle(element).filter), /blur\(18px\)/);
    await shot(page, 'desktop-12-film-privacy');
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);

    await page.goto(`${live.url}/next#/task/preview-001`);
    await page.locator('.task-detail').waitFor();
    await decoded(page, page.locator('.task-detail .task-cover img'));
    assert.match(await page.locator('.task-detail .task-cover img').evaluate(element => getComputedStyle(element).filter), /blur\(18px\)/);
    await shot(page, 'desktop-13-task-page-privacy');
    await page.getByRole('switch', { name: '隐私模式' }).uncheck();
    assert.equal(await page.locator('.task-detail .task-cover img').evaluate(element => getComputedStyle(element).filter), 'none', 'privacy off restores the task cover');
    await page.goto(`${live.url}/next#/scrape`);
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();

    // Stop and retry still work through the queue actions.
    await page.route('**/api/tasks/preview-scan-running/cancel', route => route.fulfill({ status: 200, contentType: 'application/json', body: '{"ok":true}' }));
    await page.route('**/api/tasks/retry-batch', route => route.fulfill({ status: 202, contentType: 'application/json', body: '{"tasks":[{"id":"preview-retry","status":"queued"}],"count":1,"skipped":[]}' }));
    await page.getByLabel('搜索任务').fill('');
    await page.getByLabel('搜索任务').press('Enter');
    const liveScan = page.locator('.scrape-tasks > li').filter({ hasText: '扫描：' }).first();
    await liveScan.getByRole('button', { name: '取消', exact: true }).click();
    await page.getByText('已请求取消任务。').waitFor();
    await page.getByLabel('搜索任务').fill('DEMO-099');
    await page.getByLabel('搜索任务').press('Enter');
    const failed = page.locator('.scrape-tasks > li').filter({ hasText: 'DEMO-099' });
    await failed.getByRole('button', { name: '重试', exact: true }).click();
    await page.getByText(/已提交重试/).waitFor();
    await page.getByLabel('搜索任务').fill('');
    await page.getByLabel('搜索任务').press('Enter');
    await page.unroute('**/api/tasks/preview-scan-running/cancel');
    await page.unroute('**/api/tasks/retry-batch');

    await setMinimumSize(page, live.url);
    const desktopSource = await makeGapFolder(live.fixture, 'WORK-900');
    // Direct confirmation creates one batch and its repair children, never a scan.
    await shot(page, 'desktop-01-before-submit');
    await page.getByLabel('源路径').fill(desktopSource);
    assert.match(await page.locator('.destination').innerText(), /目标路径[\s\S]*#整理完成/);
    assert.equal(await page.getByLabel('指定文件清单').count(), 0, 'file manifest UI is removed');
    assert.equal(await page.getByRole('checkbox', { name: /智能增量/ }).count(), 0, 'old incremental checkbox is removed');
    assert.equal(await page.getByRole('button', { name: '提交扫描', exact: true }).count(), 0);
    const submitted = page.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks/smart' && response.request().method() === 'POST');
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await confirmSmartPlan(page);
    const response = await submitted;
    assert.equal(response.status(), 202);
    assert.ok(response.request().postDataJSON().plan_id, 'confirmation reuses the checked plan id');
    assert.equal('skip_scraped' in response.request().postDataJSON(), false);
    const accepted = (await response.json()).tasks[0];
    assert.equal(accepted.task_type, 'gap');
    assert.ok(accepted.gap_batch.created_tasks >= 1);
    createdId = accepted.id;
    createdIds.push(createdId);
    const createdRow = page.locator(`.scrape-tasks > li[data-task-id="${createdId}"]`);
    await createdRow.waitFor();
    assert.equal(await createdRow.count(), 1, 'submitted scan appears once in the task list');
    assert.equal(await createdRow.getAttribute('data-focus'), 'true', 'submitted scan is highlighted');
    assert.match(await createdRow.innerText(), /本次扫描/);
    assert.match(await createdRow.innerText(), /智能补漏/);
    assert.equal(await page.locator('.scan-feedback').count(), 0, 'no standalone current-scan card');
    assert.equal(await page.locator('#workbench-task-detail').count(), 0, 'no automatic log panel');
    assert.equal(new URL(page.url()).hash, '#/scrape');
    await shot(page, 'desktop-02-after-submit');

    // A filter that hides the submitted scan pins the same row; clearing it dedupes.
    await page.getByLabel('搜索任务').fill('no-such-scan-task');
    await page.getByLabel('搜索任务').press('Enter');
    const pinnedRow = page.locator(`.scrape-tasks > li[data-task-id="${createdId}"][data-pinned="true"]`);
    await pinnedRow.waitFor();
    assert.equal(await pinnedRow.count(), 1);
    assert.equal(await pinnedRow.getAttribute('data-focus'), 'true');
    await shot(page, 'desktop-03-pinned-by-filter');
    await page.getByLabel('搜索任务').fill('');
    await page.getByLabel('搜索任务').press('Enter');
    await page.waitForFunction(id => document.querySelectorAll(`.scrape-tasks > li[data-task-id="${id}"]`).length === 1
      && !document.querySelector(`.scrape-tasks > li[data-task-id="${id}"]`)?.hasAttribute('data-pinned'), createdId);

    // Pagination also pins the off-page scan and dedupes after returning.
    await page.getByRole('button', { name: '下一页', exact: true }).click();
    await pinnedRow.waitFor();
    assert.equal(await page.locator(`.scrape-tasks > li[data-task-id="${createdId}"]`).count(), 1);
    await page.getByRole('button', { name: '上一页', exact: true }).click();
    await page.waitForFunction(id => document.querySelectorAll(`.scrape-tasks > li[data-task-id="${id}"]`).length === 1
      && !document.querySelector(`.scrape-tasks > li[data-task-id="${id}"]`)?.hasAttribute('data-pinned'), createdId);
    await shot(page, 'desktop-04-deduped');

    // The existing row opens its detail page, which owns logs and results.
    await createdRow.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\//);
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    await page.locator('.gap-batch-detail').waitFor();
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);
    await createdRow.waitFor();

    const planState = await mockSmartPlan(page, accepted);
    planState.smartResponse = { tasks: [accepted], count: 0, reused: true };
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await confirmSmartPlan(page);
    await page.getByText(/同范围已有扫描/).waitFor();
    assert.match(await createdRow.innerText(), /本次扫描/);
    planState.smartResponse = null;

    planState.smartResponse = { tasks: [accepted], count: 0, stopping: true };
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await confirmSmartPlan(page);
    await page.getByText('原扫描正在退出，本次没有创建新任务。请稍后重新提交。').waitFor();
    assert.equal(await page.locator('.scrape-tasks > li[data-focus="true"]').count(), 0);
    assert.equal(await page.locator('.scan-feedback').count(), 0);
    planState.smartResponse = null;

    // Full scrape on the same source asks once, then submits skip_scraped=false exactly once.
    let settled = false;
    for (let attempt = 0; attempt < 80 && !settled; attempt++) {
      const current = await (await page.request.get(new URL(`/api/tasks/${createdId}`, live.url).href)).json();
      settled = ['succeeded', 'failed', 'cancelled'].includes(current.status);
      if (!settled) await page.waitForTimeout(100);
    }
    assert.ok(settled, 'smart scan finishes before the full scrape starts');
    const fullSubmitted = page.waitForResponse(item => new URL(item.url()).pathname === '/api/tasks' && item.request().method() === 'POST');
    await page.getByRole('button', { name: '全量刮削', exact: true }).click();
    const fullDialog = page.locator('dialog[open]').filter({ has: page.getByRole('heading', { name: '确认全量刮削', exact: true }) });
    await fullDialog.waitFor();
    assert.match(await fullDialog.innerText(), /覆盖策略[\s\S]*(保留已有文件|允许覆盖|体积更大|修改时间)/);
    let fullPosts = 0;
    const countFullPosts = request => {
      if (new URL(request.url()).pathname === '/api/tasks' && request.method() === 'POST') fullPosts += 1;
    };
    page.on('request', countFullPosts);
    await page.waitForTimeout(150);
    assert.equal(fullPosts, 0, 'full scrape waits for confirmation');
    await shot(page, 'desktop-17-full-confirm');
    await fullDialog.getByRole('button', { name: '确认全量刮削', exact: true }).click();
    const fullResponse = await fullSubmitted;
    page.off('request', countFullPosts);
    assert.equal(fullPosts, 1, 'full scrape posts exactly once');
    assert.equal(fullResponse.status(), 202);
    assert.equal(fullResponse.request().postDataJSON().skip_scraped, false);
    const fullTask = (await fullResponse.json()).tasks[0];
    createdIds.push(fullTask.id);
    await page.locator(`.scrape-tasks > li[data-task-id="${fullTask.id}"]`).waitFor();
    assert.equal(await page.locator(`.scrape-tasks > li[data-task-id="${fullTask.id}"]`).getAttribute('data-focus'), 'true');
    assert.equal(new URL(page.url()).hash, '#/scrape');
    await shot(page, 'desktop-18-full-submitted');

    // The submitted source path survives a browser refresh.
    await page.reload();
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
    await page.getByLabel('源路径').waitFor();
    assert.equal(await page.getByLabel('源路径').inputValue(), desktopSource);

    // Empty path and missing presets disable both scrape modes.
    await page.getByLabel('源路径').fill('');
    assert.equal(await page.getByRole('button', { name: '智能刮削', exact: true }).isDisabled(), true);
    assert.equal(await page.getByRole('button', { name: '全量刮削', exact: true }).isDisabled(), true);
    await page.getByLabel('源路径').fill(`${live.fixture}/empty`);
    assert.equal(await page.getByRole('button', { name: '智能刮削', exact: true }).isEnabled(), true);
    await page.route('**/api/presets', route => route.fulfill({ json: [] }));
    await page.reload();
    await page.getByText('没有可用预设，请先在工作台的“刮削预设”中创建。').waitFor();
    assert.equal(await page.getByRole('button', { name: '智能刮削', exact: true }).isDisabled(), true);
    assert.equal(await page.getByRole('button', { name: '全量刮削', exact: true }).isDisabled(), true);
    await page.unroute('**/api/presets');

    // Same-directory presets hide the whole target block; other directories show one line.
    await page.reload();
    await page.locator('.destination').waitFor();
    await page.route('**/api/presets', async route => {
      const response = await route.fetch();
      const data = await response.json();
      data[0].form_values.summarizer.move_files = false;
      await route.fulfill({ response, json: data });
    });
    await page.reload();
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
    await page.getByLabel('源路径').waitFor();
    await page.waitForFunction(() => !document.querySelector('.destination'));
    await page.unroute('**/api/presets');
    await page.reload();
    await page.locator('.destination').waitFor();

    // An old task still carries its source path into the form after the file list UI was removed.
    await page.goto(`${live.url}/next#/organize/preview-001`);
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
    await page.getByLabel('源路径').waitFor();
    assert.equal(await page.getByLabel('源路径').inputValue(), path.join(live.fixture, 'media', 'DEMO-001', 'DEMO-001.mp4'));

    // A rapid double click on the smart button still sends one request.
    await page.goto(`${live.url}/next#/scrape`);
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
    await page.getByLabel('源路径').fill(desktopSource);
    let duplicatePosts = 0;
    let releaseDuplicate;
    const duplicateGate = new Promise(resolve => { releaseDuplicate = resolve; });
    await page.route('**/api/tasks/smart', async route => {
      duplicatePosts += 1;
      await duplicateGate;
      return route.fulfill({ status: 202, json: { tasks: [accepted], count: 0, reused: true } });
    });
    const plansBeforeDuplicate = planState.planCalls;
    await page.evaluate(() => {
      const button = [...document.querySelectorAll('button')].find(item => item.textContent?.trim() === '智能刮削');
      button.click();
      button.click();
    });
    await page.getByRole('button', { name: /只提交需修复项（1）/ }).waitFor();
    assert.equal(planState.planCalls, plansBeforeDuplicate + 1, 'duplicate click opens one local plan');
    await page.getByRole('button', { name: /只提交需修复项（1）/ }).click();
    await page.getByRole('button', { name: /正在创建修复任务/ }).waitFor();
    assert.equal(duplicatePosts, 1, 'duplicate click is blocked while submitting');
    releaseDuplicate();
    await page.getByText(/同范围已有扫描/).waitFor();
    await page.unroute('**/api/tasks/smart');

    await page.getByRole('navigation', { name: '刮削模块' }).getByRole('link', { name: '刮削预设', exact: true }).click();
    await page.getByRole('heading', { name: '刮削预设', exact: true }).waitFor();
    await page.getByRole('navigation', { name: '刮削模块' }).getByRole('link', { name: '工作台', exact: true }).click();
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 1440);
    await page.goto(`${live.url}/next#/film/preview-classic`);
    await page.locator('.film-detail').waitFor();
    await page.waitForFunction(() => document.querySelectorAll('.film-detail-stills .still').length === 9);
    await page.waitForFunction(() => [...document.querySelectorAll('.film-detail-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    assert.equal(await page.getByRole('button', { name: /展开其余/ }).count(), 0, 'film detail renders all stills');
    await shot(page, 'desktop-15-film-detail-stills');
    assert.deepEqual(errors, []);
    console.log('desktop: next workspace, log, detail/stills, stop/retry, direct submit, tabs passed');
    await page.close();

    const mobile = await browser.newPage({ viewport: { width: 390, height: 844 } });
    mobile.setDefaultTimeout(12000);
    await mobile.goto(`${live.url}/next#/scrape`);
    await login(mobile);
    const order = await mobile.evaluate(() => {
      const box = selector => document.querySelector(selector).getBoundingClientRect();
      return { next: box('#workbench-new'), schedule: box('#workbench-schedule'), tasks: box('#workbench-tasks') };
    });
    assert.ok(order.next.bottom <= order.schedule.top + 1, 'mobile stacks new before schedule');
    assert.ok(order.schedule.bottom <= order.tasks.top + 1, 'mobile stacks schedule before tasks');
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile workspace overflow');
    await shot(mobile, 'mobile-01-before-submit');
    const mobileScanRow = mobile.locator('.scrape-tasks > li[data-task-id="preview-scan"]');
    await mobileScanRow.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await mobile.waitForURL(/#\/task\/preview-scan$/);
    await mobile.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    assert.equal(await mobile.locator('.task-detail .task-cover').count(), 0, 'mobile scan detail has no poster column');
    assert.match(await mobile.locator('.task-detail').innerText(), /扫描判断[\s\S]*DEMO-DETAIL-bulk-080\.mp4/);
    await mobile.locator('.task-log').waitFor();
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile scan detail overflow');
    await shot(mobile, 'mobile-04-scan-detail');
    await mobile.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await mobile.waitForURL(/#\/scrape$/);

    await mobile.getByLabel('搜索任务').fill('海岸放映室');
    await mobile.getByLabel('搜索任务').press('Enter');
    await mobile.locator('.scrape-tasks > li').first().locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await mobile.waitForURL(/#\/task\/preview-classic$/);
    await mobile.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    const mobileDetail = mobile.locator('.task-detail');
    await decoded(mobile, mobileDetail.locator('.task-cover img'));
    assert.equal(await mobileDetail.locator('.task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    const mobileDetailCover = await mobile.request.get(`${live.url}/api/tasks/preview-classic/cover/0`);
    assert.equal(sha256(await mobileDetailCover.body()), (await artworkHashes(live.fixture, 'DEMO-DETAIL'))['poster.jpg'],
      'mobile finished task cover is poster.jpg');
    assert.equal(await mobileDetail.locator('.task-stills .still').count(), 6, 'mobile task detail previews six stills');
    const mobileFilmStillsMore = mobileDetail.getByRole('button', { name: '展开其余 3 张', exact: true });
    await mobileFilmStillsMore.waitFor();
    await mobileFilmStillsMore.scrollIntoViewIfNeeded();
    await mobile.waitForFunction(() => [...document.querySelectorAll('.task-detail .task-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    await shot(mobile, 'mobile-07-film-detail');
    await mobileFilmStillsMore.click();
    await mobile.waitForFunction(() => document.querySelectorAll('.task-detail .task-stills .still').length === 9);
    await mobile.waitForFunction(() => [...document.querySelectorAll('.task-detail .task-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    await shot(mobile, 'mobile-12-film-stills-expanded');
    await mobileDetail.getByRole('button', { name: '收起剧照', exact: true }).click();
    assert.match(await mobileDetail.innerText(), /刮削来源[\s\S]*任务日志/);
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile film detail overflow');
    await shot(mobile, 'mobile-10-film-detail-full');
    await mobile.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await mobile.waitForURL(/#\/scrape$/);

    await mobile.getByLabel('搜索任务').fill('处理中封面');
    await mobile.getByLabel('搜索任务').press('Enter');
    const mobileRunningCard = mobile.locator('.scrape-tasks > li[data-task-id="preview-running-cover"]');
    await mobileRunningCard.waitFor();
    await mobileRunningCard.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await mobile.waitForURL(/#\/task\/preview-running-cover$/);
    await mobile.locator('.task-detail .task-cover.is-missing').waitFor();
    assert.match(await mobile.locator('.task-detail .task-cover').innerText(), /等待封面/);
    assert.equal(await mobile.locator('.task-detail .task-cover img').count(), 0, 'mobile running task hides fanart.jpg');
    await shot(mobile, 'mobile-16-running-cover-placeholder');
    await mobile.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await mobile.waitForURL(/#\/scrape$/);

    await mobile.getByLabel('搜索任务').fill('处理中海报');
    await mobile.getByLabel('搜索任务').press('Enter');
    const mobileRunningPosterCard = mobile.locator('.scrape-tasks > li[data-task-id="preview-running-poster"]');
    await mobileRunningPosterCard.waitFor();
    await mobileRunningPosterCard.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await mobile.waitForURL(/#\/task\/preview-running-poster$/);
    await decoded(mobile, mobile.locator('.task-detail .task-cover img'));
    assert.equal(await mobile.locator('.task-detail .task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    const mobileRunningCover = await mobile.request.get(`${live.url}/api/tasks/preview-running-poster/cover/0`);
    assert.equal(sha256(await mobileRunningCover.body()), (await artworkHashes(live.fixture, 'DEMO-RUNNING-POSTER'))['poster.jpg'],
      'mobile running cover is the generated poster');
    await shot(mobile, 'mobile-17-running-poster');
    await mobile.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await mobile.waitForURL(/#\/scrape$/);
    await mobile.getByLabel('搜索任务').fill('海岸放映室');
    await mobile.getByLabel('搜索任务').press('Enter');
    await mobile.locator('.scrape-tasks > li').first().waitFor();

    await mobile.getByRole('switch', { name: '隐私模式' }).check();
    await mobile.locator('.scrape-tasks > li').first().locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await mobile.waitForURL(/#\/task\/preview-classic$/);
    await decoded(mobile, mobile.locator('.task-detail .task-cover img'));
    assert.match(await mobile.locator('.task-detail .task-cover img').evaluate(element => getComputedStyle(element).filter), /blur\(18px\)/);
    await shot(mobile, 'mobile-11-film-privacy');
    await mobile.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await mobile.waitForURL(/#\/scrape$/);
    await mobile.getByRole('switch', { name: '隐私模式' }).uncheck();
    await mobile.locator('.scrape-tasks > li').first().locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await mobile.waitForURL(/#\/task\/preview-classic$/);
    await decoded(mobile, mobile.locator('.task-detail .task-cover img'));
    assert.equal(await mobile.locator('.task-detail .task-cover img').evaluate(element => getComputedStyle(element).filter), 'none', 'mobile privacy off restores the task cover');
    await mobile.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await mobile.waitForURL(/#\/scrape$/);
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile detail overflow');

    const mobileSource = await makeGapFolder(live.fixture, 'WORK-901');
    await mobile.getByLabel('源路径').fill(mobileSource);
    const mobileSubmitted = mobile.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks/smart' && response.request().method() === 'POST');
    await mobile.getByRole('button', { name: '智能刮削', exact: true }).click();
    await confirmSmartPlan(mobile);
    const mobileResponse = await mobileSubmitted;
    assert.equal(mobileResponse.status(), 202);
    const mobileTask = (await mobileResponse.json()).tasks[0];
    createdIds.push(mobileTask.id);
    const mobileFocus = mobile.locator(`.scrape-tasks > li[data-task-id="${mobileTask.id}"]`);
    await mobileFocus.waitFor();
    assert.equal(await mobileFocus.count(), 1, 'mobile submitted scan appears once');
    assert.equal(await mobileFocus.getAttribute('data-focus'), 'true');
    assert.equal(await mobileFocus.getAttribute('data-pinned'), 'true', 'mobile filter hides new scan and pins it');
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile submitted workspace overflow');
    await shot(mobile, 'mobile-02-after-submit');
    await mobile.getByLabel('搜索任务').fill('');
    await mobile.getByLabel('搜索任务').press('Enter');
    await mobile.waitForFunction(id => document.querySelectorAll(`.scrape-tasks > li[data-task-id="${id}"]`).length === 1
      && !document.querySelector(`.scrape-tasks > li[data-task-id="${id}"]`)?.hasAttribute('data-pinned'), mobileTask.id);
    await shot(mobile, 'mobile-03-deduped');
    await mobile.reload();
    await mobile.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
    await mobile.getByLabel('源路径').waitFor();
    assert.equal(await mobile.getByLabel('源路径').inputValue(), mobileSource);
    await mobile.goto(`${live.url}/next#/film/preview-classic`);
    await mobile.locator('.film-detail').waitFor();
    await mobile.waitForFunction(() => document.querySelectorAll('.film-detail-stills .still').length === 9);
    await mobile.waitForFunction(() => [...document.querySelectorAll('.film-detail-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    assert.equal(await mobile.getByRole('button', { name: /展开其余/ }).count(), 0, 'mobile film detail renders all stills');
    await shot(mobile, 'mobile-13-film-detail-stills');
    await mobile.close();
    console.log('mobile: stack order, workspace and detail overflow passed');
  } finally {
    await browser.close();
    live.stop();
    for (const id of createdIds) await fetch(`${live.url}/api/tasks/${id}`, { method: 'DELETE' }).catch(() => undefined);
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
