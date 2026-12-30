// Regression: the category directory (LibraryCategories) must never show the
// "加载更多分类" button while the page is still shorter than the viewport.
// The sentinel auto-fills pages until the grid overflows the viewport (or the
// directory ends), exposes the manual button only afterwards, keeps one
// request per offset, pauses while a film detail covers the list, and handles
// search reset / category switch / next-page errors without spinning.
// It also guards the Lumen Glass (312) merge: the same auto-fill, fallback
// button and error/retry row must work in both light and dark appearance, use
// the theme tokens instead of legacy colours, stay readable (WCAG AA) and keep
// the loaded directory untouched when the appearance is toggled.
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_LIBRARY_CATEGORIES_SCREENSHOTS && path.resolve(root, process.env.NEXT_LIBRARY_CATEGORIES_SCREENSHOTS);
const port = Number(process.env.NEXT_LIBRARY_CATEGORIES_PORT || 18961);
const pageSize = 24;
const actressTotal = 100;

const viewports = [
  { name: 'desktop-1440x900', width: 1440, height: 900 },
  { name: 'laptop-1024x768', width: 1024, height: 768 },
  { name: 'tablet-768x1024', width: 768, height: 1024 },
  { name: 'phone-390x844', width: 390, height: 844 },
  { name: 'phone-375x667', width: 375, height: 667 },
  { name: 'phone-320x568', width: 320, height: 568 },
];

/** Lumen Glass tokens the directory must render with, per appearance. */
const lumen = {
  light: { accent: '#a3372a', accentFill: '#ff9685', surface: '#ffffff', ink: '#0f172a', danger: '#c0261c', canvas: '#eef2fb' },
  dark: { accent: '#ff9988', accentFill: '#ff9988', surface: '#161616', ink: '#f5f5f5', danger: '#ff6b60', canvas: '#0a0a0a' },
};

function rgb(value) {
  const text = String(value).trim();
  if (text.startsWith('#')) {
    const hex = text.slice(1);
    const full = hex.length === 3 ? hex.split('').map(channel => channel + channel).join('') : hex;
    return { rgb: [0, 2, 4].map(index => parseInt(full.slice(index, index + 2), 16)), alpha: 1 };
  }
  const parts = text.match(/[\d.]+/g).map(Number);
  return { rgb: parts.slice(0, 3), alpha: parts.length > 3 ? parts[3] : 1 };
}

/** Flattens a translucent colour over an opaque background, the way the browser paints it. */
function flatten(value, backdrop) {
  const { rgb: fg, alpha } = rgb(value);
  const { rgb: bg } = rgb(backdrop);
  if (alpha >= 1) return fg;
  return fg.map((channel, index) => Math.round(channel * alpha + bg[index] * (1 - alpha)));
}

