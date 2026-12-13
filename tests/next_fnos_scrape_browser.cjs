const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { once } = require('node:events');
const { copyFile, mkdir, mkdtemp, readFile, readdir, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const path = require('node:path');
const { DatabaseSync } = require('node:sqlite');
const { pathToFileURL } = require('node:url');
const { setTimeout: delay } = require('node:timers/promises');
const { chromium } = require('../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const frontend = path.join(root, 'frontend');
const screenshots = process.env.NEXT_FNOS_SCRAPE_SCREENSHOTS;
const entry = '/tests/fnos-scrape-preview.html';
const dimensions = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

async function startFixture(empty = false) {
  const folder = await mkdtemp(path.join(tmpdir(), 'javsp-fnos-scrape-'));
  const child = spawn(process.env.PYTHON || 'python', ['tests/next_fnos_scrape_fixture.py', folder, ...(empty ? ['--empty'] : [])],
    { cwd: root, stdio: ['ignore', 'pipe', 'inherit'] });
  const exited = once(child, 'close');
  async function stop() {
    child.kill();
    await exited.catch(() => undefined);
    await rm(folder, { recursive: true, force: true, maxRetries: 3 });
  }
  let buffer = '';
  let vite;
  try {
    const port = await new Promise((resolve, reject) => {
      const timeout = setTimeout(() => reject(new Error('Fixture did not start')), 12000);
      function ready(error, result) {
        clearTimeout(timeout);
        if (error) reject(error);
        else resolve(result);
      }
      child.once('error', ready);
      child.once('exit', code => ready(new Error(`Fixture exited (${code})`)));
      child.stdout.setEncoding('utf8').on('data', chunk => {
        buffer += chunk;
        const match = buffer.match(/Fixture port: (\d+)\r?\n/);
        if (match) ready(null, Number(match[1]));
      });
    });
    const target = `http://127.0.0.1:${port}`;
    let healthy = false;
    for (let attempt = 0; attempt < 35 && !healthy; attempt++) {
      healthy = await fetch(`${target}/health`).then(response => response.ok).catch(() => false);
      if (!healthy) await delay(100);
    }
    assert(healthy, 'fixture health check');
    const viteModule = require.resolve('vite', { paths: [frontend] });
    const { createServer } = await import(pathToFileURL(viteModule));
    vite = await createServer({ root: frontend, configFile: false, esbuild: { jsx: 'automatic' },
      cacheDir: path.join(folder, 'vite-cache'), optimizeDeps: { entries: [entry.slice(1)] },
      server: { host: '127.0.0.1', port: 0, hmr: false, proxy: { '/api': target } } });
    await vite.listen();
    return { folder, backend: target, url: `http://127.0.0.1:${vite.httpServer.address().port}${entry}`,
      stop: async () => { try { await vite.close(); } finally { await stop(); } } };
  } catch (error) {
    try { await vite?.close(); } finally { await stop(); }
    throw error;
  }
}

async function authenticate(page, fixture, username = 'preview') {
  const response = await page.request.post(new URL('/api/auth/login', fixture.url).href, { data: { username, password: 'javsp-local-preview' } });
  assert.equal(response.status(), 200);
}

function databaseTitle(folder) {
  const db = new DatabaseSync(path.join(folder, 'trimmedia.db'), { readOnly: true });
  try { return db.prepare('SELECT title FROM item').get().title; }
  finally { db.close(); }
}

async function shot(page, size, name) {
  await page.locator('#main-content').press('Control+Home');
  await page.waitForFunction(() => scrollY === 0);
  const { width, height } = dimensions[size];
  assert.deepEqual(await page.evaluate(() => [document.documentElement.scrollWidth, innerHeight]), [width, height], `${size}-${name} viewport`);
  if (screenshots) await page.screenshot({ path: path.join(screenshots, `${size}-${name}.png`), animations: 'disabled' });
}

async function checkEmpty(browser, fixture) {
  const page = await browser.newPage({ viewport: dimensions.mobile });
  const errors = [];
  page.on('pageerror', error => errors.push(error.stack));
  page.setDefaultTimeout(6000);
  try {
    const anonymous = await fetch(`${fixture.backend}/api/fnos-bridge/status`);
    assert.equal(anonymous.status, 401);
    await authenticate(page, fixture);
    const statusRequest = '**/api/fnos-bridge/status';
    await page.route(statusRequest, route => route.fulfill({ status: 503, json: { detail: '同步状态暂不可用' } }));
    await page.goto(`${fixture.url}#/fnos-bridge`);
    await page.getByText('同步状态暂不可用').waitFor();
    assert.equal(await page.getByRole('button', { name: '试运行' }).isDisabled(), true);
    await page.unroute(statusRequest);
    await page.getByRole('button', { name: '重试', exact: true }).click();
    await page.getByText('还没有同步记录。可以先试运行查看匹配关系。').waitFor();
    await page.getByRole('tab', { name: '同步设置', exact: true }).waitFor();
    await page.getByRole('heading', { name: '路径配置与检查', exact: true }).waitFor();
    await page.getByText('未找到', { exact: true }).first().waitFor();
    assert.equal(await page.getByRole('tab', { name: '工具', exact: true }).count(), 0);
    assert.equal(await page.getByRole('button', { name: '影视数据库', exact: true }).count(), 0);
    const tasksRequest = url => url.pathname === '/api/tasks' && url.searchParams.get('view') === 'all';
    await page.route(tasksRequest, route => route.fulfill({ status: 503, json: { detail: '任务暂不可用' } }));
    await page.getByRole('link', { name: '查看刮削任务' }).click();
    await page.waitForURL('**#/scrape');
    await page.getByText('任务暂不可用').waitFor();
    await page.unroute(tasksRequest);
    await page.getByRole('button', { name: '重试', exact: true }).click();
    await page.getByText('暂无刮削任务', { exact: true }).waitFor();
    await page.getByLabel('源路径').fill(path.join(fixture.folder, 'not-mounted'));
    await page.getByRole('button', { name: '智能刮削', exact: true }).click();
    const failedPlan = page.locator('.scrape-tasks > li').filter({ hasText: '智能补漏' }).first();
    await failedPlan.waitFor();
    await failedPlan.getByText('失败', { exact: true }).waitFor();
    assert.match(await failedPlan.innerText(), /输入路径不存在/, 'path failure is reported on the plan row');
    assert.equal(await page.locator('.scrape-tasks > li[data-focus="true"]').filter({ hasText: '扫描：' }).count(), 0, 'path failure creates no scan');
    console.log('空状态、未登录、状态及任务请求失败重试、后台路径失败通过');
    assert.deepEqual(errors, []);
  } finally { await page.close(); }
}

async function verify(browser, fixture, size) {
  const page = await browser.newPage({ viewport: dimensions[size] });
  page.setDefaultTimeout(7000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  try {
    await authenticate(page, fixture, 'preview-admin');
    await page.goto(`${fixture.url}#/fnos-bridge`);
    await page.getByRole('heading', { name: '同步状态', exact: true }).waitFor();
    await page.getByRole('tab', { name: '工具', exact: true }).click();
    await page.getByRole('heading', { name: '影视数据库', exact: true }).waitFor();
    await page.locator('.fnos-database-table tbody tr').first().waitFor();
    await shot(page, size, 'fnos-tools');
    assert.equal(await page.getByRole('heading', { name: '同步状态', exact: true }).count(), 0);
    assert.equal(await page.getByRole('button', { name: /立即同步/ }).isVisible(), true);
    assert.equal(await page.getByRole('button', { name: '全库同步', exact: true }).isVisible(), true);
    await page.getByRole('tab', { name: '同步设置', exact: true }).click();
    await page.getByRole('heading', { name: '同步状态', exact: true }).waitFor();
    await page.getByRole('heading', { name: '当前进度', exact: true }).waitFor();
    await shot(page, size, 'fnos-bridge');
    await page.getByRole('heading', { name: '路径配置与检查', exact: true }).waitFor();
    await page.getByRole('heading', { name: '自动同步', exact: true }).waitFor();
    await page.getByText('已找到', { exact: true }).first().waitFor();
    assert.deepEqual(await page.locator('.fnos-settings h2').allTextContents(), ['路径配置与检查', '自动同步', '缺失简介补同步', '写入与图片']);
    await shot(page, size, 'fnos-settings-tab');
    if (size === 'desktop') {
      await page.getByLabel('定时同步范围', { exact: false }).selectOption('incremental');
      const cron = page.getByLabel('定时规则', { exact: false });
      await cron.fill('invalid cron');
      await page.getByText('有未保存的修改；下面的检查结果仍对应上次保存的设置。').waitFor();
      const save = page.getByRole('button', { name: '保存同步设置' });
      await save.click();
      await page.getByRole('button', { name: '确认保存' }).click();
      await page.getByRole('alert').getByText(/cron 表达式无效/).waitFor();
      assert.equal(await cron.inputValue(), 'invalid cron');
      assert.equal(await page.getByRole('button', { name: '试运行' }).isDisabled(), true);
      await page.getByLabel('常用时间').selectOption('*/30 * * * *');
      assert.equal(await cron.inputValue(), '*/30 * * * *');
      await cron.fill('5 2 29 2 *');
      await page.getByLabel(/启用飞牛定时同步/).check();
      await save.click();
      await page.getByRole('button', { name: '确认保存' }).click();
      await page.getByText('同步设置已保存。').waitFor();
      const persisted = JSON.parse(await readFile(path.join(fixture.folder, 'fnos_bridge.json'), 'utf8'));
      assert.equal(persisted.cron, '5 2 29 2 *');
      assert.equal(persisted.enabled, true);
      await shot(page, size, 'fnos-settings');
      await page.getByRole('button', { name: '全库同步', exact: true }).click();
      await page.getByRole('dialog').getByText('确认全库同步', { exact: true }).waitFor();
      await page.getByRole('dialog').getByRole('button', { name: '取消' }).click();
      const dry = page.getByRole('button', { name: '试运行' });
      const run = page.getByRole('button', { name: '立即同步' });
      await dry.click();
      await page.getByText(/试运行 · 预计更新 1 · 跳过 \d+ · 失败 0/).first().waitFor();
      assert.equal(databaseTitle(fixture.folder), '同步前的资料');
      await run.click();
      await page.getByRole('dialog').getByRole('button', { name: '取消' }).click();
      assert.equal(databaseTitle(fixture.folder), '同步前的资料');
      await run.click();
      await page.getByRole('button', { name: '确认同步' }).click();
      await page.getByText(/正式同步 · 已更新 1 · 跳过 \d+ · 失败 0/).first().waitFor();
      await page.getByRole('heading', { name: '同步记录', exact: true }).evaluate(element => element.scrollIntoView({ block: 'start' }));
      if (size === 'mobile') await page.evaluate(() => scrollBy(0, -60));
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), dimensions[size].width, `${size}-fnos-success overflows`);
      if (screenshots) await page.screenshot({ path: path.join(screenshots, `${size}-fnos-success.png`), animations: 'disabled' });
      assert.equal(databaseTitle(fixture.folder), '海岸放映室');
      assert((await readdir(fixture.folder)).some(name => name.startsWith('trimmedia.db.nfo-bridge-') && name.endsWith('.bak')));
      const filter = page.getByRole('combobox', { name: /显示/ });
      await filter.selectOption('失败');
      await page.getByText('没有符合筛选条件的记录。').waitFor();
      await filter.selectOption('');
      await page.getByText('诊断日志（最近 200 行）', { exact: true }).click();
      await page.getByLabel('飞牛同步日志').filter({ hasText: /同步结束/ }).waitFor();
    }
    if (size === 'mobile') {
      await page.getByLabel('定时规则', { exact: false }).waitFor();
      await shot(page, size, 'fnos-settings');
    }

    await page.getByRole('link', { name: '查看刮削任务' }).click();
    await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
    await page.getByText('目标文件已存在，保留已有文件').waitFor();
    await page.getByRole('heading', { name: '新建刮削', exact: true }).waitFor();
    await shot(page, size, 'scrape');
    const queue = page.getByRole('region', { name: '任务与进度' });
    await queue.getByRole('button', { name: '下一页' }).click();
    await queue.getByText('第 13–24 条', { exact: false }).waitFor();
    if (size === 'mobile') assert(await page.evaluate(() => scrollY > 0), 'narrow viewport scrolls to queue');
    await queue.locator('.scrape-metrics .button').filter({ hasText: '失败' }).click();
    await queue.locator('.scrape-tasks > li[data-task-id="preview-conflict"] a.scrape-task-entry')
      .click({ position: { x: 20, y: 18 } });
    await page.getByRole('alert').getByText('目标文件已存在，保留已有文件').waitFor();
    await page.goto(`${fixture.url}#/task/preview-001`);
    await page.locator('.task-detail').getByText('第 4 张 · 已剔除 · 重复图片').waitFor();
    await page.locator('.task-detail').getByRole('heading', { name: '图片进度' }).scrollIntoViewIfNeeded();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), dimensions[size].width);

    if (size === 'desktop') {
      await page.goto(`${fixture.url}#/scrape`);
      await page.getByRole('button', { name: '选择路径' }).click();
      const picker = page.getByRole('dialog');
      await picker.getByRole('listbox', { name: '目录内容' }).waitFor();
      await picker.getByRole('option').filter({ hasText: 'incoming' }).dblclick();
      await picker.getByRole('option').filter({ hasText: 'DEMO-099.mp4' }).click();
      await picker.getByRole('button', { name: '选择此文件' }).click();
      const source = page.getByLabel('源路径');
      assert.equal(await source.inputValue(), '/incoming/DEMO-099.mp4');
      const media = path.join(fixture.folder, 'media', 'DEMO-004');
      const nfo = path.join(media, 'DEMO-004.nfo');
      const before = await readFile(nfo);
      await copyFile(path.join(media, 'poster.jpg'), path.join(media, 'preview.jpg'));
      await source.fill(path.join(media, 'DEMO-004.mp4'));
      assert.equal(await page.getByText('指定文件清单（可选）', { exact: true }).count(), 0);
      let taskPosts = 0;
      const countTaskPost = request => {
        if (new URL(request.url()).pathname === '/api/tasks' && request.method() === 'POST') taskPosts += 1;
      };
      page.on('request', countTaskPost);
      await page.getByRole('button', { name: '智能刮削', exact: true }).click();
      const planRow = page.locator('.scrape-tasks > li').filter({ hasText: '智能补漏' }).first();
      await planRow.waitFor();
      await planRow.getByText('已完成', { exact: true }).waitFor({ timeout: 15000 });
      assert.match(await planRow.innerText(), /已检查\s*\d+\/\d+/);
      assert.match(await planRow.innerText(), /已创建\s*0/);
      assert.equal(taskPosts, 0, 'complete film is skipped without submitting a scan');
      assert.match(await planRow.innerText(), /智能计划/);
      page.off('request', countTaskPost);
      assert.deepEqual(await readFile(nfo), before);
    }
    assert.deepEqual(errors, []);
    console.log(`${size} ${dimensions[size].width}×${dimensions[size].height} 飞牛同步与刮削通过`);
  } finally { await page.close(); }
}

