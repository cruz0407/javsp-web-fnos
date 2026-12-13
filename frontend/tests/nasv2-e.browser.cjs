// Route E measurement harness: first visit vs return visit per page, chunk
// fetches, long tasks, duplicate API requests and visible state, plus viewport
// screenshots. Not part of `npm test`; run explicitly:
//   node frontend/tests/nasv2-e.browser.cjs --json out.json --shots dir
//   node frontend/tests/nasv2-e.browser.cjs --login      # operator role
const { spawn } = require('node:child_process');
const { mkdir, writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

const argv = process.argv.slice(2);
const arg = (name, fallback) => {
  const index = argv.indexOf(`--${name}`);
  return index >= 0 ? argv[index + 1] : fallback;
};
const flag = name => argv.includes(`--${name}`);
const root = path.resolve(arg('root', path.join(__dirname, '../..')));
const port = Number(arg('port', 8393));
const jsonPath = arg('json');
const shots = arg('shots');
const login = flag('login');
const sizes = {
  desktop: { width: 1440, height: 900 },
  mobile: { width: 390, height: 844 },
  narrow: { width: 320, height: 640 },
};
const routes = [
  ['library', '/library', '影片库'],
  ['discover', '/discover', '发现'],
  ['image-search', '/image-search', '图搜'],
  ['workbench', '/scrape', /整理与刮削|任务/],
  ['fnos', '/fnos-bridge', '飞牛同步'],
  ['downloads', '/downloads', '下载管理'],
  ['settings', '/settings', '系统设置'],
];

function start() {
  const args = ['scripts/next_preview.py', '--port', String(port), '--task-detail'];
  if (!login) args.push('--login-free');
  const handle = spawn(process.env.PYTHON?.trim() || 'python', args, { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  handle.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  handle.stderr.setEncoding('utf8').on('data', data => { stdout += data; });
  return new Promise((resolve, reject) => {
    const timer = setInterval(async () => {
      if (handle.exitCode !== null) { clearInterval(timer); reject(Error(stdout)); return; }
      if ((await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
        clearInterval(timer);
        resolve({ url: `http://127.0.0.1:${port}`, stop: () => handle.kill() });
      }
    }, 150);
    setTimeout(() => { clearInterval(timer); handle.kill(); reject(Error(`preview timeout\n${stdout}`)); }, 60_000);
  });
}

const CHUNK = /\/assets\/next\/(?:assets\/[^/]+\.js|app\.js)$/;
const CSS = /\/assets\/next\/(?:assets\/[^/]+\.css|app\.css)$/;

async function install(page) {
  await page.addInitScript(() => {
    window.__longTasks = [];
    try {
      new PerformanceObserver(list => {
        for (const entry of list.getEntries()) window.__longTasks.push({ start: entry.startTime, duration: entry.duration });
      }).observe({ type: 'longtask', buffered: true });
    } catch {}
    window.__lcp = [];
    try {
      new PerformanceObserver(list => {
        const entries = list.getEntries();
        const last = entries[entries.length - 1];
        if (last) window.__lcp.push({ start: last.startTime, size: last.size });
      }).observe({ type: 'largest-contentful-paint', buffered: true });
    } catch {}
  });
}

async function snapshot(page) {
  return page.evaluate(() => {
    const text = element => (element?.textContent || '').replace(/\s+/g, ' ').trim();
    const statuses = [...document.querySelectorAll('[role=status]')].map(text).filter(Boolean).slice(0, 6);
    const alerts = [...document.querySelectorAll('[role=alert]')].map(text).filter(Boolean);
    return {
      title: document.title,
      heading: text(document.querySelector('h1')),
      statuses, alerts,
      cards: document.querySelectorAll('.poster-card').length,
      scrollY: Math.round(scrollY),
      overflow: document.documentElement.scrollWidth - innerWidth,
      nav: [...document.querySelectorAll('.sidebar nav a')].map(text),
      longTasks: (window.__longTasks || []).map(item => ({ start: Math.round(item.start), duration: Math.round(item.duration) })),
      lcp: (window.__lcp || []).at(-1) || null,
    };
  });
}

async function resources(page) {
  return page.evaluate(() => performance.getEntriesByType('resource').map(entry => ({
    name: entry.name,
    start: Math.round(entry.startTime),
    duration: Math.round(entry.duration),
    transfer: entry.transferSize,
    encoded: entry.encodedBodySize,
    type: entry.initiatorType,
  })));
}

function chunkSummary(entries) {
  const js = entries.filter(entry => /\/assets\/next\/(?:assets\/[^/]+\.js|app\.js)$/.test(entry.name));
  const css = entries.filter(entry => /\/assets\/next\/(?:assets\/[^/]+\.css|app\.css)$/.test(entry.name));
  return {
    js: js.map(entry => ({ name: entry.name.split('/').pop(), transfer: entry.transfer, duration: entry.duration })),
    css: css.map(entry => ({ name: entry.name.split('/').pop(), transfer: entry.transfer, duration: entry.duration })),
    jsBytes: js.reduce((total, entry) => total + entry.transfer, 0),
    cssBytes: css.reduce((total, entry) => total + entry.transfer, 0),
  };
}

function requestLog(page, log) {
  page.on('request', request => {
    const url = new URL(request.url());
    if (url.pathname.startsWith('/api/')) log.push({ at: Date.now(), method: request.method(), path: url.pathname + url.search });
  });
}

function duplicates(log) {
  const index = new Map();
  for (const item of log) {
    const key = `${item.method} ${item.path}`;
    index.set(key, [...(index.get(key) || []), item]);
  }
  return [...index.entries()].filter(([, items]) => items.length > 1)
    .map(([key, items]) => ({ request: key, count: items.length }));
}

async function visit(page, name, route, expect, log, shots, sizeName) {
  const started = Date.now();
  const before = log.length;
  const resourceIndex = (await resources(page)).length;
  await page.evaluate(next => { window.location.hash = `#${next}`; }, route);
  await page.waitForFunction(patterns => {
    const heading = document.querySelector('h1')?.textContent || '';
    return patterns.some(pattern => new RegExp(pattern).test(heading));
  }, expect instanceof RegExp ? [expect.source] : [String(expect)], { timeout: 15_000 }).catch(() => {});
  await page.waitForLoadState('networkidle').catch(() => {});
  // Let in-page loading placeholders resolve so screenshots compare content, not request racing.
  await page.waitForFunction(() => ![...document.querySelectorAll('[role=status]')]
    .some(node => /正在(读取|加载)/.test(node.textContent || '')), null, { timeout: 8000 }).catch(() => {});
  await page.waitForTimeout(400);
  const entries = (await resources(page)).slice(resourceIndex);
  const state = await snapshot(page);
  const collected = log.slice(before);
  const shot = shots && path.join(shots, `${sizeName}-${name}.png`);
  if (shot) await page.screenshot({ path: shot, animations: 'disabled' });
  return {
    route,
    wallMs: Date.now() - started,
    resources: entries.map(entry => ({ name: entry.name.split('/').pop(), start: entry.start, duration: entry.duration, transfer: entry.transfer, type: entry.type })),
    heading: state.heading,
    title: state.title,
    statuses: state.statuses,
    alerts: state.alerts,
    cards: state.cards,
    overflow: state.overflow,
    chunks: chunkSummary(entries),
    longTasks: state.longTasks,
    longTaskMs: state.longTasks.reduce((total, item) => total + item.duration, 0),
    lcp: state.lcp,
    requests: collected.length,
    api: collected.map(item => `${item.method} ${item.path}`),
    duplicates: duplicates(collected),
  };
}

async function loginIfNeeded(page, url) {
  await page.goto(`${url}/next`, { waitUntil: 'domcontentloaded' });
  await page.waitForTimeout(500);
  if (await page.getByLabel('用户名').count()) {
    await page.getByLabel('用户名').fill('preview');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录' }).click();
  }
  await page.waitForSelector('#main-content', { timeout: 15_000 });
}

async function measure(browser, url, sizeName, viewport) {
  const context = await browser.newContext({ viewport, cacheEnabled: true });
  const page = await context.newPage();
  await install(page);
  const log = [];
  requestLog(page, log);
  await loginIfNeeded(page, url);
  // Cold first visit of the default route.
  await page.waitForSelector('.poster-card', { timeout: 15_000 });
  await page.waitForTimeout(400);
  await page.waitForFunction(() => ![...document.querySelectorAll('[role=status]')]
    .some(node => /正在(读取|加载)/.test(node.textContent || '')), null, { timeout: 8000 }).catch(() => {});
  const coldEntries = await resources(page);
  const cold = {
    state: await snapshot(page),
    chunks: chunkSummary(coldEntries),
    waterfall: coldEntries.filter(entry => /\.js$/.test(entry.name) || entry.type === 'fetch')
      .map(entry => ({ name: entry.name.replace(/^.*\/assets\/next\//, ''), start: entry.start, duration: entry.duration, transfer: entry.transfer, type: entry.type }))
      .sort((left, right) => left.start - right.start),
  };
  const first = {};
  for (const [name, route, expect] of routes) first[name] = await visit(page, name, route, expect, log, shots, sizeName);
  // Second visit: return to each page after leaving it (cached chunk + query data).
  const second = {};
  for (const [name, route, expect] of routes) {
    const other = name === 'library' ? '/downloads' : '/library';
    await page.evaluate(next => { window.location.hash = `#${next}`; }, other);
    await page.waitForTimeout(250);
    second[name] = await visit(page, `${name}-return`, route, expect, log, undefined, sizeName);
  }
  // Reload with a warm HTTP cache: fixed-name app.js must revalidate, not stay stale.
  const reloadStart = Date.now();
  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.waitForSelector('#main-content', { timeout: 15_000 });
  await page.waitForTimeout(800);
  const reload = { wallMs: Date.now() - reloadStart, state: await snapshot(page), chunks: chunkSummary(await resources(page)) };
  const me = await page.evaluate(() => fetch('/api/auth/me').then(response => response.json()).catch(() => null));
  const nav = await page.evaluate(() => [...document.querySelectorAll('.drawer-content nav a, .sidebar nav a')].map(link => link.textContent.trim()));
  await context.close();
  return { viewport, role: me?.role, nav, cold, first, second, reload };
}

(async () => {
  if (shots) await mkdir(shots, { recursive: true });
  const live = await start();
  const browser = await chromium.launch();
  try {
    const result = {};
    for (const [sizeName, viewport] of Object.entries(sizes)) {
      result[sizeName] = await measure(browser, live.url, sizeName, viewport);
    }
    if (jsonPath) await writeFile(jsonPath, JSON.stringify(result, null, 2));
    console.log(JSON.stringify(result, null, 2));
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });