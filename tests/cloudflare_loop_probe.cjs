#!/usr/bin/env node
/**
 * Read-only Cloudflare challenge-loop probe.
 *
 * Default mode starts an isolated local synthetic fixture (403 + cf-mitigated:
 * challenge document, a Turnstile script whose connection is closed, and a
 * page script that reloads itself every ~700ms) and loads it once in a FRESH
 * Chromium profile. `--url <https://host/board>` runs the same read-only probe
 * against a public page: fresh profile, no cookies, no login, no clicks, no
 * challenge solving, one navigation only; the page is never reloaded by this
 * script.
 *
 * Structured output only: time, URL host (never path/query), HTTP status,
 * resource failure category, challenge state, navigation/reload facts and
 * whether any retry was triggered. Page text/title/cookies are never printed
 * or written anywhere.
 *
 * Usage:
 *   node tests/cloudflare_loop_probe.cjs [--url https://www.f101w.com/...]
 *     [--duration-ms 6000] [--chromium /path/to/chrome]
 */
const { spawn } = require('node:child_process');
const { mkdtemp, readFile, rm } = require('node:fs/promises');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');

const delay = ms => new Promise(resolve => setTimeout(resolve, ms));

function defaultChromium() {
  if (process.env.CHROMIUM || process.env.JAVSP_GOOGLE_CHROMIUM) {
    return process.env.CHROMIUM || process.env.JAVSP_GOOGLE_CHROMIUM;
  }
  const home = os.homedir();
  const candidates = [
    path.join(home, 'AppData/Local/ms-playwright/chromium-1255/chrome-win64/chrome.exe'),
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome-stable',
    '/usr/bin/google-chrome',
  ];
  return candidates.find(candidate => {
    try { require('node:fs').accessSync(candidate); return true; } catch { return false; }
  });
}

const LOOP_PAGE = `<!doctype html><html><head><meta charset="utf-8">
<title>Just a moment...</title>
<script>window._cf_chl_opt={cvId:"3"};</script></head>
<body><h2>正在进行安全验证</h2>
<p>本站使用安全服务防护恶意自动程序</p>
<p>陷入循环? 请进行故障排查</p>
<script src="/turnstile/api.js"></script>
<script>setTimeout(function(){location.reload();},700);</script>
</body></html>`;

function startSyntheticServer() {
  const stats = { board: 0, turnstile: 0 };
  const sockets = new Set();
  const server = http.createServer((req, res) => {
    if (req.url === '/board') {
      stats.board += 1;
      res.writeHead(403, {
        'Content-Type': 'text/html; charset=utf-8',
        'cf-mitigated': 'challenge',
        'Cache-Control': 'no-store',
      });
      res.end(LOOP_PAGE);
      return;
    }
    if (req.url === '/turnstile/api.js') {
      // Simulates the observed Chrome HAR failure: net::ERR_CONNECTION_CLOSED.
      stats.turnstile += 1;
      req.socket.destroy();
      return;
    }
    res.writeHead(404, { 'Content-Type': 'text/plain' });
    res.end('not found');
  });
  server.on('connection', socket => {
    sockets.add(socket);
    socket.on('close', () => sockets.delete(socket));
  });
  return new Promise(resolve => {
    server.listen(0, '127.0.0.1', () => {
      const port = server.address().port;
      resolve({
        origin: `http://127.0.0.1:${port}`,
        stats,
        close: () => new Promise(done => {
          for (const socket of sockets) socket.destroy();
          server.close(() => done());
        }),
      });
    });
  });
}

class Cdp {
  constructor(ws) {
    this.ws = ws;
    this.nextId = 1;
    this.pending = new Map();
    this.listeners = new Map();
    ws.addEventListener('message', event => {
      const message = JSON.parse(String(event.data));
      if (message.id) {
        const pending = this.pending.get(message.id);
        this.pending.delete(message.id);
        if (pending) {
          if (message.error) pending.reject(new Error(message.error.message || 'cdp error'));
          else pending.resolve(message.result);
        }
        return;
      }
      const handlers = this.listeners.get(message.method);
      if (handlers) for (const handler of handlers) handler(message.params || {});
    });
  }
  send(method, params = {}) {
    const id = this.nextId++;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }
  on(method, handler) {
    if (!this.listeners.has(method)) this.listeners.set(method, []);
    this.listeners.get(method).push(handler);
  }
}

/** Structural page facts only; never returns page text or title. */
const PAGE_FACTS_JS = `(() => {
  const html = (document.documentElement && document.documentElement.outerHTML || '').slice(0, 256000);
  const challenge = /<title[^>]*>\\s*(just a moment|checking your browser|verifying you are human)|\\b_?cf_chl_opt\\b|cf-chl-(browser|verify|running)|正在进行安全验证|安全服务防护恶意自动程序|verify you are human/i.test(html);
  let controls = 0;
  try {
    for (const el of document.querySelectorAll('input:not([type="hidden"]),button,select,textarea,[role="button"],[role="checkbox"],.cf-turnstile')) {
      if (el.getClientRects().length > 0) controls += 1;
    }
  } catch (error) { controls = 0; }
  let frames = 0;
  try {
    for (const frame of document.querySelectorAll('iframe')) {
      if (frame.getClientRects().length > 0) frames += 1;
    }
  } catch (error) { frames = 0; }
  return JSON.stringify({
    ready: document.readyState,
    challenge: challenge,
    controls: controls,
    frames: frames,
    time_origin: Number(performance.timeOrigin || 0),
  });
})()`;

function hostOf(rawUrl) {
  try { return new URL(rawUrl).host; } catch { return ''; }
}

function failureCategory(errorText) {
  const text = String(errorText || 'unknown');
  if (/ERR_CONNECTION_CLOSED|ERR_EMPTY_RESPONSE|ERR_CONNECTION_RESET|ERR_CONNECTION_REFUSED/.test(text)) return 'connection_closed';
  if (/ERR_NAME_NOT_RESOLVED|ERR_NAME_RESOLUTION_FAILED/.test(text)) return 'dns';
  if (/ERR_TIMED_OUT|TIMEOUT/.test(text)) return 'timeout';
  if (/ERR_CERT|ERR_SSL/.test(text)) return 'tls';
  if (/ERR_BLOCKED|ERR_ABORTED/.test(text)) return 'blocked_or_aborted';
  return 'other';
}

async function waitForPort(profileDir) {
  const portFile = path.join(profileDir, 'DevToolsActivePort');
  for (let attempt = 0; attempt < 200; attempt += 1) {
    try {
      const text = await readFile(portFile, 'utf8');
      const port = Number(text.split(/\r?\n/)[0]);
      if (port > 0) return port;
    } catch { /* not ready yet */ }
    await delay(50);
  }
  throw new Error('chromium DevTools port did not appear');
}

