const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const shots = process.env.NEXT_TASK_ENTRY_SCREENSHOTS && path.resolve(root, process.env.NEXT_TASK_ENTRY_SCREENSHOTS);

async function shot(page, name) {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, `${name}.png`), animations: 'disabled' });
}

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port), '--task-detail'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 150; attempt++) {
      if (spawnError) throw spawnError;
      const ready = (await fetch(url + '/health').catch(() => null))?.ok;
      if (ready) return { url, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) { child.kill(); throw error; }
}

async function login(page) {
  await page.getByLabel('用户名').fill('preview-admin');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
}

const listScroll = page => page.locator('.scrape-tasks').evaluate(element => element.scrollTop);

const cardLayout = page => page.evaluate(() => {
  const box = element => element.getBoundingClientRect();
  const list = document.querySelector('.scrape-tasks');
  const card = id => document.querySelector(`.scrape-tasks > li[data-task-id="${id}"]`);
  const classic = card('preview-classic');
  const longCard = card('preview-012');
  const title = classic.querySelector('.scrape-task-title');
  const status = classic.querySelector('.scrape-task-status');
  const longTitle = longCard.querySelector('.scrape-task-title');
  const longStatus = longCard.querySelector('.scrape-task-status');
  const cardBox = box(classic);
  const titleBox = box(title);
  const statusBox = box(status);
  return {
    classicHeight: cardBox.height,
    longHeight: box(longCard).height,
    titleStatusTop: Math.abs(titleBox.top - statusBox.top),
    longTitleStatusTop: Math.abs(box(longTitle).top - box(longStatus).top),
    statusRightGap: cardBox.right - statusBox.right,
    longStatusRightGap: box(longCard).right - box(longStatus).right,
    titleWidth: titleBox.width,
    longTitleWidth: box(longTitle).width,
    longTitleGap: box(longStatus).left - box(longTitle).right,
    metaSpread: Math.max(...[...classic.querySelectorAll('.scrape-task-source, .scrape-task-stat')]
      .map(element => box(element).top)) - Math.min(...[...classic.querySelectorAll('.scrape-task-source, .scrape-task-stat')]
      .map(element => box(element).top)),
    listHeight: list.clientHeight,
    rowsPerList: Math.floor((list.clientHeight + 6) / (cardBox.height + 6)),
    overflow: document.documentElement.scrollWidth - window.innerWidth,
  };
});

function assertCompact(layout, label, rows) {
  assert.ok(layout.classicHeight <= 70, `${label}: completed card is compact (${layout.classicHeight}px)`);
  assert.ok(layout.longHeight <= 80, `${label}: long-title card stays compact (${layout.longHeight}px)`);
  assert.ok(layout.titleStatusTop < 8, `${label}: title and status share a row`);
  assert.ok(layout.longTitleStatusTop < 8, `${label}: long title does not push the status down`);
  assert.ok(layout.statusRightGap >= 0 && layout.statusRightGap <= 14, `${label}: status stays at the card edge`);
  assert.ok(layout.longStatusRightGap >= 0 && layout.longStatusRightGap <= 14, `${label}: long title keeps status at the edge`);
  assert.ok(layout.longTitleWidth >= 180, `${label}: long title keeps enough width (${layout.longTitleWidth}px)`);
  assert.ok(layout.longTitleGap >= 0, `${label}: long title never overlaps the status (${layout.longTitleGap}px gap)`);
  assert.ok(label !== 'desktop' || layout.metaSpread <= 2, `${label}: metadata uses one row (${layout.metaSpread}px spread)`);
  assert.ok(layout.rowsPerList >= rows, `${label}: at least ${rows} compact rows fit the list (${layout.rowsPerList})`);
  assert.ok(layout.overflow <= 0, `${label}: no horizontal overflow`);
}

