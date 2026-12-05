const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_WORKBENCH_LAYOUT_SCREENSHOTS && path.resolve(root, process.env.NEXT_WORKBENCH_LAYOUT_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const password = 'javsp-local-preview';

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port)],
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
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) { child.kill(); throw error; }
}


const pause = ms => new Promise(resolve => setTimeout(resolve, ms));

function mockedScan(id, status, inputDirectory, overrides = {}) {
  return {
    id, task_type: 'scan', status, name: `扫描：${id}`, file_name: `扫描：${id}`,
    input_directory: inputDirectory, preset_id: 'default', preset_name: '默认配置',
    created_at: new Date().toISOString(), finished_at: status === 'succeeded' ? new Date().toISOString() : null,
    scan: { discovered_files: 0, created_tasks: 0, skipped_active: 0, message: '等待后台扫描' },
    log_tail: ['已接收扫描请求，等待后台读取目录或所选文件'], ...overrides,
  };
}

function sendJson(route, status, body) {
  return route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
}

async function openScrape(page, live) {
  await page.goto(`${live.url}/#/scrape?tab=tasks`);
  await page.reload();
  await page.getByRole('heading', { name: '任务与进度', exact: true }).waitFor();
  await page.locator('.scrape-tasks > li').first().waitFor();
}