async function probe({ targetUrl, durationMs, chromium }) {
  const profileDir = await mkdtemp(path.join(os.tmpdir(), 'javsp-cf-probe-'));
  const child = spawn(chromium, [
    '--headless=new', '--no-first-run', '--no-default-browser-check',
    '--disable-gpu', '--disable-extensions', '--disable-background-networking',
    '--disable-component-update', '--disable-sync', '--metrics-recording-only',
    '--user-data-dir=' + profileDir, '--remote-debugging-port=0', 'about:blank',
  ], { stdio: ['ignore', 'ignore', 'ignore'] });
  const events = [];
  const resourceFailures = [];
  const responseStatuses = [];
  const pageFacts = [];
  let navigations = 0;
  let requestedNavigations = 0;
  let targetHost = hostOf(targetUrl);
  try {
    const port = await waitForPort(profileDir);
    let target = null;
    for (let attempt = 0; attempt < 100 && !target; attempt += 1) {
      const list = await fetch(`http://127.0.0.1:${port}/json/list`).then(r => r.json()).catch(() => []);
      target = list.find(item => item.type === 'page');
      if (!target) await delay(50);
    }
    if (!target) throw new Error('no page target');
    const ws = new WebSocket(target.webSocketDebuggerUrl);
    await new Promise((resolve, reject) => {
      ws.addEventListener('open', resolve, { once: true });
      ws.addEventListener('error', reject, { once: true });
    });
    const cdp = new Cdp(ws);
    const requests = new Map();
    const startedAt = Date.now();
    const stamp = () => Date.now() - startedAt;
    cdp.on('Network.requestWillBeSent', params => {
      const url = params.request?.url || '';
      if (!/^https?:/i.test(url)) return;
      requests.set(params.requestId, { host: hostOf(url), type: params.type || 'Other', navigation: params.type === 'Document' });
    });
    cdp.on('Network.responseReceived', params => {
      const url = params.response?.url || '';
      if (!/^https?:/i.test(url)) return;
      responseStatuses.push({ t: stamp(), host: hostOf(url), status: params.response?.status || 0 });
    });
    cdp.on('Network.loadingFailed', params => {
      const info = requests.get(params.requestId) || { host: '', type: params.type || 'Other' };
      if (!info.host) return;
      resourceFailures.push({
        t: stamp(), host: info.host, type: info.type,
        category: failureCategory(params.errorText), error: String(params.errorText || ''),
      });
    });
    cdp.on('Page.frameNavigated', params => {
      if (params.frame?.parentId) return;
      navigations += 1;
      events.push({ t: stamp(), kind: 'navigation', host: hostOf(params.frame?.url || ''), navigation: navigations });
    });
    await cdp.send('Network.enable');
    await cdp.send('Page.enable');
    await cdp.send('Runtime.enable');
    requestedNavigations += 1;
    await cdp.send('Page.navigate', { url: targetUrl });
    const pollMs = 500;
    const polls = Math.max(1, Math.floor(durationMs / pollMs));
    for (let index = 0; index < polls; index += 1) {
      await delay(pollMs);
      try {
        const result = await cdp.send('Runtime.evaluate', { expression: PAGE_FACTS_JS, returnByValue: true });
        const raw = result?.result?.value;
        if (typeof raw === 'string') {
          const facts = JSON.parse(raw);
          pageFacts.push({ t: stamp(), challenge: facts.challenge ? 'challenge' : 'unknown',
            ready: facts.ready, controls: facts.controls, frames: facts.frames, time_origin: facts.time_origin });
        }
      } catch { /* navigation in progress */ }
    }
    try { await cdp.send('Browser.close'); } catch { /* ignore */ }
  } finally {
    try { child.kill(); } catch { /* ignore */ }
    await delay(150);
    await rm(profileDir, { recursive: true, force: true }).catch(() => {});
  }
  const distinctDocuments = new Set(pageFacts.map(fact => fact.time_origin).filter(Boolean)).size;
  return {
    mode: targetHost.startsWith('127.0.0.1') ? 'synthetic' : 'remote-readonly',
    targetHost,
    chromiumRequestedNavigations: requestedNavigations,
    pageNavigations: navigations,
    distinctDocuments,
    challengeStates: [...new Set(pageFacts.map(fact => fact.challenge))],
    controlsSeen: Math.max(0, ...pageFacts.map(fact => fact.controls || 0)),
    turnstileFramesSeen: Math.max(0, ...pageFacts.map(fact => fact.frames || 0)),
    responseStatuses: [...new Map(responseStatuses.map(item => [`${item.host}:${item.status}`, item])).values()],
    resourceFailures: resourceFailures.slice(0, 20),
    events,
    javspRetries: 0,
    privacy: 'host/status/category/structure only; no page text, title, cookie or URL path',
  };
}

async function main() {
  const args = process.argv.slice(2);
  const option = name => {
    const index = args.indexOf(name);
    return index >= 0 ? args[index + 1] : '';
  };
  const chromium = option('--chromium') || defaultChromium();
  if (!chromium) throw new Error('chromium not found; pass --chromium or set CHROMIUM');
  const durationMs = Number(option('--duration-ms') || 6000);
  const explicitUrl = option('--url');
  const server = explicitUrl ? null : await startSyntheticServer();
  const targetUrl = explicitUrl || `${server.origin}/board`;
  if (!/^https?:\/\//i.test(targetUrl)) throw new Error('only http(s) URLs are allowed');
  let report;
  try {
    report = await probe({ targetUrl, durationMs, chromium });
    if (server) {
      report.syntheticServer = {
        boardRequests: server.stats.board,
        turnstileRequests: server.stats.turnstile,
      };
    }
  } finally {
    if (server) await server.close();
  }
  console.log(JSON.stringify(report, null, 2));
  if (!explicitUrl) {
    const ok = report.pageNavigations > 1
      && report.distinctDocuments > 1
      && report.challengeStates.includes('challenge')
      && report.resourceFailures.some(item => item.host && item.category === 'connection_closed')
      && report.javspRetries === 0;
    if (!ok) {
      console.error('synthetic challenge-loop fixture did not reproduce as expected');
      process.exitCode = 1;
    }
  }
}

main().catch(error => {
  console.error(String(error && error.message || error));
  process.exitCode = 1;
});