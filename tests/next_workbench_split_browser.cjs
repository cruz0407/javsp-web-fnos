const assert = require('node:assert/strict');
const { createHash } = require('node:crypto');
const { spawn } = require('node:child_process');
const { mkdir, readFile } = require('node:fs/promises');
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

    // Live log panel and list switching.
    const scanRow = page.locator('.scrape-tasks > li').first();
    await scanRow.getByRole('button', { name: '日志', exact: true }).click();
    await page.locator('#workbench-task-detail').getByText(/正在检查影片/).first().waitFor();
    assert.match(await page.locator('#workbench-task-detail').innerText(), /扫描进度[\s\S]*发现 \d+ 个视频/);

    // Scan result modal: wide summary, no poster, collapsed decisions with internal scroll.
    const fixtureScan = page.locator('.scrape-tasks > li[data-task-id="preview-scan"]');
    await fixtureScan.getByRole('button', { name: '详细结果', exact: true }).click();
    const scanResult = page.locator('dialog[open]').filter({ has: page.getByRole('heading', { name: '扫描结果', exact: true }) });
    await scanResult.waitFor();
    assert.equal(await scanResult.locator('.task-cover').count(), 0, 'scan result has no poster column');
    const scanBox = await scanResult.boundingBox();
    const overviewBox = await scanResult.locator('.task-detail-overview').boundingBox();
    const messageBox = await scanResult.locator('.scan-result-message').boundingBox();
    assert.ok(overviewBox.width > scanBox.width * 0.85, 'scan summary spans the dialog');
    assert.ok(messageBox.width > scanBox.width * 0.85, 'long scan message spans the dialog');
    assert.match(await scanResult.locator('.facts').innerText(), /源路径[\s\S]*状态[\s\S]*发现视频[\s\S]*创建子任务/);
    const decisionDetails = scanResult.locator('details.scan-decisions');
    assert.equal(await decisionDetails.getAttribute('open'), null, 'per-file decisions stay collapsed');
    assert.match(await decisionDetails.locator('summary').innerText(), /逐文件判断（84）/);
    await shot(page, 'desktop-05-scan-default');
    await decisionDetails.locator('summary').click();
    const decisionScroll = scanResult.locator('.scan-decisions-scroll');
    const virtualRows = scanResult.locator('.scan-decisions-virtual > li');
    assert.ok(await decisionScroll.evaluate(element => element.scrollHeight > element.clientHeight), 'expanded decisions scroll internally');
    assert.ok(await virtualRows.count() < 20, 'virtual list renders only the visible window');
    const expandedBox = await scanResult.boundingBox();
    assert.ok(expandedBox.height <= 900 - 20, 'expanded scan dialog stays inside the viewport');
    await decisionScroll.hover();
    await page.mouse.wheel(0, 900);
    await page.waitForTimeout(120);
    assert.ok(await decisionScroll.evaluate(element => element.scrollTop) > 0, 'mouse wheel scrolls the decision list');
    await shot(page, 'desktop-06-scan-expanded');
    await decisionScroll.evaluate(element => { element.scrollTop = element.scrollHeight; });
    await page.waitForTimeout(120);
    const lastDecision = virtualRows.filter({ hasText: 'DEMO-DETAIL-bulk-080.mp4' });
    assert.equal(await lastDecision.count(), 1, 'last decision renders at the bottom');
    await lastDecision.scrollIntoViewIfNeeded();
    await page.waitForTimeout(120);
    assert.ok(await lastDecision.isVisible(), 'last decision is reachable');
    assert.ok(await scanResult.locator('.scan-result-review').isVisible(), 'review summary stays above the scroller');
    const bottomBox = await scanResult.boundingBox();
    assert.equal(Math.round(bottomBox.height), Math.round(expandedBox.height), 'dialog height stays stable while the virtual list scrolls');
    console.log(`desktop scan dialog: default ${Math.round(scanBox.height)}px, expanded ${Math.round(expandedBox.height)}px (viewport 900px)`);
    await shot(page, 'desktop-07-scan-bottom');
    await scanResult.getByRole('button', { name: '关闭', exact: true }).click();

    // Film detail modal, cover decode, stills lightbox.
    await page.getByLabel('搜索任务').fill('海岸放映室');
    await page.getByLabel('搜索任务').press('Enter');
    const card = page.locator('.scrape-tasks > li').first();
    await card.waitFor();
    await card.getByRole('button', { name: '影片详情', exact: true }).click();
    const dialog = page.locator('dialog[open]').first();
    await dialog.waitFor();
    await dialog.getByRole('heading', { name: '影片详情', exact: true }).waitFor();
    await decoded(page, dialog.locator('.task-cover img'));
    const detailHashes = await artworkHashes(live.fixture, 'DEMO-DETAIL');
    assert.equal(new Set(Object.values(detailHashes)).size, 3, 'poster, fanart and first still are distinct fixtures');
    assert.equal(await dialog.locator('.task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    const detailCover = await page.request.get(`${live.url}/api/tasks/preview-classic/cover/0`);
    const detailCoverBody = await detailCover.body();
    assert.equal(sha256(detailCoverBody), detailHashes['poster.jpg'], 'finished task cover is poster.jpg');
    assert.notEqual(sha256(detailCoverBody), detailHashes['fanart.jpg']);
    assert.notEqual(sha256(detailCoverBody), detailHashes['extrafanart/0.jpg']);
    const filmFolds = dialog.locator('details.task-fold');
    assert.equal(await filmFolds.count(), 3, 'film result has three collapsed details');
    assert.equal(await dialog.locator('details.task-fold[open]').count(), 0, 'film result folds start collapsed');
    assert.equal(await dialog.locator('.task-stills .still').count(), 8, 'task modal previews eight stills');
    const filmStillsMore = dialog.getByRole('button', { name: '展开其余 1 张', exact: true });
    await filmStillsMore.waitFor();
    await page.waitForFunction(() => [...document.querySelectorAll('dialog[open] .task-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    const filmDefaultBox = await dialog.boundingBox();
    await shot(page, 'desktop-08-film-default');
    await filmStillsMore.click();
    await page.waitForFunction(() => document.querySelectorAll('dialog[open] .task-stills .still').length === 9);
    await page.waitForFunction(() => [...document.querySelectorAll('dialog[open] .task-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    await shot(page, 'desktop-14-film-stills-expanded');
    await dialog.getByRole('button', { name: '收起剧照', exact: true }).click();
    await dialog.getByRole('button', { name: '编辑资料', exact: true }).click();
    const editor = page.getByRole('heading', { name: '编辑影片资料', exact: true }).locator('xpath=ancestor::dialog').last();
    await editor.waitFor();
    await editor.getByRole('button', { name: '取消', exact: true }).click();
    await dialog.locator('.still').first().click();
    const lightbox = page.locator('.still-modal[open]');
    await lightbox.waitFor();
    await decoded(page, lightbox.locator('.still-lightbox-stage img'));
    await lightbox.getByRole('button', { name: '下一张', exact: true }).click();
    await page.waitForTimeout(200);
    await decoded(page, lightbox.locator('.still-lightbox-stage img'));
    await lightbox.getByRole('button', { name: '关闭', exact: true }).click();

    const filmFold = name => dialog.locator('details.task-fold > summary').filter({ hasText: name });
    const openFoldBody = () => dialog.locator('details.task-fold[open] .task-fold-body');
    const foldHeights = [];
    const filmOpenHeights = [];
    await filmFold('刮削来源详情').click();
    assert.equal(await dialog.locator('details.task-fold[open]').count(), 1, 'only one film detail opens at a time');
    foldHeights.push(await openFoldBody().evaluate(element => element.getBoundingClientRect().height));
    assert.ok(await openFoldBody().evaluate(element => element.scrollHeight > element.clientHeight), 'sources scroll inside the fold');
    filmOpenHeights.push((await dialog.boundingBox()).height);
    await openFoldBody().scrollIntoViewIfNeeded();
    await page.waitForTimeout(100);
    await shot(page, 'desktop-09-film-sources');
    await filmFold('逐张图片进度').click();
    assert.equal(await dialog.locator('details.task-fold[open]').count(), 1, 'image progress replaces the sources fold');
    foldHeights.push(await openFoldBody().evaluate(element => element.getBoundingClientRect().height));
    assert.ok(await openFoldBody().evaluate(element => element.scrollHeight > element.clientHeight), 'image progress scrolls inside the fold');
    filmOpenHeights.push((await dialog.boundingBox()).height);
    await openFoldBody().scrollIntoViewIfNeeded();
    await page.waitForTimeout(100);
    await shot(page, 'desktop-10-film-images');
    await filmFold('任务日志').click();
    assert.equal(await dialog.locator('details.task-fold[open]').count(), 1, 'log replaces the image progress fold');
    foldHeights.push(await openFoldBody().evaluate(element => element.getBoundingClientRect().height));
    assert.ok(await openFoldBody().locator('.task-log').evaluate(element => element.scrollHeight > element.clientHeight), 'task log scrolls inside the fold');
    filmOpenHeights.push((await dialog.boundingBox()).height);
    await openFoldBody().scrollIntoViewIfNeeded();
    await page.waitForTimeout(100);
    const filmOpenBox = await dialog.boundingBox();
    assert.ok(foldHeights.every(height => Math.abs(height - 260) < 2), 'film detail bodies keep a fixed height');
    assert.equal(new Set(filmOpenHeights.map(height => Math.round(height))).size, 1, 'film dialog height stays stable across folds');
    assert.ok(filmOpenBox.height <= 900 - 20, 'expanded film dialog stays inside the viewport');
    console.log(`desktop film dialog: default ${Math.round(filmDefaultBox.height)}px, expanded ${Math.round(filmOpenBox.height)}px (viewport 900px)`);
    await shot(page, 'desktop-11-film-log');
    await dialog.getByRole('button', { name: '关闭', exact: true }).click();

    // A poster request that fails shows the placeholder, then recovers on reopen.
    await page.route('**/api/tasks/preview-classic/cover/0*', route => route.fulfill({ status: 500, body: '' }), { times: 1 });
    await card.getByRole('button', { name: '影片详情', exact: true }).click();
    const retryDialog = page.locator('dialog[open]').first();
    await retryDialog.locator('.task-cover.is-missing').waitFor();
    assert.equal(await retryDialog.locator('.task-cover img').count(), 0, 'failed poster shows the placeholder');
    await shot(page, 'desktop-15-film-cover-error');
    await retryDialog.getByRole('button', { name: '关闭', exact: true }).click();
    await page.unroute('**/api/tasks/preview-classic/cover/0*');
    await card.getByRole('button', { name: '影片详情', exact: true }).click();
    const recoveredDialog = page.locator('dialog[open]').first();
    await decoded(page, recoveredDialog.locator('.task-cover img'));
    assert.equal(await recoveredDialog.locator('.task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    await recoveredDialog.getByRole('button', { name: '关闭', exact: true }).click();

    // Running task before the poster exists: placeholder, never the downloaded fanart source.
    await page.getByLabel('搜索任务').fill('处理中封面');
    await page.getByLabel('搜索任务').press('Enter');
    const runningCard = page.locator('.scrape-tasks > li[data-task-id="preview-running-cover"]');
    await runningCard.waitFor();
    await runningCard.getByRole('button', { name: '影片详情', exact: true }).click();
    const runningDialog = page.locator('dialog[open]').first();
    await runningDialog.getByRole('heading', { name: '影片详情', exact: true }).waitFor();
    await runningDialog.locator('.task-cover.is-missing').waitFor();
    assert.match(await runningDialog.locator('.task-cover').innerText(), /等待封面/);
    assert.equal(await runningDialog.locator('.task-cover img').count(), 0, 'running task does not show fanart.jpg as its poster');
    assert.equal((await page.request.get(`${live.url}/api/tasks/preview-running-cover/cover/0?scope=task`)).status(), 404);
    await shot(page, 'desktop-16-running-cover-placeholder');
    await runningDialog.getByRole('button', { name: '关闭', exact: true }).click();

    // Running task after the poster is published: the vertical slot serves that poster.
    await page.getByLabel('搜索任务').fill('处理中海报');
    await page.getByLabel('搜索任务').press('Enter');
    const runningPosterCard = page.locator('.scrape-tasks > li[data-task-id="preview-running-poster"]');
    await runningPosterCard.getByRole('button', { name: '影片详情', exact: true }).click();
    const runningPosterDialog = page.locator('dialog[open]').first();
    await decoded(page, runningPosterDialog.locator('.task-cover img'));
    assert.equal(await runningPosterDialog.locator('.task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    const runningHashes = await artworkHashes(live.fixture, 'DEMO-RUNNING-POSTER');
    assert.equal(new Set(Object.values(runningHashes)).size, 3);
    const runningCover = await page.request.get(`${live.url}/api/tasks/preview-running-poster/cover/0`);
    assert.equal(sha256(await runningCover.body()), runningHashes['poster.jpg'], 'running task cover is its generated poster');
    await shot(page, 'desktop-17-running-poster');
    await runningPosterDialog.getByRole('button', { name: '关闭', exact: true }).click();
    await page.getByLabel('搜索任务').fill('海岸放映室');
    await page.getByLabel('搜索任务').press('Enter');
    await card.waitFor();

    await page.getByRole('switch', { name: '隐私模式' }).check();
    await card.getByRole('button', { name: '影片详情', exact: true }).click();
    const privateDialog = page.locator('dialog[open]').first();
    await privateDialog.waitFor();
    await decoded(page, privateDialog.locator('.task-cover img'));
    assert.match(await privateDialog.locator('.task-cover img').evaluate(element => getComputedStyle(element).filter), /blur\(18px\)/);
    await shot(page, 'desktop-12-film-privacy');
    await privateDialog.getByRole('button', { name: '关闭', exact: true }).click();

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

    // Direct submission keeps the workbench and tracks the new scan.
    await shot(page, 'desktop-01-before-submit');
    await page.getByLabel('源路径').fill(`${live.fixture}/empty`);
    assert.match(await page.locator('.destination').innerText(), /目标路径[\s\S]*#整理完成/);
    assert.equal(await page.getByLabel('指定文件清单').count(), 0, 'file manifest UI is removed');
    assert.equal(await page.getByRole('checkbox', { name: /智能增量/ }).count(), 0, 'old incremental checkbox is removed');
    assert.equal(await page.getByRole('button', { name: '提交扫描', exact: true }).count(), 0);
    const submitted = page.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks' && response.request().method() === 'POST');
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    const response = await submitted;
    assert.equal(response.status(), 202);
    assert.equal(response.request().postDataJSON().skip_scraped, true);
    const accepted = (await response.json()).tasks[0];
    createdId = accepted.id;
    createdIds.push(createdId);
    const createdRow = page.locator(`.scrape-tasks > li[data-task-id="${createdId}"]`);
    await createdRow.waitFor();
    assert.equal(await createdRow.count(), 1, 'submitted scan appears once in the task list');
    assert.equal(await createdRow.getAttribute('data-focus'), 'true', 'submitted scan is highlighted');
    assert.match(await createdRow.innerText(), /本次扫描/);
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

    // The existing row expands log and scan detail on demand.
    await createdRow.getByRole('button', { name: '日志', exact: true }).click();
    await page.locator('#workbench-task-detail').waitFor();
    await page.locator('#workbench-task-detail').getByRole('button', { name: '关闭', exact: true }).click();
    await createdRow.getByRole('button', { name: '详细结果', exact: true }).click();
    const scanDialog = page.locator('dialog[open]').filter({ has: page.getByRole('heading', { name: '扫描结果', exact: true }) });
    await scanDialog.waitFor();
    await scanDialog.getByRole('button', { name: '关闭', exact: true }).click();

    const submitPost = route => route.request().method() === 'POST'
      ? route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ tasks: [accepted], reused: true }) })
      : route.continue();
    await page.route('**/api/tasks', submitPost);
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await page.getByText(/同范围已有扫描/).waitFor();
    assert.match(await createdRow.innerText(), /本次扫描/);
    await page.unroute('**/api/tasks');

    await page.route('**/api/tasks', route => route.request().method() === 'POST'
      ? route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ tasks: [accepted], stopping: true }) })
      : route.continue());
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    await page.getByText('原扫描正在退出，本次没有创建新任务。请稍后重新提交。').waitFor();
    assert.equal(await page.locator('.scrape-tasks > li[data-focus="true"]').count(), 0);
    assert.equal(await page.locator('.scan-feedback').count(), 0);
    await page.unroute('**/api/tasks');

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
    assert.equal(await page.getByLabel('源路径').inputValue(), `${live.fixture}/empty`);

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
    await page.getByLabel('源路径').fill(`${live.fixture}/empty`);
    let duplicatePosts = 0;
    let releaseDuplicate;
    const duplicateGate = new Promise(resolve => { releaseDuplicate = resolve; });
    await page.route('**/api/tasks', async route => {
      if (route.request().method() !== 'POST') return route.continue();
      duplicatePosts += 1;
      await duplicateGate;
      return route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ tasks: [accepted], reused: true }) });
    });
    await page.evaluate(() => {
      const button = [...document.querySelectorAll('button')].find(item => item.textContent?.trim() === '智能刮削');
      button.click();
      button.click();
    });
    await page.getByRole('status').filter({ hasText: '正在提交刮削' }).waitFor();
    assert.equal(duplicatePosts, 1, 'duplicate click is blocked while submitting');
    releaseDuplicate();
    await page.getByText(/同范围已有扫描/).waitFor();
    await page.unroute('**/api/tasks');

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
    await mobileScanRow.getByRole('button', { name: '详细结果', exact: true }).click();
    const mobileScanResult = mobile.locator('dialog[open]').filter({ has: mobile.getByRole('heading', { name: '扫描结果', exact: true }) });
    await mobileScanResult.waitFor();
    assert.equal(await mobileScanResult.locator('.task-cover').count(), 0, 'mobile scan result has no poster column');
    const mobileScanBox = await mobileScanResult.boundingBox();
    const mobileOverviewBox = await mobileScanResult.locator('.task-detail-overview').boundingBox();
    const mobileMessageBox = await mobileScanResult.locator('.scan-result-message').boundingBox();
    assert.ok(mobileOverviewBox.width > mobileScanBox.width * 0.85, 'mobile scan summary spans the dialog');
    assert.ok(mobileMessageBox.width > mobileScanBox.width * 0.85, 'mobile scan message spans the dialog');
    const mobileDecisions = mobileScanResult.locator('details.scan-decisions');
    assert.equal(await mobileDecisions.getAttribute('open'), null, 'mobile decisions stay collapsed');
    assert.match(await mobileDecisions.locator('summary').innerText(), /逐文件判断（84）/);
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile scan dialog overflow');
    await shot(mobile, 'mobile-04-scan-default');
    await mobileDecisions.locator('summary').click();
    const mobileDecisionScroll = mobileScanResult.locator('.scan-decisions-scroll');
    const mobileVirtualRows = mobileScanResult.locator('.scan-decisions-virtual > li');
    assert.ok(await mobileDecisionScroll.evaluate(element => element.scrollHeight > element.clientHeight), 'mobile decisions scroll internally');
    assert.ok(await mobileVirtualRows.count() < 20, 'mobile virtual list renders only the visible window');
    const mobileExpandedBox = await mobileScanResult.boundingBox();
    assert.ok(mobileExpandedBox.height <= 844 - 20, 'mobile scan dialog stays inside the viewport');
    await mobileDecisionScroll.evaluate(element => { element.scrollTop = element.scrollHeight / 2; });
    await mobile.waitForTimeout(120);
    await shot(mobile, 'mobile-05-scan-expanded');
    await mobileDecisionScroll.evaluate(element => { element.scrollTop = element.scrollHeight; });
    await mobile.waitForTimeout(120);
    const mobileLastDecision = mobileVirtualRows.filter({ hasText: 'DEMO-DETAIL-bulk-080.mp4' });
    assert.equal(await mobileLastDecision.count(), 1, 'mobile last decision renders at the bottom');
    await mobileLastDecision.scrollIntoViewIfNeeded();
    await mobile.waitForTimeout(120);
    assert.ok(await mobileLastDecision.isVisible(), 'mobile last decision is reachable');
    assert.ok(await mobileScanResult.locator('.scan-result-review').isVisible(), 'mobile review summary stays above the scroller');
    const mobileBottomBox = await mobileScanResult.boundingBox();
    assert.equal(Math.round(mobileBottomBox.height), Math.round(mobileExpandedBox.height), 'mobile dialog height stays stable while the virtual list scrolls');
    console.log(`mobile scan dialog: default ${Math.round(mobileScanBox.height)}px, expanded ${Math.round(mobileExpandedBox.height)}px (viewport 844px)`);
    await shot(mobile, 'mobile-06-scan-bottom');
    await mobileScanResult.getByRole('button', { name: '关闭', exact: true }).click();
    await mobile.getByLabel('搜索任务').fill('海岸放映室');
    await mobile.getByLabel('搜索任务').press('Enter');
    await mobile.locator('.scrape-tasks > li').first().getByRole('button', { name: '影片详情', exact: true }).click();
    const mobileDialog = mobile.locator('dialog[open]').first();
    await mobileDialog.waitFor();
    await mobileDialog.getByRole('heading', { name: '影片详情', exact: true }).waitFor();
    await decoded(mobile, mobileDialog.locator('.task-cover img'));
    assert.equal(await mobileDialog.locator('.task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    const mobileDetailCover = await mobile.request.get(`${live.url}/api/tasks/preview-classic/cover/0`);
    assert.equal(sha256(await mobileDetailCover.body()), (await artworkHashes(live.fixture, 'DEMO-DETAIL'))['poster.jpg'],
      'mobile finished task cover is poster.jpg');
    assert.equal(await mobileDialog.locator('details.task-fold').count(), 3, 'mobile film result has three collapsed details');
    assert.equal(await mobileDialog.locator('details.task-fold[open]').count(), 0, 'mobile film result folds start collapsed');
    assert.equal(await mobileDialog.locator('.task-stills .still').count(), 8, 'mobile task modal previews eight stills');
    const mobileFilmStillsMore = mobileDialog.getByRole('button', { name: '展开其余 1 张', exact: true });
    await mobileFilmStillsMore.waitFor();
    await mobile.waitForFunction(() => [...document.querySelectorAll('dialog[open] .task-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    const mobileFilmDefaultBox = await mobileDialog.boundingBox();
    await shot(mobile, 'mobile-07-film-default');
    await mobileFilmStillsMore.scrollIntoViewIfNeeded();
    await mobile.waitForTimeout(100);
    await shot(mobile, 'mobile-15-film-stills-default8');
    await mobileFilmStillsMore.click();
    await mobile.waitForFunction(() => document.querySelectorAll('dialog[open] .task-stills .still').length === 9);
    await mobile.waitForFunction(() => [...document.querySelectorAll('dialog[open] .task-stills .still img')].every(image => image.complete && image.naturalWidth > 0));
    await shot(mobile, 'mobile-12-film-stills-expanded');
    await mobileDialog.getByRole('button', { name: '收起剧照', exact: true }).click();
    const mobileFold = name => mobileDialog.locator('details.task-fold > summary').filter({ hasText: name });
    const mobileFoldBody = () => mobileDialog.locator('details.task-fold[open] .task-fold-body');
    const mobileFoldHeights = [];
    const mobileOpenHeights = [];
    await mobileFold('刮削来源详情').click();
    assert.equal(await mobileDialog.locator('details.task-fold[open]').count(), 1);
    mobileFoldHeights.push(await mobileFoldBody().evaluate(element => element.getBoundingClientRect().height));
    assert.ok(await mobileFoldBody().evaluate(element => element.scrollHeight > element.clientHeight), 'mobile sources scroll inside the fold');
    mobileOpenHeights.push((await mobileDialog.boundingBox()).height);
    await mobileFoldBody().scrollIntoViewIfNeeded();
    await mobile.waitForTimeout(100);
    await shot(mobile, 'mobile-08-film-sources');
    await mobileFold('逐张图片进度').click();
    assert.equal(await mobileDialog.locator('details.task-fold[open]').count(), 1);
    mobileFoldHeights.push(await mobileFoldBody().evaluate(element => element.getBoundingClientRect().height));
    assert.ok(await mobileFoldBody().evaluate(element => element.scrollHeight > element.clientHeight), 'mobile image progress scrolls inside the fold');
    mobileOpenHeights.push((await mobileDialog.boundingBox()).height);
    await mobileFoldBody().scrollIntoViewIfNeeded();
    await mobile.waitForTimeout(100);
    await shot(mobile, 'mobile-09-film-images');
    await mobileFold('任务日志').click();
    assert.equal(await mobileDialog.locator('details.task-fold[open]').count(), 1);
    mobileFoldHeights.push(await mobileFoldBody().evaluate(element => element.getBoundingClientRect().height));
    assert.ok(await mobileFoldBody().locator('.task-log').evaluate(element => element.scrollHeight > element.clientHeight), 'mobile task log scrolls inside the fold');
    mobileOpenHeights.push((await mobileDialog.boundingBox()).height);
    await mobileFoldBody().scrollIntoViewIfNeeded();
    await mobile.waitForTimeout(100);
    assert.ok(mobileFoldHeights.every(height => Math.abs(height - 230) < 2), 'mobile film detail bodies keep a fixed height');
    assert.equal(new Set(mobileOpenHeights.map(height => Math.round(height))).size, 1, 'mobile film dialog height stays stable across folds');
    const mobileFilmOpenBox = await mobileDialog.boundingBox();
    assert.ok(mobileFilmOpenBox.height <= 844 - 20, 'mobile expanded film dialog stays inside the viewport');
    console.log(`mobile film dialog: default ${Math.round(mobileFilmDefaultBox.height)}px, expanded ${Math.round(mobileFilmOpenBox.height)}px (viewport 844px)`);
    await shot(mobile, 'mobile-10-film-log');
    await mobileDialog.getByRole('button', { name: '关闭', exact: true }).click();

    await mobile.getByLabel('搜索任务').fill('处理中封面');
    await mobile.getByLabel('搜索任务').press('Enter');
    const mobileRunningCard = mobile.locator('.scrape-tasks > li[data-task-id="preview-running-cover"]');
    await mobileRunningCard.waitFor();
    await mobileRunningCard.getByRole('button', { name: '影片详情', exact: true }).click();
    const mobileRunningDialog = mobile.locator('dialog[open]').first();
    await mobileRunningDialog.getByRole('heading', { name: '影片详情', exact: true }).waitFor();
    await mobileRunningDialog.locator('.task-cover.is-missing').waitFor();
    assert.match(await mobileRunningDialog.locator('.task-cover').innerText(), /等待封面/);
    assert.equal(await mobileRunningDialog.locator('.task-cover img').count(), 0, 'mobile running task hides fanart.jpg');
    await shot(mobile, 'mobile-16-running-cover-placeholder');
    await mobileRunningDialog.getByRole('button', { name: '关闭', exact: true }).click();

    await mobile.getByLabel('搜索任务').fill('处理中海报');
    await mobile.getByLabel('搜索任务').press('Enter');
    const mobileRunningPosterCard = mobile.locator('.scrape-tasks > li[data-task-id="preview-running-poster"]');
    await mobileRunningPosterCard.waitFor();
    await mobileRunningPosterCard.getByRole('button', { name: '影片详情', exact: true }).click();
    const mobileRunningPosterDialog = mobile.locator('dialog[open]').first();
    await decoded(mobile, mobileRunningPosterDialog.locator('.task-cover img'));
    assert.equal(await mobileRunningPosterDialog.locator('.task-cover img').evaluate(image => `${image.naturalWidth}x${image.naturalHeight}`), '420x600');
    const mobileRunningCover = await mobile.request.get(`${live.url}/api/tasks/preview-running-poster/cover/0`);
    assert.equal(sha256(await mobileRunningCover.body()), (await artworkHashes(live.fixture, 'DEMO-RUNNING-POSTER'))['poster.jpg'],
      'mobile running cover is the generated poster');
    await shot(mobile, 'mobile-17-running-poster');
    await mobileRunningPosterDialog.getByRole('button', { name: '关闭', exact: true }).click();
    await mobile.getByLabel('搜索任务').fill('海岸放映室');
    await mobile.getByLabel('搜索任务').press('Enter');
    await mobile.locator('.scrape-tasks > li').first().waitFor();

    await mobile.getByRole('switch', { name: '隐私模式' }).check();
    await mobile.locator('.scrape-tasks > li').first().getByRole('button', { name: '影片详情', exact: true }).click();
    const mobilePrivateDialog = mobile.locator('dialog[open]').first();
    await mobilePrivateDialog.waitFor();
    await decoded(mobile, mobilePrivateDialog.locator('.task-cover img'));
    assert.match(await mobilePrivateDialog.locator('.task-cover img').evaluate(element => getComputedStyle(element).filter), /blur\(18px\)/);
    await shot(mobile, 'mobile-11-film-privacy');
    await mobilePrivateDialog.getByRole('button', { name: '关闭', exact: true }).click();
    await mobile.getByRole('switch', { name: '隐私模式' }).uncheck();
    await mobile.locator('.scrape-tasks > li').first().getByRole('button', { name: '影片详情', exact: true }).click();
    const mobileRestoredDialog = mobile.locator('dialog[open]').first();
    await mobileRestoredDialog.waitFor();
    await decoded(mobile, mobileRestoredDialog.locator('.task-cover img'));
    assert.equal(await mobileRestoredDialog.locator('.task-cover img').evaluate(element => getComputedStyle(element).filter), 'none', 'mobile privacy off restores the task cover');
    await mobileRestoredDialog.getByRole('button', { name: '关闭', exact: true }).click();
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile detail overflow');

    await mobile.getByLabel('源路径').fill(`${live.fixture}/empty`);
    const mobileSubmitted = mobile.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks' && response.request().method() === 'POST');
    await mobile.getByRole('button', { name: '智能刮削', exact: true }).click();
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
    assert.equal(await mobile.getByLabel('源路径').inputValue(), `${live.fixture}/empty`);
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