async function verifyStates(browser, fixture, size) {
  const page = await browser.newPage({ viewport: dimensions[size] });
  page.setDefaultTimeout(7000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  let current;
  let history = { runs: [] };
  await authenticate(page, fixture, 'preview-admin');
  const response = await page.request.get(new URL('/api/fnos-bridge/status', fixture.url).href);
  assert.equal(response.status(), 200);
  const base = await response.json();
  await page.route('**/api/fnos-bridge/status', route => route.fulfill({ json: current }));
  await page.route('**/api/fnos-bridge/history', route => route.fulfill({ json: history }));
  async function load() {
    await page.goto(`${fixture.url}#/fnos-bridge`);
    await page.reload();
    await page.getByRole('heading', { name: '同步状态', exact: true }).waitFor();
  }
  async function stateShot(name, target) {
    await target.evaluate(element => element.scrollIntoView({ block: 'start' }));
    await page.waitForTimeout(100);
    if (size === 'mobile') await page.evaluate(() => scrollBy(0, -60));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), dimensions[size].width, `${size}-${name} overflows`);
    if (screenshots) await page.screenshot({ path: path.join(screenshots, `${size}-${name}.png`), animations: 'disabled' });
  }
  try {
    current = { ...base, syncing: false, auto_sync_pending: false, last_run: null, logs_tail: [], settings: base.settings };
    history = { runs: [] };
    await load();
    const settingsTab = page.getByRole('tab', { name: '同步设置', exact: true });
    const toolsTab = page.getByRole('tab', { name: '工具', exact: true });
    await settingsTab.focus();
    await page.keyboard.press('ArrowRight');
    await page.getByRole('heading', { name: '影视数据库', exact: true }).waitFor();
    assert.equal(await toolsTab.getAttribute('aria-selected'), 'true');
    assert.equal(await settingsTab.getAttribute('tabindex'), '-1');
    assert.equal(await page.getByRole('heading', { name: '同步状态', exact: true }).count(), 0);
    assert.equal(await page.getByRole('heading', { name: '飞牛同步', exact: true }).isVisible(), true);
    assert.equal(await page.getByRole('button', { name: /立即同步/ }).isVisible(), true);
    await page.keyboard.press('ArrowLeft');
    await page.getByRole('heading', { name: '同步状态', exact: true }).waitFor();
    assert.equal(await settingsTab.getAttribute('aria-selected'), 'true');
    await page.keyboard.press('End');
    await page.getByRole('heading', { name: '影视数据库', exact: true }).waitFor();
    await page.keyboard.press('Home');
    await page.getByRole('heading', { name: '同步状态', exact: true }).waitFor();
    await page.goto(`${fixture.url}#/fnos-bridge?tab=database`);
    await page.getByRole('heading', { name: '影视数据库', exact: true }).waitFor();
    assert.equal(await toolsTab.getAttribute('aria-selected'), 'true');
    await page.goto(`${fixture.url}#/fnos-bridge?tab=settings`);
    await page.getByRole('heading', { name: '同步状态', exact: true }).waitFor();
    assert.equal(await settingsTab.getAttribute('aria-selected'), 'true');

    current = { ...base, syncing: false, auto_sync_pending: false, last_run: null, logs_tail: [],
      settings: { ...base.settings, enabled: false, auto_sync_after_scrape: false },
      preflight: { ...base.preflight, trim_db: { ...base.preflight.trim_db, exists: false } } };
    history = { runs: [] };
    await load();
    await page.getByRole('alert').getByText('影视数据库未找到', { exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: /立即同步/ }).isDisabled(), true);
    assert.equal(await page.getByRole('button', { name: '试运行', exact: true }).isDisabled(), true);
    await stateShot('fnos-db-missing', page.getByRole('heading', { name: '同步状态', exact: true }));
    await page.getByRole('button', { name: '打开同步设置', exact: true }).click();
    await page.getByRole('heading', { name: '路径配置与检查', exact: true }).waitFor();
    await page.locator('.fnos-settings').getByText('未找到', { exact: true }).first().waitFor();
    await stateShot('fnos-db-missing-settings', page.locator('.fnos-settings'));

    current = { ...base, syncing: true, auto_sync_pending: false, last_run: null,
      logs_tail: ['00:00:01 [INFO] 扫描媒体目录 /media', '00:00:02 [INFO] 找到 1 个 NFO'] };
    await load();
    await page.getByText(/正在(试运行|同步) · (增量|全库)/).waitFor();
    await page.getByText(/找到 1 个 NFO/).waitFor();
    assert.equal(await page.getByRole('button', { name: /同步中/ }).isDisabled(), true);
    assert.equal(await page.getByRole('button', { name: '试运行', exact: true }).isDisabled(), true);
    await stateShot('fnos-progress', page.getByRole('heading', { name: '当前进度', exact: true }));

    const successRun = { id: 'state-success', dry_run: false, finished_at: Math.floor(Date.now() / 1000), updated: 1, skipped: 1, failed: 0,
      results: [{ name: 'DEMO-002', status: '完成', detail: '字段 1，演员 1，标签 0，图片 0' },
        { name: 'DEMO-003', status: '跳过', detail: '飞牛影视里还没有这个条目' }] };
    current = { ...base, syncing: false, auto_sync_pending: false, logs_tail: [], last_run: successRun };
    history = { runs: [successRun] };
    await load();
    await page.getByText(/正式同步 · 已更新 1 · 跳过 1 · 失败 0/).first().waitFor();
    await stateShot('fnos-success-state', page.getByRole('heading', { name: '同步记录', exact: true }));

    current = { ...base, syncing: false, auto_sync_pending: false, logs_tail: [],
      last_run: { dry_run: false, finished_at: Math.floor(Date.now() / 1000), updated: 0, skipped: 0, failed: 0,
        error: '打开数据库失败：数据库不存在：/trim/db/trimmedia.db', results: [] } };
    history = { runs: [] };
    await load();
    await page.getByRole('alert').getByText(/上次同步失败/).waitFor();
    await page.getByText(/数据库不存在/).first().waitFor();
    assert.equal(await page.getByRole('button', { name: '重试同步', exact: true }).isEnabled(), true);
    await stateShot('fnos-failure', page.getByRole('heading', { name: '同步记录', exact: true }));
    await page.getByRole('button', { name: '检查设置', exact: true }).click();
    await page.getByRole('heading', { name: '路径配置与检查', exact: true }).waitFor();
    await page.getByLabel('定时规则', { exact: false }).waitFor();
    await stateShot('fnos-settings', page.locator('.fnos-settings'));

    current = { ...base, syncing: false, auto_sync_pending: false, last_run: null, logs_tail: [] };
    await load();
    await page.goto(`${fixture.url}#/fnos-bridge?tab=logs`);
    await page.getByLabel('飞牛同步日志').waitFor();
    assert.equal(await page.locator('.fnos-record-logs').getAttribute('open'), '');
    await stateShot('fnos-diagnostics', page.locator('.fnos-record-logs'));
    await load();
    let posts = 0;
    const runRoute = '**/api/fnos-bridge/run';
    await page.route(runRoute, route => { posts += 1; return route.fulfill({ json: { started: true, dry_run: true } }); });
    await page.evaluate(() => {
      const button = [...document.querySelectorAll('button')].find(item => item.textContent?.includes('试运行'));
      button.click();
      button.click();
    });
    await page.getByRole('button', { name: /同步中/ }).waitFor();
    assert.equal(await page.getByRole('button', { name: /同步中/ }).isDisabled(), true);
    await page.waitForTimeout(300);
    assert.equal(posts, 1, 'second click while starting must not POST');
    await page.unroute(runRoute);
    assert.deepEqual(errors, []);
    console.log(`${size} 飞牛同步空、数据库缺失、进行中、失败恢复、设置展开、重复提交通过`);
  } finally { await page.close(); }
}

