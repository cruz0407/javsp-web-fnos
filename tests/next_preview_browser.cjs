const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_SCREENSHOTS;
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

async function start(port, empty = false) {
  const url = `http://127.0.0.1:${port}`;
  const processHandle = spawn(process.env.PYTHON?.trim() || 'python', [
    'scripts/next_preview.py', '--port', port, ...(empty ? ['--empty'] : []),
    ...(process.env.NEXT_FIXTURE_PARENT ? ['--fixture-parent', process.env.NEXT_FIXTURE_PARENT] : []),
  ], { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  processHandle.once('error', error => { spawnError = error; });
  processHandle.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  processHandle.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 150; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(url + '/health').catch(() => null))?.ok) {
        return { url, fixture, stop: () => processHandle.kill() };
      }
      if (processHandle.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) {
    processHandle.kill();
    throw error;
  }
}

async function verify(browser, live, empty, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(4500);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const heading = (name) => page.getByRole('heading', { name, exact: true }).first();
  async function shot(name) {
    await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]:not([hidden])')].every(image => {
      const bounds = image.getBoundingClientRect();
      const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight;
      return !visible || (image.complete && image.naturalWidth > 0);
    }));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows ${size}`);
    if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
  }
  async function login(url) {
    const response = await page.goto(`${url}/next`);
    assert.equal(response.status(), 200, 'independent /next entry');
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
  }
  async function navigate(name) {
    if (size === 'mobile') await page.getByRole('button', { name: '菜单' }).click();
    const link = page.getByRole('navigation').getByRole('link', { name, exact: true });
    const target = await link.getAttribute('href');
    await link.click();
    await heading(name).waitFor();
    assert.equal(await page.locator(`nav a[href="${target}"]`).getAttribute('aria-current'), 'page');
  }
  try {
    await login(live.url);
    await page.getByRole('link', { name: /远山回声/ }).waitFor();
    await page.locator('.poster-card img').first().evaluate(image => image.decode());
    await shot('library');
    await page.getByRole('button', { name: '下一页' }).click();
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 2);
    await page.getByRole('link', { name: /午夜信号/ }).waitFor();
    await page.getByRole('button', { name: '上一页' }).click();
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    await page.getByRole('combobox', { name: '排序', exact: true }).selectOption('publish_date:asc');
    await page.waitForFunction(() => document.querySelector('.poster-card')?.textContent.includes('DEMO-008'));
    await page.getByRole('combobox', { name: '分组', exact: true }).selectOption('year');
    await page.getByRole('combobox', { name: '分组值', exact: true }).selectOption({ label: '2026（3）' });
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 3);
    await page.getByRole('link', { name: /午夜信号/ }).waitFor();
    await shot('filter');
    await page.getByLabel('搜索影片').fill('DEMO-001');
    await page.getByLabel('搜索影片').press('Enter');
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 1);
    await page.getByRole('link', { name: /午夜信号/ }).click();
    await heading('午夜信号').waitFor();
    await page.getByRole('button', { name: '查看剧照 1' }).click();
    await page.getByRole('dialog').waitFor();
    if (size === 'mobile') await shot('gallery');
    await page.keyboard.press('Escape');
    await page.getByRole('dialog').waitFor({ state: 'hidden' });
    if (size === 'desktop') {
      await page.getByRole('button', { name: '查找播放入口' }).click();
      await page.getByText(/未在绑定媒体库中找到影片/).waitFor();
    }
    await page.evaluate(() => window.scrollTo(0, 0));
    await shot('detail');
    await page.goBack();
    await page.getByRole('link', { name: /午夜信号/ }).waitFor();

    await navigate('整理');
    const source = page.getByLabel('源路径');
    await source.fill(`${live.fixture}/incoming`);
    await page.getByRole('button', { name: '检查路径' }).click();
    await page.getByText('NFO 影片标识与视频文件名冲突').waitFor();
    if (size === 'mobile') await page.getByText('NFO 影片标识与视频文件名冲突').scrollIntoViewIfNeeded();
    await shot('organize');
    if (size === 'desktop') {
      const incremental = page.getByRole('checkbox', { name: /智能增量/ });
      await incremental.uncheck();
      await page.getByRole('button', { name: '检查路径' }).click();
      await page.getByText(/先解决待检查或暂缓项/).waitFor();
      assert.equal(await page.getByRole('button', { name: '确认并提交' }).isEnabled(), false);
      await incremental.check();
      await source.fill(`${live.fixture}/empty`);
      assert.equal(await page.getByRole('button', { name: '确认并提交' }).isEnabled(), false);
      await page.getByRole('button', { name: '检查路径' }).click();
      await page.getByText('此范围没有支持的视频文件。').waitFor();
      assert.equal(await page.getByRole('button', { name: '确认并提交' }).isEnabled(), false);
      await source.fill(`${live.fixture}/media/DEMO-001/DEMO-001.mp4`);
      await page.getByRole('button', { name: '检查路径' }).click();
      await page.getByText('NFO 有效且对应影片，所需图片完整，跳过').waitFor();
      await page.getByRole('button', { name: '确认并提交' }).click();
      await page.getByRole('dialog').getByRole('button', { name: '取消' }).click();
      await page.getByRole('button', { name: '确认并提交' }).click();
      const submitted = page.waitForResponse(res => new URL(res.url()).pathname === '/api/tasks' && res.request().method() === 'POST');
      await page.getByRole('dialog').getByRole('button', { name: '提交扫描' }).click();
      const response = await submitted;
      assert.equal(response.status(), 202);
      assert.equal(response.request().postDataJSON().skip_scraped, true);
      await page.getByText(/已提交扫描/).waitFor();
      await page.getByText('创建 0 个子任务').waitFor();
      await shot('scan');
    }
    await page.goto(`${live.url}/next#task/preview-001`);
    await page.getByText('第 4 张 · 已剔除 · 重复图片').waitFor();
    if (size === 'mobile') await page.getByText('图片进度', { exact: true }).scrollIntoViewIfNeeded();
    await shot('task');

    for (const [name, file] of [['发现', 'discover'], ['排行榜', 'rankings'], ['订阅', 'subscriptions'], ['图搜', 'image-search']]) {
      await navigate(name);
      await page.getByText('未接通', { exact: true }).first().waitFor();
      await shot(file);
    }
    await page.getByLabel('选择图片').setInputFiles({ name: 'fixture.png', mimeType: 'image/png', buffer: Buffer.from('fixture') });
    await page.getByText(/fixture\.png/).waitFor();
    assert.equal(await page.getByRole('button', { name: '开始图搜' }).isEnabled(), false);

    await page.route('**/api/tasks?view=overview&*', route => route.abort('failed'), { times: 1 });
    await navigate('影片库');
    await page.getByText('影片库加载失败').waitFor();
    await shot('error');
    await page.getByRole('button', { name: '重试', exact: true }).click();
    await page.getByRole('link', { name: /午夜信号/ }).waitFor();
    await login(empty.url);
    await page.getByText('影片库为空').waitFor();
    await shot('empty');
    assert.deepEqual(errors, []);
    console.log(`${size}: navigation, query, sorting, detail, inspection, unavailable modules, error/retry and empty passed`);
  } finally {
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_TEST_PORT || 18898);
  const live = await start(port);
  let empty, browser;
  try {
    empty = await start(port + 1, true);
    browser = await chromium.launch();
    const old = await fetch(live.url + '/');
    assert.equal(old.status, 200);
    assert.match(await old.text(), /data-view="scrape"/);
    const forbidden = await fetch(live.url + '/api/tasks?view=overview');
    assert.equal(forbidden.status, 401);
    await verify(browser, live, empty, 'desktop', sizing.desktop);
    await verify(browser, live, empty, 'mobile', sizing.mobile);
  } finally {
    await browser?.close();
    live.stop();
    empty?.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
