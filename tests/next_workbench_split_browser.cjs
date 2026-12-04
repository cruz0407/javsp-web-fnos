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
    await page.getByRole('heading', { name: '新建与检查', exact: true }).waitFor();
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

    await page.getByLabel('源路径').fill(`${live.fixture}/incoming`);
    await page.getByRole('button', { name: '检查路径' }).click();
    const conflict = page.getByText('NFO 影片标识与视频文件名冲突');
    await conflict.waitFor();
    await conflict.scrollIntoViewIfNeeded();
    await shot('02-workbench-check');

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
    await page.getByRole('heading', { name: '新建与检查', exact: true }).waitFor();
    assert.equal(hash(), '#/scrape');

    await tabs().getByRole('link', { name: '刮削预设', exact: true }).click();
    await heading('刮削预设').waitFor();
    await page.goBack();
    await page.getByRole('heading', { name: '新建与检查', exact: true }).waitFor();

    await tabs().getByRole('link', { name: '资料来源', exact: true }).click();
    await heading('整理与刮削').waitFor();
    await heading('资料来源').waitFor();
    assert.equal(hash(), '#/crawlers');
    await activeTab('资料来源');
    await page.getByRole('button', { name: '新建自定义爬虫', exact: true }).waitFor();
    await shot('04-sources');
    await tabs().getByRole('link', { name: '工作台', exact: true }).click();
    await page.getByRole('heading', { name: '新建与检查', exact: true }).waitFor();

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
    await page.getByRole('heading', { name: '新建与检查', exact: true }).waitFor();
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
