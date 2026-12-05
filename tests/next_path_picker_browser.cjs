/* /next 路径选择器：隔离目录夹具、桌面与窄屏、类型/回填/错误态回归。 */
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdtemp, mkdir, writeFile, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_SCREENSHOTS && path.resolve(root, process.env.NEXT_SCREENSHOTS);

async function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => { const { port } = server.address(); server.close(() => resolve(port)); });
  });
}

async function fixture() {
  const base = await mkdtemp(path.join(tmpdir(), 'javsp-path-picker-'));
  const pending = path.join(base, 'video', '待整理');
  await mkdir(path.join(pending, '子目录'), { recursive: true });
  await writeFile(path.join(pending, 'DEMO-001.mp4'), 'fixture');
  await writeFile(path.join(pending, 'DEMO-001.nfo'), '<movie><title>old</title></movie>');
  await writeFile(path.join(pending, 'DEMO-002.mp4'), 'fixture');
  await writeFile(path.join(pending, '子目录', 'DEMO-003.mkv'), 'fixture');
  await mkdir(path.join(base, 'video', '已整理'), { recursive: true });
  await writeFile(path.join(base, 'video', '已整理', 'DEMO-004.mp4'), 'fixture');
  await writeFile(path.join(base, 'video', '已整理', 'DEMO-004.nfo'), '<movie><title>done</title></movie>');
  return base;
}

