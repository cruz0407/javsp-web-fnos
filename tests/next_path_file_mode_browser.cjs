/* 路径选择器「只选视频文件」：空目录、只有子目录、含视频、模式切换与选择/取消回归。 */
const assert = require('node:assert/strict');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const frontend = path.join(root, 'frontend');
const screenshots = process.env.NEXT_PATH_FILE_SCREENSHOTS && path.resolve(root, process.env.NEXT_PATH_FILE_SCREENSHOTS);
const entries = {
  '/': [
    { name: '空目录', path: '/空目录', kind: 'directory', size: 0, mtime: 1, scraped: false, unscraped: 0 },
    { name: '只有子目录', path: '/只有子目录', kind: 'directory', size: 0, mtime: 1, scraped: false, unscraped: 0 },
    { name: '含文件', path: '/含文件', kind: 'directory', size: 0, mtime: 1, scraped: false, unscraped: 1 },
  ],
  '/空目录': [],
  '/只有子目录': [{ name: '下级', path: '/只有子目录/下级', kind: 'directory', size: 0, mtime: 1, scraped: false, unscraped: 0 }],
  '/只有子目录/下级': [],
  '/含文件': [{ name: 'DEMO-001.mp4', path: '/含文件/DEMO-001.mp4', kind: 'file', size: 1024, mtime: 1, scraped: false }],
};

async function mockBrowse(page) {
  await page.route('**/api/path-history', async route => route.request().method() === 'PUT'
    ? route.fulfill({ json: { last: '/', recent: [] } })
    : route.fulfill({ json: { histories: {} } }));
  await page.route('**/api/path/browse?*', route => {
    const requested = new URL(route.request().url()).searchParams.get('path');
    const parent = requested === '/' ? null : requested.split('/').slice(0, -1).join('/') || '/';
    return route.fulfill({ json: { path: requested, parent, entries: entries[requested] || [] } });
  });
}

async function start() {
  const cache = await mkdtemp(path.join(tmpdir(), 'javsp-path-file-mode-'));
  const viteModule = require.resolve('vite', { paths: [frontend] });
  const { createServer } = await import(pathToFileURL(viteModule));
  const vite = await createServer({ root: frontend, configFile: false, esbuild: { jsx: 'automatic' },
    cacheDir: cache, optimizeDeps: { entries: ['tests/path-file-mode-preview.tsx'] },
    server: { host: '127.0.0.1', port: 0, hmr: false } });
  await vite.listen();
  return {
    url: `http://127.0.0.1:${vite.httpServer.address().port}/tests/path-file-mode-preview.html`,
    stop: async () => { try { await vite.close(); } finally { await rm(cache, { recursive: true, force: true, maxRetries: 3 }); } },
  };
}

(async () => {
  const live = await start();
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(6000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await mockBrowse(page);
    await page.goto(live.url);
    await page.getByRole('heading', { name: '选择容器视频文件' }).waitFor();
    const dialog = () => page.getByRole('dialog');
    const row = name => dialog().getByRole('option').filter({ hasText: name });

    await row('空目录').dblclick();
    await page.getByText('没有可选的视频文件', { exact: true }).waitFor();
    assert.match(await dialog().innerText(), /此文件夹没有视频文件，请返回上一级或更换目录/);
    assert.equal(await page.getByRole('button', { name: '选择当前文件夹', exact: true }).count(), 0);
    assert.equal(await page.getByRole('button', { name: '选择视频文件', exact: true }).isDisabled(), true);
    if (screenshots) await page.screenshot({ path: path.join(screenshots, 'desktop-path-file-empty.png'), animations: 'disabled' });

    await dialog().getByRole('button', { name: '上一级' }).click();
    await row('只有子目录').dblclick();
    await page.getByRole('status').filter({ hasText: '当前目录没有视频文件' }).waitFor();
    assert.match(await dialog().innerText(), /请进入子文件夹、返回上一级或更换目录/);
    assert.equal(await page.getByRole('button', { name: '选择视频文件', exact: true }).isDisabled(), true);
    if (screenshots) await page.screenshot({ path: path.join(screenshots, 'desktop-path-file-subdirs.png'), animations: 'disabled' });

    await row('下级').dblclick();
    await page.getByText('没有可选的视频文件', { exact: true }).waitFor();
    await dialog().getByRole('button', { name: '上一级' }).click();
    await page.waitForFunction(() => document.querySelector('#path-browser-address')?.value === '/只有子目录');
    await dialog().getByRole('button', { name: '上一级' }).click();
    await page.waitForFunction(() => document.querySelector('#path-browser-address')?.value === '/');
    await row('含文件').dblclick();
    await row('DEMO-001.mp4').click();
    await dialog().getByRole('button', { name: '选择此文件' }).click();
    assert.equal(await page.locator('#chosen').textContent(), '/含文件/DEMO-001.mp4');
    assert.equal(await dialog().count(), 0);

    await page.getByRole('button', { name: '文件夹模式' }).click();
    await page.getByRole('heading', { name: '选择容器文件夹' }).waitFor();
    await row('空目录').dblclick();
    await page.getByText('此文件夹为空', { exact: true }).waitFor();
    assert.match(await dialog().innerText(), /可以选择当前文件夹，或返回上一级/);
    assert.equal(await page.getByRole('button', { name: '选择当前文件夹', exact: true }).isEnabled(), true);
    await dialog().getByRole('button', { name: '取消' }).click();
    assert.equal(await dialog().count(), 0);
    assert.deepEqual(errors, []);

    const mobile = await browser.newPage({ viewport: { width: 390, height: 844 } });
    mobile.setDefaultTimeout(6000);
    await mockBrowse(mobile);
    await mobile.goto(live.url);
    await mobile.getByRole('heading', { name: '选择容器视频文件' }).waitFor();
    const mobileDialog = () => mobile.getByRole('dialog');
    await mobileDialog().getByRole('option').filter({ hasText: '空目录' }).dblclick();
    await mobile.getByText('没有可选的视频文件', { exact: true }).waitFor();
    assert.match(await mobileDialog().innerText(), /请返回上一级或更换目录/);
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390);
    if (screenshots) await mobile.screenshot({ path: path.join(screenshots, 'mobile-path-file-empty.png'), animations: 'disabled' });
    await mobile.close();
    console.log('Path file-mode checks passed: empty, subdirs-only, files, mode switch, select/cancel, desktop 1440x900 and mobile 390x844.');
  } finally {
    await browser.close();
    await live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
