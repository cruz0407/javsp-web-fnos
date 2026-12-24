// #259 L-2 / L-3 / L-4 browser regression.
//
// L-2: the film detail keeps one decoded backdrop <img>; the blurred base is a
//      CSS background reusing the hero's selected URL (one backdrop request).
// L-3: a library summary has no preview fields, but the detail payload does:
//      opening a film must not issue /preview/status; while the task detail
//      polls (2.5s) a running preview does not additionally poll status (1.5s);
//      an idle task with a running preview keeps the status poll.
// L-4: manual collection judgement patches the detail and cached overview cards
//      without refetching overview pages/playback/status/children; the library
//      probe refresh reloads only the first overview page; a cover edit does not
//      reload the visible task records list.
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_WASTE_FIX_SCREENSHOTS && path.resolve(root, process.env.NEXT_WASTE_FIX_SCREENSHOTS);
const port = Number(process.env.NEXT_WASTE_FIX_PORT || 18956);

async function start() {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python',
    ['scripts/next_preview.py', '--port', String(port), '--cover-edit'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 300; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) { child.kill(); throw error; }
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

async function shot(page, name) {
  if (!output) return;
  await mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, name), animations: 'disabled' });
}

function recordRequests(page) {
  const requests = [];
  page.on('request', request => {
    const parsed = new URL(request.url());
    if (!parsed.pathname.startsWith('/api/')) return;
    requests.push({ method: request.method(), path: parsed.pathname, search: parsed.search });
  });
  return requests;
}

const count = (requests, predicate) => requests.filter(predicate).length;
const listRequests = requests => requests.filter(item => item.path === '/api/tasks' && item.method === 'GET');