async function verifyRounds(browser, fixture, size) {
  const page = await browser.newPage({ viewport: dimensions[size] });
  page.setDefaultTimeout(7000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  await authenticate(page, fixture, 'preview-admin');
  const response = await page.request.get(new URL('/api/fnos-bridge/status', fixture.url).href);
  assert.equal(response.status(), 200);
  const base = await response.json();
  const settings = { ...base.settings, sync_artwork: true };
  const now = Math.floor(Date.now() / 1000);
  let current;
  await page.route('**/api/fnos-bridge/status', route => route.fulfill({ json: current }));
  await page.route('**/api/fnos-bridge/history', route =>
    route.fulfill({ json: { runs: current.last_run ? [current.last_run] : [] } }));
  async function load() {
    await page.goto(`${fixture.url}#/fnos-bridge`);
    await page.reload();
    await page.getByRole('heading', { name: '同步状态', exact: true }).waitFor();
  }
  async function stateShot(name) {
    const target = page.getByRole('heading', { name: '当前进度', exact: true });
    await target.evaluate(element => element.scrollIntoView({ block: 'start' }));
    await page.waitForTimeout(100);
    if (size === 'mobile') await page.evaluate(() => scrollBy(0, -60));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), dimensions[size].width, `${size}-${name} overflows`);
    if (screenshots) await page.screenshot({ path: path.join(screenshots, `${size}-${name}.png`), animations: 'disabled' });
  }
  try {
    const results = [
      { name: 'DEMO-002', status: '完成', detail: '字段 1，演员 1，标签 0，图片 2' },
      { name: 'DEMO-003', status: '完成', detail: '字段 1，演员 0，标签 0，图片 0' },
      { name: 'DEMO-004', status: '失败', detail: '封面写入失败：permission denied' },
    ];
    const fullRun = {
      id: 'round-full', dry_run: false, mode: 'full', scope: 'full', auto_full: false,
      started_at: now - 11, finished_at: now, found: 89, checked: 89, unchanged: 0,
      updated: 89, skipped: 0, failed: 0, pending_before: 0, pending_after: 0,
      results, results_total: 89,
    };
    current = { ...base, syncing: false, auto_sync_pending: false, resume_pending: false,
      last_run: fullRun, logs_tail: [], settings, incremental: { ...base.incremental, pending: 0 } };
    await load();
    await page.getByText('本轮已结束 · 全库', { exact: true }).waitFor();
    const round = page.getByLabel('本轮同步结果');
    const roundText = await round.innerText();
    assert.match(roundText, /本轮模式\s*全库/, 'finished full round names its mode');
    assert.match(roundText, /范围\s*全库/, 'finished full round names its scope');
    if (size === 'desktop') assert.match(roundText, /范围\s*全库\n遍历全部媒体目录/, 'full scope explains that it walks every media dir');
    assert.match(roundText, /本轮计数\s*更新 89 · 跳过 0 · 失败 0 · 检查 89 · 无变化 0 · 待处理 0 → 0/, 'counts come from this round');
    assert.match(roundText, /图片\s*封面\/背景 写入 2 · 未写入 1 · 失败 1 · 明细仅保留前 3 条，合计可能偏小/, 'artwork writes and gaps');
    assert.match(roundText, /开始\s*\d{4}\/\d{1,2}\/\d{1,2} \d{2}:\d{2}:\d{2}/, 'start time is this round');
    assert.match(roundText, /结束\s*\d{4}\/\d{1,2}\/\d{1,2} \d{2}:\d{2}:\d{2}/, 'end time is this round');
    await page.getByRole('status').getByText(/2 条没有写入封面\/背景.*飞牛影视可能仍显示旧海报/).waitFor();
    for (const secret of [settings.trim_db, settings.trim_img_dir, ...settings.media_dirs]) {
      if (secret) assert.equal(roundText.includes(secret), false, `round block must not leak ${secret}`);
    }
    await stateShot('fnos-round-full');

    current = { ...base, syncing: true, auto_sync_pending: false, resume_pending: false,
      current_mode: 'scheduled', last_run: fullRun, settings,
      incremental: { ...base.incremental, pending: 0,
        last_batch: { id: 'batch-live', status: 'running', mode: 'scheduled', scope: 'full',
          started_at: now - 4, total: 120, updated: 39, skipped: 0, failed: 0 } },
      logs_tail: ['10:00:00 [INFO] 同步结束（全库）：成功 89',
        '10:05:00 [INFO] 开始定时同步（范围：全库）',
        '10:05:01 [INFO] 扫描媒体目录', '10:05:02 [INFO] 找到 120 个 NFO', '10:05:03 [INFO] 图片 2'] };
    await load();
    await page.getByText('正在同步 · 自动 · 全库', { exact: true }).waitFor();
    const live = page.getByLabel('本轮同步结果');
    assert.match(await live.innerText(), /本轮模式\s*自动 · 全库/, 'scheduled full round is named auto + full');
    assert.match(await live.innerText(), /本轮计数\s*更新 39 · 跳过 0 · 失败 0 · 待处理 0 → 0/, 'live counts come from the running batch');
    assert.match(await live.innerText(), /结束\s*进行中/);
    const liveLogs = await page.getByLabel('当前同步日志').innerText();
    assert.match(liveLogs, /开始定时同步（范围：全库）/);
    assert.equal(liveLogs.includes('成功 89'), false, 'previous round log line must not show');
    await stateShot('fnos-round-live');

    current = { ...base, syncing: false, auto_sync_pending: false, resume_pending: false,
      last_run: { id: 'round-empty', dry_run: false, mode: 'incremental', scope: 'incremental',
        started_at: now - 2, finished_at: now, found: 0, checked: 0, unchanged: 0,
        updated: 0, skipped: 0, failed: 0, pending_before: 0, pending_after: 0, results: [] },
      logs_tail: [], settings, incremental: { ...base.incremental, pending: 0 } };
    await load();
    await page.getByText('本轮已结束 · 增量 · 无变化', { exact: true }).waitFor();
    await page.getByText('本轮没有需要处理的变更。', { exact: false }).waitFor();
    const emptyRound = await page.getByLabel('本轮同步结果').innerText();
    assert.match(emptyRound, /图片\s*本轮没有处理条目/, 'empty round never invents artwork writes');
    assert.equal(await page.getByRole('status').count(), 0, 'no stale-poster warning for an empty round');
    await stateShot('fnos-round-empty');

    current = { ...base, syncing: false, auto_sync_pending: false, resume_pending: false,
      last_run: { id: 'round-retry', dry_run: false, mode: 'resume', scope: 'full',
        started_at: now - 6, finished_at: now, found: 1, checked: 1, unchanged: 0,
        updated: 1, skipped: 0, failed: 0, pending_before: 2, pending_after: 1,
        results: [{ name: 'DEMO-002', status: '完成', detail: '字段 1，演员 1，标签 0，图片 2' }] },
      logs_tail: [], settings, incremental: { ...base.incremental, pending: 1 } };
    await load();
    await page.getByText('本轮已结束 · 重试 · 全库', { exact: true }).waitFor();
    assert.match(await page.getByLabel('本轮同步结果').innerText(), /待处理 2 → 1/, 'retry round shows the queue drain');

    const runRoute = '**/api/fnos-bridge/run';
    let posts = 0;
    await page.route(runRoute, route => { posts += 1; return route.fulfill({ json: { started: true, dry_run: false } }); });
    await page.getByRole('button', { name: '全库同步', exact: true }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByText('确认全库同步', { exact: true }).waitFor();
    await dialog.getByRole('button', { name: '取消' }).click();
    await page.waitForTimeout(200);
    assert.equal(posts, 0, 'cancelling the confirmation must not POST');
    await page.getByRole('button', { name: '全库同步', exact: true }).click();
    await page.getByRole('dialog').getByText('确认全库同步', { exact: true }).waitFor();
    await page.getByRole('dialog').getByRole('button', { name: '确认同步' }).evaluate(button => {
      button.click();
      button.click();
    });
    await page.getByText('已提交同步 · 全库', { exact: true }).waitFor();
    await page.waitForTimeout(300);
    assert.equal(posts, 1, 'double-clicking confirm must POST once');
    await page.unroute(runRoute);
    assert.deepEqual(errors, []);
    console.log(`${size} 本轮模式/范围/计数/开始结束/图片缺口/日志归属/双确认单 POST 通过`);
  } finally { await page.close(); }
}

(async () => {
  if (screenshots) await mkdir(screenshots, { recursive: true });
  const browser = await chromium.launch();
  let fixture;
  let empty;
  try {
    fixture = await startFixture();
    empty = await startFixture(true);
    await checkEmpty(browser, empty);
    await verify(browser, fixture, 'desktop');
    await verifyStates(browser, fixture, 'desktop');
    await verify(browser, fixture, 'mobile');
    await verifyStates(browser, fixture, 'mobile');
    await verifyRounds(browser, fixture, 'desktop');
    await verifyRounds(browser, fixture, 'mobile');
  } finally {
    try { await browser.close(); }
    finally { await Promise.all([fixture?.stop(), empty?.stop()]); }
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
