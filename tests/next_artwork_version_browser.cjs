// Artwork version canonicalization browser regression.
//
// Opening the film detail paints the library summary snapshot first and then
// swaps to the detail API response. Before the fix the snapshot (merged with a
// newer sibling auxiliary task in the overview) and the detail carried two
// different `v` values, so every fanart/cover/backdrop/preview URL was fetched
// twice and the first wave aborted. This harness mounts the real Film and
// TaskInspector components, serves one canonical `artwork_version` with
// different `updated_at` timestamps, and asserts:
//   - film detail (snapshot -> detail) requests each image URL once;
//   - linked task detail uses the exact same artwork URLs/versions;
//   - no two versions appear for the same image path and no first-wave abort.
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const frontend = path.join(root, 'frontend');
const entry = '/tests/artwork-version-preview.html';
const canonical = '2026-12-09T20:53:00.895550+08:00';
const auxStamp = '2026-12-12T16:49:11.084601+08:00';

function imageSvg(kind) {
  const colors = { cover: ['#213c5a', '#7fb3ff'], backdrop: ['#3c2747', '#d8a5db'], fanart: ['#2c4c3d', '#8ed2b4'], preview: ['#413139', '#f3a65b'] };
  const [background, accent] = colors[kind] || colors.fanart;
  return `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="480" viewBox="0 0 640 480">
    <rect width="640" height="480" fill="${background}"/><circle cx="320" cy="210" r="110" fill="${accent}"/>
    <text x="32" y="444" fill="#fff" font-family="Arial, sans-serif" font-size="28">${kind}</text>
  </svg>`;
}

async function startVite(cacheDir) {
  const viteModule = require.resolve('vite', { paths: [frontend] });
  const { createServer } = await import(pathToFileURL(viteModule));
  const vite = await createServer({
    root: frontend, configFile: false, esbuild: { jsx: 'automatic' }, cacheDir,
    optimizeDeps: { entries: [entry.slice(1)] },
    server: { host: '127.0.0.1', port: 0, hmr: false },
  });
  await vite.listen();
  return { vite, url: `http://127.0.0.1:${vite.httpServer.address().port}${entry}` };
}

function kindOf(url) {
  const pathname = new URL(url).pathname;
  if (pathname.endsWith('/preview/status')) return 'preview-status';
  if (pathname.endsWith('/preview')) return 'preview';
  if (pathname.includes('/cover/')) return 'cover';
  if (pathname.includes('/fanart/')) return 'fanart';
  if (pathname.endsWith('/backdrop')) return 'backdrop';
  return 'other';
}

