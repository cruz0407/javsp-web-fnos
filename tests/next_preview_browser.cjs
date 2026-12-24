const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_SCREENSHOTS && path.resolve(root, process.env.NEXT_SCREENSHOTS);
const screenshotPages = process.env.NEXT_SCREENSHOT_PAGES?.split(',');
const image = process.env.NEXT_TEST_IMAGE;
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const firstBatch = 12;
const previewCount = 61;  // 60 scraped films plus the distinct DEMO-001 part2 version

async function start(port, empty = false) {
  const url = `http://127.0.0.1:${port}`;
  const args = ['scripts/next_preview.py', '--port', image ? '8098' : String(port), ...(empty ? ['--empty'] : [])];
  if (image) args.unshift('run', '--rm', '--publish', `127.0.0.1:${port}:8098`, '--entrypoint', 'python', image);
  if (image) args.push('--host', '0.0.0.0');
  else if (process.env.NEXT_FIXTURE_PARENT) args.push('--fixture-parent', process.env.NEXT_FIXTURE_PARENT);
  const processHandle = spawn(image ? 'docker' : process.env.PYTHON?.trim() || 'python', args,
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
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

async function checkMasonry(grid, columns, requireUneven = false) {
  const layout = await grid.evaluate(element => {
    const { top, left, width, height } = element.getBoundingClientRect();
    const styles = getComputedStyle(element);
    return {
      width, height, gap: parseFloat(styles.getPropertyValue('--masonry-gap')),
      scrollWidth: element.scrollWidth, clientWidth: element.clientWidth,
      cards: Array.from(element.children, card => {
        const rect = card.getBoundingClientRect();
        return { x: rect.left - left, y: rect.top - top, width: rect.width, height: rect.height };
      }),
    };
  });
  assert.equal(layout.scrollWidth, layout.clientWidth, 'cards fit without horizontal scrolling');
  assert.ok(layout.height > 0);
  const stride = (layout.width + layout.gap) / columns;
  const heights = Array(columns).fill(0);
  for (const card of layout.cards) {
    assert.ok(Math.abs(card.width - stride + layout.gap) < 1);
    const column = Math.round(card.x / stride);
    assert.ok(Math.abs(card.y - Math.min(...heights)) < 2, 'card flows into the shortest column');
    assert.ok(Math.abs(card.y - heights[column]) < 2, 'cards do not overlap');
    heights[column] = card.y + card.height + layout.gap;
  }
  if (requireUneven) assert.ok(new Set(layout.cards.map(card => Math.round(card.height))).size > 1);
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
      const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight && bounds.right > 0 && bounds.left < innerWidth;
      return !visible || (image.complete && image.naturalWidth > 0);
    }));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows ${size}`);
    if (output && (!screenshotPages || screenshotPages.includes(name))) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
  }
  async function login(url) {
    const response = await page.goto(`${url}/next`);
    assert.equal(response.status(), 200, 'independent /next entry');
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
  }
  async function navigate(name) {
    const mobile = size === 'mobile';
    if (mobile) await page.getByRole('button', { name: '菜单' }).click();
    const nav = mobile ? page.getByRole('dialog').getByRole('navigation') : page.getByRole('navigation', { name: '主导航' });
    const link = nav.getByRole('link', { name, exact: true });
    const target = await link.getAttribute('href');
    await link.click();
    await heading(name).waitFor();
    assert.equal(new URL(page.url()).hash, target);
    const current = page.getByRole('navigation', { name: '主导航' }).getByRole('link', { name, exact: true });
    if (await current.count()) assert.equal(await current.getAttribute('aria-current'), 'page');
  }
  try {
    const library = page.getByRole('region', { name: '影片结果' });
    const cards = library.locator('.poster-card');
    const columns = size === 'desktop' ? 5 : 2;
    const overview = '**/api/tasks?view=overview&*';
    const offsets = [];
    let firstItem;
    const tailRelease = Promise.withResolvers();
    const tailFinished = Promise.withResolvers();
    const categoryTailRelease = Promise.withResolvers();
    const categoryTailFinished = Promise.withResolvers();
    await page.route(overview, async route => {
      const params = new URL(route.request().url()).searchParams;
      const offset = Number(params.get('offset'));
      const group = params.get('group');
      // The 1-item liveness probe shares the overview path but is not a list page.
      if (params.get('limit') === '1') {
        await route.continue();
        return;
      }
      offsets.push([offset, params.get('sort'), params.get('direction'), params.get('query'), group]);
      if (group === 'DEMO') assert.equal(params.get('group_by'), 'producer');
      if (group === '2026') assert.equal(params.get('group_by'), 'year');
      if (offset === 24 && group === 'DEMO') {
        const response = await route.fetch();
        await categoryTailRelease.promise;
        await route.fulfill({ response }).catch(() => {});
        categoryTailFinished.resolve();
        return;
      }
      if (offset === 12 && params.get('sort') === 'publish_date') {
        const response = await route.fetch();
        await tailRelease.promise;
        await route.fulfill({ response }).catch(() => {});
        tailFinished.resolve();
      } else if (offset === 12 && offsets.filter(([value]) => value === 12).length === 1) {
        await route.abort('failed');
      } else if (params.get('sort') === 'added_at' && !params.has('query') && !params.has('group')) {
        const response = await route.fetch();
        const json = await response.json();
        if (offset === 0) firstItem = json.items[0];
        else json.items.push(firstItem);
        await route.fulfill({ response, json });
      } else await route.continue();
    });
    await login(live.url);
    await page.getByRole('link', { name: /远山回声/ }).waitFor();
    await checkMasonry(library.locator('.masonry'), columns, true);
    if (size === 'desktop') {
      await page.setViewportSize({ width: 820, height: 900 });
      await page.waitForFunction(() => document.querySelectorAll('.masonry .poster-card')[3]?.getBoundingClientRect().top > 270);
      await checkMasonry(library.locator('.masonry'), 3, true);
      await page.setViewportSize(viewport);
    }
    await shot('library');
    assert.equal(await cards.count(), 12);
    assert.deepEqual(offsets.map(([offset]) => offset), [0]);
    const initialLinks = await cards.getByRole('link').evaluateAll(links => links.map(link => link.href));
    // Decode every poster before measuring a row, otherwise late artwork changes the packed height in slow containers.
    await page.evaluate(async () => {
      const images = [...document.querySelectorAll('.poster-card img[data-artwork]')];
      images.forEach(image => { image.loading = 'eager'; });
      await Promise.all(images.map(image => image.decode().catch(() => undefined)));
    });
    const geometry = await page.evaluate(() => {
      const grid = document.querySelector('[aria-label="影片结果"] .masonry');
      const tail = document.querySelector('[aria-label="影片结果"] .library-tail');
      const style = getComputedStyle(grid);
      const cards = grid.children.length;
      const columns = Number(style.getPropertyValue('--masonry-columns'));
      const gap = parseFloat(style.getPropertyValue('--masonry-gap'));
      const rows = Math.ceil(cards / columns);
      return {
        columns, rowPitch: (grid.getBoundingClientRect().height + gap) / rows,
        tailTop: tail.getBoundingClientRect().top + scrollY,
        viewportBottom: scrollY + innerHeight,
        maxScroll: document.scrollingElement.scrollHeight - innerHeight,
      };
    });
    assert.equal(geometry.columns, columns);
    assert.ok(geometry.rowPitch > 240, `${size} preloads a whole ${geometry.rowPitch}px card row, not 240px`);
    assert.ok(geometry.tailTop - geometry.viewportBottom > geometry.rowPitch, `${size} stays idle more than a row from the tail`);
    await page.waitForTimeout(300);
    assert.deepEqual(offsets.map(([offset]) => offset), [0], `${size} does not prefetch from the top of the list`);
    const tailDistance = rows => Math.round(geometry.tailTop - viewport.height - geometry.rowPitch * rows);
    const tooEarly = tailDistance(1.5);
    if (tooEarly > 0) {
      await page.evaluate(target => window.scrollTo(0, target), tooEarly);
      await page.waitForTimeout(300);
      assert.deepEqual(offsets.map(([offset]) => offset), [0], `${size} waits while the tail is more than one row away`);
    }
    const earlyScroll = tailDistance(0.8);
    assert.ok(earlyScroll > 0 && earlyScroll < geometry.maxScroll, `${size} row trigger position is inside the scroll range`);
    const pendingEarly = page.waitForRequest(request => {
      const params = new URL(request.url()).searchParams;
      return params.get('offset') === '12';
    });
    await page.evaluate(target => window.scrollTo(0, target), earlyScroll);
    await pendingEarly;
    const scrolled = await page.evaluate(() => window.scrollY);
    assert.ok(scrolled < geometry.maxScroll, `${size} starts the next page before the exact bottom`);
    const lead = Math.round(geometry.tailTop - (scrolled + viewport.height));
    console.log(`${size}: ${geometry.columns} columns, ${Math.round(geometry.rowPitch)}px row threshold; request starts ${lead}px before the loaded tail`);
    await shot('row-preload');
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    await page.getByRole('heading', { name: '更多影片加载失败' }).waitFor();
    await shot('more-error');
    assert.ok(await page.evaluate(() => window.scrollY > 0));
    assert.equal(await cards.count(), 12);
    assert.deepEqual(offsets.map(([offset]) => offset), [0, 12]);
    await library.getByRole('button', { name: '重试' }).click();
    const loadedCount = (count) => page.waitForFunction(value => {
      window.scrollTo(0, document.scrollingElement.scrollHeight);
      return document.querySelectorAll('[aria-label="影片结果"] .poster-card').length === value;
    }, count, { timeout: 8000, polling: 100 });
    const loadTo = async count => {
      try { await loadedCount(count); }
      catch {
        const more = library.getByRole('button', { name: '加载更多' });
        if (await more.count() && await more.isVisible()) await more.click();
        await loadedCount(count);
      }
    };
    await loadTo(firstBatch * 2);
    for (let loaded = firstBatch * 2; loaded < previewCount; loaded += firstBatch) {
      await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
      await loadTo(Math.min(previewCount, loaded + firstBatch));
    }
    await page.getByText('没有更多影片', { exact: true }).waitFor();
    await page.getByRole('link', { name: /午夜信号/ }).first().waitFor();
    const allLinks = await cards.getByRole('link').evaluateAll(links => links.map(link => link.href));
    assert.equal(allLinks.length, previewCount);
    assert.equal(new Set(allLinks).size, previewCount);
    assert.deepEqual(allLinks.slice(0, 12), initialLinks);
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    await shot('library-end');
    assert.deepEqual(offsets.map(([offset]) => offset), [0, 12, 12, 24, 36, 48, 60]);

    await page.getByRole('combobox', { name: '排序', exact: true }).selectOption('publish_date:asc');
    await page.waitForFunction(() => document.querySelector('.poster-card')?.textContent.includes('CJOD-008'));
    assert.deepEqual(offsets.at(-1), [0, 'publish_date', 'asc', null, null]);
    assert.equal(await cards.count(), 12);
    const pendingTail = page.waitForRequest(request => {
      const params = new URL(request.url()).searchParams;
      return params.get('offset') === '12' && params.get('sort') === 'publish_date';
    });
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    await pendingTail;
    await page.getByText('正在加载更多影片…', { exact: true }).waitFor();
    await shot('more-loading');
    await page.getByLabel('搜索影片').fill('DEMO-001');
    await page.getByLabel('搜索影片').press('Enter');
    await page.getByRole('link', { name: /午夜信号/ }).first().waitFor();
    tailRelease.resolve();
    await tailFinished.promise;
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert.equal(await cards.count(), 2);
    assert.deepEqual(offsets.at(-1), [0, 'publish_date', 'asc', 'DEMO-001', null]);
    await page.getByLabel('搜索影片').fill('');
    await page.getByLabel('搜索影片').press('Enter');
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    assert.deepEqual(offsets.at(-1), [0, 'publish_date', 'asc', null, null]);
    await page.getByLabel('搜索影片').fill('mp4');
    await page.getByLabel('搜索影片').press('Enter');
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    await page.route('**/api/tasks/overview-groups?by=producer&*', route => route.abort('failed'), { times: 1 });
    await page.getByRole('link', { name: '片商', exact: true }).click();
    await heading('片商分类加载失败').waitFor();
    assert.equal(await cards.count(), 0);
    await shot('category-error');
    await page.getByRole('button', { name: '重试', exact: true }).click();
    const studio = page.getByRole('link', { name: 'DEMO，45 部影片' });
    await studio.waitFor();
    await shot('producer');
    await studio.click();
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    assert.deepEqual(offsets.at(-1), [0, 'publish_date', 'asc', 'mp4', 'DEMO']);
    const groupLinks = await cards.getByRole('link').evaluateAll(links => links.map(link => link.href));
    const categoryTail = page.waitForRequest(request => {
      const params = new URL(request.url()).searchParams;
      return params.get('offset') === '24' && params.get('group_by') === 'producer';
    }, { timeout: 15000 });
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    await page.waitForFunction(count => {
      window.scrollTo(0, document.scrollingElement.scrollHeight);
      return document.querySelectorAll('.poster-card').length === count;
    }, 24, { timeout: 15000, polling: 100 });
    assert.deepEqual(offsets.at(-1), [12, 'publish_date', 'asc', 'mp4', 'DEMO']);
    const loadedLinks = await cards.getByRole('link').evaluateAll(links => links.map(link => link.href));
    assert.deepEqual(loadedLinks.slice(0, 12), groupLinks);
    assert.equal(new Set(loadedLinks).size, 24);
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    await categoryTail;
    await page.getByRole('link', { name: '女优', exact: true }).click();
    await page.getByRole('link', { name: /林遥，\d+ 部影片/ }).waitFor();
    categoryTailRelease.resolve();
    await categoryTailFinished.promise;
    assert.equal(await cards.count(), 0);
    await shot('actress');
    await page.getByRole('searchbox', { name: '搜索女优名称' }).fill('无此预览女优');
    await page.getByRole('searchbox', { name: '搜索女优名称' }).press('Enter');
    await heading('没有匹配的女优分类').waitFor();
    await shot('category-empty');

    await page.getByRole('link', { name: '年份', exact: true }).click();
    await page.getByRole('link', { name: '2026，4 部影片' }).click();
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 4);
    assert.deepEqual(offsets.at(-1), [0, 'publish_date', 'asc', 'mp4', '2026']);
    assert.equal(await page.getByLabel('搜索影片').inputValue(), 'mp4');
    assert.equal(await page.getByLabel('排序').inputValue(), 'publish_date:asc');
    await shot('filter');
    await page.getByRole('link', { name: '清除分类', exact: true }).click();
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
    assert.deepEqual(offsets.at(-1), [0, 'publish_date', 'asc', 'mp4', null]);
    await page.getByRole('link', { name: '年份', exact: true }).click();
    await page.getByRole('link', { name: '2026，4 部影片' }).click();
    await page.getByRole('link', { name: /午夜信号/ }).first().waitFor();
    await page.getByLabel('搜索影片').fill('DEMO-001');
    await page.getByLabel('搜索影片').press('Enter');
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 2);
    assert.deepEqual(offsets.at(-1), [0, 'publish_date', 'asc', 'DEMO-001', '2026']);
    await page.unroute(overview);
    await page.getByRole('link', { name: '午夜信号 · DEMO-001', exact: true }).click();
    await heading('午夜信号').waitFor();
    const actors = page.locator('.film-actresses');
    await actors.getByRole('link', { name: '苏晚', exact: true }).waitFor();
    const codeLink = page.locator('.film-code-link');
    await codeLink.getByText('DEMO', { exact: true }).waitFor();
    assert.equal(new URLSearchParams((await codeLink.getAttribute('href')).split('?')[1]).get('by'), 'series');
    assert.equal(await page.locator('.film-series-card').count(), 0, 'top series card removed');
    assert.equal(await page.locator('.film-tools').count(), 0, 'film-tools bar removed');
    await actors.getByRole('link', { name: '林遥', exact: true }).click();
    const collection = page.locator('.collection-header');
    await collection.getByRole('heading', { name: '林遥', exact: true }).waitFor();
    assert.equal(await collection.locator('.collection-kind').textContent(), '女优');
    await page.goBack();
    await heading('午夜信号').waitFor();
    const management = page.locator('details.film-management');
    await management.locator('summary').click();
    await management.getByText('NFO', { exact: true }).waitFor();
    await management.getByText('整理目录', { exact: true }).waitFor();
    await management.locator('summary').click();
    await page.getByRole('button', { name: '查看剧照 1' }).click();
    await page.getByRole('dialog').waitFor();
    if (size === 'mobile') await shot('gallery');
    await page.keyboard.press('Escape');
    await page.getByRole('dialog').waitFor({ state: 'hidden' });
    await page.getByRole('status').filter({ hasText: '未在绑定媒体库中找到影片' }).waitFor();
    await page.evaluate(() => window.scrollTo(0, 0));
    await shot('detail');
    await page.goBack();
    await page.getByRole('link', { name: /午夜信号/ }).first().waitFor();

    await page.goto(`${live.url}/next#/film/preview-002`);
    const fnosLink = page.getByRole('link', { name: /飞牛影视/ });
    const fnosUrl = 'http://127.0.0.1:5666/v/video/11111111111111111111111111111111';
    await fnosLink.waitFor();
    await shot('fnos-playback');
    await page.context().route(fnosUrl, route => route.fulfill({ body: 'fnOS playback fixture' }));
    const [player] = await Promise.all([page.waitForEvent('popup'), fnosLink.click()]);
    await player.waitForURL(fnosUrl);
    await player.close();

    await navigate('整理与刮削');
    await page.getByRole('heading', { name: '新建刮削', exact: true }).waitFor();
    const source = page.getByLabel(/源路径|待处理路径/);
    await source.fill(`${live.fixture}/incoming`);
    await shot('organize');
    if (size === 'desktop') {
      await page.getByRole('button', { name: '全量刮削', exact: true }).click();
      const confirm = page.getByRole('dialog');
      await confirm.waitFor();
      assert.match(await confirm.innerText(), /确认全量刮削/);
      assert.match(await confirm.innerText(), /保留已有文件|允许覆盖|体积更大|修改时间/);
      await confirm.getByRole('button', { name: '取消' }).click();
      await source.fill(`${live.fixture}/empty`);
      const batch = { id: 'smart-gap-batch', task_type: 'gap', status: 'succeeded', name: '智能补漏：empty',
        input_directory: `${live.fixture}/empty`, preset_id: 'default', preset_name: '默认配置',
        gap_plan: { phase: 'done', message: '本地缺口计划完成：检查 1 部，发现 1 项缺口；直接创建 1 个修复子任务，跳过完整片 0 部。',
          checked: 1, total: 1, items_total: 1, items: [], counts: { new: 1 }, gap_counts: { NFO: 1 }, gap_total: 1,
          created: 1, skipped_complete: 0, skipped_attention: 0, skipped_active: 0, failed: 0, failures: [] },
        gap_batch: { total_films: 1, gap_total: 1, gap_counts: { NFO: 1 }, created_tasks: 1,
          skipped_complete: 0, skipped_attention: 0, skipped_active: 0, failed: 0, failures: [],
          message: '本地缺口计划完成：检查 1 部，发现 1 项缺口；直接创建 1 个修复子任务，跳过完整片 0 部。' } };
      await page.route('**/api/tasks/plan', route => route.fulfill({ status: 202, json: {
        tasks: [batch], count: 0, scan: false, plan: true, plan_id: batch.id, reused: false,
      } }));
      const submitted = page.waitForResponse(res => new URL(res.url()).pathname === '/api/tasks/plan' && res.request().method() === 'POST');
      await page.getByRole('button', { name: '智能刮削', exact: true }).click();
      const response = await submitted;
      assert.equal(response.status(), 202);
      assert.equal(response.request().postDataJSON().skip_scraped, true, 'smart plan checks local files only');
      assert.equal(response.request().postDataJSON().input_directory, `${live.fixture}/empty`);
      await page.locator('.scrape-tasks > li[data-focus="true"]').waitFor();
      assert.equal(await page.locator('.scan-feedback').count(), 0);
      assert.equal(await page.locator('#workbench-task-detail').count(), 0);
      assert.equal(new URL(page.url()).hash, '#/scrape');
      await shot('scan');
    }
    await page.goto(`${live.url}/next#task/preview-001`);
    await page.locator('.task-detail').getByText('第 4 张 · 已剔除 · 重复图片').waitFor();
    if (size === 'mobile') await page.locator('.task-detail').getByText('图片进度', { exact: true }).scrollIntoViewIfNeeded();
    await shot('task');

    await page.goto(`${live.url}/next#/task/preview-conflict`);
    await page.getByRole('alert').getByText('目标文件已存在，保留已有文件').waitFor();
    await shot('task-failure');

    await page.route('**/api/discovery/rankings?*', route => route.abort('failed'), { times: 1 });
    await navigate('发现');
    const rankingTab = page.getByRole('button', { name: '排行榜', exact: true });
    const subscriptionTab = page.getByRole('button', { name: '订阅', exact: true });
    assert.equal(await rankingTab.getAttribute('aria-pressed'), 'true');
    await heading('榜单加载失败').waitFor();
    await page.getByRole('button', { name: '重试', exact: true }).click();
    await page.getByText('#1', { exact: true }).waitFor();
    await page.getByText('更新时间', { exact: false }).waitFor();
    assert.equal(await page.locator('.catalog-section').count(), 1);
    assert.equal(await page.locator('.catalog-section .ranking-grid .poster-card').count(), 12);
    await shot('discover');

    await subscriptionTab.click();
    await page.getByRole('heading', { name: '订阅管理', exact: true }).waitFor();
    await page.getByRole('heading', { name: '林遥', exact: true }).waitFor();
    assert.equal(await subscriptionTab.getAttribute('aria-pressed'), 'true');
    assert.equal(await rankingTab.getAttribute('aria-pressed'), 'false');
    assert.match(new URL(page.url()).hash, /[?&]tab=subscriptions/);
    await shot('subscriptions');

    await rankingTab.click();
    await page.getByText('#1', { exact: true }).waitFor();
    await page.getByRole('button', { name: '周榜' }).click();
    await page.getByText('旧缓存', { exact: true }).waitFor();
    await page.getByText('#3', { exact: true }).waitFor();
    const retryRank = page.waitForResponse(response => response.url().includes('refresh=true'));
    await page.getByRole('button', { name: '重试榜单' }).click();
    assert.equal((await retryRank).status(), 200);
    await shot('rankings');
    await page.getByRole('combobox', { name: '来源' }).selectOption('fc2');
    await page.getByText('榜单加载失败', { exact: true }).waitFor();
    await page.getByRole('button', { name: '月榜' }).click();
    await page.getByText('FC2-1234567', { exact: true }).waitFor();

    await subscriptionTab.click();
    await page.getByRole('heading', { name: '林遥', exact: true }).waitFor();
    if (size === 'desktop') {
      const film = page.getByLabel('影片番号');
      await film.fill('invalid');
      await page.getByRole('button', { name: '订阅影片' }).click();
      await page.getByText(/请输入完整的影片番号/).waitFor();
      await film.fill('DEMO-099');
      await page.getByRole('button', { name: '订阅影片' }).click();
      const added = page.locator('.subscription-item').filter({ has: page.getByRole('heading', { name: 'DEMO-099', exact: true }) });
      await added.waitFor();
      await added.getByRole('button', { name: '暂停', exact: true }).click();
      await added.getByRole('button', { name: '恢复', exact: true }).click();
      await added.getByRole('button', { name: '暂停', exact: true }).waitFor();
      await added.getByRole('link', { name: '手动整理 DEMO-099' }).click();
      await page.getByText('待整理影片：DEMO-099', { exact: false }).waitFor();
      await page.goBack();
      await added.getByRole('button', { name: '取消订阅', exact: true }).click();
      await page.getByRole('button', { name: '确认取消订阅' }).click();
      await added.waitFor({ state: 'detached' });

      await page.getByRole('button', { name: '演员', exact: true }).click();
      await page.getByLabel('演员名称').fill('林遥');
      await page.getByRole('button', { name: '搜索演员' }).click();
      const candidates = page.getByRole('radio');
      await candidates.nth(1).waitFor();
      assert.equal(await candidates.count(), 2);
      assert.equal(await page.getByRole('button', { name: '订阅选中演员' }).isEnabled(), false);
      await page.getByRole('radio', { name: /DemoActor2/ }).check();
      const subscribed = page.waitForResponse(response => response.url().endsWith('/api/subscriptions') && response.request().method() === 'POST');
      await page.getByRole('button', { name: '订阅选中演员' }).click();
      const response = await subscribed;
      assert.equal(response.status(), 201);
      assert.equal((await response.json()).value, 'DemoActor2');
      const update = page.waitForResponse(response => response.url().endsWith('/api/subscriptions/refresh'));
      await page.getByRole('button', { name: '刷新订阅' }).click();
      assert.equal((await update).status(), 202);
      const addedActor = page.locator('.subscription-item').filter({ has: page.getByRole('link', { name: '来源资料', exact: false }) });
      await addedActor.getByRole('button', { name: '取消订阅', exact: true }).click();
      await page.getByRole('button', { name: '确认取消订阅' }).click();
      await addedActor.waitFor({ state: 'detached' });
    }

    await page.route('**/api/image-search/status', async route => {
      const response = await route.fetch();
      await route.fulfill({ response, json: { ...await response.json(), state: 'building', ready: false } });
    }, { times: 1 });
    await navigate('图搜');
    await page.getByText('正在建立索引', { exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: '开始图搜' }).isEnabled(), false);
    await page.getByText('索引就绪', { exact: true }).waitFor();
    await shot('image-search');
    const input = page.getByLabel('选择图片');
    const search = page.getByRole('button', { name: '开始图搜' });
    const poster = await page.request.get(`${live.url}/api/tasks/preview-001/cover/0`);
    assert.equal(poster.status(), 200);
    await input.setInputFiles({ name: 'poster.jpg', mimeType: 'image/jpeg', buffer: await poster.body() });
    await page.getByRole('img', { name: '待查询图片' }).evaluate(image => image.decode());
    await page.route('**/api/image-search/query', route => route.abort('failed'), { times: 1 });
    await search.click();
    await heading('图搜失败').waitFor();
    const queried = page.waitForResponse(response => response.url().endsWith('/api/image-search/query') && response.ok());
    await page.getByRole('button', { name: '重试', exact: true }).click();
    const { results } = await (await queried).json();
    assert.deepEqual(results.map(row => row.film_id), ['preview-001']);
    assert.deepEqual(results[0].versions.map(row => row.film_id), ['indexed-preview-alternate']);
    const match = page.getByRole('link', { name: /午夜信号/ });
    await match.waitFor();
    assert.equal(await page.getByRole('region', { name: '匹配影片' }).locator('.poster-card').count(), 1);
    await shot('image-results');
    await match.click();
    const filmHeading = name => page.getByRole('heading', { name, exact: true, level: 1 });
    await filmHeading('午夜信号').waitFor();
    const versions = page.getByRole('region', { name: '匹配到的版本' });
    assert.equal(await versions.getByRole('link').count(), 1);
    await versions.getByRole('link', { name: /DEMO-001-part2\.mp4/ }).click();
    await filmHeading('午夜信号（另一版本）').waitFor();
    await shot('image-version');
    await versions.getByRole('link', { name: /DEMO-001\/DEMO-001\.mp4/ }).click();
    await filmHeading('午夜信号').waitFor();
    await navigate('图搜');
    const changed = await page.evaluate(async kind => {
      const canvas = document.createElement('canvas');
      canvas.width = canvas.height = 64;
      const context = canvas.getContext('2d');
      context.fillStyle = '#00ff00'; context.fillRect(0, 0, 64, 64);
      const image = await new Promise(resolve => canvas.toBlob(resolve, 'image/png'));
      const data = new DataTransfer();
      data.items.add(new File([image], 'unrelated.png', { type: 'image/png' }));
      const target = document.querySelector('.image-drop');
      target.dispatchEvent(kind === 'paste' ? new ClipboardEvent('paste', { clipboardData: data, bubbles: true })
        : new DragEvent('drop', { dataTransfer: data, bubbles: true, cancelable: true }));
      return image.size;
    }, size === 'desktop' ? 'drop' : 'paste');
    assert.ok(changed > 0);
    await page.getByText('unrelated.png', { exact: true }).waitFor();
    await search.click();
    await heading('没有找到匹配图片').waitFor();

    await page.route('**/api/tasks?view=overview&*', route => route.abort('failed'), { times: 1 });
    await page.goto(`${live.url}/next#/library?q=${encodeURIComponent('午夜信号')}`);
    await page.getByText('影片库加载失败').waitFor();
    await shot('error');
    await page.getByRole('button', { name: '重试', exact: true }).click();
    await page.getByRole('link', { name: /午夜信号/ }).first().waitFor();
    await login(empty.url);
    await page.getByText('影片库为空').waitFor();
    await shot('empty');
    await page.getByRole('link', { name: '年份', exact: true }).click();
    await heading('暂无年份分类').waitFor();
    await shot('category-no-values');
    await navigate('图搜');
    await page.getByText('索引中没有图片', { exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: '开始图搜' }).isEnabled(), false);
    assert.deepEqual(errors, []);
    console.log(`${size}: search, sort, filter, detail, scan, task errors, discovery tabs, rankings, subscriptions, image search, retry and empty passed`);
  } finally {
    await page.close();
  }
}

