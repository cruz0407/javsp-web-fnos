// 210 regression: the film still strip must never stall on placeholders.
//
// The deployed strip reset its admission state when the record's artwork
// version changed (list summary -> detail payload `updated_at`), but the
// IntersectionObserver effect did not re-run: the observer had already
// reported those cards as intersecting, so the emptying reset was never
// refilled and every cell stayed a `<span class="still-pending">` placeholder
// forever (2026-12-20 剧照显示异常 HAR, film with 21 stills: slices 0-3
// re-requested, then the strip stopped).
//
// This script drives the real built frontend against an already running stack
// (the fixture's film rows carry a newer sibling task stamp, so the list
// summary and the detail disagree on `updated_at` exactly like production) and
// asserts, for every scenario, that the visible still cells really decode and
// that no placeholder is left behind:
//
//   flip    list summary v -> detail v for the same film (the triggering case)
//   scroll  horizontal scroller: cells scrolled into view decode, none pending
//   hot     SPA back + same card again (cache hit): decoded, no placeholders
//   rapid   30 distinct films opened through the real library pagination
//           (not 12 cards repeated), with repeated entry, horizontal
//           scrolling, delayed and aborted slice responses
//   limit   at most `stillSliceConcurrency` (2) slices in flight at once
//
// Every step uses an 8s timeout (--step-timeout-ms) and every settle loop an 8s
// budget (--timeout-ms): on a timeout the page state, network counters and a
// screenshot are recorded in the report instead of hanging.
//
// Usage:
//   node tests/film_stills_regression_browser.cjs --url http://127.0.0.1:PORT \
//        --films 30 --stills 12 --out /tmp/stills.json
const fs = require('node:fs');
const path = require('node:path');

const { chromium } = require(process.env.PLAYWRIGHT_MODULE
  || path.join(__dirname, '..', 'frontend', 'node_modules', 'playwright'));

function arg(name, fallback) {
  const index = process.argv.indexOf(`--${name}`);
  return index > 0 && index + 1 < process.argv.length ? process.argv[index + 1] : fallback;
}

const baseUrl = (arg('url', 'http://127.0.0.1:8000')).replace(/\/+$/, '');
const films = Number(arg('films', '30'));
const stills = Number(arg('stills', '12'));
const out = arg('out', '');
const concurrencyLimit = Number(arg('concurrency', '2'));
const settleTimeoutMs = Number(arg('timeout-ms', '8000'));
const stepTimeoutMs = Number(arg('step-timeout-ms', '8000'));

function uniqueInOrder(values) {
  return [...new Set(values)];
}

async function login(page) {
  await page.goto(`${baseUrl}/next`);
  await page.getByLabel('用户名').fill('admin');
  await page.getByLabel('密码').fill('admin');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
  await page.locator('.poster-card a').first().waitFor();
}

async function openLibrary(page) {
  await page.goto(`${baseUrl}/next#/library`);
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
  await page.locator('.poster-card a').first().waitFor();
  await page.waitForTimeout(150);
}

