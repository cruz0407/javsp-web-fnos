const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_SWITCH_SCREENSHOTS && path.resolve(root, process.env.NEXT_SWITCH_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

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
  async function shot(name) {
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows ${size}`);
    if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
  }
  async function login(username) {
    await page.goto(`${live.url}/`);
    await page.getByLabel('用户名').fill(username);
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await heading('影片库').waitFor();
  }
  try {
    await page.goto(`${live.url}/login`);
    await heading('登录 JavSP WEB').waitFor();
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '进入控制台', exact: true }).click();
    await heading('影片库').waitFor();
    const nav = page.getByRole('navigation', { name: '主导航' }).first();
    assert.equal(await nav.getByRole('link', { name: '整理与刮削', exact: true }).count(), 1);
    for (const hidden of ['整理', '刮削', '自动化规则', '资料来源', '渠道健康']) assert.equal(await nav.getByRole('link', { name: hidden, exact: true }).count(), 0);
    await page.goto(`${live.url}/#/health`);
    await heading('渠道健康').waitFor();
    assert.equal(new URL(page.url()).hash, '#/scrape?tab=health');
    assert.equal(await page.getByRole('navigation', { name: '刮削模块' }).getByRole('link', { name: '渠道健康', exact: true }).getAttribute('aria-current'), 'page');
    assert.equal(await nav.getByRole('link', { name: '整理与刮削', exact: true }).getAttribute('aria-current'), 'page');
    await page.goto(`${live.url}/#/scrape?tab=automation`);
    await heading('权限不足').waitFor();
    await page.goto(`${live.url}/#/presets`);
    await heading('刮削预设').waitFor();
    assert.equal(new URL(page.url()).hash, '#/presets');
    assert.equal(await page.getByRole('button', { name: '保存预设', exact: true }).count(), 0);
    await page.goto(`${live.url}/#/crawler-config`);
    await heading('权限不足').waitFor();
    assert.equal(new URL(page.url()).hash, '#/crawlers');
    await page.goto(`${live.url}/#/overview`);
    await heading('影片库').waitFor();
    assert.equal(new URL(page.url()).hash, '#/library');
    await page.goto(`${live.url}/classic#overview`);
    await heading('影片库').waitFor();
    assert.equal(new URL(page.url()).hash, '#/library');
    await shot('legacy-redirect');
    await page.goto(`${live.url}/classic#scrape?tab=tasks`);
    await heading('任务与进度').waitFor();
    assert.equal(new URL(page.url()).hash, '#/scrape?tab=tasks');
    const index = await page.request.get(`${live.url}/index.html`, { maxRedirects: 0 });
    assert.equal(index.status(), 307);
    assert.equal(index.headers().location, '/');
    await page.goto(`${live.url}/#/organize`);
    await heading('整理与刮削').waitFor();
    await page.getByRole('heading', { name: '新建刮削', exact: true }).waitFor();
    await page.getByLabel('源路径').waitFor();
    await shot('workbench-new');
    await page.goto(`${live.url}/#/scrape?tab=tasks`);
    await page.getByRole('heading', { name: '任务与进度', exact: true }).waitFor();
    await shot('workbench');
    assert.deepEqual(errors, []);

    await page.context().clearCookies();
    await login('preview-admin');
    await page.goto(`${live.url}/#/scrape`);
    await heading('整理与刮削').waitFor();
    await page.getByRole('link', { name: '刮削预设', exact: true }).click();
    await heading('刮削预设').waitFor();
    assert.equal(new URL(page.url()).hash, '#/presets');
    await page.getByRole('link', { name: '工作台', exact: true }).click();
    await heading('整理与刮削').waitFor();
    assert.equal(new URL(page.url()).hash, '#/scrape');
    await page.getByRole('link', { name: '刮削预设', exact: true }).click();
    await heading('刮削预设').waitFor();
    await page.goBack();
    await heading('整理与刮削').waitFor();
    await page.getByRole('link', { name: '渠道健康', exact: true }).click();
    await heading('渠道健康').waitFor();
    assert.equal(new URL(page.url()).hash, '#/scrape?tab=health');
    assert.equal(await page.getByRole('navigation', { name: '刮削模块' }).getByRole('link', { name: '渠道健康', exact: true }).getAttribute('aria-current'), 'page');
    await page.goBack();
    await heading('整理与刮削').waitFor();
    assert.equal(new URL(page.url()).hash, '#/scrape');
    await page.goto(`${live.url}/#/scrape?tab=presets`);
    await heading('刮削预设').waitFor();
    assert.equal(new URL(page.url()).hash, '#/presets');
    await page.getByLabel('预设名称').waitFor();
    await page.getByLabel('配置来源').selectOption('yaml');
    await page.getByLabel('配置 YAML').waitFor();
    const defaultContent = await page.getByLabel('配置 YAML').inputValue();
    assert.ok(defaultContent.length > 0);
    const presetName = `预览校验 ${Date.now()}`;
    await page.getByRole('button', { name: '新建预设', exact: true }).click();
    await page.getByLabel('预设名称').fill(presetName);
    await page.getByLabel('配置来源').selectOption('yaml');
    await page.getByLabel('配置 YAML').waitFor();
    await page.getByLabel('配置 YAML').fill(defaultContent);
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.getByRole('button', { name: new RegExp(presetName) }).waitFor();
    await shot('presets');
    await page.getByRole('button', { name: '删除', exact: true }).click();
    await page.getByRole('button', { name: '确认删除', exact: true }).click();
    await page.getByRole('button', { name: new RegExp(presetName) }).waitFor({ state: 'detached' });

    await page.goto(`${live.url}/#/scrape?tab=crawlers`);
    await heading('资料来源').waitFor();
    assert.equal(new URL(page.url()).hash, '#/crawlers');
    await page.getByRole('link', { name: '工作台', exact: true }).click();
    await heading('整理与刮削').waitFor();
    await page.goto(`${live.url}/#/crawlers`);
    await heading('资料来源').waitFor();
    const crawlerName = `preview_probe_${Date.now()}`;
    await page.getByRole('button', { name: '新建自定义爬虫', exact: true }).click();
    await page.getByLabel('爬虫名称').fill(crawlerName);
    await page.getByLabel('Python 源码').fill('def parse_data(movie):\n    return movie\n');
    await page.getByRole('button', { name: '保存爬虫', exact: true }).click();
    await page.getByRole('button', { name: new RegExp(crawlerName) }).waitFor();
    await shot('crawlers');
    await page.getByRole('button', { name: '删除', exact: true }).click();
    await page.getByRole('button', { name: '确认删除', exact: true }).click();
    await page.getByRole('button', { name: new RegExp(crawlerName) }).waitFor({ state: 'detached' });

    await page.goto(`${live.url}/#/scrape?tab=automation`);
    await heading('定时同步').waitFor();
    const ruleName = `预览定时 ${Date.now()}`;
    const schedule = page.getByRole('region', { name: '定时同步' }).last();
    await page.getByRole('button', { name: '新建定时规则', exact: true }).click();
    await schedule.getByLabel('规则名称').fill(ruleName);
    await schedule.getByLabel('扫描目录').fill(path.join(live.fixture, 'media'));
    await page.getByRole('button', { name: '保存规则', exact: true }).click();
    await page.getByRole('button', { name: new RegExp(ruleName) }).waitFor();
    const disable = schedule.getByRole('button', { name: '停用', exact: true });
    await disable.waitFor();
    await disable.click();
    await page.getByText('定时同步规则已停用。').waitFor();
    const enable = schedule.getByRole('button', { name: '启用', exact: true });
    await enable.waitFor();
    await enable.click();
    await page.getByText('定时同步规则已启用。').waitFor();
    await page.getByRole('button', { name: new RegExp(ruleName) }).click();
    await shot('automation');
    await page.getByRole('button', { name: '删除规则', exact: true }).click();
    await page.getByRole('button', { name: '确认删除', exact: true }).click();
    await page.getByRole('button', { name: new RegExp(ruleName) }).waitFor({ state: 'detached' });

    await page.goto(`${live.url}/#/fnos-bridge?tab=database`);
    await heading('影视数据库').waitFor();
    assert.ok(await page.locator('.fnos-database-table tbody tr').count() > 0);
    await page.locator('.fnos-database-table tbody tr').first().getByRole('button', { name: '编辑' }).click();
    const databaseTitle = `预览数据库标题 ${size}`;
    await page.getByRole('dialog').getByLabel('title').fill(databaseTitle);
    await page.getByRole('dialog').getByRole('button', { name: '保存记录', exact: true }).click();
    await page.getByText('记录已保存并备份。').waitFor();
    await shot('database');

    await page.goto(`${live.url}/#/task/preview-001`);
    await heading('整理任务').waitFor();
    await page.getByRole('button', { name: '编辑资料', exact: true }).click();
    await page.getByRole('dialog').getByLabel('标题').fill('预览人工标题');
    await page.getByRole('dialog').getByRole('button', { name: '保存资料', exact: true }).click();
    await page.getByRole('dialog').waitFor({ state: 'detached' });
    await page.getByText('预览人工标题').first().waitFor();
    await shot('metadata');
    assert.deepEqual(errors, []);
    console.log(`${size}: default root, legacy hashes and redirects, workbench, health tab, presets, crawlers, automation, database and metadata passed`);
  } finally {
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_SWITCH_PORT || 18998);
  const live = await start(port);
  let browser;
  try {
    browser = await chromium.launch();
    await verify(browser, live, 'desktop', sizing.desktop);
    await verify(browser, live, 'mobile', sizing.mobile);
  } finally {
    await browser?.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
