// Real Chromium + unpacked extension end-to-end flow:
// JavSP click -> extension background token handoff -> clean f101w tab ->
// content upload -> ranking refresh. The source page must never see the token.
// Run from frontend/: node tests/javlibrary-browser-refresh-extension.browser.cjs
const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { mkdir, mkdtemp, readFile, rm, writeFile } = require('node:fs/promises');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const extensionFiles = ['manifest.json', 'background.js', 'bridge.js', 'content.js',
  'README.md', 'options.html', 'options.js', 'style.css'];
const shots = path.join(root, 'docs/reports/javlibrary-browser-refresh');
const cleanMonthly = 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1';
const oldCode = 'DEMO-003';

function card(index) {
  return `<div class="video"><a href="/cn/?v=javli${index}"><div class="id">E2E-${String(index).padStart(3, '0')}</div>`
    + `<div class="title">端到端月榜 ${index}</div><img src="https://pics.dmm.co.jp/cover${index}.jpg"></a></div>`;
}

function fixture(count = 25) {
  return '<!doctype html><html><head><meta charset="utf-8"></head><body>'
    + '<script>fetch("/probe").catch(() => {});</script>'
    + '<div class="videothumblist"><div class="videos">'
    + Array.from({ length: count }, (_, index) => card(index + 1)).join('') + '</div></div></body></html>';
}

function items() {
  return Array.from({ length: 25 }, (_, index) => ({
    rank: index + 1,
    code: `E2E-${String(index + 1).padStart(3, '0')}`,
    title: `端到端月榜 ${index + 1}`,
    source_url: '',
    cover: '',
  }));
}

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      server.close(() => resolve(port));
    });
  });
}

