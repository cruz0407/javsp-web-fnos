// 210 browser-side cold detail measurement (Playwright/Chromium).
//
// Drives the real frontend against an already running stack and reports the
// phases the HTTP client cannot see: browser queueing (`requestStart -
// fetchStart`, the HAR's `blocked`), server time to first byte
// (`responseStart - requestStart`, the HAR's `wait`), content download and the
// HTTP status (200 vs 304). It never starts a server and never writes to the
// repository; the Python driver (scripts/bench_cold_detail_browser.py) seeds
// the fixture, starts the Go stack and passes the base URL in.
//
// Usage:
//   node scripts/cold_detail_browser.cjs --url http://127.0.0.1:PORT \
//        --user admin --pass admin --films 4 --out /tmp/browser.json
//
// The scenario mirrors the 卡顿 HAR: library grid first (which is what paints
// the film page instantly from the list summary), then click a card, then
// (a) hot second click of the same film, (b) a reload for 304 revalidation.
const fs = require('node:fs');

const { chromium } = require(process.env.PLAYWRIGHT_MODULE
  || '../frontend/node_modules/playwright');

function arg(name, fallback) {
  const index = process.argv.indexOf(`--${name}`);
  return index > 0 && index + 1 < process.argv.length ? process.argv[index + 1] : fallback;
}

const baseUrl = (arg('url', 'http://127.0.0.1:8000')).replace(/\/+$/, '');
const user = arg('user', 'admin');
const password = arg('pass', 'admin');
const films = Number(arg('films', '3'));
const out = arg('out', '');
const settleMs = Number(arg('settle-ms', '1200'));