(async () => {
  const live = await start(Number(process.env.NEXT_TASK_ENTRY_PORT || 18997));
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(12000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.goto(`${live.url}/next#/scrape`);
    await login(page);
    await page.locator('.scrape-tasks > li').first().waitFor();

    assertCompact(await cardLayout(page), 'desktop', 8);
    assert.equal(await page.locator('[data-task-id="preview-classic"] .scrape-task-status').innerText(), '已完成');
    assert.equal(await page.locator('[data-task-id="preview-images-failed"] .scrape-task-status').innerText(), '失败');
    assert.equal(await page.locator('[data-task-id="preview-running-cover"] .scrape-task-status').innerText(), '处理中');
    assert.equal(await page.locator('[data-task-id="preview-images-failed"]').getByRole('button', { name: '重试', exact: true }).count(), 1);
    assert.equal(await page.locator('[data-task-id="preview-running-cover"]').getByRole('button', { name: '取消', exact: true }).count(), 1);
    await shot(page, 'desktop-00-task-card-list');
    await page.getByLabel('搜索任务').fill('碎片日记');
    await page.getByLabel('搜索任务').press('Enter');
    await page.locator('[data-task-id="preview-012"]').waitFor();
    await page.locator('#workbench-tasks').evaluate(element => element.scrollIntoView({ block: 'start' }));
    await shot(page, 'desktop-00b-long-title');
    await page.getByLabel('搜索任务').fill('');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.locator('[data-task-id="preview-classic"]').waitFor();
    const stills = page.locator('[data-task-id="preview-classic"] .scrape-task-stills');
    await stills.locator('summary').click();
    assert.equal(await stills.getAttribute('open'), '', 'per-image progress expands without leaving the list');
    assert.match(page.url(), /#\/scrape$/);
    await stills.locator('summary').click();

    assert.equal(await page.getByRole('button', { name: '日志', exact: true }).count(), 0, 'cards no longer expose a log button');
    assert.equal(await page.getByRole('button', { name: '影片详情', exact: true }).count(), 0, 'cards no longer expose a film-detail button');
    assert.equal(await page.getByRole('button', { name: '详细结果', exact: true }).count(), 0, 'cards no longer expose a scan-result button');

    // Filters and pagination become part of the return snapshot.
    await page.getByLabel('搜索任务').fill('DEMO');
    await page.getByLabel('搜索任务').press('Enter');
    await page.locator('.scrape-metrics .button').filter({ hasText: '已完成' }).click();
    await page.getByText('第 1–12 条，共', { exact: false }).waitFor();
    await page.getByRole('button', { name: '下一页', exact: true }).click();
    await page.getByText('第 13–', { exact: false }).waitFor();
    const pagingText = await page.locator('.scrape-pagination small').innerText();
    assert.match(pagingText, /^第 13–\d+ 条，共 \d+ 条$/);
    const listTop = await page.locator('.scrape-tasks').evaluate(element => {
      element.scrollTop = 140;
      return element.scrollTop;
    });
    const windowTop = await page.evaluate(() => { window.scrollTo(0, 420); return window.scrollY; });
    assert.ok(listTop > 0, 'task list itself can scroll');
    assert.ok(windowTop > 0, 'workbench page can scroll');
    await shot(page, 'desktop-01-filtered-page');
    const openedId = await page.locator('.scrape-tasks > li').nth(4).getAttribute('data-task-id');
    await page.locator('.scrape-tasks > li').nth(4).locator('a.scrape-task-entry').evaluate(element => element.click());
    await page.waitForURL(/#\/task\//);
    assert.ok(page.url().includes(`#/task/${encodeURIComponent(openedId)}`), 'card body opens the task detail route');
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    await page.locator('.task-detail').waitFor();
    await page.locator('.task-log').waitFor();
    assert.equal(await page.locator('.task-log').count(), 1, 'task log is available on the detail page');
    assert.equal(await page.locator('.task-detail-return').evaluate(element => getComputedStyle(element).display), 'flex');
    await shot(page, 'desktop-02-task-detail');
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);
    await page.locator('.scrape-tasks > li').first().waitFor();
    assert.equal(await page.getByLabel('搜索任务').inputValue(), 'DEMO', 'search is restored');
    assert.equal(await page.locator('.scrape-metrics .button').filter({ hasText: '已完成' }).getAttribute('aria-pressed'), 'true', 'status filter is restored');
    assert.equal(await page.locator('.scrape-pagination small').innerText(), pagingText, 'page number is restored');
    await page.waitForFunction(top => window.scrollY === top, windowTop);
    await page.waitForFunction(top => document.querySelector('.scrape-tasks')?.scrollTop === top, listTop);
    assert.equal(await listScroll(page), listTop, 'task list scroll position is restored');
    await shot(page, 'desktop-03-restored');

    // A real click and keyboard activation both enter the detail page.
    await page.locator('.scrape-metrics .button').first().click();
    await page.getByLabel('搜索任务').fill('');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    const firstEntry = page.locator('.scrape-tasks > li').first().locator('a.scrape-task-entry');
    await firstEntry.click({ position: { x: 20, y: 18 } });
    await page.waitForURL(/#\/task\//);
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);
    await page.locator('.scrape-tasks > li').first().waitFor();
    const keyboardEntry = page.locator('.scrape-tasks > li').nth(1).locator('a.scrape-task-entry');
    await keyboardEntry.focus();
    await keyboardEntry.press('Enter');
    await page.waitForURL(/#\/task\//);
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).waitFor();
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);

    // A direct detail URL returns to the default workbench list.
    await page.goto(`${live.url}/next#/task/preview-classic`);
    await page.locator('.task-detail').waitFor();
    await page.getByRole('link', { name: '返回整理与刮削', exact: true }).click();
    await page.waitForURL(/#\/scrape$/);
    await page.locator('.scrape-tasks > li').first().waitFor();
    assert.equal(await page.getByLabel('搜索任务').inputValue(), '', 'direct detail does not invent a search');
    assert.equal(await page.locator('.scrape-metrics .button').filter({ hasText: '全部' }).getAttribute('aria-pressed'), 'true', 'direct detail does not invent a status filter');
    assert.match(await page.locator('.scrape-pagination small').innerText(), /^第 1–12 条/);
    assert.equal(await page.evaluate(() => window.scrollY), 0, 'direct detail returns to the top of the default list');

    // Mobile round trip keeps the back control usable and the layout inside the viewport.
    const mobile = await browser.newPage({ viewport: { width: 390, height: 844 } });
    mobile.setDefaultTimeout(12000);
    const mobileErrors = [];
    mobile.on('pageerror', error => mobileErrors.push(error.message));
    await mobile.goto(`${live.url}/next#/scrape`);
    await login(mobile);
    await mobile.locator('.scrape-tasks > li').first().waitFor();
    assertCompact(await cardLayout(mobile), 'mobile', 7);
    await mobile.locator('#workbench-tasks').evaluate(element => element.scrollIntoView({ block: 'start' }));
    await shot(mobile, 'mobile-00-task-card-list');
    await mobile.getByLabel('搜索任务').fill('碎片日记');
    await mobile.getByLabel('搜索任务').press('Enter');
    await mobile.locator('[data-task-id="preview-012"]').waitFor();
    await mobile.locator('#workbench-tasks').evaluate(element => element.scrollIntoView({ block: 'start' }));
    await shot(mobile, 'mobile-00b-long-title');
    await mobile.getByLabel('搜索任务').fill('海岸放映室');
    await mobile.getByLabel('搜索任务').press('Enter');
    await mobile.getByText('海岸放映室：老码头最后一夜', { exact: false }).waitFor();
    await mobile.locator('.scrape-tasks > li').first().locator('a.scrape-task-entry').click({ position: { x: 20, y: 18 } });
    await mobile.waitForURL(/#\/task\//);
    const back = mobile.getByRole('link', { name: '返回整理与刮削', exact: true });
    await back.waitFor();
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile detail does not overflow');
    const backBox = await back.boundingBox();
    assert.ok(backBox && backBox.width > 0 && backBox.height >= 30, 'mobile back control keeps a usable target');
    await mobile.locator('.task-log').waitFor();
    await shot(mobile, 'mobile-01-task-detail');
    await back.click();
    await mobile.waitForURL(/#\/scrape$/);
    await mobile.locator('.scrape-tasks > li').first().waitFor();
    assert.equal(await mobile.getByLabel('搜索任务').inputValue(), '海岸放映室', 'mobile search is restored');
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile workbench does not overflow');
    await shot(mobile, 'mobile-02-restored');

    assert.deepEqual(errors, []);
    assert.deepEqual(mobileErrors, []);
    console.log('desktop/mobile: card entry, back button, filter/page/scroll restore, direct link, keyboard, logs passed');
    await mobile.close();
    await page.close();
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