async function start(port) {
  const configured = process.env.PYTHON?.trim();
  const handle = spawn(configured || 'python', ['scripts/next_preview.py', '--port', String(port)], {
    cwd: root, stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stdout = '';
  let spawnError;
  handle.once('error', error => { spawnError = error; });
  handle.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  handle.stderr.on('data', data => process.stderr.write(data));
  for (let attempt = 0; attempt < 200; attempt++) {
    if (spawnError) throw spawnError;
    if (stdout.includes('Fixture root:') && (await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
      return { url: `http://127.0.0.1:${port}`, stop: () => handle.kill() };
    }
    if (handle.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  handle.kill();
  throw Error(`Preview did not start: ${stdout}`);
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

async function ranking(page, url) {
  await page.goto(`${url}/next#/rankings?source=javlibrary_top&period=monthly`);
  await page.getByRole('heading', { name: '发现', exact: true }).waitFor();
  await page.getByText(oldCode, { exact: true }).or(page.getByText('E2E-001', { exact: true })).waitFor();
}

async function storedImport(worker) {
  return worker.evaluate(async () => (await chrome.storage.session.get('javspRankingImport')).javspRankingImport ?? null);
}

async function requestImport(page, url, token, source = 'javlibrary_top', period = 'monthly', pageUrl = cleanMonthly, rows = items()) {
  return page.evaluate(async ({url, body}) => {
    const response = await fetch(url, {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body)});
    return {status: response.status, text: await response.text()};
  }, {url: `${url}/api/discovery/rankings/import`, body: {token, source, period, page_url: pageUrl, items: rows}});
}

async function unpackDownloadedExtension(server, target) {
  const login = await fetch(`${server.url}/api/auth/login`, {
    method: 'POST', headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({username: 'preview', password: 'javsp-local-preview'}),
  });
  assert.equal(login.status, 200, 'preview login succeeds');
  const cookies = typeof login.headers.getSetCookie === 'function'
    ? login.headers.getSetCookie() : [login.headers.get('set-cookie') || ''];
  const cookie = cookies.map(value => value.split(';')[0]).filter(Boolean).join('; ');
  const response = await fetch(`${server.url}/api/discovery/ranking-extension.zip`, {headers: {cookie}});
  assert.equal(response.status, 200, 'download endpoint is authenticated by the login session');
  assert.equal(response.headers.get('content-type'), 'application/zip');
  const disposition = response.headers.get('content-disposition') || '';
  const filename = /filename="([^"]+)"/.exec(disposition)?.[1];
  assert.match(filename || '', /^javsp-ranking-extension-\d+\.\d+\.\d+-[0-9a-f]{7}\.zip$/);

  const zipPath = path.join(target, filename);
  await writeFile(zipPath, Buffer.from(await response.arrayBuffer()));
  execFileSync(process.env.PYTHON?.trim() || 'python', [
    '-c', 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])', zipPath, target,
  ], {stdio: 'inherit'});
  const extension = path.join(target, 'javsp-ranking-extension');
  for (const name of extensionFiles) {
    assert.deepEqual(await readFile(path.join(extension, name)),
      await readFile(path.join(root, 'extension', name)), `${name} in the downloaded package matches source`);
  }
  const manifest = JSON.parse(await readFile(path.join(extension, 'manifest.json'), 'utf8'));
  assert.equal(manifest.manifest_version, 3);
  console.log(`Downloaded ${filename}; loaded its extracted javsp-ranking-extension folder`);
  return extension;
}

(async () => {
  const server = await start(await freePort());
  const packageDir = await mkdtemp(path.join(os.tmpdir(), 'javsp-package-'));
  const extension = await unpackDownloadedExtension(server, packageDir);
  const userData = await mkdtemp(path.join(os.tmpdir(), 'javsp-e2e-'));
  const context = await chromium.launchPersistentContext(userData, {
    channel: 'chromium', headless: true,
    args: [`--disable-extensions-except=${extension}`, `--load-extension=${extension}`],
    viewport: { width: 1440, height: 900 },
  });
  const network = [];
  context.on('request', request => {
    network.push({url: request.url(), method: request.method(), headers: request.headers(), body: request.postData()});
  });
  await context.route('https://www.f101w.com/**', route => route.fulfill({
    status: 200, contentType: 'text/html; charset=utf-8', body: fixture(),
  }));
  await context.route('https://pics.dmm.co.jp/**', route => route.abort());
  try {
    let worker = context.serviceWorkers()[0];
    if (!worker) worker = await context.waitForEvent('serviceworker', { timeout: 15000 });
    assert.match(worker.url(), /^chrome-extension:\/\/.+\/background\.js$/, 'unpacked extension service worker is running');
    await worker.evaluate(async nas => { await chrome.storage.local.set({nas}); }, server.url);
    const registered = await worker.evaluate(async () => {
      for (let index = 0; index < 100; index += 1) {
        const scripts = await chrome.scripting.getRegisteredContentScripts({ids: ['javsp-ranking-bridge']});
        if (scripts.length) return scripts[0].matches;
        await new Promise(resolve => setTimeout(resolve, 100));
      }
      return [];
    });
    assert.deepEqual(registered, ['http://127.0.0.1/*'], 'JavSP bridge content script is registered');

    const page = context.pages()[0] || await context.newPage();
    page.setDefaultTimeout(15000);
    await page.addInitScript(channel => {
      window.__javspAcks = [];
      addEventListener('message', event => {
        if (event.data?.channel === channel && event.data.type === 'ack') window.__javspAcks.push(event.data);
      });
    }, 'javsp-ranking-extension');
    await login(page, server.url);
    await ranking(page, server.url);
    assert.equal(await page.getByText(oldCode, { exact: true }).count(), 1);

    const createdResponse = page.waitForResponse(response =>
      response.url().endsWith('/api/discovery/rankings/import-requests') && response.request().method() === 'POST');
    const sourcePagePromise = context.waitForEvent('page');
    await page.getByRole('button', { name: '浏览器刷新', exact: true }).click();
    const created = await (await createdResponse).json();
    const sourcePage = await sourcePagePromise;
    sourcePage.setDefaultTimeout(20000);
    await sourcePage.locator('.javsp-ranking').waitFor();
    assert.equal(sourcePage.url(), cleanMonthly, 'source tab opens the clean ranking URL without a token');
    assert.equal(sourcePage.url().includes(created.token), false);
    assert.equal(page.url().includes(created.token), false, 'JavSP URL never carries the token');
    const acks = await page.evaluate(() => window.__javspAcks || []);
    assert.ok(acks.length > 0, 'bridge acknowledged the handoff');
    assert.equal(JSON.stringify(acks).includes(created.token), false, 'bridge ack never carries the token');

    const stored = await storedImport(worker);
    assert.equal(stored.token, created.token, 'background stores the page token');

    const sourceEvidence = await sourcePage.evaluate(() => ({
      href: location.href, hash: location.hash, name: window.name,
      html: document.documentElement.outerHTML,
      local: JSON.stringify(localStorage), session: JSON.stringify(sessionStorage),
      resources: performance.getEntriesByType('resource').map(entry => entry.name).join('\n'),
      extensionStorage: typeof chrome !== 'undefined' && chrome.storage ? 'readable' : 'unavailable',
    }));
    assert.equal(JSON.stringify(sourceEvidence).includes(created.token), false,
      'source DOM/URL/storage/window cannot read the token');
    assert.equal(sourceEvidence.extensionStorage, 'unavailable', 'source page scripts cannot open extension storage');
    const javspEvidence = await page.evaluate(() => ({
      href: location.href, name: window.name, local: JSON.stringify(localStorage),
      session: JSON.stringify(sessionStorage),
    }));
    assert.equal(JSON.stringify(javspEvidence).includes(created.token), false,
      'JavSP URL/localStorage/sessionStorage/window.name do not persist the token');

    const panel = sourcePage.locator('.javsp-ranking');
    assert.match(await panel.locator('p').first().innerText(), /JavLibrary 高评价 · 月榜 · 第 1 页 25 条/);
    const importResponse = context.waitForEvent('response', {
      predicate: response => response.url().endsWith('/api/discovery/rankings/import') && response.request().method() === 'POST',
      timeout: 20000,
    });
    await panel.getByRole('button', { name: '回传当前榜单到 JavSP' }).click();
    const imported = await (await importResponse).json();
    await panel.locator('.javsp-ranking-feedback').getByText('已回传 25 条月榜排名').waitFor();
    assert.equal(imported.ok, true);
    assert.equal((imported.import_scope, imported.page, imported.imported_count, imported.total_items, imported.is_complete),
      ('first_page', 1, 25, 25, false));
    assert.equal(await storedImport(worker), null, 'background clears the used token');
    await page.getByText('E2E-001', { exact: true }).waitFor({ timeout: 30000 });
    await page.getByText('浏览器导入 · 第1页（部分，共 25 条）', { exact: false }).waitFor();
    assert.equal(await page.getByText(oldCode, { exact: true }).count(), 0, 'first-page snapshot does not mix old complete rows');
    await page.getByRole('button', { name: /上次完整榜单/ }).click();
    await page.getByText(oldCode, { exact: true }).waitFor();
    assert.equal(await page.getByText('E2E-001', { exact: true }).count(), 0, 'complete snapshot keeps its own rows');
    await page.getByRole('button', { name: /首页快照/ }).click();
    await page.getByText('E2E-001', { exact: true }).waitFor();

    const sourceRequests = network.filter(request => /(^|\.)(f101w\.com|javlibrary\.com)$/.test(new URL(request.url).hostname));
    assert.ok(sourceRequests.length > 0);
    for (const request of sourceRequests) {
      assert.equal(request.url.includes(created.token), false, `source request URL must not contain the token: ${request.url}`);
      assert.equal(JSON.stringify(request.headers).includes(created.token), false, 'source Referer/headers must not contain the token');
      assert.equal((request.body || '').includes(created.token), false, 'source request body must not contain the token');
    }
    assert.equal(network.some(request => request.url.includes(created.token)), false, 'no network URL contains the token');
    const importBody = JSON.parse(network.find(request => request.url.endsWith('/api/discovery/rankings/import')
      && request.method === 'POST')?.body || '{}');
    assert.equal(importBody.token, created.token, 'only the extension background sends the token to JavSP');
    assert.equal((importBody.import_scope, importBody.page), ('first_page', 1), 'extension payload declares its first-page scope');
    await mkdir(shots, { recursive: true });
    await page.screenshot({ path: path.join(shots, 'e2e-real-extension-monthly.png'), animations: 'disabled' });
    await sourcePage.screenshot({ path: path.join(shots, 'e2e-real-extension-source-clean.png'), animations: 'disabled' });

    // Page refresh clears the extension token and cancels it on the server.
    const clearResponse = page.waitForResponse(response =>
      response.url().endsWith('/api/discovery/rankings/import-requests') && response.request().method() === 'POST');
    const clearSourcePromise = context.waitForEvent('page');
    await page.getByRole('button', { name: '浏览器刷新', exact: true }).click();
    const clearCreated = await (await clearResponse).json();
    const clearSource = await clearSourcePromise;
    await clearSource.locator('.javsp-ranking').waitFor();
    assert.ok(await storedImport(worker));
    await page.reload({ waitUntil: 'domcontentloaded' });
    await page.waitForTimeout(1200);
    assert.equal(await storedImport(worker), null, 'JavSP pagehide clears the extension token');
    const cancelled = await page.evaluate(async ({url, requestId}) => {
      const response = await fetch(`${url}/api/discovery/rankings/import-status/${requestId}`);
      return response.status;
    }, {url: server.url, requestId: clearCreated.request_id});
    assert.equal(cancelled, 404, 'JavSP pagehide cancels the server request');
    await clearSource.close();

    // Wrong period: the background rejects the upload before JavSP changes the board.
    await ranking(page, server.url);
    const wrongResponse = page.waitForResponse(response =>
      response.url().endsWith('/api/discovery/rankings/import-requests') && response.request().method() === 'POST');
    const wrongSourcePromise = context.waitForEvent('page');
    await page.getByRole('button', { name: '浏览器刷新', exact: true }).click();
    const wrongCreated = await (await wrongResponse).json();
    const wrongSource = await wrongSourcePromise;
    await wrongSource.locator('.javsp-ranking').waitFor();
    await wrongSource.goto('https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1', {waitUntil: 'domcontentloaded'});
    const wrongPanel = wrongSource.locator('.javsp-ranking');
    await wrongPanel.waitFor();
    assert.match(await wrongPanel.locator('p').first().innerText(), /当前页为 JavLibrary 高评价 · 总榜/);
    assert.equal(await wrongPanel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isDisabled(), true);
    const wrongServer = await requestImport(page, server.url, wrongCreated.token, 'javlibrary_top', 'all',
      'https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1');
    assert.equal(wrongServer.status, 422);
    assert.equal(await page.getByText('E2E-001', { exact: true }).count(), 1, 'wrong period keeps the old board');
    await page.screenshot({ path: path.join(shots, 'e2e-real-extension-wrong-period.png'), animations: 'disabled' });
    await wrongSource.close();

    // Expired local request: panel refuses upload and the old board remains.
    await page.getByRole('button', { name: '月榜', exact: true }).click();
    const expiredResponse = page.waitForResponse(response =>
      response.url().endsWith('/api/discovery/rankings/import-requests') && response.request().method() === 'POST');
    const expiredSourcePromise = context.waitForEvent('page');
    await page.getByRole('button', { name: /浏览器刷新|重新打开榜单/ }).click();
    const expiredCreated = await (await expiredResponse).json();
    const expiredSource = await expiredSourcePromise;
    await expiredSource.locator('.javsp-ranking').waitFor();
    await worker.evaluate(async () => {
      const {javspRankingImport} = await chrome.storage.session.get('javspRankingImport');
      javspRankingImport.expiresAt = Date.now() - 1;
      await chrome.storage.session.set({javspRankingImport});
    });
    await expiredSource.reload({waitUntil: 'domcontentloaded'});
    const expiredPanel = expiredSource.locator('.javsp-ranking');
    await expiredPanel.waitFor();
    assert.match(await expiredPanel.locator('p').first().innerText(), /导入请求已过期/);
    assert.equal(await expiredPanel.getByRole('button', { name: '回传当前榜单到 JavSP' }).isDisabled(), true);
    assert.equal(await page.getByText('E2E-001', { exact: true }).count(), 1, 'expired request keeps the old board');
    await expiredSource.close();

    // Server replay: the same one-time token is rejected without touching the board.
    const replay = await requestImport(page, server.url, created.token);
    assert.equal(replay.status, 410);
    const afterReplay = await page.evaluate(async url =>
      (await fetch(`${url}/api/discovery/rankings/first-page?source=javlibrary_top&period=monthly`)).json(), server.url);
    assert.equal(afterReplay.snapshot.items[0].code, 'E2E-001', 'replay keeps the first-page snapshot');
    assert.equal(afterReplay.complete.items[0].code, oldCode, 'replay keeps the old complete snapshot');
    console.log('Real-extension JavLibrary browser-refresh E2E passed');
    console.log(`token stored in background only: ${created.token.slice(0, 8)}… (source URL/headers/DOM checked)`);
  } finally {
    await context.close();
    await server.stop();
    await rm(userData, {recursive: true, force: true});
    await rm(packageDir, {recursive: true, force: true});
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