async function start(browseRoot) {
  const port = await freePort();
  const url = `http://127.0.0.1:${port}`;
  const handle = spawn(process.env.PYTHON?.trim() || 'python',
    ['scripts/next_preview.py', '--port', String(port), '--browse-root', browseRoot],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  handle.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  handle.stderr.on('data', data => process.stderr.write(data));
  let spawnError;
  handle.once('error', error => { spawnError = error; });
  try {
    for (let attempt = 0; attempt < 150; attempt++) {
      if (spawnError) throw spawnError;
      if ((await fetch(url + '/health').catch(() => null))?.ok) return { url, stop: () => handle.kill() };
      if (handle.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start: ${stdout}`);
  } catch (error) { handle.kill(); throw error; }
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview-admin');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('navigation', { name: '主导航' }).getByRole('link', { name: '整理与刮削' }).waitFor();
}

async function openOrganizePicker(page, url) {
  await page.goto(`${url}/next#/scrape`);
  await page.getByRole('heading', { name: '整理与刮削' }).waitFor();
  await page.getByLabel('源路径').waitFor();
  await page.getByRole('button', { name: '选择路径' }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('listbox', { name: '目录内容' }).waitFor();
  return dialog;
}

const row = (dialog, name) => dialog.getByRole('option').filter({ hasText: name });

async function main() {
  const browseRoot = await fixture();
  const live = await start(browseRoot);
  const browser = await chromium.launch({ headless: true });
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(6000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await login(page, live.url);

    let dialog = await openOrganizePicker(page, live.url);
    assert.equal(await dialog.getByLabel('容器内路径').inputValue(), '/');
    await row(dialog, 'video').dblclick();
    await row(dialog, '待整理').waitFor();
    assert.equal(await dialog.getByLabel('容器内路径').inputValue(), '/video');

    // 混合目录仍有未刮削视频时保留；已全部刮削的目录、已刮削视频一起隐藏，计数同步变化。
    await dialog.getByLabel('只看未刮削').check();
    assert.equal(await dialog.getByRole('option').count(), 1);
    assert.equal(await row(dialog, '待整理').count(), 1);
    assert.equal(await row(dialog, '已整理').count(), 0);
    assert.match(await dialog.locator('.browser-toolbar .chip').textContent(), /1 项/);
    if (output) await page.screenshot({ path: path.join(output, 'desktop-path-picker-filter.png'), animations: 'disabled' });
    await row(dialog, '待整理').dblclick();
    await row(dialog, 'DEMO-002.mp4').waitFor();
    assert.equal(await dialog.getByLabel('容器内路径').inputValue(), '/video/待整理');
    assert.equal(await dialog.getByRole('option').count(), 2);
    assert.equal(await row(dialog, 'DEMO-001.mp4').count(), 0);
    assert.equal(await row(dialog, '子目录').count(), 1);
    assert.match(await dialog.locator('.browser-toolbar .chip').textContent(), /2 项/);
    await dialog.getByRole('button', { name: '上一级' }).click();
    await row(dialog, '待整理').waitFor();
    assert.equal(await dialog.getByLabel('只看未刮削').isChecked(), true);
    assert.equal(await row(dialog, '已整理').count(), 0);
    await dialog.getByRole('button', { name: '刷新' }).click();
    await row(dialog, '待整理').waitFor();
    assert.equal(await dialog.getByLabel('只看未刮削').isChecked(), true);
    assert.equal(await row(dialog, '已整理').count(), 0);
    assert.equal(await dialog.getByRole('option').count(), 1);
    await dialog.getByLabel('只看未刮削').uncheck();
    assert.equal(await dialog.getByRole('option').count(), 2);
    assert.equal(await row(dialog, '已整理').count(), 1);
    assert.match(await dialog.locator('.browser-toolbar .chip').textContent(), /2 项/);
    await row(dialog, '待整理').dblclick();
    await row(dialog, 'DEMO-001.mp4').waitFor();
    await dialog.getByRole('searchbox', { name: '筛选当前目录' }).fill('DEMO-002');
    assert.equal(await dialog.getByRole('option').count(), 1);
    await dialog.getByRole('searchbox', { name: '筛选当前目录' }).fill('');

    await row(dialog, 'DEMO-002.mp4').click();
    assert.equal(await dialog.locator('.browser-selection code').textContent(), '/video/待整理/DEMO-002.mp4');
    await dialog.getByRole('button', { name: '选择此文件' }).click();
    assert.equal(await page.getByLabel('源路径').inputValue(), '/video/待整理/DEMO-002.mp4');
    assert.equal(await page.getByRole('dialog').count(), 0);

    // 父目录 / 根目录 / 回填当前文件夹。
    await page.getByLabel('源路径').fill('/video/待整理');
    await page.getByRole('button', { name: '选择路径' }).click();
    dialog = page.getByRole('dialog');
    await dialog.getByLabel('容器内路径').waitFor();
    await page.waitForFunction(() => document.querySelector('#path-browser-address')?.value === '/video/待整理');
    await dialog.getByRole('button', { name: '上一级' }).click();
    await page.waitForFunction(() => document.querySelector('#path-browser-address')?.value === '/video');
    await dialog.getByRole('navigation', { name: '路径导航' }).getByRole('button', { name: '根目录' }).click();
    await page.waitForFunction(() => document.querySelector('#path-browser-address')?.value === '/');
    await dialog.getByLabel('容器内路径').fill('/video/待整理');
    await dialog.getByLabel('容器内路径').press('Enter');
    await row(dialog, 'DEMO-002.mp4').waitFor();
    await dialog.getByRole('button', { name: '选择当前文件夹' }).click();
    assert.equal(await page.getByLabel('源路径').inputValue(), '/video/待整理');

    // 异常与权限边界：缺失目录、越界路径都不可回填，且可返回根目录恢复。
    await page.getByRole('button', { name: '选择路径' }).click();
    dialog = page.getByRole('dialog');
    await dialog.getByLabel('容器内路径').waitFor();
    await page.waitForFunction(() => document.querySelector('#path-browser-address')?.value === '/video/待整理');
    await dialog.getByLabel('容器内路径').fill('/missing');
    await dialog.getByLabel('容器内路径').press('Enter');
    await dialog.getByRole('alert').getByText('无法打开此目录').waitFor();
    assert.match(await dialog.getByRole('alert').textContent(), /目录不存在或不可访问/);
    assert.equal(await dialog.getByRole('button', { name: '选择当前文件夹' }).isDisabled(), true);
    await dialog.getByLabel('容器内路径').fill('/../etc');
    await dialog.getByLabel('容器内路径').press('Enter');
    await dialog.getByRole('alert').getByText('路径超出可浏览范围').waitFor();
    assert.equal(await dialog.getByRole('button', { name: '选择当前文件夹' }).isDisabled(), true);
    await dialog.getByRole('button', { name: '返回根目录' }).click();
    await row(dialog, 'video').waitFor();
    assert.equal(await dialog.getByLabel('容器内路径').inputValue(), '/');
    if (output) await page.screenshot({ path: path.join(output, 'desktop-path-picker.png'), animations: 'disabled' });
    await dialog.getByRole('button', { name: '取消' }).click();

    // 旧回归 4eaee3b：过期目录回复不得覆盖更新的位置。
    let releaseVideo;
    const videoGate = new Promise(resolve => { releaseVideo = resolve; });
    let delayed = false;
    await page.route('**/api/path/browse?*', async route => {
      const requested = new URL(route.request().url()).searchParams.get('path');
      if (!delayed && requested === '/video') { delayed = true; await videoGate; }
      await route.continue().catch(() => undefined);
    });
    await page.getByLabel('源路径').fill('/');
    await page.getByRole('button', { name: '选择路径' }).click();
    dialog = page.getByRole('dialog');
    await row(dialog, 'video').waitFor();
    await row(dialog, 'video').click();
    await dialog.getByRole('navigation', { name: '路径导航' }).getByRole('button', { name: '根目录' }).click();
    await page.waitForFunction(() => document.querySelector('#path-browser-address')?.value === '/');
    releaseVideo();
    await page.waitForTimeout(400);
    assert.equal(await dialog.getByLabel('容器内路径').inputValue(), '/');
    await page.unroute('**/api/path/browse?*');
    await dialog.getByRole('button', { name: '取消' }).click();

    // 类型：定时同步只允许目录，视频行没有选择动作。
    await page.getByRole('heading', { name: '定时同步' }).scrollIntoViewIfNeeded();
    await page.locator('#workbench-schedule').getByRole('button', { name: '新建定时规则' }).click();
    await page.locator('#workbench-schedule').getByRole('button', { name: '浏览' }).click();
    dialog = page.getByRole('dialog');
    await dialog.getByRole('heading', { name: '选择容器文件夹' }).waitFor();
    await row(dialog, 'video').dblclick();
    await row(dialog, '待整理').dblclick();
    await row(dialog, 'DEMO-002.mp4').waitFor();
    assert.equal(await row(dialog, 'DEMO-002.mp4').getByRole('button', { name: '选择' }).count(), 0);
    await row(dialog, 'DEMO-002.mp4').click();
    assert.equal(await dialog.getByRole('button', { name: '选择此文件' }).count(), 0);
    await dialog.getByRole('button', { name: '选择当前文件夹' }).click();
    assert.equal(await page.getByLabel('扫描目录').inputValue(), '/video/待整理');
    assert.deepEqual(errors, []);

    // 窄屏：无横向溢出，弹窗完整落在 390×844 视口内。
    const mobile = await browser.newPage({ viewport: { width: 390, height: 844 } });
    await login(mobile, live.url);
    dialog = await openOrganizePicker(mobile, live.url);
    await mobile.waitForFunction(() => document.querySelector('#path-browser-address')?.value === '/');
    const bounds = await dialog.evaluate(element => {
      const rect = element.getBoundingClientRect();
      return { left: rect.left, right: rect.right, width: document.documentElement.scrollWidth };
    });
    assert.ok(bounds.left >= 0 && bounds.right <= 390, JSON.stringify(bounds));
    assert.ok(bounds.width <= 390, JSON.stringify(bounds));
    await row(dialog, 'video').dblclick();
    await row(dialog, '待整理').waitFor();
    await dialog.getByLabel('只看未刮削').check();
    assert.equal(await row(dialog, '待整理').count(), 1);
    assert.equal(await row(dialog, '已整理').count(), 0);
    assert.match(await dialog.locator('.browser-toolbar .chip').textContent(), /1 项/);
    if (output) await mobile.screenshot({ path: path.join(output, 'mobile-path-picker-filter.png'), animations: 'disabled' });
    await row(dialog, '待整理').dblclick();
    await row(dialog, 'DEMO-002.mp4').waitFor();
    assert.equal(await row(dialog, 'DEMO-001.mp4').count(), 0);
    if (output) await mobile.screenshot({ path: path.join(output, 'mobile-path-picker.png'), animations: 'disabled' });
    console.log('Path picker checks passed: root, parent, backfill, typed path, filter, stale reply, directory-only type, permission/error recovery, desktop 1440x900 and mobile 390x844.');
  } finally {
    await browser.close();
    live.stop();
    await rm(browseRoot, { recursive: true, force: true });
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
