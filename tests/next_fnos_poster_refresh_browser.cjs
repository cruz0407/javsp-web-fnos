const assert = require('node:assert/strict');
const { mkdir, mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const frontend = path.join(root, 'frontend');
const screenshots = process.env.NEXT_FNOS_POSTER_SCREENSHOTS;
const entry = '/tests/fnos-poster-refresh-preview.html';
const dimensions = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

async function start(cache) {
  const viteModule = require.resolve('vite', { paths: [frontend] });
  const { createServer } = await import(pathToFileURL(viteModule));
  const vite = await createServer({ root: frontend, configFile: false, esbuild: { jsx: 'automatic' },
    cacheDir: path.join(cache, 'cache'),
    optimizeDeps: { entries: [entry.slice(1)] },
    server: { host: '127.0.0.1', port: 0, hmr: false } });
  await vite.listen();
  return { url: `http://127.0.0.1:${vite.httpServer.address().port}${entry}`,
    stop: async () => { try { await vite.close(); } finally { await rm(cache, { recursive: true, force: true }); } } };
}

async function shot(page, size, name) {
  if (!screenshots) return;
  await mkdir(screenshots, { recursive: true });
  await page.screenshot({ path: path.join(screenshots, `${size}-${name}.png`), animations: 'disabled' });
}

async function check(page, size, url) {
  const { width, height } = dimensions[size];
  await page.setViewportSize({ width, height });
  await page.goto(url, { waitUntil: 'networkidle' });
  await page.getByRole('heading', { name: '飞牛海报强刷', exact: true }).waitFor();
  await page.getByText('合成影片 · DEMO-001').waitFor();
  assert.match(await page.getByRole('region', { name: '飞牛海报强刷' }).getByText('未挂载 · 未读取缓存', { exact: true }).innerText(), /未挂载/);
  assert.match(await page.getByRole('status').first().innerText(), /没有读取或删除任何缓存/);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true,
    'no horizontal overflow');
  await shot(page, size, 'status');

  await page.getByRole('button', { name: '强刷飞牛海报' }).click();
  await page.getByText('强刷完成：飞牛封面地址已更换。').waitFor();
  assert.match(await page.getByText('v1 · URL 已更换').innerText(), /v1/);
  assert.match(await page.getByText('60×90 · 18432 字节').innerText(), /60×90/);
  assert.match(await page.getByText('未挂载 · 本次未读取缓存', { exact: true }).innerText(), /未挂载/);
  assert.match(await page.getByText(/无法证明 400px 派生图已失效/).innerText(), /400px/);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true,
    'result has no horizontal overflow');
  const requests = await page.evaluate(() => window.__requests);
  const post = requests.find(item => item.method === 'POST');
  assert.deepEqual(post.body, { task_id: 'demo-001' });
  await shot(page, size, 'refreshed');
}

async function main() {
  const cache = await mkdtemp(path.join(tmpdir(), 'vite-fnos-poster-'));
  const fixture = await start(cache);
  const browser = await chromium.launch();
  try {
    for (const size of Object.keys(dimensions)) {
      const page = await browser.newPage();
      await check(page, size, fixture.url);
      await page.close();
    }
  } finally {
    await browser.close();
    await fixture.stop();
  }
}

main().catch(error => { console.error(error); process.exit(1); });