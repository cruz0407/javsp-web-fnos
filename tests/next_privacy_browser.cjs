const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_PRIVACY_SCREENSHOTS && path.resolve(root, process.env.NEXT_PRIVACY_SCREENSHOTS);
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

const style = (page, selector, property) => page.locator(selector).first()
  .evaluate((element, name) => getComputedStyle(element)[name], property);

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_PRIVACY_PORT || 18899);
  const live = await start(port);
  const browser = await chromium.launch();
  const errors = [];
  try {
    async function session(size, viewport) {
      const page = await browser.newPage({ viewport });
      page.setDefaultTimeout(10000);
      page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
      async function shot(name) {
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${size} ${name} overflows horizontally`);
        if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
      }
      async function login() {
        const response = await page.goto(`${live.url}/next`);
        assert.equal(response.status(), 200);
        await page.getByLabel('用户名').fill('preview');
        await page.getByLabel('密码').fill('javsp-local-preview');
        await page.getByRole('button', { name: '登录', exact: true }).click();
        await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
        await page.locator('.masonry .poster-card img').first().waitFor();
      }
      async function toggle() {
        return page.locator(size === 'mobile' ? '.mobile-header .privacy-toggle input' : '.sidebar .privacy-toggle input');
      }
      return { page, shot, login, toggle };
    }

    {
      const { page, shot, login, toggle } = await session('desktop', sizing.desktop);
      try {
        await login();
        assert.equal(await style(page, '.masonry .poster-card img', 'filter'), 'none', 'privacy mode starts off');
        await (await toggle()).check();
        assert.equal(await page.evaluate(() => localStorage.getItem('javsp-web.privacy-mode')), '1');
        assert.equal(await page.evaluate(() => document.documentElement.dataset.privacyMode), '1');
        assert.equal(await style(page, '.masonry .poster-card img', 'filter'), 'blur(18px)', 'library covers are masked');
        assert.equal(await style(page, '.poster-caption', 'filter'), 'none', 'labels stay readable');
        assert.ok(await page.locator('.poster-caption h2').first().isVisible());
        await shot('library-privacy');
        await page.reload();
        await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
        assert.equal(await (await toggle()).isChecked(), true, 'privacy survives a reload');
        assert.equal(await style(page, '.masonry .poster-card img', 'filter'), 'blur(18px)');

        await page.getByRole('navigation', { name: '主导航' }).getByRole('link', { name: '发现', exact: true }).click();
        await page.getByRole('heading', { name: '发现', exact: true }).waitFor();
        await page.locator('.ranking-grid .poster-card img').first().waitFor();
        assert.equal(await style(page, '.ranking-grid .poster-card img', 'filter'), 'blur(18px)', 'ranking covers are masked');
        await shot('discover-privacy');

        await page.goto(`${live.url}/next#/film/preview-001`);
        await page.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();
        await page.locator('.film-artwork img').waitFor();
        assert.equal(await style(page, '.film-artwork img', 'filter'), 'blur(18px)', 'detail poster is masked');
        assert.match(await style(page, '.film-backdrop img', 'filter'), /blur\(40px\) brightness\(0\.3\)/, 'detail backdrop is darkened');
        await page.locator('.stills .still img').first().waitFor();
        assert.equal(await style(page, '.stills .still img', 'filter'), 'blur(18px)', 'stills are masked');
        await page.locator('.stills .still').first().click();
        await page.locator('.lightbox img').waitFor();
        assert.equal(await style(page, '.lightbox img', 'filter'), 'blur(22px)', 'enlarged still is masked');
        await shot('film-privacy-lightbox');
        await page.getByRole('button', { name: '关闭', exact: true }).click();
        assert.ok(await page.getByRole('heading', { name: '影片资料', exact: true }).isVisible(), 'facts stay readable');
        await shot('film-privacy');

        await page.goto(`${live.url}/next#/scrape?tab=tasks`);
        await page.getByRole('heading', { name: '任务与进度', exact: true }).waitFor();
        assert.equal(await style(page, '.workbench-section', 'filter'), 'none', 'task surfaces are not masked');
        await shot('workbench-privacy');

        await page.goto(`${live.url}/next#/library?by=actress`);
        await page.locator('.library-directory').waitFor();
        await page.locator('.library-category-card img').first().waitFor();
        assert.equal(await style(page, '.library-category-card img', 'filter'), 'blur(18px)', 'category covers are masked');
        await shot('library-categories-privacy');

        await page.goto(`${live.url}/next#/image-search`);
        await page.getByRole('heading', { name: '图搜', exact: true }).waitFor();
        await page.locator('input[type=file]').setInputFiles({
          name: 'query.png', mimeType: 'image/png',
          buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==', 'base64'),
        });
        await page.locator('.image-preview img').waitFor();
        assert.equal(await style(page, '.image-preview img', 'filter'), 'blur(14px)', 'image-search preview is masked');
        await shot('image-search-privacy');

        await page.goto(`${live.url}/next#/library`);
        await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
        await (await toggle()).uncheck();
        assert.equal(await page.evaluate(() => localStorage.getItem('javsp-web.privacy-mode')), '0');
        assert.equal(await page.evaluate(() => document.documentElement.dataset.privacyMode), '0');
        assert.equal(await style(page, '.masonry .poster-card img', 'filter'), 'none', 'covers are restored');
        await shot('library-normal');

        await (await toggle()).check();
        await page.goto(`${live.url}/classic#overview`);
        await page.locator('#privacy-mode').waitFor({ state: 'attached' });
        assert.equal(await page.evaluate(() => document.documentElement.dataset.privacyMode), '1', 'classic reads the shared preference');
        assert.equal(await page.locator('#privacy-mode').isChecked(), true);
        await page.locator('.lc-film-cover img').first().waitFor();
        assert.equal(await style(page, '.lc-film-cover img', 'filter'), 'blur(18px)', 'classic masks the same covers');
        await shot('classic-privacy');
        await page.locator('#privacy-mode').evaluate(element => element.click());
        assert.equal(await page.evaluate(() => localStorage.getItem('javsp-web.privacy-mode')), '0', 'classic writes the shared preference');
        await page.goto(`${live.url}/next#/library`);
        await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
        assert.equal(await (await toggle()).isChecked(), false, 'new UI picks up the classic preference');
        assert.equal(await style(page, '.masonry .poster-card img', 'filter'), 'none');
      } finally { await page.close(); }
    }

    {
      const { page, shot, login, toggle } = await session('mobile', sizing.mobile);
      try {
        await login();
        await (await toggle()).check();
        assert.equal(await style(page, '.masonry .poster-card img', 'filter'), 'blur(18px)', 'mobile covers are masked');
        await shot('library-privacy');
        await page.getByRole('button', { name: '菜单' }).click();
        const drawerToggle = page.locator('.nav-drawer .privacy-toggle input');
        await drawerToggle.waitFor();
        assert.equal(await drawerToggle.isChecked(), true);
        await shot('drawer-privacy');
        await page.getByRole('button', { name: '关闭菜单' }).click();
        await page.goto(`${live.url}/next#/film/preview-001`);
        await page.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();
        await page.locator('.film-artwork img').waitFor();
        assert.equal(await style(page, '.film-artwork img', 'filter'), 'blur(18px)', 'mobile detail poster is masked');
        await shot('film-privacy');
        await page.reload();
        await page.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();
        assert.equal(await (await toggle()).isChecked(), true, 'mobile reload keeps privacy');
        await page.goto(`${live.url}/next#/library`);
        await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
        await page.locator('.masonry .poster-card img').first().waitFor();
        await (await toggle()).uncheck();
        assert.equal(await style(page, '.masonry .poster-card img', 'filter'), 'none');
        await shot('library-normal');
      } finally { await page.close(); }
    }

    assert.deepEqual(errors, []);
    console.log('privacy mode: desktop and mobile coverage, persistence and classic sharing passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
