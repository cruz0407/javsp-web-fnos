const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_HEALTH_SCREENSHOTS && path.resolve(root, process.env.NEXT_HEALTH_SCREENSHOTS);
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
    for (let attempt = 0; attempt < 200; attempt++) {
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
  try {
    await page.goto(`${live.url}/next`);
    await page.getByLabel('用户名').fill('preview-admin');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await heading('影片库').waitFor();

    await page.goto(`${live.url}/#/health`);
    await page.waitForURL(/#\/scrape\?tab=health$/);
    await heading('整理与刮削').waitFor();
    await heading('渠道健康').waitFor();
    await page.getByText('连续 2 次渠道级失败会熔断', { exact: false }).waitFor();
    const tabs = page.getByRole('navigation', { name: '刮削模块' });
    assert.deepEqual(await tabs.getByRole('link').allTextContents(), ['工作台', '渠道健康', '刮削预设', '资料来源']);
    assert.equal(await tabs.getByRole('link', { name: '渠道健康', exact: true }).getAttribute('aria-current'), 'page');
    const mainNav = page.getByRole('navigation', { name: '主导航' }).first();
    assert.equal(await mainNav.getByRole('link', { name: '渠道健康', exact: true }).count(), 0, 'health is not a sidebar entry');
    if (size === 'desktop') {
      assert.equal(await mainNav.getByRole('link', { name: '整理与刮削', exact: true }).getAttribute('aria-current'), 'page');
    } else {
      await page.getByRole('button', { name: '菜单' }).click();
      const drawerNav = page.getByRole('dialog', { name: '全部导航' }).getByRole('navigation', { name: '主导航' });
      assert.equal(await drawerNav.getByRole('link', { name: '渠道健康', exact: true }).count(), 0, 'health is not a drawer entry');
      await page.getByRole('button', { name: '关闭菜单' }).click();
    }
    const summary = page.locator('.health-summary');
    const tripped = summary.locator('.health-stat.health-danger');
    await tripped.getByText('熔断').waitFor();
    assert.equal((await tripped.locator('strong').innerText()).trim(), '1');

    const trippedRow = page.locator('.health-table tbody tr').filter({ hasText: 'jav321fix' });
    await trippedRow.getByText('超时', { exact: true }).waitFor();
    await trippedRow.getByText('已熔断', { exact: false }).waitFor();
    assert.match(await trippedRow.innerText(), /连续失败 2\/2/);
    const healthy = page.locator('.health-table tbody tr').filter({ hasText: 'jabusfix' });
    await healthy.getByText('正常', { exact: true }).waitFor();
    const notFound = page.locator('.health-table tbody tr').filter({ hasText: 'javlib' });
    await notFound.getByText('可达但未收录', { exact: true }).waitFor();
    await shot('health');

    await page.reload();
    await heading('渠道健康').waitFor();
    assert.equal(new URL(page.url()).hash, '#/scrape?tab=health', 'refresh keeps the health tab');
    await page.getByRole('link', { name: '刮削预设', exact: true }).click();
    await heading('刮削预设').waitFor();
    assert.equal(new URL(page.url()).hash, '#/presets');
    await page.goBack();
    await heading('渠道健康').waitFor();
    assert.equal(new URL(page.url()).hash, '#/scrape?tab=health', 'back returns to the health tab');
    assert.equal(await tabs.getByRole('link', { name: '渠道健康', exact: true }).getAttribute('aria-current'), 'page');
    await page.locator('.health-summary').waitFor();

    await page.route('**/api/channel-health/jabusfix/probe', route => route.fulfill({ status: 200, contentType: 'application/json', body: '{}' }));
    await healthy.getByRole('button', { name: '探活' }).click();
    await page.getByText('已探活 jabusfix。', { exact: true }).waitFor();
    await page.unroute('**/api/channel-health/jabusfix/probe');

    if (size === 'desktop') {
      const fc2 = page.locator('.health-table tbody tr').filter({ has: page.getByText('fc2ppvdb', { exact: true }) });
      await fc2.getByText('可达但内容异常', { exact: true }).waitFor();
      await fc2.getByRole('button', { name: '重置' }).click();
      await page.getByText(/已重置 fc2ppvdb/).waitFor();
      await page.locator('.health-table tbody tr').filter({ has: page.getByText('fc2ppvdb', { exact: true }) })
        .getByText('未检查', { exact: true }).waitFor();
    }

    assert.deepEqual(errors, []);
    console.log(`${size}: health tab redirect, refresh/back, sidebar highlight, summary, manual probe/reset and cooldown passed`);
  } finally {
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_HEALTH_PORT || 18997);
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
