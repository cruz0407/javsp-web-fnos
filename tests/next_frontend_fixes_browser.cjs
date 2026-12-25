// #261 L-2 / M-4 frontend regression.
//
// L-2.1: a landed record refreshes the CollectionHeader count (overview-groups
//        key included in the invalidation scope); the header has no poll.
// L-2.2: a collection judgement on an auxiliary task opened as /film/{auxId}
//        patches the overview card keyed by the resolved linked film id.
// L-2.3: a cover edit refreshes the thumbnail URL seen by the next visible
//        library list (no list replay during the save itself).
// M-4:   one explicit library refresh sends exactly one `refresh=1` request
//        per visible availability view (overview list / group header /
//        group directory); polling and the limit=1 probe never carry it and
//        the query key itself does not keep the flag.
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_FRONTEND_FIXES_SCREENSHOTS && path.resolve(root, process.env.NEXT_FRONTEND_FIXES_SCREENSHOTS);
const port = Number(process.env.NEXT_FRONTEND_FIXES_PORT || 18957);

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
const params = item => new URLSearchParams(item.search);
const isProbe = item => item.method === 'GET' && item.path === '/api/tasks'
  && params(item).get('view') === 'overview' && params(item).get('limit') === '1';
const isOverviewList = item => item.method === 'GET' && item.path === '/api/tasks'
  && params(item).get('view') === 'overview' && params(item).get('limit') === '12';
const isGroupProbe = item => item.method === 'GET' && item.path === '/api/tasks/overview-groups'
  && params(item).get('limit') === '1';
const isGroupDirectory = item => item.method === 'GET' && item.path === '/api/tasks/overview-groups'
  && params(item).get('limit') === '24';
const isRefresh = item => params(item).get('refresh') === '1';
/** Artwork derivatives are `<img>` loads, not data refetches. */
const isImageRequest = item => /\/(cover|fanart|backdrop|preview|avatar)(\/|$)/.test(item.path);

/** Fetch + mutate JSON without the browser's cached If-None-Match short circuit. */
async function fetchJson(route) {
  const headers = { ...route.request().headers() };
  delete headers['if-none-match'];
  const response = await route.fetch({ headers });
  return { response, json: await response.json() };
}

async function waitFor(predicate, timeout = 10000, label = 'condition') {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    if (await predicate()) return;
    await new Promise(resolve => setTimeout(resolve, 120));
  }
  throw Error(`timed out waiting for ${label}`);
}

const filmCollection = (state, manual = null) => ({
  key: 'path:demo-001', state, source: manual ? 'manual' : 'auto', manual, rule: manual ? 'manual' : 'number',
  reason: state === 'collection' ? 'duration' : '番号未命中合集规则', confidence: manual ? null : 0.7,
  updated_at: '2026-12-25T00:00:00+00:00',
  auto: { state, rule: 'number', reason: '', confidence: 0.7, updated_at: '2026-12-25T00:00:00+00:00' },
});