async function verifySubmission(page, live, size, shot) {
  const statusRequests = [];
  await page.route('**/api/scrape-status', route => {
    statusRequests.push(route.request().url());
    return sendJson(route, 500, { detail: '默认流程不得检查路径' });
  });

  // Slow scan: one POST, card and detail keep tracking the returned id, list keeps filters and page.
  let posts = 0;
  let details = 0;
  await page.route('**/api/tasks**', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (request.method() === 'POST' && url.pathname === '/api/tasks') {
      posts += 1;
      const body = JSON.parse(request.postData() || '{}');
      await pause(100);
      return sendJson(route, 202, { tasks: [mockedScan('scan-slow', 'queued', body.input_directory)], count: 1, scan: true });
    }
    if (request.method() === 'GET' && url.pathname === '/api/tasks/scan-slow') {
      details += 1;
      await pause(280);
      const done = details >= 3;
      const count = 10 + details * 5;
      return sendJson(route, 200, mockedScan('scan-slow', done ? 'succeeded' : 'running', `${live.fixture}/media/DEMO-002`, {
        scan: {
          discovered_files: 4, created_tasks: done ? 2 : 0, skipped_active: done ? 1 : 0,
          message: done ? '扫描完成，已创建 2 个处理任务' : `正在检查影片 ${details}/6`,
          decisions: done ? [{ path: `${live.fixture}/incoming/DEMO-099.mp4`, name: 'DEMO-099.mp4', state: 'review', label: '待检查', reason: 'NFO 影片标识与视频文件名冲突' }] : [],
          decisions_total: done ? 1 : 0,
        },
        log_tail: Array.from({ length: count }, (_, index) => `[] 扫描日志 ${index} ${'x'.repeat(60)}`),
      }));
    }
    return route.continue();
  });
  await openScrape(page, live);
  await page.locator('.filter-bar select').selectOption('succeeded');
  await page.locator('.scrape-tasks > li').first().waitFor();
  await page.getByRole('button', { name: '下一页', exact: true }).click();
  await page.getByText(/第 13–/).waitFor();
  const paging = await page.locator('.scrape-pagination small').innerText();
  await page.getByLabel('源路径').fill(`${live.fixture}/media/DEMO-002`);
  const started = Date.now();
  await page.getByRole('button', { name: '提交扫描', exact: true }).dblclick();
  await page.locator('.scan-feedback[data-task-id="scan-slow"]').waitFor();
  const cardMs = Date.now() - started;
  assert.equal(posts, 1, 'double click submits exactly one scan');
  assert.equal(await page.locator('.scan-feedback').getAttribute('data-task-id'), 'scan-slow');
  assert.match(await page.locator('.scan-feedback').innerText(), /scan-slow/);
  assert.equal(new URL(page.url()).hash, '#/scrape?tab=tasks');
  assert.equal(await page.locator('.filter-bar select').inputValue(), 'succeeded');
  assert.equal(await page.locator('.scrape-pagination small').innerText(), paging, 'submission keeps filter and page');
  await page.locator('#workbench-task-detail').waitFor();
  await page.getByRole('region', { name: '本次扫描' }).scrollIntoViewIfNeeded();
  await shot('02-workbench-scan');
  await page.locator('.scan-feedback .chip').filter({ hasText: '已完成' }).waitFor({ timeout: 12000 });
  const completedMs = Date.now() - started;
  assert.match(await page.locator('.scan-feedback').innerText(), /扫描完成，已创建 2 个处理任务/);
  assert.match(await page.locator('#workbench-task-detail').innerText(), /扫描判断/);
  assert.equal(await page.locator('.scrape-pagination small').innerText(), paging, 'completion keeps filter and page');
  console.log(`${size}: ${cardMs}ms to scan card, ${completedMs}ms to background completion`);
  await page.getByRole('link', { name: '打开独立详情页', exact: true }).click();
  await page.waitForURL(/#\/task\/scan-slow/);
  await page.getByRole('heading', { name: '整理任务', exact: true }).waitFor();
  await page.goBack();
  await page.getByRole('heading', { name: '任务与进度', exact: true }).waitFor();
  await page.unroute('**/api/tasks**');

  // Stop, retry and log auto-follow on a running scan.
  let stopPosts = 0;
  let cancelled = false;
  let retryBody;
  let stopDetails = 0;
  await page.route('**/api/tasks**', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (request.method() === 'POST' && url.pathname === '/api/tasks') {
      stopPosts += 1;
      const body = JSON.parse(request.postData() || '{}');
      return sendJson(route, 202, { tasks: [mockedScan('scan-stop', 'queued', body.input_directory)], count: 1, scan: true });
    }
    if (request.method() === 'POST' && url.pathname === '/api/tasks/scan-stop/cancel') {
      cancelled = true;
      return sendJson(route, 200, { ok: true });
    }
    if (request.method() === 'POST' && url.pathname === '/api/tasks/retry-batch') {
      retryBody = JSON.parse(request.postData() || '{}');
      return sendJson(route, 202, { tasks: [mockedScan('scan-retry', 'queued', '/retry')], count: 1, skipped: [], scan: true });
    }
    if (request.method() === 'GET' && url.pathname === '/api/tasks/scan-stop') {
      stopDetails += 1;
      const count = 12 + stopDetails * 8;
      return sendJson(route, 200, mockedScan('scan-stop', cancelled ? 'cancelled' : 'running', `${live.fixture}/media/DEMO-002`, {
        scan: { discovered_files: 8, created_tasks: cancelled ? 0 : 1, skipped_active: 0, message: cancelled ? '已请求停止' : '正在检查影片 3/8' },
        log_tail: Array.from({ length: count }, (_, index) => `[] 实时日志 ${index} ${'y'.repeat(60)}`),
      }));
    }
    return route.continue();
  });
  await openScrape(page, live);
  await page.getByLabel('源路径').fill(`${live.fixture}/media/DEMO-002`);
  await page.getByRole('button', { name: '提交扫描', exact: true }).click();
  await page.locator('.scan-feedback[data-task-id="scan-stop"]').waitFor();
  await page.locator('#workbench-task-detail').waitFor();
  const detail = page.getByRole('region', { name: '任务详情' });
  const log = detail.getByLabel('当前任务日志');
  await page.waitForFunction(() => (document.querySelector('.task-log')?.textContent || '').split('\n').length >= 12);
  const refresh = detail.getByRole('button', { name: '刷新任务', exact: true });
  await log.evaluate(element => { element.scrollTop = 0; });
  await refresh.click();
  await page.waitForFunction(() => (document.querySelector('.task-log')?.textContent || '').split('\n').length >= 20);
  assert.equal(await log.evaluate(element => element.scrollTop), 0, 'reading older logs keeps position');
  await log.evaluate(element => { element.scrollTop = element.scrollHeight; });
  await refresh.click();
  await page.waitForFunction(() => (document.querySelector('.task-log')?.textContent || '').split('\n').length >= 28);
  const atBottom = await log.evaluate(element => ({ top: element.scrollTop, height: element.scrollHeight, client: element.clientHeight }));
  assert.ok(atBottom.top >= atBottom.height - atBottom.client - 2, 'log keeps following at the bottom');
  await detail.getByRole('button', { name: '停止任务', exact: true }).click();
  await page.getByText('已请求停止任务，等待后台退出。').waitFor();
  await page.locator('.scan-feedback .chip').filter({ hasText: '已取消' }).waitFor({ timeout: 8000 });
  await detail.getByRole('button', { name: '重试任务', exact: true }).click();
  await page.getByText('已提交重试，新的扫描任务会出现在列表中。').waitFor();
  assert.deepEqual(retryBody.ids, ['scan-stop']);
  assert.equal(new URL(page.url()).hash, '#/scrape?tab=tasks');
  assert.equal(stopPosts, 1);
  await shot('02b-workbench-stop');
  await page.unroute('**/api/tasks**');

  // Reused: same range already has a scan; the card tracks the original id.
  await page.route('**/api/tasks**', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (request.method() === 'POST' && url.pathname === '/api/tasks') {
      const body = JSON.parse(request.postData() || '{}');
      return sendJson(route, 202, { tasks: [mockedScan('scan-original', 'running', body.input_directory)], count: 1, scan: true, reused: true });
    }
    if (request.method() === 'GET' && url.pathname === '/api/tasks/scan-original') {
      return sendJson(route, 200, mockedScan('scan-original', 'running', `${live.fixture}/media/DEMO-002`, {
        scan: { discovered_files: 3, created_tasks: 1, skipped_active: 0, message: '正在检查影片 2/3' }, log_tail: ['[] 原扫描仍在运行'],
      }));
    }
    return route.continue();
  });
  await openScrape(page, live);
  await page.getByLabel('源路径').fill(`${live.fixture}/media/DEMO-002`);
  await page.getByRole('button', { name: '提交扫描', exact: true }).click();
  await page.locator('.scan-feedback[data-task-id="scan-original"]').waitFor();
  assert.match(await page.locator('.scan-feedback').innerText(), /同范围已有扫描/);
  assert.equal(await page.locator('.scan-feedback').getAttribute('data-task-id'), 'scan-original');
  await page.locator('#workbench-task-detail').waitFor();
  await page.unroute('**/api/tasks**');

  // Stopping: the original scan is exiting; this submission created nothing.
  await page.route('**/api/tasks**', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (request.method() === 'POST' && url.pathname === '/api/tasks') {
      const body = JSON.parse(request.postData() || '{}');
      return sendJson(route, 202, { tasks: [mockedScan('scan-stopping', 'cancelled', body.input_directory)], count: 1, scan: true, stopping: true });
    }
    if (request.method() === 'GET' && url.pathname === '/api/tasks/scan-stopping') {
      return sendJson(route, 200, mockedScan('scan-stopping', 'cancelled', `${live.fixture}/media/DEMO-002`));
    }
    return route.continue();
  });
  await openScrape(page, live);
  await page.getByLabel('源路径').fill(`${live.fixture}/media/DEMO-002`);
  await page.getByRole('button', { name: '提交扫描', exact: true }).click();
  await page.locator('.scan-feedback[data-task-id="scan-stopping"]').waitFor();
  assert.match(await page.locator('.scan-feedback').innerText(), /原扫描正在退出，本次没有创建新任务/);
  assert.equal(await page.locator('#workbench-task-detail').count(), 0);
  await page.unroute('**/api/tasks**');

  // Backend failure surfaces on the card and detail.
  await page.route('**/api/tasks**', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (request.method() === 'POST' && url.pathname === '/api/tasks') {
      const body = JSON.parse(request.postData() || '{}');
      return sendJson(route, 202, { tasks: [mockedScan('scan-fail', 'queued', body.input_directory)], count: 1, scan: true });
    }
    if (request.method() === 'GET' && url.pathname === '/api/tasks/scan-fail') {
      return sendJson(route, 200, mockedScan('scan-fail', 'failed', `${live.fixture}/media/DEMO-002`, {
        error: '扫描失败：无法读取输入目录: mount offline',
        scan: { discovered_files: 0, created_tasks: 0, skipped_active: 0, message: '扫描失败：无法读取输入目录: mount offline' },
        log_tail: ['[] 读取目录失败'],
      }));
    }
    return route.continue();
  });
  await openScrape(page, live);
  await page.getByLabel('源路径').fill(`${live.fixture}/media/DEMO-002`);
  await page.getByRole('button', { name: '提交扫描', exact: true }).click();
  await page.locator('.scan-feedback[data-task-id="scan-fail"]').waitFor();
  await page.locator('.scan-feedback .chip').filter({ hasText: '失败' }).waitFor({ timeout: 8000 });
  assert.match(await page.locator('.scan-feedback').innerText(), /mount offline/);
  assert.match(await page.locator('#workbench-task-detail').innerText(), /mount offline/);
  await page.unroute('**/api/tasks**');

  // Submit failure stays on the workbench form with a retry reason.
  await page.route('**/api/tasks**', route => {
    const request = route.request();
    if (request.method() === 'POST' && new URL(request.url()).pathname === '/api/tasks') {
      return sendJson(route, 500, { detail: '提交失败：服务暂不可用' });
    }
    return route.continue();
  });
  await openScrape(page, live);
  await page.getByLabel('源路径').fill(`${live.fixture}/media/DEMO-002`);
  await page.getByRole('button', { name: '提交扫描', exact: true }).click();
  await page.locator('.organize-form .error-text').waitFor();
  assert.match(await page.locator('.organize-form .error-text').innerText(), /提交失败：服务暂不可用/);
  assert.equal(await page.locator('.scan-feedback').count(), 0);
  assert.equal(new URL(page.url()).hash, '#/scrape?tab=tasks');
  await page.unroute('**/api/tasks**');

  // Forced rescan: one explicit confirmation, no scrape-status, backend guard reason on the card.
  let forcedPosts = 0;
  let forcedBody;
  await page.route('**/api/tasks**', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (request.method() === 'POST' && url.pathname === '/api/tasks') {
      forcedPosts += 1;
      forcedBody = JSON.parse(request.postData() || '{}');
      return sendJson(route, 202, { tasks: [mockedScan('scan-guard', 'queued', forcedBody.input_directory)], count: 1, scan: true });
    }
    if (request.method() === 'GET' && url.pathname === '/api/tasks/scan-guard') {
      const error = '扫描失败：强制重刮已终止：1 组影片需要人工确认（待检查）。DEMO-099.mp4：NFO 影片标识与视频文件名冲突。未创建子任务。';
      return sendJson(route, 200, mockedScan('scan-guard', 'failed', `${live.fixture}/incoming`, {
        error, scan: { discovered_files: 1, created_tasks: 0, skipped_active: 0, message: error }, log_tail: [error],
      }));
    }
    return route.continue();
  });
  await openScrape(page, live);
  await page.getByLabel('源路径').fill(`${live.fixture}/incoming`);
  await page.getByLabel('智能增量 · 保留已完成资料，优先补全').uncheck();
  await page.getByRole('button', { name: '提交扫描', exact: true }).click();
  const dialog = page.getByRole('dialog');
  await dialog.waitFor();
  assert.match(await dialog.innerText(), /确认强制重刮/);
  assert.match(await dialog.innerText(), /incoming/);
  assert.match(await dialog.innerText(), /默认配置/);
  assert.equal(forcedPosts, 0, 'forced rescan waits for confirmation');
  await dialog.getByRole('button', { name: '确认强制重刮', exact: true }).click();
  await page.locator('.scan-feedback[data-task-id="scan-guard"]').waitFor();
  assert.equal(forcedPosts, 1);
  assert.equal(forcedBody.skip_scraped, false);
  await page.locator('.scan-feedback .chip').filter({ hasText: '失败' }).waitFor({ timeout: 8000 });
  assert.match(await page.locator('.scan-feedback').innerText(), /强制重刮已终止/);
  await page.unroute('**/api/tasks**');

  // Slow response for the previous task must not overwrite the newly selected task.
  await openScrape(page, live);
  const rows = page.locator('.scrape-tasks > li');
  const ids = await rows.evaluateAll(nodes => nodes.slice(0, 2).map(node => {
    const href = node.querySelector('.scrape-task-main > a')?.getAttribute('href') || '';
    return decodeURIComponent(href.split('/task/')[1] || '');
  }));
  await page.route(`**/api/tasks/${ids[0]}`, async route => {
    await pause(900);
    return route.continue();
  });
  await rows.nth(0).getByRole('button', { name: '查看详情', exact: true }).click();
  await rows.nth(1).getByRole('button', { name: '查看详情', exact: true }).click();
  const currentHeading = page.locator('#workbench-task-detail h2').first();
  await page.waitForFunction(() => {
    const text = document.querySelector('#workbench-task-detail h2')?.textContent || '';
    return text && text !== '正在读取任务';
  });
  const heading = await currentHeading.innerText();
  await pause(1200);
  assert.equal(await currentHeading.innerText(), heading, 'slow previous task does not replace the current detail');
  assert.equal(new URL(page.url()).hash, '#/scrape?tab=tasks');
  await page.unroute(`**/api/tasks/${ids[0]}`);
  assert.deepEqual(statusRequests, [], 'default and forced submissions never call /api/scrape-status');
  console.log(`${size}: direct submission, in-place card/detail, switching, stop/retry, reused/stopping/failure and forced guard passed`);
}