function contrastRatio(foreground, background, backdrop) {
  const backgroundRgb = backdrop ? flatten(background, backdrop) : rgb(background).rgb;
  const backgroundCss = `rgb(${backgroundRgb.join(', ')})`;
  const foregroundRgb = flatten(foreground, backgroundCss);
  const luminance = channels => {
    const [r, g, b] = channels.map(value => {
      const channel = value / 255;
      return channel <= 0.03928 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  const [light, dark] = [luminance(foregroundRgb), luminance(backgroundRgb)].sort((a, b) => b - a);
  return (light + 0.05) / (dark + 0.05);
}

async function start() {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python',
    ['scripts/next_preview.py', '--port', String(port)],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  const spawnError = [];
  child.once('error', error => spawnError.push(error));
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 300; attempt++) {
      if (spawnError.length) throw spawnError[0];
      if ((await fetch(`${url}/health`).catch(() => null))?.ok) return { url, stop: () => child.kill() };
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
  await page.screenshot({ path: path.join(output, `${name}.png`), animations: 'disabled' });
}

const categoryCards = page => page.locator('.library-category-grid .library-category-card');
const cardCount = page => categoryCards(page).count();

/** Synthetic directory pages in the backend's shape (clamped offset + slice). */
function directoryPayload(by, offset, query) {
  if (by === 'producer') {
    const all = Array.from({ length: 7 }, (_, index) => ({
      key: `producer-${index}`, name: `片商${index}`, count: 10, covers: [],
    }));
    return { by, groups: all, total: all.length, offset: 0, limit: pageSize, warnings: [] };
  }
  const all = Array.from({ length: actressTotal }, (_, index) => ({
    key: `actress-${index}`,
    name: index % 5 === 0 ? `特别女优${index}` : `女优${index}`,
    count: actressTotal - index,
    covers: [],
  })).filter(group => !query || group.name.includes(query));
  const total = all.length;
  const maxOffset = total > 0 ? Math.floor((total - 1) / pageSize) * pageSize : 0;
  const start = offset > maxOffset ? maxOffset : offset;
  return {
    by, groups: all.slice(start, start + pageSize), total, offset: start, limit: pageSize, warnings: [],
  };
}

/**
 * Records every `limit=24` directory request and answers from the synthetic
 * directory unless the scenario deliberately fails one page.
 */
async function installDirectory(page, scenario = {}) {
  const requests = [];
  await page.route(/\/api\/tasks\/overview-groups\?/, async route => {
    const url = new URL(route.request().url());
    if (url.searchParams.get('limit') !== String(pageSize)) return route.continue();
    const by = url.searchParams.get('by') || '';
    const offset = Number(url.searchParams.get('offset') || '0');
    const query = url.searchParams.get('query') || '';
    const entry = { by, offset, query };
    requests.push(entry);
    // One-shot failure for the next page: `failOffset24` is the fixed
    // auto-fill scenario, `failOffset` lets a caller pick the offset it knows
    // comes next (the Lumen theme runs fill one page further).
    const failAt = scenario.failOffset ?? (scenario.failOffset24 ? pageSize : undefined);
    if (by === 'actress' && failAt !== undefined && offset === failAt) {
      if (scenario.failOffset !== undefined) delete scenario.failOffset;
      else scenario.failOffset24 = false;
      scenario.failures = (scenario.failures || 0) + 1;
      entry.failed = true;
      return route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ detail: '模拟分类页失败' }) });
    }
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(directoryPayload(by, offset, query)) });
  });
  return requests;
}

const directoryRequests = (requests, by = 'actress', query = '') => requests.filter(item => item.by === by && item.query === query);

async function directoryIdle(page, requests) {
  const started = Date.now();
  let lastCount = requests.length;
  let stable = 0;
  while (Date.now() - started < 15000) {
    const busy = await page.evaluate(() => document.querySelector('.library-directory')?.getAttribute('aria-busy') === 'true');
    if (!busy && requests.length === lastCount) stable += 1;
    else stable = 0;
    if (stable >= 5) return;
    lastCount = requests.length;
    await page.waitForTimeout(100);
  }
  throw Error(`directory did not settle (${requests.length} requests)`);
}

async function waitForCards(page, count, timeout = 15000) {
  await page.waitForFunction(expected => document.querySelectorAll('.library-category-grid .library-category-card').length === expected,
    count, { timeout, polling: 100 });
}

/** Records any frame where the load-more button exists while the grid is shorter than the viewport. */
const monitorScript = () => {
  window.__categoryMonitor = { violations: [], samples: 0 };
  const sample = () => {
    const directory = document.querySelector('.library-directory');
    const grid = directory?.querySelector('.library-category-grid');
    const button = directory && [...directory.querySelectorAll('button')]
      .find(element => (element.textContent || '').includes('加载更多分类'));
    window.__categoryMonitor.samples += 1;
    if (button && grid) {
      // Document-relative bottom: only a page whose whole content is still
      // shorter than one viewport counts as unfilled (any scrolled page is full).
      const bottom = grid.getBoundingClientRect().bottom + window.scrollY;
      if (bottom < window.innerHeight) {
        window.__categoryMonitor.violations.push({
          bottom: Math.round(bottom), innerHeight: window.innerHeight,
          text: button.textContent, top: Math.round(button.getBoundingClientRect().top),
        });
      }
    }
    requestAnimationFrame(sample);
  };
  requestAnimationFrame(sample);
};

async function layoutState(page) {
  return page.evaluate(() => {
    const directory = document.querySelector('.library-directory');
    const grid = directory?.querySelector('.library-category-grid');
    const button = directory && [...directory.querySelectorAll('button')]
      .find(element => (element.textContent || '').includes('加载更多分类'));
    const names = [...document.querySelectorAll('.library-category-grid .library-category-card')]
      .map(card => card.getAttribute('aria-label'));
    return {
      cards: names.length,
      unique: new Set(names).size,
      gridBottom: grid ? Math.round(grid.getBoundingClientRect().bottom) : 0,
      innerHeight: window.innerHeight,
      button: button ? { text: button.textContent, top: Math.round(button.getBoundingClientRect().top), disabled: button.disabled } : null,
      retryVisible: Boolean(directory && [...directory.querySelectorAll('button')].some(item => item.textContent === '重试分类')),
      alerts: [...document.querySelectorAll('.library-directory [role=alert]')].map(node => node.textContent),
      violations: window.__categoryMonitor?.violations ?? [],
    };
  });
}