// The library grid paginates 12 cards per page. Returns the film IDs currently
// rendered, in DOM order, decoded from each card's `#/film/<id>` link.
async function cardIds(page) {
  return page.evaluate(() => [...document.querySelectorAll('.poster-card a')]
    .map(link => {
      const match = (link.getAttribute('href') || '').match(/\/film\/([^/?#]+)/);
      return match ? decodeURIComponent(match[1]) : '';
    })
    .filter(Boolean));
}

async function openedFilmId(page) {
  return page.evaluate(() => {
    const match = (location.hash || '').match(/\/film\/([^/?#]+)/);
    return match ? decodeURIComponent(match[1]) : '';
  });
}

// Scrolls the grid tail to trigger the next page; falls back to the explicit
// "加载更多" button when the observer does not fire. Fails after 8s with the
// page state recorded instead of waiting on a missing nth card.
async function loadNextPage(page, before, targetId = '') {
  const progressed = ({ previous, target }) => {
    const links = [...document.querySelectorAll('.poster-card a')];
    if (links.length > previous) return true;
    // The library restore effect can finish loading pages between the caller's
    // snapshot and this wait; a target card already present makes the count
    // increase impossible to observe but the card is ready.
    return Boolean(target) && links.some(link => (link.getAttribute('href') || '').includes(`/film/${target}`));
  };
  await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
  try {
    await page.waitForFunction(progressed, { previous: before, target: targetId }, { timeout: stepTimeoutMs });
  } catch (error) {
    const more = page.locator('.library-tail button');
    if (!(await more.count())) throw error;
    await more.first().click({ timeout: stepTimeoutMs });
    await page.waitForFunction(progressed, { previous: before, target: targetId }, { timeout: stepTimeoutMs });
  }
}

async function loadCatalog(page, target) {
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor({ timeout: stepTimeoutMs });
  await page.locator('.poster-card a').first().waitFor({ timeout: stepTimeoutMs });
  for (let attempt = 0; attempt < 12; attempt++) {
    const ids = uniqueInOrder(await cardIds(page));
    if (ids.length >= target) break;
    await loadNextPage(page, await page.locator('.poster-card a').count());
  }
  const ids = uniqueInOrder(await cardIds(page));
  console.log(`[catalog] ${ids.length} unique film cards loaded (target ${target})`);
  return ids;
}

// Makes sure the target film's card is in the grid, loading further pages when
// the list was remounted after coming back from a detail page.
async function ensureCard(page, id) {
  const snapshot = () => page.evaluate(target => {
    const links = [...document.querySelectorAll('.poster-card a')];
    return {
      count: links.length,
      present: links.some(link => (link.getAttribute('href') || '').includes(`/film/${target}`)),
    };
  }, id);
  for (let attempt = 0; attempt < 10; attempt++) {
    const state = await snapshot();
    if (state.present) return;
    await loadNextPage(page, state.count, id);
  }
  if (!(await snapshot()).present) throw new Error(`film card ${id} not found after pagination`);
}

async function clickCardById(page, id) {
  await ensureCard(page, id);
  await page.locator(`.poster-card a[href="#/film/${encodeURIComponent(id)}"]`).first().click({ timeout: stepTimeoutMs });
  await page.locator('.film-detail-heading h1').waitFor({ timeout: stepTimeoutMs });
  const opened = await openedFilmId(page);
  if (opened !== id) throw new Error(`opened ${opened || '(none)'} instead of ${id}`);
  return opened;
}

async function openFilmById(page, id) {
  if (await page.locator('.film-back').count()) {
    await page.locator('.film-back').first().click({ timeout: stepTimeoutMs });
  }
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor({ timeout: stepTimeoutMs });
  await page.locator('.poster-card a').first().waitFor({ timeout: stepTimeoutMs });
  return clickCardById(page, id);
}

async function backToLibrary(page) {
  if (await page.locator('.film-back').count()) {
    await page.locator('.film-back').first().click({ timeout: stepTimeoutMs });
  }
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor({ timeout: stepTimeoutMs });
  await page.locator('.poster-card a').first().waitFor({ timeout: stepTimeoutMs });
}

// Reads the still strip state: cell count, placeholders, decoded images,
// artwork-missing fallbacks, visible decode and the URLs used. Also counts
// images on the detail page that still belong to another film (stale event /
// stale render isolation).
async function stripState(page, expectedCells, filmId) {
  return page.evaluate(async ({ settleTimeoutMs, expectedCells, filmId }) => {
    const sleepInPage = ms => new Promise(resolve => setTimeout(resolve, ms));
    const deadline = performance.now() + settleTimeoutMs;
    const snapshot = () => {
      const cells = [...document.querySelectorAll('.film-detail .still')];
      const imgs = [...document.querySelectorAll('.film-detail .still img')];
      const scroller = document.querySelector('.film-detail .stills');
      const sr = scroller ? scroller.getBoundingClientRect() : null;
      // A still clipped outside the horizontal scroller is not visible even
      // when its window-relative rect is still inside the viewport.
      const inScroller = rect => !sr || (rect.bottom > sr.top && rect.top < sr.bottom
        && rect.right > sr.left && rect.left < sr.right);
      const visibleImgs = imgs.filter(img => {
        const rect = img.getBoundingClientRect();
        return rect.width > 1 && rect.height > 1 && rect.bottom > 0 && rect.top < innerHeight
          && rect.right > 0 && rect.left < innerWidth && inScroller(rect);
      });
      return {
        cells,
        imgs,
        visibleImgs,
        pending: cells.filter(cell => cell.querySelector('.still-pending')).length,
        visiblePending: cells.filter(cell => cell.querySelector('.still-pending')).filter(cell => {
          const rect = cell.getBoundingClientRect();
          return rect.width > 1 && rect.bottom > 0 && rect.top < innerHeight && rect.right > 0 && rect.left < innerWidth && inScroller(rect);
        }).length,
        missing: document.querySelectorAll('.film-detail .still .artwork-missing').length,
        foreign: [...document.querySelectorAll('.film-detail img[data-artwork]')].filter(img => {
          const match = (img.currentSrc || img.src || '').match(/\/api\/tasks\/([0-9a-f]+)\//);
          return match && match[1] !== filmId;
        }).length,
      };
    };
    let state = snapshot();
    // Step 1: the first screen's visible cells must decode without scrolling
    // (the 226 strip admits only cells intersecting the scroller while the
    // strip itself is in the vertical viewport; off-screen cells stay
    // `<span class="still-pending">` until scrolled into view).
    let initialVisibleDecoded = false;
    let initialPending = 0;
    const initialDeadline = Math.min(deadline, performance.now() + 5000);
    while (performance.now() < initialDeadline) {
      state = snapshot();
      initialPending = state.pending;
      const visibleLoaded = state.visibleImgs.length > 0
        && state.visibleImgs.every(img => img.complete && img.naturalWidth > 0);
      const visiblePending = state.visiblePending === 0;
      if (state.cells.length === expectedCells && visibleLoaded && visiblePending) {
        initialVisibleDecoded = true;
        break;
      }
      await sleepInPage(25);
    }
    // Step 2: scroll through the whole strip like a reader. Every cell must
    // be admitted, decode and lose its placeholder (no stalled generation).
    const scroller = document.querySelector('.film-detail .stills');
    if (scroller && state.cells.length === expectedCells) {
      const step = Math.max(120, Math.round(scroller.clientWidth * 0.8));
      for (let x = 0; x <= scroller.scrollWidth; x += step) {
        scroller.scrollLeft = Math.min(scroller.scrollWidth, x);
        await sleepInPage(35);
      }
    }
    while (performance.now() < deadline) {
      state = snapshot();
      const allLoaded = state.imgs.length > 0 && state.imgs.every(img => img.complete && img.naturalWidth > 0);
      const visibleLoaded = state.visibleImgs.length > 0
        && state.visibleImgs.every(img => img.complete && img.naturalWidth > 0);
      if (state.cells.length === expectedCells && state.pending === 0 && allLoaded && visibleLoaded) break;
      await sleepInPage(25);
    }
    // Wire-level concurrency from the resource timeline: how many fanart slice
    // requests were actually in flight at the same time (requestStart ->
    // responseEnd). This is the browser's own record, not Node event timing.
    const fanart = performance.getEntriesByType('resource')
      .filter(entry => /\/api\/tasks\/[0-9a-f]+\/fanart\/\d+/.test(entry.name)
        && entry.requestStart > 0 && entry.responseEnd > 0);
    const events = [];
    for (const entry of fanart) {
      events.push([entry.requestStart, 1]);
      events.push([entry.responseEnd, -1]);
    }
    events.sort((a, b) => a[0] - b[0] || a[1] - b[1]);
    let running = 0;
    let peakFanart = 0;
    for (const [, delta] of events) {
      running += delta;
      if (running > peakFanart) peakFanart = running;
    }
    // decode() rejects for any bitmap that will not actually render.
    const decoded = [];
    for (const img of state.imgs) {
      try {
        await img.decode();
        decoded.push({ ok: true, src: img.currentSrc || img.src, width: img.naturalWidth });
      } catch (error) {
        decoded.push({ ok: false, src: img.currentSrc || img.src, error: String(error) });
      }
    }
    let visibleDecodedOk = 0;
    for (const img of state.visibleImgs) {
      try { await img.decode(); } catch { /* counted below */ }
      if (img.complete && img.naturalWidth > 0) visibleDecodedOk += 1;
    }
    return {
      cells: state.cells.length,
      pending: state.pending,
      visiblePending: state.visiblePending,
      initialVisibleDecoded,
      initialPending,
      imgs: state.imgs.length,
      missing: state.missing,
      foreign: state.foreign,
      visibleImgs: state.visibleImgs.length,
      visibleDecodedOk,
      decodedOk: decoded.filter(item => item.ok).length,
      decodedBad: decoded.filter(item => !item.ok),
      urls: decoded.map(item => item.src),
      peakFanartOnWire: peakFanart,
    };
  }, { settleTimeoutMs, expectedCells, filmId });
}

function checkStrip(label, state, { allowMissing = 0 } = {}) {
  const failures = [];
  if (state.cells !== stills) failures.push(`cells=${state.cells} want ${stills}`);
  if (state.initialVisibleDecoded === false) failures.push('visible still images did not decode before scrolling');
  if (state.pending !== 0) failures.push(`${state.pending} placeholder(s) left (<span class="still-pending">)`);
  if (state.visiblePending !== 0) failures.push(`${state.visiblePending} visible placeholder(s) left`);
  if (state.decodedBad.length) failures.push(`${state.decodedBad.length} image(s) failed to decode: ${state.decodedBad[0].src}`);
  if (state.missing > allowMissing) failures.push(`${state.missing} artwork-missing fallback(s), allowed ${allowMissing}`);
  if (state.decodedOk < stills - allowMissing) failures.push(`only ${state.decodedOk} decodable images of ${stills}`);
  if (state.visibleImgs === 0) failures.push('no visible still image to verify');
  else if (state.visibleDecodedOk !== state.visibleImgs) {
    failures.push(`only ${state.visibleDecodedOk}/${state.visibleImgs} visible still images decoded`);
  }
  if (state.foreign !== 0) failures.push(`${state.foreign} image(s) from another film still rendered`);
  return { label, ok: failures.length === 0, failures, state };
}

function versionOf(url) {
  try {
    return new URL(url).searchParams.get('v') || '';
  } catch {
    return '';
  }
}

// Counts simultaneously in-flight fanart slice requests (the concurrency cap).
function trackSlices(page) {
  const pending = new Set();
  const state = { inflight: 0, peak: 0, started: 0, failed: 0, finished: 0, urls: [] };
  page.on('request', request => {
    if (!/\/api\/tasks\/[0-9a-f]+\/fanart\/\d+/.test(request.url())) return;
    state.started += 1;
    state.urls.push(request.url());
    pending.add(request);
    state.inflight = pending.size;
    if (state.inflight > state.peak) state.peak = state.inflight;
  });
  const settle = (request, ok) => {
    if (!pending.delete(request)) return;
    state.inflight = pending.size;
    if (ok) state.finished += 1;
    else state.failed += 1;
  };
  page.on('requestfinished', request => settle(request, true));
  page.on('requestfailed', request => settle(request, false));
  state.reset = () => {
    state.peak = state.inflight;
    state.started = 0;
    state.failed = 0;
    state.finished = 0;
    state.urls = [];
  };
  state.snapshot = () => ({
    inflight: state.inflight, peak: state.peak, started: state.started,
    failed: state.failed, finished: state.finished,
  });
  return state;
}

// Reads the current page state without waiting: used to explain a failure
// instead of hanging (test script bug vs product stall).
async function dumpState(page) {
  try {
    return await page.evaluate(() => {
      const cells = [...document.querySelectorAll('.film-detail .still')];
      const imgs = [...document.querySelectorAll('.film-detail .still img')];
      return {
        hash: location.hash,
        cards: document.querySelectorAll('.poster-card a').length,
        heading: (document.querySelector('.film-detail-heading h1, h1, h2')?.textContent || '').slice(0, 60),
        cells: cells.length,
        pending: cells.filter(cell => cell.querySelector('.still-pending')).length,
        imgs: imgs.length,
        decodeComplete: imgs.filter(img => img.complete && img.naturalWidth > 0).length,
        missing: document.querySelectorAll('.film-detail .still .artwork-missing').length,
        body: (document.body ? document.body.innerText : '').slice(0, 120),
      };
    });
  } catch (error) {
    return { error: String(error) };
  }
}

// 8-second timeout evidence: page state, network counters and a screenshot.
async function collectEvidence(page, slices, error) {
  const item = {
    error: String(error && error.message ? error.message : error).split('\n')[0],
    at: new Date().toISOString(),
    url: page.url(),
    state: await dumpState(page),
    slices: slices ? slices.snapshot() : null,
  };
  if (out) {
    const screenshot = `${out}.timeout.png`;
    try {
      await page.screenshot({ path: screenshot, fullPage: false });
      item.screenshot = screenshot;
    } catch { /* best-effort evidence */ }
  }
  return item;
}

async function main() {
  const browser = await chromium.launch({ args: ['--no-sandbox'] });
  const results = [];
  const report = {
    baseUrl, films, stills, concurrencyLimit, settleTimeoutMs, stepTimeoutMs,
    scenarios: results, failures: [],
  };
  let page;
  let slices;
  try {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    page = await context.newPage();
    page.setDefaultTimeout(stepTimeoutMs);
    slices = trackSlices(page);
    await login(page);

    // --- flip: the list summary carries a different artwork stamp than the
    // detail payload for the same film (production shape: sibling task row
    // merged into the list, card id keeps its own payload stamp).
    console.log('[scenario] flip - version switch');
    const cold = { label: 'flip', ok: true, failures: [] };
    try {
      await openLibrary(page);
      const firstId = (await cardIds(page))[0];
      if (!firstId) throw new Error('library grid has no film card');
      const listStamp = await page.evaluate(async id => {
        const response = await fetch('/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc');
        const payload = await response.json();
        const item = (payload.items || []).find(entry => entry.id === id) || (payload.items || [])[0];
        return item?.updated_at || '';
      }, firstId);
      slices.reset();
      const started = Date.now();
      await clickCardById(page, firstId);
      const state = await stripState(page, stills, firstId);
      Object.assign(cold, checkStrip('flip', state));
      const detailStamp = await page.evaluate(async id => {
        const response = await fetch(`/api/tasks/${encodeURIComponent(id)}`);
        const payload = await response.json();
        return payload.updated_at || '';
      }, firstId);
      cold.filmId = firstId;
      cold.listStamp = listStamp;
      cold.detailStamp = detailStamp;
      cold.detailStampDiffers = detailStamp !== listStamp;
      if (!cold.detailStampDiffers) cold.failures.push(`list and detail stamps are equal (${listStamp || '(empty)'}); version flip not triggered`);
      cold.sliceVersion = versionOf(state.urls[0] || '');
      if (!detailStamp) cold.failures.push('detail updated_at is empty');
      else if (cold.sliceVersion !== detailStamp) {
        cold.failures.push(`slice URLs carry v=${cold.sliceVersion || '(none)'}, detail stamp is ${detailStamp}`);
      }
      cold.versionsRequested = uniqueInOrder(slices.urls.map(versionOf).filter(Boolean));
      cold.sliceRequests = slices.started;
      cold.sliceFailures = slices.failed;
      cold.peakConcurrency = slices.peak;
      if (slices.peak > concurrencyLimit) cold.failures.push(`slice concurrency peak ${slices.peak} > ${concurrencyLimit}`);
      if (state.peakFanartOnWire > concurrencyLimit) {
        cold.failures.push(`slice wire concurrency peak ${state.peakFanartOnWire} > ${concurrencyLimit}`);
      }
      cold.elapsedMs = Date.now() - started;
      if (cold.failures.length) cold.ok = false;
    } catch (error) {
      cold.ok = false;
      cold.failures.push(String(error.message || error).split('\n')[0]);
      cold.evidence = await collectEvidence(page, slices, error);
    }
    results.push(cold);
    if (cold.state) {
      console.log(`[flip] ${cold.ok ? 'PASS' : 'FAIL'} cells=${cold.state.cells} pending=${cold.state.pending} `
        + `decoded=${cold.state.decodedOk}/${cold.state.imgs} visible=${cold.state.visibleDecodedOk}/${cold.state.visibleImgs} `
        + `v=${cold.sliceVersion ? cold.sliceVersion.slice(0, 10) : '(none)'} stampDiffers=${cold.detailStampDiffers} `
        + `peak=${cold.peakConcurrency}/${cold.state.peakFanartOnWire} versions=${JSON.stringify(cold.versionsRequested)}`);
    }

    // --- horizontal scroll: cells scrolled into view must decode too.
    console.log('[scenario] scroll - horizontal stills strip');
    const scrolled = { label: 'scroll', ok: true, failures: [] };
    try {
      slices.reset();
      const scrollInfo = await page.evaluate(() => {
        const scroller = document.querySelector('.film-detail .stills');
        if (!scroller) return { found: false };
        scroller.scrollLeft = scroller.scrollWidth;
        return { found: true, scrollLeft: scroller.scrollLeft, scrollWidth: scroller.scrollWidth, clientWidth: scroller.clientWidth };
      });
      await page.waitForTimeout(200);
      const state = await stripState(page, stills, cold.filmId || '');
      Object.assign(scrolled, checkStrip('scroll', state));
      scrolled.scroll = scrollInfo;
      if (!scrollInfo.found) scrolled.failures.push('still scroller not found');
      else if (scrollInfo.scrollWidth <= scrollInfo.clientWidth || scrollInfo.scrollLeft <= 0) {
        scrolled.failures.push(`horizontal scroller did not scroll (width=${scrollInfo.scrollWidth} client=${scrollInfo.clientWidth} left=${scrollInfo.scrollLeft})`);
      }
      scrolled.peakConcurrency = slices.peak;
      if (slices.peak > concurrencyLimit) scrolled.failures.push(`slice concurrency peak ${slices.peak} > ${concurrencyLimit}`);
      if (state.peakFanartOnWire > concurrencyLimit) {
        scrolled.failures.push(`slice wire concurrency peak ${state.peakFanartOnWire} > ${concurrencyLimit}`);
      }
      if (scrolled.failures.length) scrolled.ok = false;
    } catch (error) {
      scrolled.ok = false;
      scrolled.failures.push(String(error.message || error).split('\n')[0]);
      scrolled.evidence = await collectEvidence(page, slices, error);
    }
    results.push(scrolled);
    if (scrolled.state) {
      console.log(`[scroll] ${scrolled.ok ? 'PASS' : 'FAIL'} cells=${scrolled.state.cells} pending=${scrolled.state.pending} `
        + `decoded=${scrolled.state.decodedOk}/${scrolled.state.imgs} visible=${scrolled.state.visibleDecodedOk}/${scrolled.state.visibleImgs} `
        + `left=${scrolled.scroll ? scrolled.scroll.scrollLeft : -1} peak=${scrolled.peakConcurrency}`);
    }

    // --- hot second open: SPA back to the grid and the same card again.
    console.log('[scenario] hot - re-open same film');
    const hot = { label: 'hot', ok: true, failures: [] };
    try {
      await backToLibrary(page);
      await page.waitForTimeout(200);
      slices.reset();
      const started = Date.now();
      await clickCardById(page, cold.filmId || (await cardIds(page))[0]);
      const state = await stripState(page, stills, cold.filmId || '');
      Object.assign(hot, checkStrip('hot', state));
      hot.sliceRequests = slices.started;
      if (hot.sliceRequests > stills) hot.failures.push(`hot re-open requested ${hot.sliceRequests} slices (> ${stills})`);
      hot.peakConcurrency = slices.peak;
      if (slices.peak > concurrencyLimit) hot.failures.push(`slice concurrency peak ${slices.peak} > ${concurrencyLimit}`);
      hot.elapsedMs = Date.now() - started;
      if (hot.failures.length) hot.ok = false;
    } catch (error) {
      hot.ok = false;
      hot.failures.push(String(error.message || error).split('\n')[0]);
      hot.evidence = await collectEvidence(page, slices, error);
    }
    results.push(hot);
    if (hot.state) {
      console.log(`[hot] ${hot.ok ? 'PASS' : 'FAIL'} cells=${hot.state.cells} pending=${hot.state.pending} `
        + `decoded=${hot.state.decodedOk}/${hot.state.imgs} visible=${hot.state.visibleDecodedOk}/${hot.state.visibleImgs} `
        + `sliceRequests=${hot.sliceRequests} peak=${hot.peakConcurrency}`);
    }

    // --- rapid 30 distinct films with repeated entry, horizontal scrolling,
    // and slow / aborted slice responses. The library grid only renders one
    // page (12 cards) at a time, so every target id is reached through the
    // real pagination instead of reusing the first page's cards.
    console.log('[scenario] rapid - 30 distinct film IDs through pagination');
    const rapid = { label: 'rapid', ok: true, failures: [] };
    const visited = [];
    const openedDistinct = [];
    try {
      await openLibrary(page);
      const rapidTotal = Math.max(films, 30);
      const catalogIds = await loadCatalog(page, rapidTotal);
      rapid.catalogUnique = catalogIds.length;
      if (catalogIds.length < rapidTotal) {
        rapid.failures.push(`library pagination exposed ${catalogIds.length} unique films, need ${rapidTotal}`);
      }
      const targetIds = catalogIds.slice(0, rapidTotal);
      rapid.targetIds = targetIds;
      let requestIndex = 0;
      await page.route('**/api/tasks/*/fanart/**', async route => {
        requestIndex += 1;
        try {
          if (requestIndex % 11 === 0) {
            await route.abort('aborted');
            return;
          }
          if (requestIndex % 5 === 0) {
            await new Promise(resolve => setTimeout(resolve, 180));
          }
          await route.continue();
        } catch {
          // The still slice was canceled by a generation switch or navigation
          // while this route was delayed, so the route is already handled.
        }
      });
      slices.reset();
      for (let index = 1; index <= targetIds.length; index++) {
        const targetId = targetIds[index - 1];
        const started = Date.now();
        try {
          await backToLibrary(page);
          await clickCardById(page, targetId);
          const openedId = await openedFilmId(page);
          if (!openedDistinct.includes(openedId)) openedDistinct.push(openedId);
          const entry = { film: index, expected: targetId, opened: openedId, ok: true };
          visited.push(entry);
          // Only a short dwell: the next film interrupts this one mid-flight.
          await page.waitForTimeout(60 + (index % 4) * 40);
          if (index % 6 === 0) {
            await page.evaluate(() => {
              const scroller = document.querySelector('.film-detail .stills');
              if (scroller) scroller.scrollLeft = scroller.scrollWidth;
            });
          }
          if (index % 9 === 0) {
            // Re-enter the same film immediately: repeated clicks on one record.
            await backToLibrary(page);
            await clickCardById(page, targetId);
            await page.waitForTimeout(80);
            entry.reentered = true;
          }
          const quick = await page.evaluate(() => {
            const cells = [...document.querySelectorAll('.film-detail .still')];
            const current = decodeURIComponent(((location.hash || '').match(/\/film\/([^/?#]+)/) || [])[1] || '');
            const stale = [...document.querySelectorAll('.film-detail img[data-artwork]')]
              .map(img => ((img.currentSrc || img.src || '').match(/\/api\/tasks\/([0-9a-f]+)\//) || [])[1])
              .filter(id => id && id !== current).length;
            return {
              cells: cells.length,
              pending: cells.filter(cell => cell.querySelector('.still-pending')).length,
              stale,
            };
          });
          Object.assign(entry, quick);
          console.log(`[rapid] film ${index}/${targetIds.length} id=${targetId} opened=${openedId} ok `
            + `cells=${quick.cells} pending=${quick.pending} stale=${quick.stale} `
            + `cards=${await page.locator('.poster-card a').count()} ms=${Date.now() - started}`);
        } catch (error) {
          const evidence = await collectEvidence(page, slices, error);
          visited.push({ film: index, expected: targetId, ok: false, error: evidence.error, evidence });
          console.log(`[rapid] film ${index}/${targetIds.length} id=${targetId} FAILED after `
            + `${Date.now() - started}ms: ${evidence.error} state=${JSON.stringify(evidence.state)}`);
          rapid.failures.push(`rapid film ${index} (${targetId}) failed within ${stepTimeoutMs}ms: ${evidence.error}`);
          break;
        }
      }
      await page.unroute('**/api/tasks/*/fanart/**');
      const failed = visited.filter(entry => !entry.ok);
      if (failed.length) rapid.ok = false;
      if (visited.length < targetIds.length) rapid.failures.push(`rapid loop visited ${visited.length}/${targetIds.length} films`);
      if (openedDistinct.length !== targetIds.length) {
        rapid.failures.push(`rapid opened ${openedDistinct.length} distinct film IDs, expected ${targetIds.length}`);
      }
      const wrong = visited.filter(entry => entry.ok && entry.expected !== entry.opened);
      if (wrong.length) {
        rapid.failures.push(`rapid opened wrong film at step ${wrong[0].film}: ${wrong[0].opened} != ${wrong[0].expected}`);
      }
      const staleSteps = visited.filter(entry => entry.ok && entry.stale > 0);
      if (staleSteps.length) {
        rapid.failures.push(`${staleSteps.length} rapid step(s) rendered artwork from another film`);
      }
      rapid.filmsVisited = visited.filter(entry => entry.ok).length;
      rapid.distinctOpened = openedDistinct.length;
      rapid.openedIds = openedDistinct;
      rapid.visited = visited;
      rapid.peakConcurrency = slices.peak;
      rapid.sliceRequests = slices.started;
      rapid.sliceFailures = slices.failed;
      if (slices.peak > concurrencyLimit) {
        rapid.failures.push(`slice concurrency peak ${slices.peak} > ${concurrencyLimit} during rapid switching`);
      }
      // Settle on the last film after the fault-injection route is removed so
      // the final strip is verified end to end (real decode, no placeholder).
      if (!failed.length && targetIds.length) {
        const lastId = targetIds[targetIds.length - 1];
        const finalStarted = Date.now();
        await openFilmById(page, lastId);
        const finalState = await stripState(page, stills, lastId);
        const finalCheck = checkStrip('rapid', finalState);
        rapid.state = finalState;
        rapid.finalId = lastId;
        rapid.finalElapsedMs = Date.now() - finalStarted;
        rapid.failures.push(...finalCheck.failures);
        if (finalState.peakFanartOnWire > concurrencyLimit) {
          rapid.failures.push(`slice wire concurrency peak ${finalState.peakFanartOnWire} > ${concurrencyLimit}`);
        }
      } else {
        rapid.ok = false;
      }
      if (rapid.failures.length) rapid.ok = false;
    } catch (error) {
      rapid.ok = false;
      rapid.failures.push(String(error.message || error).split('\n')[0]);
      rapid.evidence = await collectEvidence(page, slices, error);
    }
    results.push(rapid);
    if (rapid.state) {
      console.log(`[rapid] final ${rapid.ok ? 'PASS' : 'FAIL'} distinct=${rapid.distinctOpened}/${rapid.filmsVisited + 0} `
        + `cells=${rapid.state.cells} pending=${rapid.state.pending} decoded=${rapid.state.decodedOk}/${rapid.state.imgs} `
        + `visible=${rapid.state.visibleDecodedOk}/${rapid.state.visibleImgs} peak=${rapid.peakConcurrency}`);
    }
  } catch (error) {
    report.fatal = await collectEvidence(page, slices, error);
    console.error(`[fatal] ${report.fatal.error}`);
  } finally {
    await browser.close();
  }
  for (const scenario of results) {
    if (!scenario.ok) report.failures.push(`${scenario.label}: ${scenario.failures.join('; ')}`);
  }
  if (report.fatal) report.failures.push(`fatal: ${report.fatal.error}`);
  report.ok = report.failures.length === 0 && results.length === 4;
  const text = JSON.stringify(report, null, 2);
  if (out) fs.writeFileSync(out, text, 'utf8');
  else process.stdout.write(text);
  for (const scenario of results) {
    const state = scenario.state;
    if (!state) {
      console.log(`${scenario.ok ? 'PASS' : 'FAIL'} ${scenario.label}: ${scenario.failures.join('; ') || 'no evidence'}`);
      continue;
    }
    const peakNote = state.peakFanartOnWire !== undefined ? ` wirePeak=${state.peakFanartOnWire}` : '';
    console.log(`${scenario.ok ? 'PASS' : 'FAIL'} ${scenario.label}: cells=${state.cells} pending=${state.pending} `
      + `decoded=${state.decodedOk}/${state.imgs} visible=${state.visibleDecodedOk}/${state.visibleImgs} missing=${state.missing}`
      + `${scenario.peakConcurrency !== undefined ? ` peak=${scenario.peakConcurrency}` : ''}${peakNote}`
      + `${scenario.sliceVersion !== undefined ? ` v=${scenario.sliceVersion ? scenario.sliceVersion.slice(0, 10) : '(none)'}` : ''}`
      + `${scenario.detailStampDiffers !== undefined ? ` stampDiffers=${scenario.detailStampDiffers}` : ''}`);
    for (const failure of scenario.failures) console.log(`     - ${failure}`);
  }
  if (!report.ok) {
    process.stderr.write(`film stills regression failed: ${report.failures.join('; ')}\n`);
    process.exitCode = 1;
  }
}

main().catch(error => {
  process.stderr.write(`${error && error.stack ? error.stack : error}\n`);
  process.exit(1);
});