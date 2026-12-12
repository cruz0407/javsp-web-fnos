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

async function mockSmartPlan(page, accepted) {
  const state = { planCalls: 0, planResponse: null };
  await page.route('**/api/tasks/plan', route => {
    state.planCalls += 1;
    return route.fulfill({ status: 202, json: state.planResponse || {
      tasks: [accepted], count: 0, scan: false, plan: true, plan_id: accepted.id, reused: true,
    } });
  });
  return state;
}

async function waitTaskStatus(page, url, id, statuses) {
  let current;
  for (let attempt = 0; attempt < 150; attempt++) {
    const response = await page.request.get(new URL(`/api/tasks/${id}`, url).href);
    if (response.ok()) {
      current = await response.json();
      if (statuses.includes(current.status)) return current;
    }
    await page.waitForTimeout(100);
  }
  throw Error(`task ${id} did not reach ${statuses.join('/')}: ${current?.status}`);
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

    // Old hashes and tab deep links land on one workspace or its single-purpose pages.
    const scrapeNav = page.getByRole('navigation', { name: '刮削模块' });
    await page.goto(`${live.url}/next#/health`);
    await page.waitForURL(/#\/scrape\?tab=health$/);
    await page.getByRole('heading', { name: '渠道健康', exact: true }).waitFor();
    assert.equal(await scrapeNav.getByRole('link', { name: '渠道健康', exact: true }).getAttribute('aria-current'), 'page');
    await shot(page, 'desktop-20-tab-health');

    await page.goto(`${live.url}/next#/scrape?tab=tasks`);
    await page.getByRole('heading', { name: '新建刮削', exact: true }).waitFor();
    assert.equal(await scrapeNav.getByRole('link', { name: '工作台', exact: true }).getAttribute('aria-current'), 'page');

    // The code deep link from subscriptions only pre-fills the notice, never a task.
    await page.goto(`${live.url}/next#/organize?code=DEMO-001`);
    await page.getByText('待整理影片：').waitFor();
    assert.match(await page.locator('main').innerText(), /待整理影片：\s*DEMO-001/);
    assert.equal(await page.getByLabel('源路径').inputValue(), '');
    assert.equal(await page.getByRole('button', { name: '智能刮削', exact: true }).isDisabled(), true);
    await shot(page, 'desktop-21-code-prefill');

    await page.goto(`${live.url}/next#/scrape?code=DEMO-001`);
    await page.getByText('待整理影片：').waitFor();
    assert.match(await page.locator('main').innerText(), /待整理影片：\s*DEMO-001/);

    // An operator reaches the same tab URL but only the admin gate renders.
    await page.route('**/api/auth/me', route => route.fulfill({ json: {
      username: 'preview-admin', display_name: '预览受限', role: 'operator',
    } }));
    await page.goto(`${live.url}/next#/scrape?tab=automation`);
    await page.reload();
    await page.getByRole('heading', { name: '权限不足', exact: true }).waitFor();
    assert.match(await page.locator('main').innerText(), /只有管理员可以维护定时同步。/);
    assert.equal(await page.getByLabel('源路径').count(), 0, 'operator gate replaces the workspace');
    assert.equal(await scrapeNav.getByRole('link', { name: '资料来源', exact: true }).count(), 0, 'operator sees no crawler link');
    await shot(page, 'desktop-22-operator-gate');
    await page.unroute('**/api/auth/me');

    await page.goto(`${live.url}/next#/scrape`);
    await page.reload();
    await page.getByRole('heading', { name: '新建刮削', exact: true }).waitFor();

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
    let scanCoverRequests = 0;
    const countScanCovers = request => { if (request.url().includes('/api/tasks/preview-scan/cover')) scanCoverRequests += 1; };
    page.on('request', countScanCovers);
    await fixtureScan.locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\/preview-scan$/);
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    const scanDetail = page.locator('.task-detail');
    assert.equal(await scanDetail.locator('.task-cover').count(), 0, 'scan detail has no poster column');
    assert.match(await scanDetail.locator('.facts').innerText(), /源路径[\s\S]*发现视频[\s\S]*创建子任务/);
    assert.match(await scanDetail.innerText(), /扫描判断[\s\S]*DEMO-DETAIL-bulk-080\.mp4/);
    await page.waitForTimeout(300);
    page.off('request', countScanCovers);
    assert.equal(scanCoverRequests, 0, 'scan detail never requests a cover');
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
    const submitted = page.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks/plan' && response.request().method() === 'POST');
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    const response = await submitted;
    assert.equal(response.status(), 202);
    assert.equal(response.request().postDataJSON().skip_scraped, true, 'smart plan checks local files only');
    const planTask = (await response.json()).tasks[0];
    assert.equal(planTask.task_type, 'gap');
    assert.ok(planTask.gap_plan, 'plan progress is available immediately');
    createdId = planTask.id;
    createdIds.push(createdId);
    const createdRow = page.locator(`.scrape-tasks > li[data-task-id="${createdId}"]`);
    await createdRow.waitFor();
    assert.equal(await createdRow.count(), 1, 'submitted plan appears once in the task list');
    assert.equal(await createdRow.getAttribute('data-focus'), 'true', 'submitted plan is highlighted');
    assert.match(await createdRow.innerText(), /本次扫描/);
    assert.match(await createdRow.innerText(), /智能计划/);
    const accepted = await waitTaskStatus(page, live.url, createdId, ['succeeded', 'failed', 'cancelled']);
    assert.equal(accepted.status, 'succeeded', accepted.error);
    assert.ok(accepted.gap_batch.created_tasks >= 1);
    await page.waitForFunction(id => document.querySelector(`.scrape-tasks > li[data-task-id="${id}"]`)?.textContent?.includes('已完成'), createdId);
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
    planState.planResponse = { tasks: [accepted], count: 0, scan: false, plan: true, plan_id: accepted.id, reused: true };
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await page.getByText(/同一路径与预设已有智能计划/).waitFor();
    assert.match(await createdRow.innerText(), /本次扫描/);
    planState.planResponse = null;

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

    // A long source path stays inside the form at desktop width.
    const longSource = `D:/media/${'very-long-directory-name/'.repeat(6)}待整理影片合集`;
    await page.getByLabel('源路径').fill(longSource);
    assert.equal(await page.getByLabel('源路径').inputValue(), longSource);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 1440, 'long path never widens the desktop page');
    await shot(page, 'desktop-23-long-path');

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
    await page.route('**/api/tasks/plan', async route => {
      duplicatePosts += 1;
      await duplicateGate;
      return route.fulfill({ status: 202, json: {
        tasks: [accepted], count: 0, scan: false, plan: true, plan_id: accepted.id, reused: true,
      } });
    });
    await page.evaluate(() => {
      const button = [...document.querySelectorAll('button')].find(item => item.textContent?.trim() === '智能刮削');
      button.click();
      button.click();
    });
    for (let attempt = 0; attempt < 20 && duplicatePosts === 0; attempt++) await page.waitForTimeout(50);
    assert.equal(duplicatePosts, 1, 'duplicate click opens one local plan and blocks the second click while pending');
    releaseDuplicate();
    await page.getByText(/同一路径与预设已有智能计划/).waitFor();
    await page.unroute('**/api/tasks/plan');

    await page.getByRole('navigation', { name: '刮削模块' }).getByRole('link', { name: '刮削预设', exact: true }).click();
    await page.getByRole('heading', { name: '刮削预设', exact: true }).waitFor();
    await page.getByRole('navigation', { name: '刮削模块' }).getByRole('link', { name: '工作台', exact: true }).click();
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 1440);

    // Keyboard: Tab reaches the card overlay link, shows the accent ring and Enter opens it.
    let keyboardFocused = false;
    for (let attempt = 0; attempt < 60 && !keyboardFocused; attempt++) {
      await page.keyboard.press('Tab');
      keyboardFocused = await page.evaluate(() => document.activeElement?.classList.contains('scrape-task-entry') ?? false);
    }
    assert.equal(keyboardFocused, true, 'Tab reaches a task card link');
    const focusRing = await page.evaluate(() => {
      const style = getComputedStyle(document.activeElement);
      return `${style.outlineStyle} ${style.outlineWidth}`;
    });
    assert.equal(focusRing, 'solid 2px', 'focused task card draws the accent ring');
    await shot(page, 'desktop-24-keyboard-focus');
    await page.keyboard.press('Enter');
    await page.waitForURL(/#\/task\//);
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);
    await page.locator('.scrape-tasks > li').first().waitFor();

    // Polling stops while the tab is hidden and resumes with one refetch.
    let listPolls = 0;
    const countListPolls = request => {
      const url = new URL(request.url());
      if (url.pathname === '/api/tasks' && url.searchParams.get('view') === 'all') listPolls += 1;
    };
    page.on('request', countListPolls);
    await page.waitForTimeout(500);
    listPolls = 0;
    await page.waitForTimeout(3000);
    assert.ok(listPolls >= 1, 'visible workbench polls while a task runs');
    await page.evaluate(() => {
      Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
      document.dispatchEvent(new Event('visibilitychange'));
    });
    await page.waitForTimeout(500);
    listPolls = 0;
    await page.waitForTimeout(3000);
    assert.equal(listPolls, 0, 'a hidden tab stops the task poll');
    await page.evaluate(() => {
      delete document.visibilityState;
      document.dispatchEvent(new Event('visibilitychange'));
    });
    let resumed = false;
    for (let attempt = 0; attempt < 30 && !resumed; attempt++) {
      resumed = listPolls > 0;
      if (!resumed) await page.waitForTimeout(100);
    }
    page.off('request', countListPolls);
    assert.equal(resumed, true, 'returning to the tab refetches once');

    // An empty page keeps the workspace metrics and shows the empty state.
    await page.route('**/api/tasks?view=all*', route => route.fulfill({ json: {
      items: [], total: 0, limit: 12, offset: 0,
      metrics: { total: 0, running: 0, executing: 0, queued: 0, failed: 0, succeeded: 0, cancelled: 0 },
    } }));
    await page.reload();
    await page.getByRole('heading', { name: '暂无刮削任务', exact: true }).waitFor();
    assert.equal(await page.locator('.scrape-tasks > li').count(), 0);
    assert.match(await page.locator('.scrape-metrics').innerText(), /0[\s\S]*0/);
    await shot(page, 'desktop-25-empty-list');
    await page.unroute('**/api/tasks?view=all*');

    // Select all 39 matching rows across pages, uncheck one, retry exactly 38.
    const bulkItems = Array.from({ length: 12 }, (_, index) => ({
      id: `bulk-${String(index + 1).padStart(2, '0')}`, task_type: 'scrape', status: 'failed', source: 'manual',
      name: `批量任务 ${String(index + 1).padStart(2, '0')}`,
    }));
    const bulkSelection = Array.from({ length: 39 }, (_, index) => ({
      id: `bulk-${String(index + 1).padStart(2, '0')}`, status: 'failed', retryable: true, clearable: true,
    }));
    await page.route('**/api/tasks?view=all*', route => route.fulfill({ json: {
      items: bulkItems, total: 39, limit: 12, offset: 0,
      metrics: { total: 39, running: 0, executing: 0, queued: 0, failed: 39, succeeded: 0, cancelled: 0 },
    } }));
    await page.route('**/api/tasks/selection?*', route => route.fulfill({ json: { items: bulkSelection, total: 39 } }));
    let retriedIds = [];
    await page.route('**/api/tasks/retry-batch', async route => {
      retriedIds = route.request().postDataJSON().ids;
      await route.fulfill({ status: 202, json: {
        tasks: retriedIds.map(id => ({ id: `retry-${id}`, status: 'queued' })), count: retriedIds.length, skipped: [],
      } });
    });
    await page.reload();
    await page.getByRole('button', { name: '全选筛选结果（39）', exact: true }).click();
    await page.getByText('已选择当前筛选结果中的 39 条任务。').waitFor();
    await page.getByRole('checkbox', { name: '选择任务 批量任务 01', exact: true }).uncheck();
    await page.waitForFunction(() => document.querySelector('.scrape-selection b')?.textContent === '38');
    await page.getByRole('button', { name: '批量重试（38）', exact: true }).click();
    await page.getByRole('button', { name: '确认批量重试', exact: true }).click();
    await page.getByText('批量重试完成：成功 38 条、跳过 0 条、失败 0 条。').waitFor();
    assert.equal(retriedIds.length, 38, 'one unchecked row drops out of the cross-page selection');
    assert.ok(!retriedIds.includes('bulk-01'));
    await shot(page, 'desktop-26-selection-38');
    await page.unroute('**/api/tasks?view=all*');
    await page.unroute('**/api/tasks/selection?*');
    await page.unroute('**/api/tasks/retry-batch');
    await page.reload();
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();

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
    const mobileSubmitted = mobile.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks/plan' && response.request().method() === 'POST');
    await mobile.getByRole('button', { name: '智能刮削', exact: true }).click();
    const mobileResponse = await mobileSubmitted;
    assert.equal(mobileResponse.status(), 202);
    const mobileTask = (await mobileResponse.json()).tasks[0];
    createdIds.push(mobileTask.id);
    const mobileFocus = mobile.locator(`.scrape-tasks > li[data-task-id="${mobileTask.id}"]`);
    await mobileFocus.waitFor();
    await waitTaskStatus(mobile, live.url, mobileTask.id, ['succeeded', 'failed', 'cancelled']);
    assert.equal(await mobileFocus.count(), 1, 'mobile submitted plan appears once');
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
    const mobileLongSource = `D:/media/${'very-long-directory-name/'.repeat(6)}待整理影片合集`;
    await mobile.getByLabel('源路径').fill(mobileLongSource);
    assert.equal(await mobile.getByLabel('源路径').inputValue(), mobileLongSource);
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'long path never widens the mobile page');
    await shot(mobile, 'mobile-20-long-path');
    await mobile.goto(`${live.url}/next#/film/preview-classic`);
    await mobile.locator('.film-detail').waitFor();
    await mobile.waitForFunction(() => document.querySelectorAll('.film-detail-stills .still').length === 9);
    await mobile.waitForFunction(() => [...document.querySelectorAll('.film-detail-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    assert.equal(await mobile.getByRole('button', { name: /展开其余/ }).count(), 0, 'mobile film detail renders all stills');
    await shot(mobile, 'mobile-13-film-detail-stills');
    await mobile.close();
    console.log('mobile: stack order, workspace and detail overflow passed');

    // 320px: the same workspace and detail keep the dark theme, privacy blur and no overflow.
    const narrow = await browser.newPage({ viewport: { width: 320, height: 800 } });
    narrow.setDefaultTimeout(12000);
    await narrow.goto(`${live.url}/next#/scrape`);
    await login(narrow);
    const theme = await narrow.evaluate(() => ({
      scheme: getComputedStyle(document.documentElement).colorScheme,
      background: getComputedStyle(document.documentElement).backgroundColor,
    }));
    assert.equal(theme.scheme, 'dark');
    assert.equal(theme.background, 'rgb(35, 34, 34)');
    assert.ok(await narrow.evaluate(() => document.documentElement.scrollWidth) <= 320, '320 workspace overflow');
    await shot(narrow, 'narrow-01-workbench');
    const narrowSource = `D:/media/${'very-long-directory-name/'.repeat(6)}待整理影片合集`;
    await narrow.getByLabel('源路径').fill(narrowSource);
    assert.equal(await narrow.getByLabel('源路径').inputValue(), narrowSource);
    assert.ok(await narrow.evaluate(() => document.documentElement.scrollWidth) <= 320, '320 long path overflow');
    await shot(narrow, 'narrow-02-long-path');
    await narrow.getByLabel('搜索任务').fill('海岸放映室');
    await narrow.getByLabel('搜索任务').press('Enter');
    await narrow.locator('.scrape-tasks > li').first().locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await narrow.waitForURL(/#\/task\/preview-classic$/);
    await narrow.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    await decoded(narrow, narrow.locator('.task-detail .task-cover img'));
    await narrow.getByRole('switch', { name: '隐私模式' }).check();
    assert.match(await narrow.locator('.task-detail .task-cover img').evaluate(element => getComputedStyle(element).filter), /blur\(18px\)/);
    assert.ok(await narrow.evaluate(() => document.documentElement.scrollWidth) <= 320, '320 detail overflow');
    await shot(narrow, 'narrow-03-detail-privacy');
    await narrow.getByRole('switch', { name: '隐私模式' }).uncheck();
    await narrow.reload();
    await narrow.getByRole('heading', { name: '整理任务', exact: true }).waitFor();
    await decoded(narrow, narrow.locator('.task-detail .task-cover img'));
    assert.equal(await narrow.locator('.task-detail .task-cover img').evaluate(element => getComputedStyle(element).filter), 'none');
    assert.ok(await narrow.evaluate(() => document.documentElement.scrollWidth) <= 320, '320 detail reload overflow');
    await narrow.close();
    console.log('320: dark theme, long path, privacy and overflow passed');
  } finally {
    await browser.close();
    live.stop();
    for (const id of createdIds) await fetch(`${live.url}/api/tasks/${id}`, { method: 'DELETE' }).catch(() => undefined);
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