async function verifyFilmRequestScope(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const requests = recordRequests(page);
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/library?q=DEMO-002`);
    await page.locator('.poster-card a').first().waitFor();
    const mark = requests.length;
    await page.locator('.poster-card a').first().click();
    await page.getByTestId('film-title').waitFor();
    await page.waitForFunction(() => {
      const hero = document.querySelector('.film-artwork img');
      const base = document.querySelector('.film-detail-backdrop-image');
      return Boolean(hero && hero.complete && hero.naturalWidth > 0 && base
        && getComputedStyle(base).backgroundImage.includes('/backdrop?'));
    });
    await page.waitForTimeout(350);
    const opened = requests.slice(mark);
    assert.equal(count(opened, item => item.path === '/api/tasks/preview-002' && item.method === 'GET'), 1,
      'one detail request');
    assert.equal(count(opened, item => item.path === '/api/tasks/preview-002/preview/status'), 0,
      'the detail payload settles preview_status without an extra status read');
    assert.equal(count(opened, item => item.path === '/api/tasks/preview-002/playback'), 1,
      'the first-screen play entry keeps exactly one playback lookup');
    assert.equal(count(opened, item => item.path === '/api/tasks/preview-002/backdrop'), 1,
      'one backdrop derivative serves both the hero and the blurred base');
    assert.equal(await page.locator('.film-artwork img').count(), 1, 'one hero backdrop image');
    assert.equal(await page.locator('.film-detail-backdrop img').count(), 0,
      'the blurred base adds no second decoded backdrop <img>');
    const backdrop = await page.evaluate(() => {
      const hero = document.querySelector('.film-artwork img');
      const base = document.querySelector('.film-detail-backdrop-image');
      const background = base ? getComputedStyle(base).backgroundImage : '';
      return {
        hero: hero ? hero.currentSrc : '',
        background: background.replace(/^url\(["']?/, '').replace(/["']?\)$/, ''),
        filter: base ? getComputedStyle(base).filter : '',
        opacity: base ? getComputedStyle(base).opacity : '',
        heroOpacity: hero ? getComputedStyle(hero).opacity : '',
        heroBox: hero ? [Math.round(hero.getBoundingClientRect().width), Math.round(hero.getBoundingClientRect().height)] : null,
        baseBox: base ? [Math.round(base.getBoundingClientRect().width), Math.round(base.getBoundingClientRect().height)] : null,
      };
    });
    assert.equal(backdrop.background, backdrop.hero, 'the blurred base reuses the hero-selected URL');
    assert.match(backdrop.filter, /blur\(42px\)/, 'the blurred base keeps its filter');
    assert.equal(backdrop.heroOpacity, '1', 'the hero stays at full opacity');
    assert.ok(backdrop.heroBox[0] > 0 && backdrop.heroBox[1] > 0, 'the hero keeps its layout box');
    assert.ok(backdrop.baseBox[0] >= backdrop.heroBox[0] && backdrop.baseBox[1] >= backdrop.heroBox[1],
      'the blurred base still covers the hero area');
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 1440, 'detail has no horizontal overflow');
    await shot(page, 'waste-detail-desktop.png');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function overrideDetail(page, mutate) {
  await page.route(/\/api\/tasks\/preview-002(\?.*)?$/, async route => {
    if (route.request().method() !== 'GET') return route.continue();
    const response = await route.fetch();
    const json = await response.json();
    mutate(json);
    await route.fulfill({ response, json });
  });
}

async function verifyPreviewPolling(browser, live) {
  {
    // Active task: the 2.5s detail poll is the live preview source.
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(12000);
    const requests = recordRequests(page);
    await overrideDetail(page, task => {
      task.status = 'running';
      task.preview_gap = true;
      task.preview_status = 'running';
      task.preview_stage = 'extract';
      task.frames_done = 12;
      task.frames_total = 40;
      task.preview_columns = 4;
    });
    try {
      await login(page, live.url);
      await page.goto(`${live.url}/next#/film/preview-002`);
      await page.getByTestId('film-title').waitFor();
      await page.getByText('抽帧中 12 / 40', { exact: true }).waitFor();
      const deadline = Date.now() + 7000;
      while (Date.now() < deadline && count(requests, item => item.path === '/api/tasks/preview-002') < 2) {
        await page.waitForTimeout(120);
      }
      const detailReads = count(requests, item => item.path === '/api/tasks/preview-002' && item.method === 'GET');
      assert.ok(detailReads >= 2, `the active task detail is polled (${detailReads})`);
      assert.equal(count(requests, item => item.path.endsWith('/preview/status')), 0,
        'a running preview does not add a 1.5s status poll over the 2.5s detail poll');
    } finally {
      await page.close();
    }
  }
  {
    // Idle task with a running preview: no detail poll exists, so status polls.
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(12000);
    const requests = recordRequests(page);
    await overrideDetail(page, task => {
      task.status = 'succeeded';
      task.preview_gap = true;
      task.preview_status = 'running';
      task.preview_stage = 'extract';
      task.frames_done = 12;
      task.frames_total = 40;
      task.preview_columns = 4;
    });
    await page.route(/\/api\/tasks\/preview-002\/preview\/status$/, route => route.fulfill({
      json: { status: 'running', stage: 'extract', frames_done: 12, frames_total: 40, columns: 4, error: '' },
    }));
    try {
      await login(page, live.url);
      await page.goto(`${live.url}/next#/film/preview-002`);
      await page.getByTestId('film-title').waitFor();
      await page.getByText('抽帧中 12 / 40', { exact: true }).waitFor();
      const deadline = Date.now() + 5000;
      while (Date.now() < deadline && count(requests, item => item.path.endsWith('/preview/status')) < 1) {
        await page.waitForTimeout(120);
      }
      assert.ok(count(requests, item => item.path.endsWith('/preview/status')) >= 1,
        'an idle task with a running preview keeps the status poll');
      assert.equal(count(requests, item => item.path === '/api/tasks/preview-002' && item.method === 'GET'), 1,
        'an idle task detail is not polled');
    } finally {
      await page.close();
    }
  }
}