async function verifyFilm(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const heading = name => page.getByRole('heading', { name, exact: true, level: 1 }).first();
  async function shot(name) {
    await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]:not([hidden])')].every(image => {
      const bounds = image.getBoundingClientRect();
      const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight && bounds.right > 0 && bounds.left < innerWidth;
      return !visible || (image.complete && image.naturalWidth > 0);
    }));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows ${size}`);
    if (output && (!screenshotPages || screenshotPages.includes(name))) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
  }
  async function login() {
    await page.goto(`${live.url}/next`);
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await heading('影片库').waitFor();
  }
  const film = id => page.goto(`${live.url}/next#/film/${id}`);
  try {
    await login();
    const unmatchedResponse = page.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks/preview-001/playback');
    const backdropResponse = page.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks/preview-001/backdrop');
    await film('preview-001');
    await heading('午夜信号').waitFor();
    assert.equal((await unmatchedResponse).status(), 404, 'playback lookup runs on open');
    const hero = page.locator('.film-artwork img');
    await hero.waitFor();
    assert.ok(await hero.evaluate(async image => {
      await image.decode();
      return image.naturalWidth > 0 && image.naturalHeight > 0;
    }), 'detail hero decodes');
    assert.match(await hero.getAttribute('src'), /\/backdrop\?/, 'detail hero requests the wide fanart entry');
    assert.doesNotMatch(await hero.getAttribute('src'), /\/fanart\/|\/cover\//, 'detail hero is not a still or poster');
    assert.deepEqual(await hero.evaluate(async image => {
      await image.decode();
      const bitmap = await createImageBitmap(await (await fetch(image.currentSrc)).blob());
      return [bitmap.width, bitmap.height];
    }), [640, 360], 'detail hero decodes the small fanart derivative without upscaling');
    const backdrop = page.locator('.film-detail-backdrop-image');
    await backdrop.waitFor();
    await page.waitForFunction(() => {
      const element = document.querySelector('.film-detail-backdrop-image');
      return Boolean(element && getComputedStyle(element).backgroundImage.includes('/backdrop?'));
    });
    assert.equal((await backdropResponse).status(), 200, 'backdrop lookup runs on open');
    const backdropBackground = await backdrop.evaluate(element => getComputedStyle(element).backgroundImage);
    assert.match(backdropBackground, /\/backdrop\?/, 'backdrop requests the wide fanart entry');
    assert.doesNotMatch(backdropBackground, /\/fanart\/|\/cover\//, 'backdrop is not a still or poster');
    assert.equal(await page.locator('.film-detail-backdrop img').count(), 0, 'blurred base decodes no second image');
    assert.deepEqual(await backdrop.evaluate(async element => {
      const background = getComputedStyle(element).backgroundImage;
      const url = background.replace(/^url\(["']?/, '').replace(/["']?\)$/, '');
      const bitmap = await createImageBitmap(await (await fetch(url)).blob());
      return [bitmap.width, bitmap.height];
    }), [640, 360], 'backdrop decodes the small fanart derivative without upscaling');
    await shot('detail-fanart-hero');

    await page.getByRole('status').filter({ hasText: '未在绑定媒体库中找到影片' }).waitFor();
    assert.equal(await page.getByRole('button', { name: /查找播放入口/ }).count(), 0, 'manual playback search removed');
    await shot('playback-unmatched');

    const back = page.getByRole('link', { name: '返回影片库' });
    assert.equal(await back.getAttribute('href'), '#/library');
    await back.click();
    await heading('影片库').waitFor();

    await film('preview-003');
    await heading('纸上月球').waitFor();
    const before = await page.request.get(`${live.url}/api/tasks/preview-003/cover/0?thumbnail=true`);
    const beforeEtag = before.headers()['etag'];
    const source = await page.request.get(`${live.url}/api/tasks/preview-00${size === 'desktop' ? 4 : 5}/fanart/0`);
    const buffer = await source.body();
    const upload = await page.request.put(`${live.url}/api/tasks/preview-003/artwork/cover/0`, {
      multipart: { file: { name: 'cover.jpg', mimeType: 'image/jpeg', buffer } },
    });
    assert.equal(upload.status(), 200, 'cover replacement accepted');
    await page.reload();
    await heading('纸上月球').waitFor();
    assert.match(await page.locator('.film-artwork img').getAttribute('src'), /\/backdrop\?/,
      'replacing the poster keeps the wide fanart hero');
    const after = await page.request.get(`${live.url}/api/tasks/preview-003/cover/0?thumbnail=true`);
    assert.notEqual(after.headers()['etag'], beforeEtag, 'replaced cover bypasses stale cache');
    await shot('detail-replaced');

    let thumbnailRequests = 0;
    const brokenThumbnail = '**/api/tasks/preview-008/cover/0*thumbnail=true';
    await page.route(brokenThumbnail, route => { thumbnailRequests += 1; return route.fulfill({ status: 500, body: '' }); });
    await film('preview-008');
    await heading('无人电台').waitFor();
    const heroOnly = page.locator('.film-artwork img');
    await heroOnly.waitFor();
    assert.match(await heroOnly.getAttribute('src'), /\/backdrop\?/, 'detail does not fall back to the poster');
    assert.equal(thumbnailRequests, 1, 'detail requests the poster thumbnail once');
    await page.locator('.film-poster-thumb .artwork-missing').waitFor();
    await shot('detail-fanart-only-hero');
    await page.unroute(brokenThumbnail);

    const missing = '**/api/tasks/preview-006/cover/0*';
    const missingBackdrop = '**/api/tasks/preview-006/backdrop*';
    await page.route(missing, route => route.fulfill({ status: 404, body: '' }));
    await page.route(missingBackdrop, route => route.fulfill({ status: 404, body: '' }));
    await film('preview-006');
    await page.locator('.film-detail:not(.film-detail-skeleton)').waitFor();
    await page.waitForFunction(() => !document.querySelector('.film-artwork img')
      && !(document.querySelector('.film-detail-backdrop-image')?.style.backgroundImage || '').includes('/backdrop?'));
    await page.waitForFunction(() => getComputedStyle(document.querySelector('.film-detail:not(.film-detail-skeleton) .film-detail-backdrop')).backgroundColor === 'rgb(38, 35, 36)');
    assert.equal(await page.locator('.film-detail-backdrop-image').evaluate(element => getComputedStyle(element).backgroundImage), 'none',
      'missing fanart leaves the blurred base without a background image');
    assert.equal(await page.locator('.film-artwork').evaluate(element => getComputedStyle(element).backgroundColor),
      'rgb(38, 35, 36)', 'missing fanart.jpg keeps the hero base color');
    assert.equal(await page.locator('.film-detail-backdrop').evaluate(element => getComputedStyle(element).backgroundColor),
      'rgb(38, 35, 36)', 'missing fanart.jpg keeps the base backdrop color');
    assert.equal(await page.locator('.film-detail img[src*="/cover/"]').count(), 0, 'missing fanart.jpg does not fall back to the poster');
    await shot('detail-missing-fanart');
    await page.unroute(missing);
    await page.unroute(missingBackdrop);

    const fnosUrl = 'http://127.0.0.1:5666/v/video/11111111111111111111111111111111';
    await page.context().route(fnosUrl, route => route.fulfill({ body: 'fnOS playback fixture' }));
    const matchedResponse = page.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks/preview-002/playback');
    await film('preview-002');
    await heading('海岸放映室').waitFor();
    assert.equal((await matchedResponse).status(), 200, 'playback lookup runs on open');
    await page.locator('.film-code-link').getByText('CJOD', { exact: true }).waitFor();
    await page.locator('.film-actresses').getByRole('link', { name: '纪舟', exact: true }).waitFor();
    const fnosLink = page.getByRole('link', { name: /飞牛影视 · 海岸放映室/ });
    await fnosLink.waitFor();
    assert.equal(await fnosLink.getAttribute('href'), fnosUrl);
    const [player] = await Promise.all([page.waitForEvent('popup'), fnosLink.click()]);
    await player.waitForURL(fnosUrl);
    await player.close();
    await shot('fnos-playback');
    await page.context().unroute(fnosUrl);

    const failed = '**/api/tasks/preview-007/playback';
    await page.route(failed, route => route.fulfill({
      status: 503, contentType: 'application/json', body: JSON.stringify({ detail: '媒体服务暂时不可用' }),
    }));
    await film('preview-007');
    await page.getByRole('alert').filter({ hasText: '播放入口不可用：媒体服务暂时不可用' }).waitFor();
    await shot('playback-error');
    await page.unroute(failed);
    assert.deepEqual(errors, []);
    console.log(`${size}: detail cover decode, replacement, missing cover and automatic playback passed`);
  } finally {
    await page.close();
  }
}

async function verifyWorkbench(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', error => errors.push(error));
  const heading = name => page.getByRole('heading', { name, exact: true }).first();
  async function shot(name) {
    await page.waitForFunction(() => [...document.querySelectorAll('img[data-artwork]:not([hidden])')].every(image => {
      const bounds = image.getBoundingClientRect();
      const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight && bounds.right > 0 && bounds.left < innerWidth;
      return !visible || (image.complete && image.naturalWidth > 0);
    }));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows ${size}`);
    if (output && (!screenshotPages || screenshotPages.includes(name))) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
  }
  async function signIn(username) {
    await page.context().clearCookies();
    await page.goto(`${live.url}/next#/library`);
    await page.getByLabel('用户名').fill(username);
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await heading('影片库').waitFor();
  }
  async function open(name) {
    if (size === 'mobile') await page.getByRole('button', { name: '菜单' }).click();
    const nav = size === 'mobile' ? page.getByRole('dialog').getByRole('navigation') : page.getByRole('navigation', { name: '主导航' });
    const link = nav.getByRole('link', { name, exact: true });
    await link.scrollIntoViewIfNeeded();
    await link.click();
    await heading(name).waitFor();
    assert.equal(new URL(page.url()).hash.startsWith('#/'), true);
  }
  try {
    await signIn('preview');
    if (size === 'mobile') await page.getByRole('button', { name: '菜单' }).click();
    const nav = size === 'mobile' ? page.getByRole('dialog').getByRole('navigation') : page.getByRole('navigation', { name: '主导航' });
    for (const hidden of ['AI 助手', '系统设置', '渠道健康']) assert.equal(await nav.getByRole('link', { name: hidden, exact: true }).count(), 0, `${hidden} hidden from operator`);
    for (const shown of ['下载管理', '整理与刮削', '飞牛同步']) assert.equal(await nav.getByRole('link', { name: shown, exact: true }).count(), 1, `${shown} shown to operator`);
    if (size === 'mobile') await page.getByRole('button', { name: '关闭菜单' }).click();
    await page.goto(`${live.url}/next#/settings`);
    await heading('权限不足').waitFor();
    await page.goto(`${live.url}/next#/ai-scrape`);
    await heading('权限不足').waitFor();

    await page.goto(`${live.url}/next#/library`);
    await heading('影片库').waitFor();
    await open('下载管理');
    await page.getByText('尚未添加下载器', { exact: true }).waitFor();
    await shot('downloads');
    await open('整理与刮削');
    await page.getByRole('heading', { name: '任务与进度', exact: true }).waitFor();
    await shot('scrape');
    await open('飞牛同步');
    await page.getByRole('heading', { name: '同步状态', exact: true }).waitFor();
    await shot('fnos-bridge');
    assert.deepEqual(errors, []);

    await signIn('preview-admin');
    if (size === 'mobile') await page.getByRole('button', { name: '菜单' }).click();
    const adminNav = size === 'mobile' ? page.getByRole('dialog').getByRole('navigation') : page.getByRole('navigation', { name: '主导航' });
    for (const shown of ['AI 助手', '系统设置', '下载管理', '整理与刮削', '飞牛同步']) assert.equal(await adminNav.getByRole('link', { name: shown, exact: true }).count(), 1, `${shown} shown to admin`);
    assert.equal(await adminNav.getByRole('link', { name: '渠道健康', exact: true }).count(), 0, 'channel health is not a sidebar entry');
    if (size === 'mobile') await page.getByRole('button', { name: '关闭菜单' }).click();
    await page.goto(`${live.url}/next#/settings`);
    await heading('系统设置').waitFor();
    await page.getByRole('navigation', { name: '设置分类' }).waitFor();
    await shot('settings');
    await page.goto(`${live.url}/next#/ai-scrape`);
    await heading('AI 助手').waitFor();
    await shot('assistant');
    await page.goto(`${live.url}/next#/downloads`);
    await heading('下载管理').waitFor();
    await page.getByRole('link', { name: '配置下载器', exact: true }).waitFor();
    assert.deepEqual(errors, []);
    console.log(`${size}: workbench routes, permissions and navigation passed`);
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
    const deep = await browser.newPage();
    try {
      await deep.goto(`${live.url}/next#/film/preview-001`);
      await deep.getByLabel('用户名').fill('preview');
      await deep.getByLabel('密码').fill('javsp-local-preview');
      await deep.getByRole('button', { name: '登录', exact: true }).click();
      await deep.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();
      const session = (await deep.context().cookies()).find(cookie => cookie.name.startsWith('javsp_web_session'));
      assert.equal(session?.httpOnly, true);
      await deep.reload();
      await deep.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();
      await deep.goto(`${live.url}/classic#overview`);
      await deep.getByRole('heading', { name: '影片库', exact: true }).waitFor();
      assert.equal(new URL(deep.url()).hash, '#/library');
      await deep.reload();
      await deep.getByRole('heading', { name: '影片库', exact: true }).waitFor();
      await deep.goto(`${live.url}/next#/film/preview-001`);
      await deep.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();
      await deep.getByRole('button', { name: '退出', exact: true }).click();
      await deep.getByLabel('用户名').waitFor();
      assert.equal((await deep.request.get(`${live.url}/api/auth/me`)).status(), 401);
      await deep.getByLabel('用户名').fill('preview');
      await deep.getByLabel('密码').fill('javsp-local-preview');
      await deep.getByRole('button', { name: '登录', exact: true }).click();
      await deep.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();
      await deep.context().clearCookies();
      await deep.getByRole('navigation', { name: '主导航' }).getByRole('link', { name: '发现', exact: true }).click();
      await deep.getByText('会话已过期，请重新登录。').waitFor();
    } finally {
      await deep.close();
    }
    const root = await fetch(live.url + '/');
    assert.equal(root.status, 200);
    assert.match(await root.text(), /assets\/next\/app\.js/);
    const old = await fetch(live.url + '/classic');
    assert.equal(old.status, 200);
    const oldHtml = await old.text();
    assert.match(oldHtml, /location\.replace\('\/#'/);
    assert.doesNotMatch(oldHtml, /data-view="scrape"/);
    if (image) {
      const noVncPage = await fetch(live.url + '/google-browser/vnc.html');
      assert.equal(noVncPage.status, 200);
      assert.match(await noVncPage.text(), /noVNC/);
      const noVncModule = await fetch(live.url + '/google-browser/app/ui.js');
      assert.equal(noVncModule.status, 200);
    }
    const forbidden = await fetch(live.url + '/api/tasks?view=overview');
    assert.equal(forbidden.status, 401);
    await verify(browser, live, empty, 'desktop', sizing.desktop);
    await verify(browser, live, empty, 'mobile', sizing.mobile);
    await verifyFilm(browser, live, 'desktop', sizing.desktop);
    await verifyFilm(browser, live, 'mobile', sizing.mobile);
    await verifyWorkbench(browser, live, 'desktop', sizing.desktop);
    await verifyWorkbench(browser, live, 'mobile', sizing.mobile);
  } finally {
    await browser?.close();
    live.stop();
    empty?.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