async function installRoutes(page, options = {}) {
  const images = [];
  let pollCount = 0;
  const etags = new Map();
  page.on('requestfailed', request => {
    if (kindOf(request.url()) === 'other') return;
    images.push({ failed: true, url: request.url(), error: request.failure()?.errorText || '' });
  });
  await page.route('**/api/**', async route => {
    const requestUrl = new URL(route.request().url());
    const pathname = requestUrl.pathname;
    const kind = kindOf(requestUrl.href);
    if (kind !== 'other') {
      if (kind === 'preview-status') {
        await route.fulfill({ json: { status: 'done', frames_done: 40, frames_total: 40, columns: 4, error: '', stage: 'done' } });
        return;
      }
      const etag = etags.get(requestUrl.href) || `"${kind}-${etags.size + 1}"`;
      etags.set(requestUrl.href, etag);
      const conditional = route.request().headers()['if-none-match'];
      if (conditional === etag) {
        images.push({ url: requestUrl.href, v: requestUrl.searchParams.get('v'), kind, width: requestUrl.searchParams.get('width'), status: 304 });
        await route.fulfill({ status: 304, headers: { ETag: etag, 'Cache-Control': 'private, no-cache' } });
        return;
      }
      images.push({ url: requestUrl.href, v: requestUrl.searchParams.get('v'), kind, width: requestUrl.searchParams.get('width'), status: 200 });
      const svg = imageSvg(kind);
      await route.fulfill({ status: 200, contentType: 'image/svg+xml', headers: { 'Cache-Control': 'private, no-cache', ETag: etag }, body: svg });
      return;
    }
    if (pathname === '/api/tasks/film-66') {
      // Delay the detail response so the initial library snapshot paints first.
      await new Promise(resolve => setTimeout(resolve, 180));
      pollCount += 1;
      if (options.running) {
        // A running task's updated_at moves on every poll while artwork_version
        // stays canonical: image URLs must not change.
        const progressStamp = new Date(Date.UTC(2026, 11, 9, 12, 53, pollCount * 5)).toISOString();
        await route.fulfill({ json: {
          id: 'film-66', status: 'running', task_type: 'scrape', name: '版本测试影片', title: '版本测试影片',
          updated_at: progressStamp, artwork_version: canonical, cover_count: 1, fanart_count: 2,
          preview_status: 'done', frames_done: 40, frames_total: 40, preview_columns: 4,
          progress: { metadata: { dvdid: 'VER-066', title: '版本测试影片' }, output: { save_dir: '/media/VER-066' } },
        } });
        return;
      }
      await route.fulfill({ json: {
        id: 'film-66', status: 'succeeded', task_type: 'scrape', name: '版本测试影片', title: '版本测试影片',
        updated_at: '2026-12-09T20:53:00.895550+08:00', finished_at: '2026-12-09T20:53:00.639941+08:00',
        artwork_version: canonical, cover_count: 1, fanart_count: 10,
        preview_status: 'done', frames_done: 40, frames_total: 40, preview_columns: 4,
        progress: {
          metadata: { dvdid: 'VER-066', title: '版本测试影片' },
          output: { save_dir: '/media/VER-066' },
          images: { cover_status: 'completed', fanart_done: 10, fanart_total: 10 },
          image_sources: { fanart_source: { width: 1280, height: 720, ratio: 1.78, kind: 'dmm', standard: true } },
        },
      } });
      return;
    }
    if (pathname === '/api/tasks/copy-1') {
      await new Promise(resolve => setTimeout(resolve, 60));
      await route.fulfill({ json: {
        id: 'copy-1', status: 'succeeded', task_type: 'copy', name: '版本测试影片', title: '版本测试影片',
        linked_film_id: 'film-66', linked_film_status: 'available', linked_cover_count: 1, linked_fanart_count: 10,
        updated_at: auxStamp, finished_at: auxStamp, artwork_version: canonical,
        preview_status: 'done', frames_done: 40, frames_total: 40, preview_columns: 4,
        progress: {
          metadata: { dvdid: 'VER-066', title: '版本测试影片' },
          output: { save_dir: '/media/VER-066' },
        },
      } });
      return;
    }
    if (pathname.endsWith('/playback')) {
      await route.fulfill({ json: { links: [] } });
      return;
    }
    if (pathname.endsWith('/children')) {
      await route.fulfill({ json: { items: [], total: 0 } });
      return;
    }
    await route.fulfill({ json: {} });
  });
  return images;
}

function summarize(images) {
  const ok = images.filter(item => !item.failed);
  const failed = images.filter(item => item.failed);
  const downloads = ok.filter(item => item.status === 200);
  const byUrl = new Map();
  for (const item of downloads) byUrl.set(item.url, (byUrl.get(item.url) || 0) + 1);
  const baseVersion = value => (value || '').replace(/-\d+$/, '');
  return {
    ok, failed, downloads,
    duplicates: [...byUrl.entries()].filter(([, count]) => count > 1),
    versions: [...new Set(ok.map(item => baseVersion(item.v)))],
  };
}

async function scrollStillsToEnd(page) {
  await page.evaluate(async () => {
    const scroller = document.querySelector('.film-detail .stills');
    if (!scroller) return;
    const step = Math.max(200, Math.floor(scroller.clientWidth * 0.6));
    for (let left = 0; left <= scroller.scrollWidth; left += step) {
      scroller.scrollLeft = left;
      await new Promise(resolve => setTimeout(resolve, 120));
    }
    scroller.scrollLeft = scroller.scrollWidth;
  });
  await page.waitForFunction(() => {
    const stills = [...document.querySelectorAll('.film-detail .stills .still img')];
    return stills.length === 10 && stills.every(image => image.complete && image.naturalWidth > 0);
  });
}