const ROUTE_PATTERNS = [
  [/\/api\/tasks\/[0-9a-f]+\/fanart\/(\d+)/, () => '/api/tasks/:id/fanart/:n'],
  [/\/api\/tasks\/[0-9a-f]+\/cover\/(\d+)/, () => '/api/tasks/:id/cover/:n'],
  [/\/api\/tasks\/[0-9a-f]+\/backdrop/, () => '/api/tasks/:id/backdrop'],
  [/\/api\/tasks\/[0-9a-f]+\/preview\/status/, () => '/api/tasks/:id/preview/status'],
  [/\/api\/tasks\/[0-9a-f]+\/preview/, () => '/api/tasks/:id/preview'],
  [/\/api\/tasks\/[0-9a-f]+\/playback/, () => '/api/tasks/:id/playback'],
  [/\/api\/tasks\/[0-9a-f]+\/?$/, () => '/api/tasks/:id'],
  [/\/api\/tasks\?/, () => '/api/tasks'],
  [/\/api\/auth/, () => '/api/auth'],
  [/\/assets\//, () => '/assets/*'],
];

function routeOf(rawUrl) {
  for (const [pattern, name] of ROUTE_PATTERNS) {
    if (pattern.test(rawUrl)) return name();
  }
  try {
    return new URL(rawUrl).pathname;
  } catch {
    return rawUrl;
  }
}

function percentile(values, p) {
  const ordered = [...values].sort((a, b) => a - b);
  if (!ordered.length) return 0;
  const rank = Math.max(0, Math.min(ordered.length - 1, Math.ceil(p / 100 * ordered.length) - 1));
  return ordered[rank];
}

async function login(page) {
  await page.goto(`${baseUrl}/next`);
  await page.getByLabel('用户名').fill(user);
  await page.getByLabel('密码').fill(password);
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

async function openLibrary(page) {
  await page.goto(`${baseUrl}/next#/library`);
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
  await page.locator('.poster-card a').first().waitFor();
  // Let the grid's own requests (list + covers) leave the buffer.
  await page.waitForTimeout(settleMs);
}

async function waitForFilmSettled(page) {
  await page.locator('.film-detail-heading h1').waitFor();
  await page.waitForTimeout(200);
  await page.evaluate(async () => {
    const images = [...document.querySelectorAll('.film-detail img')];
    await Promise.all(images.map(image => (image.complete && image.naturalWidth > 0
      ? null
      : new Promise(resolve => {
        const done = () => resolve();
        image.addEventListener('load', done, { once: true });
        image.addEventListener('error', done, { once: true });
        setTimeout(done, 15000);
      }))));
  });
  await page.waitForTimeout(settleMs);
}

async function mark(page) {
  return page.evaluate(() => {
    performance.clearResourceTimings();
    return performance.now();
  });
}

async function collect(page, origin = 0) {
  return page.evaluate(origin => performance.getEntriesByType('resource').map(entry => ({
    name: entry.name,
    start: entry.startTime,
    fetchStart: entry.fetchStart,
    requestStart: entry.requestStart,
    responseStart: entry.responseStart,
    responseEnd: entry.responseEnd,
    transferSize: entry.transferSize,
    encodedBodySize: entry.encodedBodySize,
    status: entry.responseStatus,
    origin,
  })));
}

function summarize(entries) {
  const origin = entries.length ? entries[0].origin : 0;
  const rows = entries.map(entry => ({
    route: routeOf(entry.name),
    at: entry.start - origin,
    stalled: entry.requestStart > 0 ? entry.requestStart - entry.fetchStart : null,
    ttfb: entry.responseStart > 0 && entry.requestStart > 0 ? entry.responseStart - entry.requestStart : null,
    content: entry.responseEnd > 0 && entry.responseStart > 0 ? entry.responseEnd - entry.responseStart : null,
    total: entry.responseEnd - entry.start,
    status: entry.status,
    bytes: entry.encodedBodySize,
    start: entry.start,
  }));
  // Max overlap of in-flight API requests = the browser's used connections.
  const api = rows.filter(row => row.route.startsWith('/api/'));
  const events = [];
  for (const row of api) {
    events.push([row.at, 1]);
    events.push([row.at + row.total, -1]);
  }
  const totalBytes = rows.filter(row => row.route.startsWith('/api/')).reduce((sum, row) => sum + (row.bytes || 0), 0);
  events.sort((a, b) => a[0] - b[0] || a[1] - b[1]);
  let current = 0;
  let peak = 0;
  for (const [, delta] of events) {
    current += delta;
    if (current > peak) peak = current;
  }
  const byRoute = {};
  for (const row of rows) {
    if (!row.route.startsWith('/api/')) continue;
    (byRoute[row.route] ||= []).push(row);
  }
  const detail = byRoute['/api/tasks/:id'] || [];
  const fanart = byRoute['/api/tasks/:id/fanart/:n'] || [];
  return {
    requests: rows.filter(row => row.route.startsWith('/api/')).length,
    peak_api_concurrency: peak,
    statuses: rows.filter(row => row.route.startsWith('/api/')).reduce((acc, row) => {
      acc[row.status] = (acc[row.status] || 0) + 1;
      return acc;
    }, {}),
    detail: {
      n: detail.length,
      stalled: detail.map(row => row.stalled),
      ttfb: detail.map(row => row.ttfb),
      status: detail.map(row => row.status),
    },
    fanart: {
      n: fanart.length,
      stalled_p50: percentile(fanart.map(row => row.stalled ?? 0), 50),
      ttfb_p50: percentile(fanart.map(row => row.ttfb ?? 0), 50),
      ttfb_p95: percentile(fanart.map(row => row.ttfb ?? 0), 95),
      total_p95: percentile(fanart.map(row => row.total), 95),
      first_byte_max: Math.max(0, ...fanart.map(row => row.responseStart)),
    },
    first_screen_complete_ms: Math.max(0, ...api.map(row => {
      const done = row.at + row.total;
      return Number.isFinite(done) ? done : 0;
    })),
    api_bytes: totalBytes,
    detail_stalled_ms: detail.length ? (detail[0].stalled ?? 0) : null,
    detail_ttfb_ms: detail.length ? (detail[0].ttfb ?? 0) : null,
    api_ms: api.map(row => Math.round(row.at)),
  };
}

async function main() {
  const browser = await chromium.launch({ args: ['--no-sandbox'] });
  const report = { baseUrl, films, rounds: [] };
  try {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    const page = await context.newPage();
    await login(page);
    for (let index = 0; index < films; index++) {
      // cold film: the film has never been opened in this browser session.
      await openLibrary(page);
      const coldOrigin = await mark(page);
      await page.locator('.poster-card a').nth(index).click();
      await waitForFilmSettled(page);
      const cold = summarize(await collect(page, coldOrigin));

      // 304 revalidation: a full reload of the film page (same URLs, warm
      // derivative cache -> conditional requests).
      await page.reload();
      await waitForFilmSettled(page);
      const reload = summarize(await collect(page, 0));

      // hot second click: SPA back to the library and in again (warm caches).
      await page.locator('.film-back').click();
      await page.locator('.poster-card a').first().waitFor();
      await page.waitForTimeout(600);
      const hotOrigin = await mark(page);
      await page.locator('.poster-card a').nth(index).click();
      await waitForFilmSettled(page);
      const hot = summarize(await collect(page, hotOrigin));

      report.rounds.push({ film: index, cold, reload, hot });
    }
  } finally {
    await browser.close();
  }
  const text = JSON.stringify(report, null, 2);
  if (out) fs.writeFileSync(out, text, 'utf8');
  else process.stdout.write(text);
}

main().catch(error => {
  process.stderr.write(`${error && error.stack ? error.stack : error}\n`);
  process.exit(1);
});