async function verifyAuxCollectionPatch(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const requests = recordRequests(page);
  const auxId = 'copy-aux';
  const auxTask = {
    id: auxId, task_type: 'copy', status: 'succeeded',
    name: '补简介：DEMO-001.mp4', title: '午夜信号',
    linked_film_id: 'preview-001', linked_film_status: 'available',
    linked_cover_count: 1, linked_fanart_count: 3, cover_count: 0, fanart_count: 0,
    preview_status: 'missing', collection: filmCollection('collection'),
    progress: { metadata: { dvdid: 'DEMO-001', title: '午夜信号' } },
  };
  await page.route(/\/api\/tasks\?/, async route => {
    const url = new URL(route.request().url());
    if (url.searchParams.get('view') !== 'overview' || url.searchParams.get('limit') !== '12') return route.continue();
    const { response, json } = await fetchJson(route);
    for (const item of json.items ?? []) {
      if (item.id === 'preview-001') item.collection = filmCollection('collection');
    }
    return route.fulfill({ response, json });
  });
  await page.route(/\/api\/tasks\/copy-aux$/, route =>
    route.request().method() === 'GET' ? route.fulfill({ json: auxTask }) : route.continue());
  await page.route(/\/api\/tasks\/copy-aux\/playback$/, route => route.fulfill({ json: { links: [] } }));
  let saved = null;
  await page.route(/\/api\/tasks\/copy-aux\/collection$/, route => {
    if (route.request().method() !== 'PUT') return route.continue();
    saved = route.request().postDataJSON();
    return route.fulfill({ json: { ok: true, collection: filmCollection('not_collection', 'not_collection') } });
  });
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/library?q=DEMO-001`);
    const card = page.locator('.poster-card[data-film-id="preview-001"]');
    await card.locator('a').waitFor();
    assert.equal(await card.locator('.media-badge').textContent(), '合集', 'the film card starts as a collection');
    await page.evaluate(() => { window.__card = document.querySelector('.poster-card[data-film-id="preview-001"]'); });
    // SPA navigation to the auxiliary detail keeps the library list mounted.
    await page.evaluate(id => { location.hash = `#/film/${id}`; }, auxId);
    await page.getByTestId('film-title').waitFor();
    const cover = await page.locator('.film-poster-thumb img').getAttribute('src');
    assert.match(cover, /\/api\/tasks\/preview-001\/cover\/0\?/, 'the auxiliary detail resolves the linked film artwork');
    await page.getByText('管理与诊断', { exact: true }).click();
    await page.locator('.film-collection').waitFor();
    const mark = requests.length;
    await page.locator('.film-collection').getByRole('button', { name: '标记非合集' }).click();
    await page.getByText('已保存人工判定。').waitFor();
    await page.waitForFunction(() => document.querySelector('.collection-chip')?.textContent === '非合集 · 人工');
    assert.deepEqual(saved, { manual: 'not_collection' });
    const during = requests.slice(mark);
    assert.equal(count(during, item => item.method === 'PUT'), 1, 'one manual judgement write');
    assert.equal(count(during, item => item.method === 'GET' && !isImageRequest(item)), 0,
      `an auxiliary judgement refetches nothing: ${JSON.stringify(during)}`);
    await page.goBack();
    await page.waitForURL(/#\/library\?q=DEMO-001/);
    await page.waitForFunction(() => document.querySelector('.library-view')?.dataset.paused !== 'true');
    await page.waitForTimeout(350);
    assert.equal(count(requests.slice(mark), isOverviewList), 0, 'returning keeps the hidden library pages without refetch');
    const kept = await page.evaluate(() => Boolean(window.__card?.isConnected));
    assert.equal(kept, true, 'the covered library keeps the same card DOM node');
    const updated = page.locator('.poster-card[data-film-id="preview-001"]');
    assert.equal(await updated.locator('.media-badge').count(), 0,
      'the film card (film record id) drops the 合集 badge after the auxiliary judgement');
    assert.doesNotMatch(await updated.locator('a').getAttribute('aria-label'), /合集/);
    await shot(page, 'aux-film-collection.png');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyCollectionHeaderRefresh(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const requests = recordRequests(page);
  let probeTotal = null;
  let probeTrigger = false;
  await page.route(/\/api\/tasks\?view=overview&limit=1&offset=0$/, async route => {
    const { response, json } = await fetchJson(route);
    json.metrics = { ...(json.metrics ?? {}), running: 1 };
    if (probeTotal === null) probeTotal = json.total ?? 0;
    if (probeTrigger) {
      json.total = probeTotal + 1;
      json.metrics = { ...json.metrics, total: probeTotal + 1, succeeded: (json.metrics.succeeded ?? 0) + 1 };
    }
    return route.fulfill({ response, json });
  });
  let groupCount = null;
  await page.route(/\/api\/tasks\/overview-groups\?/, async route => {
    const url = new URL(route.request().url());
    const { response, json } = await fetchJson(route);
    if (url.searchParams.get('limit') === '1' && groupCount !== null && json.groups?.[0]) {
      json.groups[0].count = groupCount;
    }
    return route.fulfill({ response, json });
  });
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/library?by=actress&group=${encodeURIComponent('林遥')}`);
    const headerCount = page.locator('.collection-header .collection-meta > span').first();
    await headerCount.waitFor();
    await waitFor(async () => /\d+ 部影片/.test(await headerCount.textContent() ?? ''), 8000, 'collection header count');
    const initialText = await headerCount.textContent();
    const initial = Number(initialText.match(/(\d+) 部影片/)[1]);
    assert.equal(count(requests, isGroupProbe), 1, 'the header loads its count once');
    await page.waitForTimeout(1200);
    assert.equal(count(requests, isGroupProbe), 1, 'the collection header does not poll');
    // A landed record (detected by the library probe) refreshes the header.
    groupCount = initial + 1;
    probeTrigger = true;
    const mark = requests.length;
    await waitFor(async () => (await headerCount.textContent()) === `${initial + 1} 部影片`, 12000,
      'collection header count after a landed record');
    const landed = requests.slice(mark);
    assert.equal(count(landed, isGroupProbe), 1, 'one header reload for the landed record');
    assert.equal(count(landed, item => isGroupProbe(item) && isRefresh(item)), 0,
      'the record-driven header reload keeps the plain cached path');
    await shot(page, 'collection-header.png');
    // The explicit library refresh bypasses the availability TTL once.
    const clickMark = requests.length;
    await page.getByRole('button', { name: '刷新影片库' }).click();
    await waitFor(() => requests.slice(clickMark).some(isRefresh), 6000, 'the explicit refresh request');
    await page.waitForFunction(() => !document.querySelector('[aria-label="刷新影片库"]')?.disabled);
    await page.waitForTimeout(400);
    const clicked = requests.slice(clickMark);
    const listRefreshes = clicked.filter(item => isOverviewList(item) && isRefresh(item));
    const groupRefreshes = clicked.filter(item => isGroupProbe(item) && isRefresh(item));
    assert.equal(listRefreshes.length, 1, `one refresh=1 overview request (${JSON.stringify(clicked)})`);
    assert.equal(groupRefreshes.length, 1, `one refresh=1 group header request (${JSON.stringify(clicked)})`);
    assert.equal(params(listRefreshes[0]).get('group_by'), 'actress');
    assert.equal(params(listRefreshes[0]).get('offset'), '0');
    assert.equal(params(groupRefreshes[0]).get('by'), 'actress');
    assert.equal(count(clicked, item => (isOverviewList(item) || isGroupProbe(item)) && !isRefresh(item)), 0,
      'the refresh click sends no plain duplicate request');
    assert.equal(count(requests, item => isProbe(item) && isRefresh(item)), 0,
      'the limit=1 liveness probe never carries refresh');
    assert.ok(requests.some(isProbe), 'the probe kept polling during the scenario');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyDirectoryRefresh(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const requests = recordRequests(page);
  await page.route(/\/api\/tasks\/overview-groups\?/, async route => {
    const url = new URL(route.request().url());
    const { response, json } = await fetchJson(route);
    if (url.searchParams.get('refresh') === '1' && url.searchParams.get('by') === 'actress'
      && json.groups?.[0]) json.groups[0].count += 1;
    return route.fulfill({ response, json });
  });
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/library?by=actress`);
    const cards = page.locator('.library-category-grid .library-category-card');
    await cards.first().waitFor();
    const initialLabel = await cards.first().getAttribute('aria-label');
    const initial = Number(initialLabel.match(/，(\d+) 部影片/)[1]);
    assert.equal(count(requests, isGroupDirectory), 1, 'the directory loads its first page once');
    await page.waitForTimeout(600);
    assert.equal(count(requests, isGroupDirectory), 1, 'the directory does not poll');
    const mark = requests.length;
    await page.getByRole('button', { name: '刷新女优分类' }).click();
    await waitFor(async () => Number((await cards.first().getAttribute('aria-label')).match(/，(\d+) 部影片/)[1]) === initial + 1,
      6000, 'the refreshed directory count');
    await page.waitForFunction(() => !document.querySelector('[aria-label="刷新女优分类"]')?.disabled);
    await page.waitForTimeout(300);
    const clicked = requests.slice(mark);
    const refreshes = clicked.filter(item => isGroupDirectory(item) && isRefresh(item));
    assert.equal(refreshes.length, 1, `one refresh=1 directory request (${JSON.stringify(clicked)})`);
    assert.equal(params(refreshes[0]).get('by'), 'actress');
    assert.equal(params(refreshes[0]).get('limit'), '24');
    assert.equal(params(refreshes[0]).get('offset'), '0');
    assert.equal(params(refreshes[0]).get('actress_scope'), 'existing');
    assert.equal(count(clicked, item => isGroupDirectory(item) && !isRefresh(item)), 0,
      'the refresh click sends no plain duplicate directory request');
    // The normal key stays clean: a fresh mount after navigation uses no refresh.
    await page.goto(`${live.url}/next#/library?by=producer`);
    await page.locator('.library-category-grid .library-category-card').first().waitFor();
    await waitFor(() => requests.slice(mark).some(item => item.path === '/api/tasks/overview-groups'
      && params(item).get('by') === 'producer'), 5000, 'the producer directory request');
    const producer = requests.slice(mark).find(item => item.path === '/api/tasks/overview-groups'
      && params(item).get('by') === 'producer');
    assert.equal(params(producer).has('refresh'), false, 'ordinary directory reads keep the cached path');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyLibraryRefresh(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 500 } });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const requests = recordRequests(page);
  let probeTotal = null;
  let probeTrigger = false;
  let hideOne = false;
  await page.route(/\/api\/tasks\?/, async route => {
    const url = new URL(route.request().url());
    if (url.searchParams.get('view') !== 'overview') return route.continue();
    if (url.searchParams.get('limit') === '1') {
      const { response, json } = await fetchJson(route);
      json.metrics = { ...(json.metrics ?? {}), running: 1 };
      if (probeTotal === null) probeTotal = json.total ?? 0;
      if (probeTrigger) {
        json.total = probeTotal - 1;
        json.metrics = { ...json.metrics, total: probeTotal - 1, succeeded: Math.max(0, (json.metrics.succeeded ?? 1) - 1) };
      }
      return route.fulfill({ response, json });
    }
    if (url.searchParams.get('limit') !== '12' || url.searchParams.get('refresh') !== '1' || !hideOne) {
      return route.continue();
    }
    const { response, json } = await fetchJson(route);
    json.total = Math.max(0, json.total - 1);
    json.items = json.items.slice(0, -1);
    return route.fulfill({ response, json });
  });
  try {
    await login(page, live.url);
    await page.locator('.masonry .poster-card').nth(11).waitFor();
    const totalText = page.locator('.results-meta strong');
    const initialTotal = Number(await totalText.textContent());
    assert.equal(await page.locator('.masonry .poster-card').count(), 12, 'first screen holds one full page');
    await waitFor(() => count(requests, isProbe) >= 1, 9000, 'a first probe tick');
    assert.equal(count(requests, item => isProbe(item) && isRefresh(item)), 0, 'the probe polls without refresh');
    hideOne = true;
    const mark = requests.length;
    await page.getByRole('button', { name: '刷新影片库' }).click();
    await waitFor(async () => (await totalText.textContent()) === String(initialTotal - 1), 6000,
      'the deleted film leaves the list after an explicit refresh');
    await page.waitForFunction(() => !document.querySelector('[aria-label="刷新影片库"]')?.disabled);
    await page.waitForTimeout(400);
    const clicked = requests.slice(mark);
    const refreshes = clicked.filter(item => isOverviewList(item) && isRefresh(item));
    assert.equal(refreshes.length, 1, `one refresh=1 overview request (${JSON.stringify(clicked)})`);
    assert.equal(params(refreshes[0]).get('offset'), '0');
    assert.equal(count(clicked, item => isOverviewList(item) && !isRefresh(item)), 0,
      'the explicit refresh adds no plain duplicate list request');
    assert.equal(await page.locator('.masonry .poster-card').count(), 11,
      'the refreshed first screen no longer shows the externally deleted film');
    await shot(page, 'library-refresh.png');
    // A later record-driven first-page reload still uses the plain cached path,
    // so the cache key never permanently carries refresh=1.
    probeTrigger = true;
    const landingMark = requests.length;
    await waitFor(() => requests.slice(landingMark).some(item => isOverviewList(item) && !isRefresh(item)), 9000,
      'the record-driven first-page reload');
    const landed = requests.slice(landingMark).filter(isOverviewList);
    assert.ok(landed.every(item => !isRefresh(item)),
      `the probe-driven reload keeps the cached path (${JSON.stringify(landed)})`);
    assert.equal(count(requests, item => isProbe(item) && isRefresh(item)), 0,
      'no probe request ever carries refresh');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function verifyCoverEditListThumbnail(browser, live) {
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
    await page.locator('.task-cover img').waitFor();
    const beforeSrc = await page.locator('.task-cover img').getAttribute('src');
    const beforeVersion = new URL(beforeSrc, live.url).searchParams.get('v');
    assert.ok(beforeVersion, 'the task cover URL carries an artwork version');
    const mark = requests.length;
    await page.getByRole('button', { name: '右旋 90°' }).click();
    await page.locator('.cover-edit-canvas').waitFor();
    const saved = page.waitForResponse(value => value.url().includes('/cover/edit/save'));
    await page.getByRole('button', { name: '保存为新封面', exact: true }).click();
    assert.equal((await saved).status(), 200, 'cover save accepted');
    await page.getByText(/已保存为新封面/).waitFor();
    await waitFor(() => page.evaluate(old => {
      const src = document.querySelector('.task-cover img')?.getAttribute('src') || '';
      return Boolean(src) && new URL(src, location.href).searchParams.get('v') !== old;
    }, beforeVersion), 8000, 'the refreshed task detail artwork version');
    const afterSrc = await page.locator('.task-cover img').getAttribute('src');
    const afterVersion = new URL(afterSrc, live.url).searchParams.get('v');
    assert.notEqual(afterVersion, beforeVersion);
    const during = requests.slice(mark);
    assert.equal(count(during, item => item.path === '/api/tasks' && params(item).get('view') === 'manual'), 0,
      'the visible manual task records list is not reloaded by a cover edit');
    assert.equal(count(during, isOverviewList), 0, 'no overview list reload happens on the task route');
    // The visible library list opened next uses the new artwork version.
    await page.locator('.sidebar').getByRole('link', { name: '影片库' }).click();
    await page.waitForURL(/#\/library/);
    const card = page.locator('.poster-card[data-film-id="preview-cover-edit"]');
    await card.locator('img[data-artwork]').waitFor();
    const cardSrc = await card.locator('img[data-artwork]').getAttribute('src');
    assert.equal(new URL(cardSrc, live.url).searchParams.get('v'), afterVersion,
      'the visible library card thumbnail follows the saved artwork version');
    assert.equal(count(requests.slice(mark), isOverviewList), 1,
      'one normal overview first-page request on entering the library');
    await shot(page, 'cover-edit-library.png');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  const live = await start();
  const browser = await chromium.launch({ headless: true, args: ['--no-sandbox'] });
  try {
    await verifyAuxCollectionPatch(browser, live);
    await verifyCollectionHeaderRefresh(browser, live);
    await verifyDirectoryRefresh(browser, live);
    await verifyLibraryRefresh(browser, live);
    await verifyCoverEditListThumbnail(browser, live);
    console.log('frontend fixes browser check passed: L-2.1/L-2.2/L-2.3 + M-4 refresh=1 scope');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