async function verifyFilm(browser, url) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1400 } });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  const apiPaths = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('request', request => {
    const parsed = new URL(request.url());
    if (parsed.pathname.startsWith('/api/')) apiPaths.push(parsed.pathname);
  });
  const images = await installRoutes(page);
  try {
    await page.goto(url);
    await page.getByRole('button', { name: '打开影片' }).click();
    await page.getByTestId('film-title').waitFor();
    // The snapshot paints immediately; wait for the detail request/response and
    // for the first visible artwork images to decode, then scroll the strip.
    await page.waitForResponse(response => new URL(response.url()).pathname === '/api/tasks/film-66');
    await page.waitForFunction(() => {
      const hero = document.querySelectorAll('.film-artwork img');
      const base = document.querySelector('.film-detail-backdrop-image');
      const background = base ? getComputedStyle(base).backgroundImage : '';
      const preview = document.querySelectorAll('.film-preview-viewport img');
      return hero.length === 1 && background.includes('/backdrop?') && preview.length === 1
        && [...hero, ...preview].every(image => image.complete && image.naturalWidth > 0);
    });
    // One decoded backdrop: the blurred base is a CSS background using the
    // exact URL the hero selected, so no second <img> or request exists.
    const backdrop = await page.evaluate(() => {
      const hero = document.querySelector('.film-artwork img');
      const base = document.querySelector('.film-detail-backdrop-image');
      const background = base ? getComputedStyle(base).backgroundImage : '';
      return {
        imgs: document.querySelectorAll('.film-detail-backdrop img').length,
        hero: hero ? hero.currentSrc : '',
        background: background === 'none' ? ''
          : background.replace(/^url\(["']?/, '').replace(/["']?\)$/, ''),
        filter: base ? getComputedStyle(base).filter : '',
      };
    });
    assert.equal(backdrop.imgs, 0, 'no second decoded backdrop image element');
    assert.equal(backdrop.background, backdrop.hero, 'blurred base reuses the hero backdrop URL');
    assert.match(backdrop.filter, /blur\(42px\)/, 'blurred base keeps its blur filter');
    await scrollStillsToEnd(page);
    await page.waitForTimeout(350);
    const summary = summarize(images);
    assert.deepEqual(summary.failed, [], 'no image request is aborted');
    assert.deepEqual(summary.duplicates, [], 'every image URL is downloaded at most once');
    assert.equal(summary.ok.length, summary.downloads.length, 'one detail open does not re-request an image URL');
    assert.deepEqual(summary.versions, [canonical], 'every image URL carries the canonical artwork version');
    const kinds = new Map();
    for (const item of summary.downloads) kinds.set(item.kind, (kinds.get(item.kind) || 0) + 1);
    assert.equal(kinds.get('fanart'), 10, 'all ten still slices load once while scrolling');
    assert.equal(kinds.get('cover'), 1, 'cover loads once');
    assert.equal(kinds.get('preview'), 1, 'preview loads once');
    assert.equal(kinds.get('backdrop'), 1, 'one backdrop derivative serves both hero and blurred base');
    // The detail payload already carries the preview state; the summary does
    // not, so no extra /preview/status (or repeated playback) is requested.
    assert.equal(apiPaths.filter(path => path.endsWith('/preview/status')).length, 0,
      'detail preview fields settle the state without an extra status request');
    assert.equal(apiPaths.filter(path => path.endsWith('/playback')).length, 1, 'playback stays one first-screen request');
    assert.deepEqual(errors, []);
    return { urls: summary.downloads.map(item => item.url).sort(), summary };
  } finally {
    await context.close();
  }
}

async function verifyLinkedTask(browser, url) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1400 } });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const images = await installRoutes(page);
  try {
    await page.goto(url);
    await page.getByRole('button', { name: '打开关联任务' }).click();
    await page.getByRole('heading', { name: '版本测试影片' }).first().waitFor();
    await page.locator('.task-stills').scrollIntoViewIfNeeded();
    await page.waitForFunction(() => {
      const stills = [...document.querySelectorAll('.task-stills .still img')];
      const cover = document.querySelectorAll('.task-cover img');
      const preview = document.querySelectorAll('.film-preview-viewport img');
      return stills.length === 6 && cover.length === 1 && preview.length === 1
        && [...stills, ...cover, ...preview].every(image => image.complete && image.naturalWidth > 0);
    });
    await page.getByRole('button', { name: '展开其余 4 张', exact: true }).click();
    await page.waitForFunction(() => {
      const stills = [...document.querySelectorAll('.task-stills .still img')];
      return stills.length === 10 && stills.every(image => image.complete && image.naturalWidth > 0);
    });
    await page.waitForTimeout(250);
    const summary = summarize(images);
    assert.deepEqual(summary.failed, [], 'no linked task image request is aborted');
    assert.deepEqual(summary.duplicates, [], 'every linked task image URL is downloaded at most once');
    assert.equal(summary.ok.length, summary.downloads.length, 'one task open does not re-request an image URL');
    assert.deepEqual(summary.versions, [canonical], 'linked task URLs use the film canonical version');
    const kinds = new Map();
    for (const item of summary.downloads) kinds.set(item.kind, (kinds.get(item.kind) || 0) + 1);
    assert.equal(kinds.get('fanart'), 10, 'linked task stills load once, including expanded rows');
    assert.equal(kinds.get('cover'), 1, 'linked task cover loads once');
    assert.equal(kinds.get('preview'), 1, 'linked task preview loads once');
    assert.deepEqual(errors, []);
    return { urls: summary.downloads.map(item => item.url).sort(), summary };
  } finally {
    await context.close();
  }
}