async function verify(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const heading = name => page.getByRole('heading', { name, exact: true }).first();
  const tabs = () => page.getByRole('navigation', { name: '刮削模块' });
  const hash = () => new URL(page.url()).hash;
  async function activeTab(label) {
    assert.equal(await tabs().getByRole('link', { name: label, exact: true }).getAttribute('aria-current'), 'page');
  }
  async function shot(name) {
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows ${size}`);
    if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
  }
  async function login(username) {
    await page.goto(`${live.url}/`);
    await page.getByLabel('用户名').fill(username);
    await page.getByLabel('密码').fill(password);
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await heading('影片库').waitFor();
  }

  try {
    await login('preview-admin');
    for (const [route, title, expected, active] of [
      ['/presets', '刮削预设', '#/presets', '刮削预设'],
      ['/crawlers', '资料来源', '#/crawlers', '资料来源'],
      ['/scrape?tab=tasks', '任务与进度', '#/scrape?tab=tasks', '工作台'],
    ]) {
      await page.goto(live.url + route);
      await heading('整理与刮削').waitFor();
      await heading(title).waitFor();
      assert.equal(hash(), expected, `${route} boots the React page at ${expected}`);
      assert.equal(await tabs().getByRole('link').count(), 3);
      await activeTab(active);
    }
    const classic = await page.request.get(`${live.url}/classic`);
    assert.match(await classic.text(), /location\.replace\('\/#'/);
    assert.doesNotMatch(await classic.text(), /data-view="scrape"/);
    assert.equal((await page.request.get(`${live.url}/api/not-a-route`)).status(), 404);
    assert.equal((await page.request.get(`${live.url}/assets/next/app.js`)).status(), 200);

    await page.goto(`${live.url}/#/scrape`);
    await heading('整理与刮削').waitFor();
    await page.getByRole('heading', { name: '新建扫描', exact: true }).waitFor();
    const sections = await page.locator('.workbench-section').evaluateAll(nodes => nodes.map(node => node.id));
    assert.deepEqual(sections, ['workbench-new', 'workbench-schedule', 'workbench-tasks']);
    assert.equal(await page.getByRole('region', { name: '刮削预设' }).count(), 0);
    assert.equal(await page.getByRole('region', { name: '资料来源' }).count(), 0);
    assert.equal(await tabs().getByRole('link').count(), 3);
    await activeTab('工作台');

    const layout = await page.evaluate(() => {
      const box = id => {
        const rect = document.getElementById(id).getBoundingClientRect();
        return { top: rect.top, left: rect.left, right: rect.right, bottom: rect.bottom, width: rect.width, height: rect.height };
      };
      return { next: box('workbench-new'), schedule: box('workbench-schedule'), tasks: box('workbench-tasks') };
    });
    if (viewport.width >= 1100) {
      assert.ok(Math.abs(layout.next.top - layout.schedule.top) < 2, 'new/check and schedule share the first row');
      assert.ok(layout.schedule.left > layout.next.left + layout.next.width - 2, 'schedule sits to the right of new/check');
      assert.ok(Math.abs(layout.tasks.left - layout.next.left) < 2, 'tasks start at the content edge');
      assert.ok(Math.abs(layout.tasks.right - layout.schedule.right) < 2, 'tasks span the full workbench width');
      assert.ok(layout.tasks.top >= Math.max(layout.next.bottom, layout.schedule.bottom) - 1, 'tasks sit below both first-row sections');
    } else {
      assert.ok(Math.abs(layout.next.left - layout.schedule.left) < 2, 'new/check and schedule stack in one column');
      assert.ok(Math.abs(layout.schedule.left - layout.tasks.left) < 2, 'tasks stack in the same column');
      assert.ok(layout.next.top < layout.schedule.top && layout.schedule.top < layout.tasks.top, 'single-column order is new, schedule, tasks');
    }
    await page.evaluate(() => window.scrollTo(0, 0));
    await shot('01-workbench-layout');

    await verifySubmission(page, live, size, shot);

    await page.evaluate(() => window.scrollTo(0, 0));
    const chrome = await page.locator('.page-heading').first().elementHandle();
    await tabs().getByRole('link', { name: '刮削预设', exact: true }).click();
    await heading('整理与刮削').waitFor();
    await heading('刮削预设').waitFor();
    assert.equal(hash(), '#/presets');
    assert.equal(await chrome.evaluate(node => node.isConnected && document.querySelector('.page-heading') === node), true,
      'title and tab bar stay mounted while the content switches');
    await activeTab('刮削预设');
    await page.getByLabel('预设名称').waitFor();
    await shot('03-presets');
    await tabs().getByRole('link', { name: '工作台', exact: true }).click();
    await page.getByRole('heading', { name: '新建扫描', exact: true }).waitFor();
    assert.equal(hash(), '#/scrape');

    await tabs().getByRole('link', { name: '刮削预设', exact: true }).click();
    await heading('刮削预设').waitFor();
    await page.goBack();
    await page.getByRole('heading', { name: '新建扫描', exact: true }).waitFor();

    await tabs().getByRole('link', { name: '资料来源', exact: true }).click();
    await heading('整理与刮削').waitFor();
    await heading('资料来源').waitFor();
    assert.equal(hash(), '#/crawlers');
    await activeTab('资料来源');
    await page.getByRole('button', { name: '新建自定义爬虫', exact: true }).waitFor();
    await shot('04-sources');
    await tabs().getByRole('link', { name: '工作台', exact: true }).click();
    await page.getByRole('heading', { name: '新建扫描', exact: true }).waitFor();

    for (const [route, title, expected] of [
      ['#presets', '刮削预设', '#presets'],
      ['#crawler-config', '资料来源', '#/crawlers'],
      ['#auto-scrape', '定时同步', '#/scrape?tab=automation'],
      ['#scrape', '整理与刮削', '#scrape'],
      ['#tasks', '任务与进度', '#/scrape?tab=tasks'],
      ['#/scrape?tab=presets', '刮削预设', '#/presets'],
      ['#/scrape?tab=crawlers', '资料来源', '#/crawlers'],
      ['#/crawler-config', '资料来源', '#/crawlers'],
      ['#/auto-scrape', '定时同步', '#/scrape?tab=automation'],
      ['#/scrape?tab=tasks', '任务与进度', '#/scrape?tab=tasks'],
    ]) {
      await page.goto(`${live.url}/${route}`);
      await heading('整理与刮削').waitFor();
      await heading(title).waitFor();
      assert.equal(hash(), expected, `${route} redirects to ${expected}`);
    }

    const ruleName = `布局验证 ${size} ${Date.now()}`;
    await page.goto(`${live.url}/#/scrape?tab=automation`);
    await heading('定时同步').waitFor();
    const schedule = page.getByRole('region', { name: '定时同步' }).last();
    await page.getByRole('button', { name: '新建定时规则', exact: true }).click();
    await schedule.getByLabel('规则名称').fill(ruleName);
    await schedule.getByLabel('扫描目录').fill(path.join(live.fixture, 'media'));
    await page.getByRole('button', { name: '保存规则', exact: true }).click();
    await page.getByText('定时同步规则已保存。').waitFor();
    await page.getByRole('button', { name: new RegExp(ruleName) }).waitFor();
    await schedule.scrollIntoViewIfNeeded();
    await shot('05-workbench-schedule');
    await page.getByRole('button', { name: new RegExp(ruleName) }).click();
    await page.getByRole('button', { name: '删除规则', exact: true }).click();
    await page.getByRole('button', { name: '确认删除', exact: true }).click();
    await page.getByRole('button', { name: new RegExp(ruleName) }).waitFor({ state: 'detached' });

    await page.goto(`${live.url}/#/scrape?tab=tasks`);
    await heading('任务与进度').waitFor();
    await page.locator('.scrape-tasks li').first().waitFor();
    assert.ok(await page.locator('.scrape-progress').count() > 0);
    await page.locator('#workbench-tasks').scrollIntoViewIfNeeded();
    await shot('06-workbench-tasks');

    await page.context().clearCookies();
    await login('preview');
    await page.goto(`${live.url}/#/scrape`);
    await heading('整理与刮削').waitFor();
    assert.equal(await tabs().getByRole('link').count(), 2);
    assert.equal(await tabs().getByRole('link', { name: '资料来源', exact: true }).count(), 0);
    assert.equal(await page.locator('#workbench-schedule').count(), 0);
    await page.goto(`${live.url}/#/crawlers`);
    await heading('整理与刮削').waitFor();
    await heading('权限不足').waitFor();
    await page.goto(`${live.url}/#/presets`);
    await heading('整理与刮削').waitFor();
    await heading('刮削预设').waitFor();
    assert.equal(await page.getByRole('button', { name: '保存预设', exact: true }).count(), 0);

    assert.deepEqual(errors, []);
    console.log(`${size}: shared chrome, responsive workbench layout, tab switching, legacy routes and operator permissions passed`);
  } finally {
    await page.close();
  }
}