async function verifyCollectionScope(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const requests = recordRequests(page);
  try {
    await login(page, live.url);
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length >= 12);
    // Load a second page so an over-broad invalidation would replay both pages.
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    let card = page.locator('.poster-card[data-film-id="preview-004"]');
    for (let attempt = 0; attempt < 8 && !(await card.count()); attempt += 1) {
      await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
      await page.waitForTimeout(300);
      card = page.locator('.poster-card[data-film-id="preview-004"]');
    }
    assert.ok(await card.count() > 0, 'collection fixture is loaded in the visible library range');
    await card.scrollIntoViewIfNeeded();
    await page.waitForTimeout(200);
    const cardsBefore = await page.locator('[aria-label="影片结果"] .poster-card').count();
    assert.ok(cardsBefore >= 24, `multiple pages stay loaded (${cardsBefore})`);
    await page.evaluate(() => {
      window.__wasteCard = document.querySelector('.poster-card[data-film-id="preview-004"]');
    });
    await card.locator('a').click();
    await page.getByTestId('film-title').waitFor();
    const chip = page.locator('.collection-chip');
    assert.equal(await chip.textContent(), '合集', 'fixture starts as an automatic collection');
    await page.getByText('管理与诊断', { exact: true }).click();
    await page.locator('.film-collection').waitFor();
    const mark = requests.length;
    await page.locator('.film-collection').getByRole('button', { name: '标记非合集' }).click();
    await page.getByText('已保存人工判定。').waitFor();
    await page.waitForFunction(() => document.querySelector('.collection-chip')?.textContent === '非合集 · 人工');
    const during = requests.slice(mark);
    assert.equal(during.filter(item => item.method === 'PUT').length, 1, 'one manual judgement write');
    assert.equal(during.filter(item => item.method === 'GET').length, 0,
      `manual judgement refetches nothing: ${JSON.stringify(during)}`);
    assert.equal(listRequests(during).length, 0, 'no overview/task list request for a manual judgement');
    await page.locator('.film-back').click();
    await page.waitForURL(/#\/library/);
    await page.waitForFunction(() => document.querySelector('.library-view')?.dataset.paused !== 'true');
    await page.waitForTimeout(350);
    const afterReturn = requests.slice(mark);
    assert.equal(listRequests(afterReturn).length, 0, 'returning keeps the hidden library pages without refetch');
    const kept = await page.evaluate(() => ({
      same: Boolean(window.__wasteCard?.isConnected), cards: document.querySelectorAll('[aria-label="影片结果"] .poster-card').length,
    }));
    assert.equal(kept.same, true, 'the covered library keeps the same card DOM node');
    assert.ok(kept.cards >= cardsBefore, `keep-mounted range does not shrink (${kept.cards}/${cardsBefore})`);
    const updatedCard = page.locator('.poster-card[data-film-id="preview-004"]');
    assert.equal(await updatedCard.locator('.media-badge').count(), 0, 'the patched card drops the 合集 badge');
    assert.doesNotMatch(await updatedCard.locator('a').getAttribute('aria-label'), /合集/);
    await shot(page, 'waste-library-collection.png');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyLibraryRefreshScope(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 420 } });
  page.setDefaultTimeout(15000);
  const listOffsets = [];
  page.on('request', request => {
    const parsed = new URL(request.url());
    if (parsed.pathname === '/api/tasks' && parsed.searchParams.get('view') === 'overview'
      && parsed.searchParams.get('limit') === '12') listOffsets.push(parsed.searchParams.get('offset'));
  });
  let probeCalls = 0;
  let baseline = 0;
  let trigger = false;
  await page.route(/\/api\/tasks\?view=overview&limit=1&offset=0$/, async route => {
    probeCalls += 1;
    const response = await route.fetch();
    const json = await response.json();
    json.metrics = { ...(json.metrics ?? {}), running: 1 };
    if (trigger && probeCalls > baseline) {
      json.total = (json.total ?? 0) + 1;
      json.metrics = { ...json.metrics, total: json.total, succeeded: (json.metrics.succeeded ?? 0) + 1 };
    }
    await route.fulfill({ response, json });
  });
  try {
    await login(page, live.url);
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length >= 12);
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length >= 24);
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.waitForTimeout(250);
    baseline = probeCalls;
    trigger = true;
    const mark = listOffsets.length;
    const deadline = Date.now() + 9000;
    while (Date.now() < deadline && probeCalls <= baseline) await page.waitForTimeout(100);
    assert.ok(probeCalls > baseline, 'the 1-item probe ticked');
    while (Date.now() < deadline && listOffsets.length === mark) await page.waitForTimeout(100);
    await page.waitForTimeout(500);
    const refreshed = listOffsets.slice(mark);
    assert.ok(refreshed.length > 0, 'the landed library record refreshes the visible overview');
    assert.deepEqual(refreshed, ['0'], `only the first overview screen reloads (${JSON.stringify(refreshed)})`);
    const beforeScroll = listOffsets.length;
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    const scrollDeadline = Date.now() + 8000;
    while (Date.now() < scrollDeadline && listOffsets.length === beforeScroll) await page.waitForTimeout(120);
    assert.ok(listOffsets.slice(beforeScroll).includes('12'),
      `later pages reload when the reader scrolls (${JSON.stringify(listOffsets.slice(beforeScroll))})`);
  } finally {
    await page.close();
  }
}