async function verifySameWorkSwitch(browser, url) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1400 } });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const images = await installRoutes(page);
  try {
    await page.goto(url);
    await page.getByRole('button', { name: '打开影片' }).click();
    await page.getByTestId('film-title').waitFor();
    await page.waitForFunction(() => {
      const cover = document.querySelectorAll('.film-poster-thumb img');
      const preview = document.querySelectorAll('.film-preview-viewport img');
      return cover.length === 1 && preview.length === 1 && [...cover, ...preview].every(image => image.complete);
    });
    await page.getByRole('button', { name: '打开关联任务' }).click();
    await page.getByRole('heading', { name: '版本测试影片' }).first().waitFor();
    await page.waitForFunction(() => {
      const cover = document.querySelectorAll('.task-cover img');
      const preview = document.querySelectorAll('.film-preview-viewport img');
      return cover.length === 1 && preview.length === 1 && [...cover, ...preview].every(image => image.complete);
    });
    await page.getByRole('button', { name: '打开影片' }).click();
    await page.getByTestId('film-title').waitFor();
    await page.waitForFunction(() => {
      const cover = document.querySelectorAll('.film-poster-thumb img');
      const preview = document.querySelectorAll('.film-preview-viewport img');
      return cover.length === 1 && preview.length === 1 && [...cover, ...preview].every(image => image.complete);
    });
    await page.waitForTimeout(300);
    const summary = summarize(images);
    assert.deepEqual(summary.failed, [], 'switching the same work never aborts an image request');
    assert.deepEqual(summary.duplicates, [], 'switching the same work never downloads an image URL twice');
    assert.deepEqual(summary.versions, [canonical], 'switching keeps one canonical artwork version');
    assert.deepEqual(errors, []);
    return summary;
  } finally {
    await context.close();
  }
}

async function verifyRunningPoll(browser, url) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1400 } });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const images = await installRoutes(page, { running: true });
  let filmReads = 0;
  page.on('response', response => {
    if (new URL(response.url()).pathname === '/api/tasks/film-66') filmReads += 1;
  });
  try {
    await page.goto(url);
    await page.getByRole('button', { name: '打开影片' }).click();
    await page.getByTestId('film-title').waitFor();
    await page.waitForFunction(() => document.querySelectorAll('.film-preview-viewport img').length === 1);
    // useTask polls an active task every 2500ms; wait for at least one poll.
    const deadline = Date.now() + 3800;
    while (Date.now() < deadline && filmReads < 2) await page.waitForTimeout(150);
    assert.ok(filmReads >= 2, `active task polled (${filmReads})`);
    await page.waitForTimeout(250);
    const summary = summarize(images);
    assert.deepEqual(summary.failed, [], 'running task poll never aborts an image request');
    assert.deepEqual(summary.duplicates, [], 'running task poll never re-downloads an image URL');
    assert.deepEqual(summary.versions, [canonical], 'running task poll keeps the canonical artwork version');
    assert.deepEqual(errors, []);
    return summary;
  } finally {
    await context.close();
  }
}

(async () => {
  const browser = await chromium.launch({ headless: true, args: ['--no-sandbox'] });
  try {
    const vite = await startVite(path.join(root, 'frontend', 'node_modules', '.vite-artwork-version'));
    try {
      const film = await verifyFilm(browser, vite.url);
      const linked = await verifyLinkedTask(browser, vite.url);
      const filmArtwork = film.urls.filter(item => /\/fanart\/|\/cover\/|\/preview\?/.test(item));
      const linkedArtwork = linked.urls.filter(item => /\/fanart\/|\/cover\/|\/preview\?/.test(item));
      assert.deepEqual(linkedArtwork, filmArtwork, 'film and linked task request the exact same artwork/preview URLs');
      await verifySameWorkSwitch(browser, vite.url);
      await verifyRunningPoll(browser, vite.url);
      console.log(`artwork version browser check passed: ${filmArtwork.length} shared artwork/preview URLs, one canonical version`);
    } finally {
      await vite.vite.close();
    }
  } finally {
    await browser.close();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