function assertSequentialOffsets(offsets, label) {
  assert.ok(offsets.length > 0, `${label}: at least the first page was requested`);
  for (let index = 0; index < offsets.length; index++) {
    assert.equal(offsets[index], index * pageSize, `${label}: offset sequence ${JSON.stringify(offsets)}`);
  }
}

async function loadRestByScrolling(page, requests, by = 'actress', query = '') {
  const deadline = Date.now() + 40000;
  while (await cardCount(page) < actressTotal) {
    if (Date.now() > deadline) throw Error(`directory did not reach ${actressTotal} cards`);
    const before = requests.length;
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    const waitStart = Date.now();
    while (requests.length === before) {
      if (Date.now() - waitStart > 8000) throw Error('scrolling to the directory tail did not request another page');
      await page.waitForTimeout(50);
    }
    await directoryIdle(page, requests);
  }
  const offsets = directoryRequests(requests, by, query).filter(item => !item.failed).map(item => item.offset);
  assertSequentialOffsets(offsets, `scroll to end (${by})`);
}

async function verifyViewport(browser, live, viewport, theme = 'light') {
  const page = await browser.newPage({ viewport: { width: viewport.width, height: viewport.height } });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  if (theme !== 'light') {
    await page.addInitScript(value => { try { localStorage.setItem('javsp-theme', value); } catch { /* private storage */ } }, theme);
  }
  await page.addInitScript(monitorScript);
  const requests = await installDirectory(page, {});
  const name = theme === 'light' ? viewport.name : `${theme}-${viewport.name}`;
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/library?by=actress`);
    await page.locator('.library-directory').waitFor();
    await page.waitForFunction(() => document.querySelectorAll('.library-category-grid .library-category-card').length > 0);
    await directoryIdle(page, requests);
    await shot(page, `${name}-auto-filled`);

    const autoOffsets = directoryRequests(requests).map(item => item.offset);
    assertSequentialOffsets(autoOffsets, `${viewport.name} auto-fill`);
    assert.equal(new Set(autoOffsets).size, autoOffsets.length,
      `${viewport.name}: auto-fill requests each offset once (${JSON.stringify(autoOffsets)})`);

    const state = await layoutState(page);
    const expectedCards = Math.min(actressTotal, autoOffsets.at(-1) + pageSize);
    assert.equal(state.cards, expectedCards, `${viewport.name}: auto-fill rendered every loaded page`);
    assert.equal(state.unique, state.cards, `${viewport.name}: no duplicate category card`);
    assert.deepEqual(state.violations, [],
      `${viewport.name}: no load-more button may appear before the grid fills the viewport (${JSON.stringify(state.violations)})`);
    assert.ok(state.gridBottom >= state.innerHeight,
      `${viewport.name}: auto-fill reaches at least the viewport bottom (grid ${state.gridBottom} vs ${state.innerHeight})`);
    assert.equal(state.retryVisible, false);
    if (state.cards < actressTotal) {
      assert.ok(state.button, `${viewport.name}: a filled page keeps the manual load-more fallback`);
      assert.equal(state.button.text, '加载更多分类');
      assert.ok(state.button.top >= state.innerHeight,
        `${viewport.name}: the fallback button sits below the filled viewport (${state.button.top} vs ${state.innerHeight})`);
    } else {
      assert.equal(state.button, null, `${viewport.name}: no button once everything is loaded`);
    }

    if (viewport.width === 1440 && theme === 'light') {
      // Desktop 5 columns: the first screen is shorter than the directory, so
      // the fallback button must exist and one explicit click loads one page.
      const before = requests.length;
      const beforeCards = state.cards;
      const nextOffset = autoOffsets.at(-1) + pageSize;
      await page.evaluate(() => {
        const button = [...document.querySelectorAll('.library-directory button')]
          .find(element => (element.textContent || '') === '加载更多分类');
        if (!button) throw Error('manual load-more button missing');
        button.click();
      });
      await page.waitForFunction(count => document.querySelectorAll('.library-category-grid .library-category-card').length === count,
        beforeCards + pageSize);
      await directoryIdle(page, requests);
      const clicked = directoryRequests(requests).slice(-1)[0];
      assert.equal(requests.length, before + 1, 'one click requests exactly one page');
      assert.equal(clicked.offset, nextOffset, 'manual fallback continues at the next offset');

      // A film detail covers the list: hidden directory must not auto-load.
      const pausedMark = requests.length;
      await page.evaluate(() => { location.hash = '#/film/preview-001'; });
      await page.getByRole('heading', { name: '午夜信号', exact: true }).waitFor();
      await page.waitForTimeout(700);
      assert.equal(requests.length, pausedMark,
        'a hidden/paused directory does not auto-load more pages while a film detail covers it');
      const beforeReturn = await cardCount(page);
      await page.goBack();
      await page.locator('.library-category-grid .library-category-card').first().waitFor();
      await page.waitForTimeout(400);
      assert.equal(requests.length, pausedMark, 'returning with a filled page does not refetch the directory');
      assert.equal(await cardCount(page), beforeReturn, 'the loaded directory DOM is preserved on return');
    }

    await loadRestByScrolling(page, requests);
    const done = await layoutState(page);
    assert.equal(done.cards, actressTotal, `${viewport.name}: every page loads after scrolling`);
    assert.equal(done.unique, actressTotal, `${viewport.name}: unique cards after scrolling to the end`);
    assert.equal(done.button, null, `${viewport.name}: no load-more button after the last page`);
    assert.equal(done.retryVisible, false);
    assert.deepEqual(done.violations, [], `${viewport.name}: no premature load-more button during scrolling`);
    await shot(page, `${name}-all-loaded`);

    // Search resets the pagination window instead of appending to old pages.
    await page.evaluate(() => window.scrollTo(0, 0));
    const search = page.getByRole('searchbox', { name: '搜索女优名称' });
    await search.fill('特别');
    await search.press('Enter');
    await waitForCards(page, 20);
    await directoryIdle(page, requests);
    const searched = directoryRequests(requests, 'actress', '特别');
    assert.deepEqual(searched.map(item => item.offset), [0],
      `${viewport.name}: a short search result stops after its first page`);
    const searchState = await layoutState(page);
    assert.equal(searchState.cards, 20, `${viewport.name}: search replaces the previous pages`);
    assert.equal(searchState.unique, 20);
    assert.equal(searchState.button, null, `${viewport.name}: no load-more button for a short result`);
    assert.deepEqual(searchState.violations, [], `${viewport.name}: no premature button during search`);

    // Switching category remounts the directory and loads only its own first page.
    await page.getByRole('link', { name: '片商', exact: true }).click();
    await page.waitForFunction(() => document.querySelectorAll('.library-category-grid .library-category-card').length === 7);
    await directoryIdle(page, requests);
    const producer = directoryRequests(requests, 'producer');
    assert.deepEqual(producer.map(item => item.offset), [0], `${viewport.name}: category switch starts at offset 0`);
    const producerState = await layoutState(page);
    assert.equal(producerState.cards, 7);
    assert.equal(producerState.button, null, `${viewport.name}: a single-page category offers no load-more button`);
    assert.deepEqual(producerState.violations, []);
    assert.deepEqual(errors, [], `${name}: no page errors`);
  } finally {
    await page.close();
  }
}

async function verifyErrorRetry(browser, live) {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await page.addInitScript(monitorScript);
  const scenario = { failOffset24: true, failures: 0 };
  const requests = await installDirectory(page, scenario);
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/library?by=actress`);
    await page.getByRole('button', { name: '重试分类', exact: true }).waitFor();
    const failedAt = requests.length;
    assert.deepEqual(directoryRequests(requests).map(item => item.offset), [0, 24],
      'auto-fill stops at the failed page and shows the retry row');
    await page.waitForTimeout(800);
    assert.equal(requests.length, failedAt, 'a failed auto-fill page is not retried automatically');
    assert.equal(scenario.failures, 1);
    let state = await layoutState(page);
    assert.equal(state.button, null, 'no load-more button while the next page failed');
    assert.ok(state.alerts.some(text => text?.includes('模拟分类页失败')), 'the failure detail is announced');
    assert.deepEqual(state.violations, []);
    await shot(page, 'error-retry');

    await page.getByRole('button', { name: '重试分类', exact: true }).click();
    await page.getByRole('button', { name: '重试分类', exact: true }).waitFor({ state: 'detached' });
    await directoryIdle(page, requests);
    const offsets = directoryRequests(requests).map(item => item.offset);
    assert.deepEqual(offsets.slice(0, 3), [0, 24, 24], 'the explicit retry repeats only the failed offset');
    const succeeded = offsets.slice(0, 1).concat(offsets.slice(2));
    assertSequentialOffsets(succeeded, 'auto-fill after retry');
    assert.equal(offsets.filter(offset => offset === 24).length, 2, 'offset 24 is requested once per attempt');
    assert.equal(new Set(offsets).size, offsets.length - 1, 'no other offset is duplicated');
    state = await layoutState(page);
    assert.deepEqual(state.violations, [], 'no premature button after recovering from the error');
    assert.ok(state.gridBottom >= state.innerHeight, 'auto-fill continues to fill the viewport after the retry');
    await shot(page, 'error-recovered');

    await loadRestByScrolling(page, requests);
    assert.equal(await cardCount(page), actressTotal);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

/**
 * Lumen Glass (312) compatibility: the directory, its fallback button and its
 * error/retry row stay token-driven and readable in both appearances, and
 * toggling the appearance neither refetches nor breaks the sentinel.
 */
async function verifyLumenTheme(browser, live, theme) {
  const expected = lumen[theme];
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await page.addInitScript(value => { try { localStorage.setItem('javsp-theme', value); } catch { /* private storage */ } }, theme);
  await page.addInitScript(monitorScript);
  const scenario = { failOffset24: false };
  const requests = await installDirectory(page, scenario);
  const readStyles = () => page.evaluate(() => {
    const rootStyle = getComputedStyle(document.documentElement);
    const directory = document.querySelector('.library-directory');
    const card = directory?.querySelector('.library-category-card');
    const cardLabel = card?.querySelector('strong');
    const button = directory && [...directory.querySelectorAll('button')]
      .find(element => (element.textContent || '') === '加载更多分类');
    const alert = directory?.querySelector('[role=alert]');
    const canvas = document.querySelector('.app-shell, main') || document.body;
    const pick = (node, keys) => node ? Object.fromEntries(keys.map(key => [key, getComputedStyle(node)[key]])) : null;
    return {
      theme: document.documentElement.dataset.theme,
      tokens: {
        accent: rootStyle.getPropertyValue('--accent').trim(),
        accentFill: rootStyle.getPropertyValue('--accent-fill').trim(),
      },
      canvas: getComputedStyle(canvas).backgroundColor,
      card: pick(card, ['backgroundColor', 'color', 'borderColor']),
      cardLabel: pick(cardLabel, ['color']),
      button: pick(button, ['backgroundColor', 'color', 'borderColor']),
      alert: pick(alert, ['color']),
    };
  });

  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#/library?by=actress`);
    await page.locator('.library-directory').waitFor();
    await page.waitForFunction(() => document.querySelectorAll('.library-category-grid .library-category-card').length > 0);
    await directoryIdle(page, requests);

    const styles = await readStyles();
    assert.equal(styles.theme, theme, `${theme}: the stored appearance is applied before the directory renders`);
    assert.equal(styles.tokens.accent, expected.accent, `${theme}: coral accent token is active`);
    assert.equal(styles.tokens.accentFill, expected.accentFill, `${theme}: coral fill token is active`);
    assert.equal(styles.card.backgroundColor, `rgb(${rgb(expected.surface).rgb.join(', ')})`,
      `${theme}: category cards use the Lumen surface token`);
    assert.equal(styles.cardLabel.color, `rgb(${rgb(expected.ink).rgb.join(', ')})`,
      `${theme}: category card labels use the Lumen ink token`);
    assert.ok(contrastRatio(styles.cardLabel.color, styles.card.backgroundColor) >= 4.5,
      `${theme}: category label contrast on the card surface`);

    const state = await layoutState(page);
    assert.deepEqual(state.violations, [], `${theme}: no load-more button before the grid fills the viewport`);
    assert.ok(state.gridBottom >= state.innerHeight,
      `${theme}: auto-fill still reaches the viewport bottom (grid ${state.gridBottom} vs ${state.innerHeight})`);
    assert.deepEqual(directoryRequests(requests).map(item => item.offset), [0, 24, 48],
      `${theme}: auto-fill pages are sequential`);
    assert.ok(state.button, `${theme}: the filled directory keeps the manual fallback button`);
    assert.ok(state.button.top >= state.innerHeight, `${theme}: the fallback button sits below the filled viewport`);
    assert.ok(contrastRatio(styles.button.color, styles.button.backgroundColor, expected.canvas) >= 4.5,
      `${theme}: load-more button label stays readable on its own fill`);
    await shot(page, `lumen-${theme}-auto-filled`);

    // Toggling the appearance keeps the loaded directory and its sentinel:
    // no refetch, no duplicate cards, and scrolling still loads the next page.
    const beforeToggle = requests.length;
    const beforeCards = state.cards;
    await page.locator('.sidebar .theme-toggle').click();
    const flipped = theme === 'light' ? 'dark' : 'light';
    await page.waitForFunction(value => document.documentElement.dataset.theme === value, flipped);
    await page.waitForTimeout(400);
    assert.equal(requests.length, beforeToggle, `${theme}: switching appearance does not refetch the directory`);
    assert.equal(await cardCount(page), beforeCards, `${theme}: loaded category cards survive the appearance switch`);
    const flippedStyles = await readStyles();
    assert.equal(flippedStyles.tokens.accent, lumen[flipped].accent, `${theme}: the switch applies the other appearance tokens`);
    assert.equal(flippedStyles.card.backgroundColor, `rgb(${rgb(lumen[flipped].surface).rgb.join(', ')})`,
      `${theme}: cards follow the switched appearance without a reload`);
    await shot(page, `lumen-${theme}-switched-to-${flipped}`);
    await page.locator('.sidebar .theme-toggle').click();
    await page.waitForFunction(value => document.documentElement.dataset.theme === value, theme);
    await page.waitForTimeout(300);
    assert.equal(requests.length, beforeToggle, `${theme}: switching back does not refetch either`);
    assert.equal(await cardCount(page), beforeCards, `${theme}: cards are still the loaded pages after the round trip`);

    // Error/retry under this appearance: the next page fails once, the row is
    // readable, and the explicit retry continues the auto-fill. The 1440px
    // auto-fill already loaded pages 0/24/48, so the failing page is 72.
    const failedOffset = directoryRequests(requests).map(item => item.offset).at(-1) + pageSize;
    scenario.failOffset = failedOffset;
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    await page.getByRole('button', { name: '重试分类', exact: true }).waitFor();
    const errorState = await readStyles();
    assert.ok(contrastRatio(errorState.alert.color, expected.canvas) >= 4.5,
      `${theme}: error text stays readable against the Lumen canvas`);
    const errorLayout = await layoutState(page);
    assert.equal(errorLayout.button, null, `${theme}: no load-more button while the next page failed`);
    assert.deepEqual(errorLayout.violations, [], `${theme}: no premature button around the failure`);
    await shot(page, `lumen-${theme}-error-retry`);
    await page.getByRole('button', { name: '重试分类', exact: true }).click();
    await page.getByRole('button', { name: '重试分类', exact: true }).waitFor({ state: 'detached' });
    await directoryIdle(page, requests);
    const retried = directoryRequests(requests).map(item => item.offset);
    assert.equal(retried.filter(offset => offset === failedOffset).length, 2,
      `${theme}: the retry repeats only the failed offset`);
    assert.ok((await cardCount(page)) > beforeCards, `${theme}: auto-fill resumes after the retry`);
    await loadRestByScrolling(page, requests);
    assert.equal(await cardCount(page), actressTotal, `${theme}: every page loads after the retry`);
    assert.deepEqual(errors, [], `${theme}: no page errors`);
  } finally {
    await page.close();
  }
}

(async () => {
  const live = await start();
  const browser = await chromium.launch({ headless: true, args: ['--no-sandbox'] });
  try {
    for (const viewport of viewports) await verifyViewport(browser, live, viewport);
    for (const viewport of viewports) await verifyViewport(browser, live, viewport, 'dark');
    await verifyErrorRetry(browser, live);
    await verifyLumenTheme(browser, live, 'light');
    await verifyLumenTheme(browser, live, 'dark');
    console.log(`library categories browser check passed: ${viewports.length} viewports × light/dark + error/retry + Lumen tokens`);
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