async function verifyBreakpoint(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1100, height: 800 } });
  page.setDefaultTimeout(8000);
  const heading = name => page.getByRole('heading', { name, exact: true }).first();
  const boxes = () => page.evaluate(() => {
    const box = id => {
      const rect = document.getElementById(id).getBoundingClientRect();
      return { top: rect.top, left: rect.left, right: rect.right, bottom: rect.bottom, width: rect.width };
    };
    return { next: box('workbench-new'), schedule: box('workbench-schedule'), tasks: box('workbench-tasks') };
  });
  try {
    await page.goto(`${live.url}/`);
    await page.getByLabel('用户名').fill('preview-admin');
    await page.getByLabel('密码').fill(password);
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await heading('影片库').waitFor();
    await page.goto(`${live.url}/#/scrape`);
    await heading('整理与刮削').waitFor();
    await page.getByRole('heading', { name: '新建扫描', exact: true }).waitFor();
    await page.waitForFunction(() => getComputedStyle(document.querySelector('.workbench-page')).gridTemplateColumns.split(' ').length === 2);
    const wide = await boxes();
    assert.ok(Math.abs(wide.next.top - wide.schedule.top) < 2, '1100px keeps the two first-row sections side by side');
    assert.ok(Math.abs(wide.tasks.left - wide.next.left) < 2 && Math.abs(wide.tasks.right - wide.schedule.right) < 2, '1100px tasks span the full width');

    await page.setViewportSize({ width: 1099, height: 800 });
    await page.waitForFunction(() => getComputedStyle(document.querySelector('.workbench-page')).gridTemplateColumns.split(' ').length === 1);
    const narrow = await boxes();
    assert.ok(Math.abs(narrow.next.left - narrow.schedule.left) < 2 && Math.abs(narrow.schedule.left - narrow.tasks.left) < 2, '1099px collapses to one column');
    assert.ok(narrow.next.top < narrow.schedule.top && narrow.schedule.top < narrow.tasks.top, '1099px keeps new, schedule, tasks order');
    console.log('1100/1099: workbench breakpoint passed');
  } finally {
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_WORKBENCH_LAYOUT_PORT || 18996);
  const live = await start(port);
  let browser;
  try {
    browser = await chromium.launch();
    await verify(browser, live, 'desktop', sizing.desktop);
    await verify(browser, live, 'mobile', sizing.mobile);
    await verifyBreakpoint(browser, live);
  } finally {
    await browser?.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
