// Regression: keeping the loaded library masonry mounted while a film detail
// covers it. Returning from the detail must show the same cards in the next
// frame: no blank skeleton frame, no jump to the top, no overview refetch and
// no rebuilt observers/images. Frame-level proof uses CDP screencast frames
// compared against the settled detail and restored library screenshots.
const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const { mkdir, mkdtemp, writeFile } = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const python = process.env.PYTHON?.trim() || 'python';
const output = process.env.KEEP_MOUNTED_OUT && path.resolve(root, process.env.KEEP_MOUNTED_OUT);
const reportPath = process.env.KEEP_MOUNTED_REPORT && path.resolve(root, process.env.KEEP_MOUNTED_REPORT);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const targetScroll = 900;
const mobileSafeArea = { top: 24, bottom: 20, left: 12, right: 12 };

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(python, ['scripts/next_preview.py', '--port', String(port)],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  let spawnError;
  child.once('error', error => { spawnError = error; });
  try {
    for (let attempt = 0; attempt < 300; attempt++) {
      if (spawnError) throw spawnError;
      if ((await fetch(`${url}/health`).catch(() => null))?.ok) return { url, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) {
    child.kill();
    throw error;
  }
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
  await page.locator('.masonry .poster-card img').first().waitFor();
}

async function loadRange(page, count) {
  await page.waitForFunction(value => {
    window.scrollTo(0, document.scrollingElement.scrollHeight);
    return document.querySelectorAll('[aria-label="影片结果"] .poster-card').length >= value;
  }, count, { timeout: 15000, polling: 100 });
}

async function clickVisibleCard(page) {
  return page.evaluate(() => {
    const link = [...document.querySelectorAll('.poster-card a')].find(anchor => {
      const rect = anchor.getBoundingClientRect();
      return rect.top > 120 && rect.bottom < innerHeight - 60;
    });
    if (!(link instanceof HTMLAnchorElement)) throw Error('No visible poster card to click');
    const card = link.closest('.poster-card');
    const result = { id: card?.dataset.filmId, top: Math.round(card.getBoundingClientRect().top) };
    window.__keepMounted = { card, image: card?.querySelector('img'), count: document.querySelectorAll('.poster-card').length };
    link.click();
    return result;
  });
}

async function waitDetail(page, title) {
  await page.waitForURL(/\/film\//);
  await page.waitForFunction(value => document.querySelector('[data-testid=film-title]')?.textContent === value, title);
  await page.waitForFunction(() => [...document.querySelectorAll('.film-detail img[data-artwork]')].every(image => {
    const bounds = image.getBoundingClientRect();
    const visible = bounds.width && bounds.height && bounds.bottom > 0 && bounds.top < innerHeight;
    return !visible || (image.complete && image.naturalWidth > 0);
  }), null, { timeout: 15000 }).catch(() => {});
  await page.waitForTimeout(250);
}

async function waitLibrary(page, cards) {
  await page.waitForURL(/#\/library/);
  await page.waitForFunction(value => {
    const view = document.querySelector('.library-view');
    return view && view.dataset.paused !== 'true'
      && document.querySelectorAll('[aria-label="影片结果"] .poster-card').length >= value;
  }, cards, { timeout: 15000, polling: 50 });
}

async function domIntact(page, targetId, cards) {
  return page.evaluate(({ id, count }) => {
    const card = [...document.querySelectorAll('.poster-card')].find(item => item.dataset.filmId === id);
    const state = window.__keepMounted;
    return {
      cards: document.querySelectorAll('[aria-label="影片结果"] .poster-card').length,
      sameCard: Boolean(state?.card && state.card === card && card.isConnected),
      sameImage: Boolean(state?.image && state.image === card?.querySelector('img') && state.image.isConnected),
      imageComplete: Boolean(card?.querySelector('img')?.complete && card.querySelector('img').naturalWidth > 0),
      expectedCards: count,
      y: Math.round(scrollY),
      cardTop: card ? Math.round(card.getBoundingClientRect().top) : null,
      paused: document.querySelector('.library-view')?.dataset.paused,
      inert: document.querySelector('.library-view')?.inert ?? null,
      ariaHidden: document.querySelector('.library-view')?.getAttribute('aria-hidden'),
    };
  }, { id: targetId, count: cards });
}

async function installReturnSamples(page, id) {
  await page.evaluate(filmId => {
    window.__returnSamples = [];
    const tick = () => {
      const view = document.querySelector('.library-view');
      if (view && view.dataset.paused !== 'true') {
        const card = [...document.querySelectorAll('.poster-card')].find(item => item.dataset.filmId === filmId);
        window.__returnSamples.push({
          y: Math.round(scrollY),
          top: card ? Math.round(card.getBoundingClientRect().top) : null,
          t: Math.round(performance.now()),
        });
      }
      if (window.__returnSamples.length < 45) requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  }, id);
}

async function readReturnSamples(page) {
  return page.evaluate(() => window.__returnSamples ?? []);
}

async function screencast(page, dir, tag) {
  await mkdir(dir, { recursive: true });
  const cdp = await page.context().newCDPSession(page);
  const frames = [];
  let seq = 0;
  cdp.on('Page.screencastFrame', frame => {
    const name = `${tag}-${String(++seq).padStart(3, '0')}.jpg`;
    const record = { name, arrived: Date.now(), timestamp: frame.metadata.timestamp, write: null };
    record.write = writeFile(path.join(dir, name), Buffer.from(frame.data, 'base64'));
    frames.push(record);
    void cdp.send('Page.screencastFrameAck', { sessionId: frame.sessionId }).catch(() => {});
  });
  await cdp.send('Page.startScreencast', { format: 'jpeg', quality: 80, everyNthFrame: 1 });
  await page.waitForTimeout(70);
  return {
    frames,
    async stop() {
      await cdp.send('Page.stopScreencast');
      await cdp.detach();
      await Promise.all(frames.map(frame => frame.write));
      for (const frame of frames) delete frame.write;
    },
  };
}

async function metrics(cdp) {
  const values = (await cdp.send('Performance.getMetrics')).metrics;
  const pick = name => values.find(item => item.name === name)?.value ?? null;
  return {
    nodes: pick('Nodes'), layoutObjects: pick('LayoutObjects'),
    layoutCount: pick('LayoutCount'), recalcStyleCount: pick('RecalcStyleCount'),
    jsHeapUsed: pick('JSHeapUsedSize'), jsHeapTotal: pick('JSHeapTotalSize'),
    documents: pick('Documents'), frames: pick('Frames'),
  };
}

async function traceDuring(cdp, action) {
  const events = [];
  const onData = payload => events.push(...payload.value);
  cdp.on('Tracing.dataCollected', onData);
  await cdp.send('Tracing.start', {
    categories: 'devtools.timeline,disabled-by-default-devtools.timeline,blink,disabled-by-default-blink.image_decoding',
    transferMode: 'ReportEvents',
  });
  const done = new Promise(resolve => cdp.once('Tracing.tracingComplete', resolve));
  await action();
  await cdp.send('Tracing.end');
  await done;
  cdp.off('Tracing.dataCollected', onData);
  const counts = {};
  for (const event of events) counts[event.name] = (counts[event.name] ?? 0) + 1;
  return {
    imageDecodeTasks: counts.ImageDecodeTask ?? 0,
    paintImages: counts.PaintImage ?? 0,
    layouts: counts.Layout ?? 0,
    scrollOffsets: counts['ScrollableArea::SetScrollOffset'] ?? 0,
    decodeEvents: Object.entries(counts).filter(([name]) => /decode/i.test(name)).reduce((total, [, value]) => total + value, 0),
  };
}

const FRAME_ANALYSIS = String.raw`
import json, sys
from PIL import Image

manifest = json.load(open(sys.argv[1], encoding='utf-8'))
def sample(path):
    image = Image.open(path).convert('RGB').resize((96, 60))
    return image, list(image.getdata())

refs = {}
for name, path in manifest['refs'].items():
    _, pixels = sample(path)
    refs[name] = pixels

def mae(a, b):
    return sum(abs(x - y) for pa, pb in zip(a, b) for x, y in zip(pa, pb)) / (len(a) * 3)

out = []
for frame in manifest['frames']:
    image, pixels = sample(frame['path'])
    values = [p[0] * .299 + p[1] * .587 + p[2] * .114 for p in pixels]
    mean = sum(values) / len(values)
    variance = sum((v - mean) ** 2 for v in values) / len(values)
    distances = {name: round(mae(pixels, ref), 2) for name, ref in refs.items()}
    out.append({
        'name': frame['name'], 'arrived': frame['arrived'],
        'mean': round(mean, 1), 'std': round(variance ** .5, 1),
        'darkRatio': round(sum(1 for v in values if v < 45) / len(values), 3),
        'distances': distances, 'nearest': min(distances, key=distances.get),
    })
print(json.dumps(out))
`;

async function analyzeFrames(dir, refs, frames) {
  const manifest = path.join(dir, `manifest-${Date.now()}-${Math.random().toString(16).slice(2)}.json`);
  await writeFile(manifest, JSON.stringify({
    refs, frames: frames.map(frame => ({ name: frame.name, path: path.join(dir, frame.name), arrived: frame.arrived })),
  }));
  const result = spawnSync(python, ['-c', FRAME_ANALYSIS, manifest], { encoding: 'utf8', maxBuffer: 10 * 1024 * 1024 });
  if (result.status !== 0) throw Error(`frame analysis failed: ${result.stderr || result.stdout}`);
  return JSON.parse(result.stdout);
}

function assertNoBlackOrBlank(frames, label, maxDistance) {
  assert.ok(frames.length > 0, `${label}: captured frames`);
  for (const frame of frames) {
    assert.ok(frame.std >= 5, `${label}: ${frame.name} is a uniform blank frame (std ${frame.std})`);
    assert.ok(frame.mean >= 20, `${label}: ${frame.name} is black (mean ${frame.mean})`);
    const nearest = Math.min(...Object.values(frame.distances));
    if (maxDistance !== undefined) {
      assert.ok(nearest <= maxDistance, `${label}: ${frame.name} matches neither detail nor library (MAE ${nearest}, ${JSON.stringify(frame.distances)})`);
    }
  }
}

async function shot(page, dir, name) {
  const file = path.join(dir, `${name}.png`);
  await page.screenshot({ path: file, animations: 'disabled' });
  return file;
}

async function verify(browser, live, size, viewport) {
  const context = await browser.newContext({ viewport });
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  const errors = [];
  page.on('pageerror', error => errors.push(String(error)));
  const requests = [];
  page.on('request', request => {
    const url = new URL(request.url());
    if (url.pathname === '/api/tasks') {
      requests.push({ t: Date.now(), kind: url.searchParams.get('view') === 'overview' ? 'overview' : 'tasks', url: request.url() });
    } else if (/\/cover\/0$/.test(url.pathname)) {
      requests.push({ t: Date.now(), kind: 'cover', url: request.url() });
    }
  });
  const work = await mkdtemp(path.join(os.tmpdir(), `javsp-keep-${size}-`));
  if (output) await mkdir(path.join(output, size), { recursive: true });
  const evidence = { size, viewport, frames: {}, requests: {}, repeated: [], framesDir: work };
  let cdp;
  try {
    if (size === 'mobile') {
      cdp = await context.newCDPSession(page);
      await cdp.send('Emulation.setSafeAreaInsetsOverride', { insets: mobileSafeArea }).catch(() => {});
      await cdp.detach();
    }
    await login(page, live.url);
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length >= 12);
    const totalFilms = await page.evaluate(() => document.querySelector('.results-meta strong')?.textContent);
    evidence.totalFilms = totalFilms;
    await loadRange(page, 36);
    await page.evaluate(value => window.scrollTo(0, value), targetScroll);
    await page.waitForTimeout(400);
    const before = await page.evaluate(() => ({
      cards: document.querySelectorAll('[aria-label="影片结果"] .poster-card').length,
      y: Math.round(scrollY), hash: location.hash,
    }));
    assert.ok(before.cards >= 36 && before.y === targetScroll, `${size}: prepared continued list (${JSON.stringify(before)})`);
    evidence.before = before;
    // Capture the visible library reference before the detail covers it.
    const libraryRef = await shot(page, work, 'library-before');
    const enterCast = await screencast(page, work, 'enter');
    const target = await clickVisibleCard(page);
    evidence.target = target;

    // Enter the detail with a detail summary; the library stays mounted and is paused.
    await page.waitForURL(/\/film\//);
    await page.locator('[data-testid=film-title]').waitFor({ timeout: 8000 });
    const detailTitle = await page.locator('[data-testid=film-title]').textContent();
    await waitDetail(page, detailTitle ?? '');
    await enterCast.stop();
    evidence.paused = await page.evaluate(() => {
      const view = document.querySelector('.library-view');
      const firstLink = view?.querySelector('.poster-card a');
      if (firstLink instanceof HTMLElement) firstLink.focus();
      return {
        exists: Boolean(view), paused: view?.dataset.paused, inert: view?.inert, ariaHidden: view?.getAttribute('aria-hidden'),
        offsetHeight: view?.offsetHeight, cards: document.querySelectorAll('.poster-card').length,
        focusedInside: Boolean(firstLink && document.activeElement === firstLink),
        docHeight: document.scrollingElement.scrollHeight, detailHeight: document.querySelector('.film-detail')?.getBoundingClientRect().height,
      };
    });
    assert.equal(evidence.paused.exists, true, `${size}: library stays mounted during detail`);
    assert.equal(evidence.paused.paused, 'true', `${size}: library is paused while covered`);
    assert.equal(evidence.paused.inert, true, `${size}: hidden library is inert`);
    assert.equal(evidence.paused.ariaHidden, 'true', `${size}: hidden library is aria-hidden`);
    assert.equal(evidence.paused.offsetHeight, 0, `${size}: hidden library takes no document height`);
    assert.equal(evidence.paused.focusedInside, false, `${size}: hidden library refuses keyboard focus`);
    assert.equal(evidence.paused.cards, before.cards, `${size}: hidden library keeps its loaded range`);
    assert.ok(evidence.paused.docHeight <= (evidence.paused.detailHeight ?? 0) + 220,
      `${size}: detail document is not inflated by the hidden list (${evidence.paused.docHeight} vs ${evidence.paused.detailHeight})`);

    // Staying in the detail must not poll or paginate the hidden list.
    const quietStart = requests.length;
    await page.waitForTimeout(1200);
    const quiet = requests.slice(quietStart);
    assert.equal(quiet.filter(item => item.kind === 'overview').length, 0, `${size}: hidden library issues no overview requests`);
    assert.equal(await page.locator('.poster-card').count(), before.cards, `${size}: hidden library does not load more pages`);

    // Lightbox still works over the detail while the library stays inert.
    await page.locator('.film-detail .still').first().click();
    await page.getByRole('dialog').waitFor();
    assert.equal(await page.locator('.film-back').evaluate(element => getComputedStyle(element).visibility), 'hidden',
      `${size}: lightbox hides the fixed detail control`);
    await page.getByRole('button', { name: '关闭', exact: true }).click();
    await page.getByRole('dialog').waitFor({ state: 'detached' });

    // Scroll the detail before returning; the library is not allowed to react.
    await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
    await page.waitForTimeout(200);
    const detailRef = await shot(page, work, 'detail-before-return');
    if (output) await page.screenshot({ path: path.join(output, size, 'detail-before-return.png'), animations: 'disabled' });

    // Return via the fixed detail control with frame capture and rAF samples.
    const returnRequests = requests.length;
    await installReturnSamples(page, target.id);
    const returnCast = await screencast(page, work, 'return');
    const returnWall = Date.now();
    await page.locator('.film-back').click();
    await waitLibrary(page, before.cards);
    await page.waitForFunction(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    await page.waitForTimeout(350);
    await returnCast.stop();
    const returnFramesRaw = returnCast.frames;
    const returnDuration = Date.now() - returnWall;
    if (output) {
      await writeFile(path.join(output, size, 'return-frames.json'),
        JSON.stringify(returnFramesRaw.map(frame => ({ name: frame.name, arrived: frame.arrived })), null, 2));
    }
    const after = await domIntact(page, target.id, before.cards);
    const afterRequests = requests.slice(returnRequests);
    const samples = await readReturnSamples(page);
    evidence.after = after;
    evidence.return = {
      durationMs: returnDuration,
      frames: returnFramesRaw.length,
      overviewRequests: afterRequests.filter(item => item.kind === 'overview').length,
      coverRequests: afterRequests.filter(item => item.kind === 'cover').length,
      samples: samples.length,
      firstSample: samples[0], lastSample: samples.at(-1),
    };
    assert.equal(after.cards, before.cards, `${size}: return keeps the loaded count (${after.cards}/${before.cards})`);
    assert.equal(after.y, before.y, `${size}: return restores the viewport offset (${after.y})`);
    assert.equal(after.cardTop, target.top, `${size}: return restores the card offset (${target.top} -> ${after.cardTop})`);
    assert.equal(after.sameCard, true, `${size}: return keeps the same card DOM node`);
    assert.equal(after.sameImage, true, `${size}: return keeps the same image element`);
    assert.equal(after.imageComplete, true, `${size}: returned visible artwork is already decoded`);
    assert.equal(after.paused, undefined, `${size}: library is visible again on return`);
    assert.equal(after.inert, false, `${size}: returned library accepts interaction again`);
    assert.equal(evidence.return.overviewRequests, 0, `${size}: return refetches no overview pages`);
    assert.equal(evidence.return.coverRequests, 0, `${size}: return requests no card artwork`);
    assert.ok(samples.length > 0, `${size}: sampled returned frames`);
    for (const sample of samples) {
      assert.ok(Math.abs(sample.y - before.y) <= 1, `${size}: returned frame stayed at saved offset (${sample.y} vs ${before.y})`);
      assert.ok(sample.top !== null && Math.abs(sample.top - target.top) <= 1, `${size}: returned frame stayed on the same card (${sample.top} vs ${target.top})`);
    }

    const returnAnalysis = await analyzeFrames(work, { library: libraryRef, detail: detailRef }, returnFramesRaw);
    evidence.frames.return = returnAnalysis;
    assertNoBlackOrBlank(returnAnalysis, `${size} return`, 20);
    const firstLibrary = returnAnalysis.findIndex(frame => frame.nearest === 'library');
    assert.ok(firstLibrary >= 0, `${size}: return reaches the library frame`);
    assert.ok(returnAnalysis.slice(firstLibrary).every(frame => frame.nearest === 'library'),
      `${size}: return never falls back to a placeholder/detail frame after the library paints`);
    evidence.return.firstLibraryFrame = firstLibrary;
    evidence.return.transitionMs = returnAnalysis[firstLibrary].arrived - returnWall;
    assert.ok(evidence.return.transitionMs <= 800, `${size}: library paints within ${evidence.return.transitionMs} ms of return`);
    // Enter frames: no uniform black/blank frame; record stats for the report.
    const enterRefs = { library: libraryRef, detail: detailRef };
    const enterAnalysis = await analyzeFrames(work, enterRefs, enterCast.frames);
    evidence.frames.enter = enterAnalysis;
    assertNoBlackOrBlank(enterAnalysis, `${size} enter`);

    // Repeated entries: alternate fixed return and browser back; each keeps the same DOM and range.
    for (const mode of ['button', 'browser', 'button']) {
      const nextTarget = await clickVisibleCard(page);
      await page.waitForURL(/\/film\//);
      await page.waitForFunction(() => Boolean(document.querySelector('[data-testid=film-title]')));
      await page.waitForTimeout(150);
      await page.evaluate(() => window.scrollTo(0, document.scrollingElement.scrollHeight));
      await installReturnSamples(page, nextTarget.id);
      const mark = requests.length;
      if (mode === 'browser') {
        await page.goBack();
      } else {
        await page.locator('.film-back').click();
      }
      await waitLibrary(page, before.cards);
      await page.waitForTimeout(250);
      const repeatedAfter = await domIntact(page, nextTarget.id, before.cards);
      const repeatedSamples = await readReturnSamples(page);
      assert.equal(repeatedAfter.cards, before.cards, `${size} ${mode}: repeated return keeps cards`);
      assert.equal(repeatedAfter.y, before.y, `${size} ${mode}: repeated return keeps position`);
      assert.equal(repeatedAfter.cardTop, nextTarget.top, `${size} ${mode}: repeated return keeps card offset`);
      assert.equal(repeatedAfter.sameCard, true, `${size} ${mode}: repeated return keeps DOM nodes`);
      assert.equal(repeatedAfter.sameImage, true, `${size} ${mode}: repeated return keeps image nodes`);
      assert.equal(requests.slice(mark).filter(item => item.kind === 'overview').length, 0,
        `${size} ${mode}: repeated return refetches no overview`);
      for (const sample of repeatedSamples) {
        assert.ok(Math.abs(sample.y - before.y) <= 1, `${size} ${mode}: repeated frame offset`);
      }
      evidence.repeated.push({ mode, target: nextTarget, after: repeatedAfter, frames: repeatedSamples.length });
    }

    // Window size change while hidden: the resume re-arranges packed cards and keeps the anchor.
    await clickVisibleCard(page);
    await page.waitForURL(/\/film\//);
    await page.waitForFunction(() => Boolean(document.querySelector('[data-testid=film-title]')));
    await page.waitForTimeout(150);
    const resized = { width: viewport.width - (size === 'mobile' ? 0 : 220), height: viewport.height };
    if (resized.width !== viewport.width) {
      await page.setViewportSize(resized);
      await page.waitForTimeout(200);
    }
    await page.locator('.film-back').click();
    await waitLibrary(page, before.cards);
    await page.waitForTimeout(250);
    const resizedState = await page.evaluate(() => {
      const grid = document.querySelector('.masonry');
      return {
        cards: document.querySelectorAll('.poster-card').length,
        columns: grid ? getComputedStyle(grid).getPropertyValue('--masonry-columns').trim() : null,
        scrollWidth: document.documentElement.scrollWidth,
        cardTop: (() => {
          const card = [...document.querySelectorAll('.poster-card')].find(item => item.dataset.filmId === window.__keepMounted?.card?.dataset.filmId);
          return card ? Math.round(card.getBoundingClientRect().top) : null;
        })(),
      };
    });
    assert.equal(resizedState.cards, before.cards, `${size}: resize return keeps cards`);
    assert.ok(resizedState.scrollWidth <= resized.width + 1, `${size}: resized library does not overflow (${resizedState.scrollWidth}/${resized.width})`);
    evidence.resize = { ...resized, state: resizedState };
    if (resized.width !== viewport.width) {
      await page.setViewportSize(viewport);
      await page.waitForTimeout(250);
    }
    // Return to the top of the list for the filter/search checks.
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.waitForTimeout(200);

    // Filter and search changes still start fresh at the top with the first page.
    const sort = page.getByRole('combobox', { name: '排序', exact: true });
    await sort.selectOption('publish_date:desc');
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12 && scrollY === 0, null, { timeout: 15000 });
    evidence.sortChange = { cards: await page.locator('.poster-card').count(), y: await page.evaluate(() => Math.round(scrollY)) };
    await page.getByLabel('搜索影片').fill('DEMO');
    const searchResponse = page.waitForResponse(response => {
      const url = new URL(response.url());
      return url.pathname === '/api/tasks' && url.searchParams.get('query') === 'DEMO';
    });
    await page.getByLabel('搜索影片').press('Enter');
    await searchResponse;
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12 && scrollY === 0, null, { timeout: 15000 });
    evidence.searchChange = {
      cards: await page.locator('.poster-card').count(),
      y: await page.evaluate(() => Math.round(scrollY)),
      query: await page.getByLabel('搜索影片').inputValue(),
    };
    assert.equal(evidence.sortChange.cards, 12, `${size}: sort change starts with the first page`);
    assert.equal(evidence.sortChange.y, 0, `${size}: sort change scrolls to the top`);
    assert.equal(evidence.searchChange.y, 0, `${size}: search change scrolls to the top`);
    assert.equal(evidence.searchChange.cards, 12, `${size}: search change starts with the first page`);

    // Leaving the library/film pair releases the hidden list; direct detail still falls back to library.
    await page.getByRole('link', { name: /整理与刮削/ }).first().click();
    await page.waitForURL(/#\/scrape/);
    await page.waitForTimeout(150);
    assert.equal(await page.locator('.library-view').count(), 0, `${size}: leaving the pair unmounts the hidden library`);
    const direct = await context.newPage();
    try {
      if (size === 'mobile') {
        const mobileCdp = await context.newCDPSession(direct);
        await mobileCdp.send('Emulation.setSafeAreaInsetsOverride', { insets: mobileSafeArea }).catch(() => {});
        await mobileCdp.detach();
      }
      await direct.goto(`${live.url}/next#/film/preview-001`);
      await direct.getByRole('heading', { level: 1 }).waitFor();
      assert.equal(await direct.locator('.film-back').getAttribute('href'), '#/library', `${size}: direct detail returns to plain library`);
      await direct.locator('.film-back').click();
      await direct.waitForURL(/#\/library$/);
      await direct.waitForFunction(() => document.querySelectorAll('.poster-card').length === 12);
      evidence.direct = await direct.evaluate(() => ({
        y: Math.round(scrollY), hash: location.hash, cards: document.querySelectorAll('.poster-card').length,
        libraryView: Boolean(document.querySelector('.library-view')),
      }));
      assert.equal(evidence.direct.y, 0, `${size}: direct fallback starts at the top`);
    } finally {
      await direct.close();
    }

    // Decode/layout/memory evidence on a final return (trace only, no screencast).
    await page.goto(`${live.url}/next#/library`);
    await page.waitForFunction(() => document.querySelectorAll('.poster-card').length >= 12);
    await loadRange(page, 36);
    await page.evaluate(value => window.scrollTo(0, value), targetScroll);
    await page.waitForTimeout(500);
    const finalBefore = await page.evaluate(() => ({
      cards: document.querySelectorAll('.poster-card').length, y: Math.round(scrollY),
    }));
    cdp = await context.newCDPSession(page);
    await cdp.send('Performance.enable');
    const metricsBefore = await metrics(cdp);
    const finalTarget = await clickVisibleCard(page);
    await page.waitForURL(/\/film\//);
    await page.locator('[data-testid=film-title]').waitFor();
    const finalTitle = await page.locator('[data-testid=film-title]').textContent();
    await waitDetail(page, finalTitle || '');
    await page.waitForTimeout(600);
    const metricsHidden = await metrics(cdp);
    const trace = await traceDuring(cdp, async () => {
      await page.locator('.film-back').click();
      await waitLibrary(page, finalBefore.cards);
      await page.waitForTimeout(300);
    });
    const metricsAfter = await metrics(cdp);
    evidence.metrics = { before: metricsBefore, hidden: metricsHidden, after: metricsAfter, trace };
    evidence.finalReturn = await page.evaluate(filmId => {
      const card = [...document.querySelectorAll('.poster-card')].find(item => item.dataset.filmId === filmId);
      return { cards: document.querySelectorAll('.poster-card').length, y: Math.round(scrollY), cardTop: card ? Math.round(card.getBoundingClientRect().top) : null };
    }, finalTarget.id);
    assert.equal(evidence.finalReturn.cards, finalBefore.cards, `${size}: traced return keeps ${finalBefore.cards} cards`);
    assert.equal(evidence.finalReturn.y, finalBefore.y, `${size}: traced return restores offset`);
    await cdp.detach();
    cdp = undefined;

    assert.deepEqual(errors, [], `${size} page errors`);
    evidence.errors = errors;
    evidence.ok = true;
  } catch (error) {
    evidence.ok = false;
    evidence.error = String(error && error.stack ? error.stack : error);
    evidence.final = await page.evaluate(() => ({
      hash: location.hash, y: Math.round(scrollY),
      cards: document.querySelectorAll('.poster-card').length,
      paused: document.querySelector('.library-view')?.dataset.paused ?? null,
    })).catch(() => null);
    console.error('FAILED', size, JSON.stringify(evidence, null, 2));
    throw error;
  } finally {
    if (cdp) await cdp.detach().catch(() => {});
    await context.close();
  }
  return evidence;
}

(async () => {
  const port = Number(process.env.NEXT_KEEP_MOUNTED_PORT || 18931);
  const live = await start(port);
  const browser = await chromium.launch();
  const report = { testedAt: new Date().toISOString(), commit: process.env.TESTED_COMMIT || '', desktop: null, mobile: null };
  try {
    if (output) await mkdir(output, { recursive: true });
    for (const [size, viewport] of Object.entries(sizing)) {
      report[size] = await verify(browser, live, size, viewport);
      console.log(`${size}: library stays mounted behind detail; return frame, DOM, request and offset checks passed`);
    }
    if (reportPath) {
      await mkdir(path.dirname(reportPath), { recursive: true });
      await writeFile(reportPath, JSON.stringify(report, null, 2));
    }
    console.log(JSON.stringify({
      desktop: report.desktop && {
        cards: report.desktop.before.cards, total: report.desktop.totalFilms,
        return: report.desktop.return, paused: report.desktop.paused,
        metrics: report.desktop.metrics, resize: report.desktop.resize,
        repeated: report.desktop.repeated.map(item => ({ mode: item.mode, y: item.after.y, top: item.after.cardTop })),
        returnFrames: report.desktop.frames.return.map(frame => ({ name: frame.name, nearest: frame.nearest, mean: frame.mean, std: frame.std })),
      },
      mobile: report.mobile && {
        cards: report.mobile.before.cards, total: report.mobile.totalFilms,
        return: report.mobile.return, paused: report.mobile.paused,
        metrics: report.mobile.metrics, resize: report.mobile.resize,
        repeated: report.mobile.repeated.map(item => ({ mode: item.mode, y: item.after.y, top: item.after.cardTop })),
      },
    }, null, 2));
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });