const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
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

    // Film detail modal, cover decode, stills lightbox.
    await page.getByLabel('搜索任务').fill('DEMO-001');
    await page.getByLabel('搜索任务').press('Enter');
    const card = page.locator('.scrape-tasks > li').first();
    await card.waitFor();
    await card.getByRole('button', { name: '影片详情', exact: true }).click();
    const dialog = page.locator('dialog[open]').first();
    await dialog.waitFor();
    await decoded(page, dialog.locator('.task-cover img'));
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
    await dialog.getByRole('button', { name: '关闭', exact: true }).click();

    // Stop and retry still work through the queue actions.
    await page.route('**/api/tasks/preview-scan-running/cancel', route => route.fulfill({ status: 200, contentType: 'application/json', body: '{"ok":true}' }));
    await page.route('**/api/tasks/retry-batch', route => route.fulfill({ status: 202, contentType: 'application/json', body: '{"tasks":[],"count":1,"skipped":[]}' }));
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
    const submitted = page.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks' && response.request().method() === 'POST');
    await page.getByRole('button', { name: '提交扫描', exact: true }).click();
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
    const scanDialog = page.locator('dialog[open]').filter({ hasText: '扫描判断' });
    await scanDialog.waitFor();
    await scanDialog.getByRole('button', { name: '关闭', exact: true }).click();

    const submitPost = route => route.request().method() === 'POST'
      ? route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ tasks: [accepted], reused: true }) })
      : route.continue();
    await page.route('**/api/tasks', submitPost);
    await page.getByRole('button', { name: '提交扫描', exact: true }).click();
    await page.getByText(/同范围已有扫描/).waitFor();
    assert.match(await createdRow.innerText(), /本次扫描/);
    await page.unroute('**/api/tasks');

    await page.route('**/api/tasks', route => route.request().method() === 'POST'
      ? route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ tasks: [accepted], stopping: true }) })
      : route.continue());
    await page.getByRole('button', { name: '提交扫描', exact: true }).click();
    await page.getByText('原扫描正在退出，本次没有创建新任务。请稍后重新提交。').waitFor();
    assert.equal(await page.locator('.scrape-tasks > li[data-focus="true"]').count(), 0);
    assert.equal(await page.locator('.scan-feedback').count(), 0);
    await page.unroute('**/api/tasks');

    await page.getByRole('navigation', { name: '刮削模块' }).getByRole('link', { name: '刮削预设', exact: true }).click();
    await page.getByRole('heading', { name: '刮削预设', exact: true }).waitFor();
    await page.getByRole('navigation', { name: '刮削模块' }).getByRole('link', { name: '工作台', exact: true }).click();
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 1440);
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
    await mobile.getByLabel('搜索任务').fill('DEMO-001');
    await mobile.getByLabel('搜索任务').press('Enter');
    await mobile.locator('.scrape-tasks > li').first().getByRole('button', { name: '影片详情', exact: true }).click();
    const mobileDialog = mobile.locator('dialog[open]').first();
    await mobileDialog.waitFor();
    await decoded(mobile, mobileDialog.locator('.task-cover img'));
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile detail overflow');
    await mobileDialog.getByRole('button', { name: '关闭', exact: true }).click();

    await mobile.getByLabel('源路径').fill(`${live.fixture}/empty`);
    const mobileSubmitted = mobile.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks' && response.request().method() === 'POST');
    await mobile.getByRole('button', { name: '提交扫描', exact: true }).click();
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
    await mobile.close();
    console.log('mobile: stack order, workspace and detail overflow passed');
  } finally {
    await browser.close();
    live.stop();
    for (const id of createdIds) await fetch(`${live.url}/api/tasks/${id}`, { method: 'DELETE' }).catch(() => undefined);
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