async function verifyCoverEditScope(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const requests = recordRequests(page);
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/task/preview-cover-edit`);
    await page.getByRole('heading', { name: '整理任务', exact: true }).waitFor();
    await page.locator('.cover-edit').waitFor();
    // Let the side task records list query settle before measuring the save.
    const readyDeadline = Date.now() + 8000;
    while (Date.now() < readyDeadline && !requests.some(item => item.path === '/api/tasks'
      && new URLSearchParams(item.search).get('view') === 'manual')) {
      await page.waitForTimeout(100);
    }
    await page.waitForTimeout(250);
    const mark = requests.length;
    await page.getByRole('button', { name: '右旋 90°' }).click();
    await page.locator('.cover-edit-canvas').waitFor();
    const responsePromise = page.waitForResponse(response => response.url().includes('/cover/edit/save'));
    await page.getByRole('button', { name: '保存为新封面', exact: true }).click();
    assert.equal((await responsePromise).status(), 200, 'cover save accepted');
    await page.getByText(/已保存为新封面/).waitFor();
    await page.waitForTimeout(500);
    const after = requests.slice(mark);
    assert.ok(after.some(item => item.method === 'POST' && item.path.endsWith('/cover/edit/save')));
    assert.equal(count(after, item => item.method === 'GET' && item.path === '/api/tasks/preview-cover-edit'), 1,
      'only the current task detail refreshes for the new artwork version');
    assert.equal(count(after, item => item.path === '/api/tasks' && new URLSearchParams(item.search).get('view') === 'manual'), 0,
      'the visible manual task records list is not reloaded by a cover edit');
    assert.equal(listRequests(after).length, 0, 'no overview or task list reloads for a cover edit');
    assert.equal(count(after, item => item.path.endsWith('/playback') || item.path.endsWith('/preview/status')
      || item.path.endsWith('/children')), 0, 'sub-resources stay untouched');
    assert.ok(await page.locator('.records li').count() > 0, 'records list stays rendered');
    await shot(page, 'waste-task-cover-edit.png');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  const live = await start();
  const browser = await chromium.launch({ headless: true, args: ['--no-sandbox'] });
  try {
    await verifyFilmRequestScope(browser, live);
    await verifyPreviewPolling(browser, live);
    await verifyCollectionScope(browser, live);
    await verifyLibraryRefreshScope(browser, live);
    await verifyCoverEditScope(browser, live);
    console.log('waste fix browser check passed: L-2 single backdrop decode, L-3 preview status scope, L-4 invalidation scope');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
