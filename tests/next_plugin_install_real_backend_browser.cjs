// Real-backend plugin install E2E: the browser talks to an isolated uvicorn
// preview and a synthetic market HTTP server. No plugin API is route-mocked.
// Run from the repo root:
//   node tests/next_plugin_install_real_backend_browser.cjs
// Screenshots default to tmp/plugin-install-e2e (override with
// NEXT_PLUGIN_E2E_SCREENSHOTS). Requires the frontend build in
// javsp_web/web/assets/next and Playwright's chromium.
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const crypto = require('node:crypto');
const http = require('node:http');
const { existsSync } = require('node:fs');
const { mkdir, rm, readdir } = require('node:fs/promises');
const path = require('node:path');
const zlib = require('node:zlib');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const shots = path.resolve(root, process.env.NEXT_PLUGIN_E2E_SCREENSHOTS || 'tmp/plugin-install-e2e');
const fixtureParent = path.resolve(root, 'tmp/plugin-install-e2e-fixtures');
const sizes = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const hostApiVersion = 18;

// -- synthetic ZIPs ---------------------------------------------------------
function crc32(buffer) {
  if (typeof zlib.crc32 === 'function') return zlib.crc32(buffer) >>> 0;
  let crc = 0xffffffff;
  for (const byte of buffer) {
    crc ^= byte;
    for (let bit = 0; bit < 8; bit++) crc = (crc >>> 1) ^ (crc & 1 ? 0xedb88320 : 0);
  }
  return (crc ^ 0xffffffff) >>> 0;
}

function dosStamp() {
  const time = (9 << 11) | (30 << 5) | 0;
  const date = ((2026 - 1980) << 9) | (12 << 5) | 6;
  return { time, date };
}

function zipStore(files) {
  const { time, date } = dosStamp();
  const locals = [];
  const centrals = [];
  let offset = 0;
  for (const [name, value] of files) {
    const nameBytes = Buffer.from(name, 'utf8');
    const data = Buffer.from(value);
    const sum = crc32(data);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(20, 4);
    local.writeUInt16LE(0, 6);
    local.writeUInt16LE(0, 8);
    local.writeUInt16LE(time, 10);
    local.writeUInt16LE(date, 12);
    local.writeUInt32LE(sum, 14);
    local.writeUInt32LE(data.length, 18);
    local.writeUInt32LE(data.length, 22);
    local.writeUInt16LE(nameBytes.length, 26);
    local.writeUInt16LE(0, 28);
    locals.push(local, nameBytes, data);
    const central = Buffer.alloc(46);
    central.writeUInt32LE(0x02014b50, 0);
    central.writeUInt16LE(20, 4);
    central.writeUInt16LE(20, 6);
    central.writeUInt16LE(0, 8);
    central.writeUInt16LE(0, 10);
    central.writeUInt16LE(time, 12);
    central.writeUInt16LE(date, 14);
    central.writeUInt32LE(sum, 16);
    central.writeUInt32LE(data.length, 20);
    central.writeUInt32LE(data.length, 24);
    central.writeUInt16LE(nameBytes.length, 28);
    central.writeUInt16LE(0, 30);
    central.writeUInt16LE(0, 32);
    central.writeUInt16LE(0, 34);
    central.writeUInt16LE(0, 36);
    central.writeUInt32LE(0, 38);
    central.writeUInt32LE(offset, 42);
    centrals.push(central, nameBytes);
    offset += local.length + nameBytes.length + data.length;
  }
  const centralSize = centrals.reduce((total, item) => total + item.length, 0);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(0, 4);
  end.writeUInt16LE(0, 6);
  end.writeUInt16LE(files.length, 8);
  end.writeUInt16LE(files.length, 10);
  end.writeUInt32LE(centralSize, 12);
  end.writeUInt32LE(offset, 16);
  end.writeUInt16LE(0, 20);
  return Buffer.concat([...locals, ...centrals, end]);
}

function manifest(id, name, version, extra = {}) {
  return JSON.stringify({
    plugin_id: id, display_name: name, version, host_api_version: hostApiVersion,
    author: 'E2E fixture', description: `${name} 的真实后端测试包。`, ...extra,
  }, null, 2);
}

const SIMPLE_SOURCE = (pluginId, name, version) => `
from src.plugins import (PluginExtension, PluginRankingBoard, PluginRankingSource,
                         PluginRegistration)


def register(context):
    label = str(context.settings.get('label') or '${pluginId}')
    return PluginRegistration(
        plugin_id='${pluginId}', display_name='${name}', version='${version}',
        extensions=(PluginExtension(key='discovery.ranking_source', data=PluginRankingSource(
            source_key='${pluginId.replace(/_/g, '')}',
            name=label,
            boards=[PluginRankingBoard(key='all', name='全部', supported_periods=['all'],
                                       fetch_numbers=lambda period: [])])),))
`;

const SETTINGS_SOURCE = `
from typing import Literal
from pydantic import BaseModel, SecretStr
from src.plugins import (PluginExtension, PluginRankingBoard, PluginRankingSource,
                         PluginRegistration)


class Settings(BaseModel):
    label: str = '市场来源'
    limit: int = 5
    mode: Literal['fast', 'full'] = 'fast'
    api_key: SecretStr | None = None


def register(context):
    label = str(context.settings.get('label') or '市场来源')
    return PluginRegistration(
        plugin_id='example_settings', display_name='示例设置插件', version='1.3.0',
        extensions=(PluginExtension(key='discovery.ranking_source', data=PluginRankingSource(
            source_key='preview', name=label,
            boards=[PluginRankingBoard(key='weekly', name='周榜', supported_periods=['all'],
                                       fetch_numbers=lambda period: ['DEMO-001'])])),))
`;

function pluginZip(id, name, version, source, extra = {}) {
  return zipStore([
    [`${id}-${version}/manifest.json`, manifest(id, name, version, extra)],
    [`${id}-${version}/__init__.py`, source],
  ]);
}

// Market packages are rootless; the backend wraps them into a single root
// directory before handing them to the shared ZIP installer.
function marketZip(id, name, version, source, extra = {}) {
  return zipStore([
    ['manifest.json', manifest(id, name, version, extra)],
    ['__init__.py', source],
  ]);
}

function badZip() {
  return Buffer.from('this is not a zip archive');
}

function sha256(buffer) {
  return crypto.createHash('sha256').update(buffer).digest('hex');
}

// -- synthetic market -------------------------------------------------------
async function startMarket() {
  const good = {
    'example-settings-1.3.0.zip': marketZip('example_settings', '示例设置插件', '1.3.0',
      SETTINGS_SOURCE, { settings_model: 'Settings' }),
    'market-zip-demo-2.0.0.zip': marketZip('market_zip_demo', '市场 ZIP 插件', '2.0.0',
      SIMPLE_SOURCE('market_zip_demo', '市场 ZIP 插件', '2.0.0')),
    'market-bad-0.1.0.zip': marketZip('market_bad', '坏 SHA 插件', '0.1.0',
      SIMPLE_SOURCE('market_bad', '坏 SHA 插件', '0.1.0')),
  };
  const state = { badSha: true, requests: [] };
  const server = http.createServer((request, response) => {
    const url = new URL(request.url, 'http://127.0.0.1');
    state.requests.push(url.pathname);
    if (url.pathname === '/index.json') {
      const base = `http://127.0.0.1:${server.address().port}`;
      const entry = (id, name, version, file, official = true) => ({
        plugin_id: id, display_name: name, description: `${name} 的市场索引条目。`,
        author: 'E2E fixture', official,
        latest: {
          version, host_api_version: hostApiVersion,
          download_url: `${base}/packages/${file}`,
          sha256: id === 'market_bad' && state.badSha ? '0'.repeat(64) : sha256(good[file]),
        },
      });
      const body = Buffer.from(JSON.stringify({
        schema_version: 1, updated_at: '2026-12-06T09:00:00Z',
        plugins: [
          entry('example_settings', '示例设置插件', '1.3.0', 'example-settings-1.3.0.zip'),
          entry('market_zip_demo', '市场 ZIP 插件', '2.0.0', 'market-zip-demo-2.0.0.zip'),
          entry('market_bad', '坏 SHA 插件', '0.1.0', 'market-bad-0.1.0.zip', false),
        ],
      }), 'utf8');
      response.writeHead(200, { 'Content-Type': 'application/json', 'Content-Length': body.length });
      return response.end(body);
    }
    if (url.pathname.startsWith('/packages/')) {
      const file = url.pathname.slice('/packages/'.length);
      const body = good[file];
      if (!body) {
        response.writeHead(404);
        return response.end('not found');
      }
      response.writeHead(200, { 'Content-Type': 'application/zip', 'Content-Length': body.length });
      return response.end(body);
    }
    response.writeHead(404);
    response.end('not found');
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  return { server, state, port: server.address().port };
}

// -- isolated backend -------------------------------------------------------
function freePort() {
  return new Promise((resolve, reject) => {
    const probe = http.createServer();
    probe.once('error', reject);
    probe.listen(0, '127.0.0.1', () => {
      const port = probe.address().port;
      probe.close(() => resolve(port));
    });
  });
}

async function startBackend(marketUrl) {
  const port = await freePort();
  const url = `http://127.0.0.1:${port}`;
  await rm(fixtureParent, { recursive: true, force: true });
  await mkdir(fixtureParent, { recursive: true });
  const env = { ...process.env, JAVSP_SAKURA_MARKET_INDEX_URL: marketUrl,
    JAVSP_SAKURA_MARKET_HOSTS: '127.0.0.1', NO_PROXY: '127.0.0.1,localhost',
    PYTHONUNBUFFERED: '1' };
  delete env.JAVSP_SAKURA_MARKET_INDEX;
  const requestedPython = process.env.PYTHON?.trim();
  const python = requestedPython && existsSync(requestedPython) ? requestedPython : 'python';
  const child = spawn(python,
    ['scripts/next_preview.py', '--port', String(port), '--empty', '--plugins',
      '--fixture-parent', fixtureParent],
    { cwd: root, env, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let stderr = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.setEncoding('utf8').on('data', data => { stderr += data; });
  const stop = () => child.kill();
  try {
    for (let attempt = 0; attempt < 400; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`, { signal: AbortSignal.timeout(1000) }).catch(() => null))?.ok) {
        return { url, fixture, stop };
      }
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}\n${stderr}`);
  } catch (error) {
    stop();
    throw error;
  }
}

// -- browser helpers --------------------------------------------------------
async function login(page, username) {
  await page.goto(`${page.baseURL}/next#/library`);
  await page.getByLabel('用户名').fill(username);
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

async function openPlugins(page, username) {
  await login(page, username);
  await page.goto(`${page.baseURL}/next#/settings?tab=plugins`);
  await page.getByRole('heading', { name: '插件管理', exact: true }).waitFor();
  await page.getByRole('tab', { name: '已安装', exact: true }).waitFor();
}

function article(page, name) {
  return page.locator('article.plugin-card')
    .filter({ has: page.getByRole('heading', { name, exact: true }) }).first();
}

async function installZip(page, name, payload) {
  await page.locator('input[type="file"]').setInputFiles({
    name, mimeType: 'application/zip', buffer: payload });
  const review = page.getByRole('region', { name: '插件安装预检' });
  await review.waitFor();
  return review;
}

async function confirmReview(page, review, verb = '确认安装') {
  await review.getByRole('button', { name: verb, exact: true }).click();
  await page.getByRole('status').filter({ hasText: /插件已(安装|更新)，插件列表已刷新。/ }).waitFor();
}

async function detail(page, pluginId) {
  return page.evaluate(async id => {
    const response = await fetch(`/api/sakura/plugins/${id}`, { credentials: 'same-origin' });
    return { status: response.status, body: await response.json() };
  }, pluginId);
}

async function shot(page, name, viewport) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width,
    `${name} overflows horizontally`);
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, `${name}.png`), animations: 'disabled' });
}

function filePayload(buffer) {
  return buffer.toString('base64');
}

// -- scenarios --------------------------------------------------------------
async function desktopZipFlow(browser, live, fixtures) {
  const page = await browser.newPage({ viewport: sizes.desktop });
  page.baseURL = live.url;
  page.setDefaultTimeout(25000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await openPlugins(page, 'preview-admin');
    await article(page, '示例设置插件').waitFor();
    const payload = fixtures.zipNew;

    // Real desktop drag-and-drop of a ZIP file.
    const b64 = filePayload(payload);
    await page.locator('.plugin-dropzone').evaluate((element, value) => {
      const bytes = Uint8Array.from(atob(value), char => char.charCodeAt(0));
      const transfer = new DataTransfer();
      transfer.items.add(new File([bytes], 'zip-new-plugin.zip', { type: 'application/zip' }));
      element.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: transfer }));
    }, b64);
    const review = page.getByRole('region', { name: '插件安装预检' });
    await review.waitFor();
    const reviewText = await review.innerText();
    assert.ok(reviewText.includes('ZIP 新插件'), reviewText);
    assert.ok(reviewText.includes('v1.0.0'), reviewText);
    assert.ok(reviewText.includes('兼容性检查通过'), reviewText);
    await shot(page, 'desktop-zip-review', sizes.desktop);
    await confirmReview(page, review);
    await article(page, 'ZIP 新插件').waitFor();
    const installed = await article(page, 'ZIP 新插件').innerText();
    assert.ok(installed.includes('v1.0.0'), installed);
    assert.ok(installed.includes('未登记'), installed);

    const state = await detail(page, 'zip_new');
    assert.equal(state.status, 200, JSON.stringify(state.body));
    assert.deepEqual(state.body.config, {
      metadata: false, actor_movies: false, ranking: false, network: false });
    assert.equal(state.body.version, '1.0.0');

    // Refresh proves the install persisted and stays disabled by default.
    await page.reload();
    await page.getByRole('heading', { name: '插件管理', exact: true }).waitFor();
    await article(page, 'ZIP 新插件').waitFor();
    assert.ok((await article(page, 'ZIP 新插件').innerText()).includes('v1.0.0'));
    const reloaded = await detail(page, 'zip_new');
    assert.equal(reloaded.body.config.ranking, false);
    await shot(page, 'desktop-zip-installed', sizes.desktop);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function mobileZipFlow(browser, live, fixtures) {
  const page = await browser.newPage({ viewport: sizes.mobile });
  page.baseURL = live.url;
  page.setDefaultTimeout(25000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await openPlugins(page, 'preview-admin');
    await article(page, '示例设置插件').waitFor();
    const review = await installZip(page, 'mobile-plugin.zip', fixtures.mobileNew);
    const text = await review.innerText();
    assert.ok(text.includes('手机 ZIP 插件'), text);
    assert.ok(text.includes('v1.0.0'), text);
    await shot(page, 'mobile-zip-review', sizes.mobile);
    await confirmReview(page, review);
    await article(page, '手机 ZIP 插件').waitFor();
    assert.ok((await article(page, '手机 ZIP 插件').innerText()).includes('未登记'));
    await page.reload();
    await page.getByRole('heading', { name: '插件管理', exact: true }).waitFor();
    await article(page, '手机 ZIP 插件').waitFor();
    const state = await detail(page, 'mobile_new');
    assert.equal(state.body.version, '1.0.0');
    assert.equal(state.body.config.ranking, false);
    await shot(page, 'mobile-zip-installed', sizes.mobile);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function marketFlow(browser, live) {
  const page = await browser.newPage({ viewport: sizes.desktop });
  page.baseURL = live.url;
  page.setDefaultTimeout(25000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await openPlugins(page, 'preview-admin');
    await article(page, '示例设置插件').waitFor();
    const before = await detail(page, 'example_settings');
    assert.equal(before.body.version, '1.2.0');
    assert.equal(before.body.config.ranking, true);
    assert.equal(before.body.settings.label, '旧配置来源');
    assert.equal(before.body.settings_summary.field_count, 4);

    await page.getByRole('tab', { name: '插件市场', exact: true }).click();
    await article(page, '示例设置插件').waitFor();
    const marketText = await page.locator('.plugin-market').innerText();
    assert.ok(marketText.includes('已装 v1.2.0'), marketText);
    assert.ok(marketText.includes('可更新'), marketText);
    assert.ok(marketText.includes('市场 ZIP 插件'), marketText);
    await shot(page, 'desktop-market-before', sizes.desktop);

    // Update keeps the registered settings and enabled ranking flag.
    await article(page, '示例设置插件').getByRole('button', { name: '更新', exact: true }).click();
    const updateReview = page.getByRole('region', { name: '插件安装预检' });
    await updateReview.waitFor();
    assert.ok((await updateReview.innerText()).includes('确认更新插件'));
    await confirmReview(page, updateReview, '确认更新');
    await page.getByRole('tab', { name: '已安装', exact: true }).click();
    await article(page, '示例设置插件').waitFor();
    assert.ok((await article(page, '示例设置插件').innerText()).includes('v1.3.0'));
    const after = await detail(page, 'example_settings');
    assert.equal(after.body.version, '1.3.0');
    assert.equal(after.body.config.ranking, true);
    assert.equal(after.body.config.metadata, false);
    assert.equal(after.body.settings.label, '旧配置来源');
    assert.equal(after.body.settings.limit, 7);
    assert.ok(after.body.sensitive_set.includes('api_key'));
    assert.equal(after.body.settings_summary.field_count, 4);

    // New market install lands disabled by default.
    await page.getByRole('tab', { name: '插件市场', exact: true }).click();
    await article(page, '市场 ZIP 插件').getByRole('button', { name: '安装', exact: true }).click();
    const installReview = page.getByRole('region', { name: '插件安装预检' });
    await installReview.waitFor();
    await confirmReview(page, installReview);
    await page.getByRole('tab', { name: '已安装', exact: true }).click();
    await article(page, '市场 ZIP 插件').waitFor();
    assert.ok((await article(page, '市场 ZIP 插件').innerText()).includes('v2.0.0'));
    const marketInstalled = await detail(page, 'market_zip_demo');
    assert.equal(marketInstalled.body.version, '2.0.0');
    assert.deepEqual(marketInstalled.body.config, {
      metadata: false, actor_movies: false, ranking: false, network: false });

    await page.reload();
    await page.getByRole('heading', { name: '插件管理', exact: true }).waitFor();
    await article(page, '市场 ZIP 插件').waitFor();
    await shot(page, 'desktop-market-installed', sizes.desktop);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function failureAndPermissionFlow(browser, live, fixtures, market) {
  const admin = await browser.newPage({ viewport: sizes.desktop });
  admin.baseURL = live.url;
  admin.setDefaultTimeout(25000);
  try {
    await openPlugins(admin, 'preview-admin');
    await article(admin, '示例设置插件').waitFor();

    // Invalid ZIP reports the backend reason, then a valid retry succeeds.
    admin.locator('input[type="file"]').setInputFiles({
      name: 'broken-plugin.zip', mimeType: 'application/zip', buffer: badZip() });
    const alert = admin.getByRole('alert').filter({ hasText: '插件包不是有效的 ZIP' });
    await alert.waitFor();
    await alert.getByRole('button', { name: '重试预检', exact: true }).waitFor();
    await shot(admin, 'desktop-bad-zip', sizes.desktop);
    const retry = await installZip(admin, 'valid-after-bad.zip', fixtures.retryNew);
    await retry.getByRole('button', { name: '取消', exact: true }).click();
    await admin.getByRole('status').filter({ hasText: '已取消，未安装插件。' }).waitFor();

    // Wrong SHA fails, the market is refreshed, and the retry installs.
    await admin.getByRole('tab', { name: '插件市场', exact: true }).click();
    await article(admin, '坏 SHA 插件').getByRole('button', { name: '安装', exact: true }).click();
    const shaError = admin.getByRole('alert').filter({ hasText: '插件包 SHA-256 校验失败' });
    await shaError.waitFor();
    await shaError.getByRole('button', { name: '重试预检', exact: true }).waitFor();
    await shot(admin, 'desktop-market-bad-sha', sizes.desktop);
    const staging = path.join(live.fixture, 'sakura-market-staging');
    const leftovers = await readdir(staging).catch(() => []);
    assert.deepEqual(leftovers, [], `wrong SHA left staging behind: ${leftovers}`);

    market.state.badSha = false;
    const refreshed = await admin.evaluate(async () => {
      const response = await fetch('/api/sakura/market?refresh=1', { credentials: 'same-origin' });
      return { status: response.status, body: await response.json() };
    });
    assert.equal(refreshed.status, 200, JSON.stringify(refreshed.body));
    await shaError.getByRole('button', { name: '重试预检', exact: true }).click();
    const recovered = admin.getByRole('region', { name: '插件安装预检' });
    await recovered.waitFor();
    assert.ok((await recovered.innerText()).includes('确认安装插件'));
    await confirmReview(admin, recovered);
    await admin.getByRole('tab', { name: '已安装', exact: true }).click();
    await article(admin, '坏 SHA 插件').waitFor();
    const badState = await detail(admin, 'market_bad');
    assert.equal(badState.body.version, '0.1.0');

    // Concurrent confirms for one real preflight token: exactly one wins.
    const race = await admin.evaluate(async value => {
      const bytes = Uint8Array.from(atob(value), char => char.charCodeAt(0));
      const form = new FormData();
      form.append('file', new File([bytes], 'race-plugin.zip', { type: 'application/zip' }));
      const staged = await fetch('/api/sakura/plugins/install/preflight',
        { method: 'POST', credentials: 'same-origin', body: form });
      const { token } = await staged.json();
      const post = () => fetch('/api/sakura/plugins/install/confirm', {
        method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token }),
      }).then(async response => ({ status: response.status, body: await response.json() }));
      return Promise.all([post(), post()]);
    }, filePayload(fixtures.raceNew));
    assert.deepEqual(race.map(item => item.status).sort(), [200, 404]);

    // Ordinary accounts are refused by both install routes.
    const operator = await browser.newPage({ viewport: sizes.desktop });
    operator.baseURL = live.url;
    operator.setDefaultTimeout(25000);
    try {
      await login(operator, 'preview');
      await operator.goto(`${live.url}/next#/settings?tab=plugins`);
      await operator.getByRole('heading', { name: '权限不足', exact: true }).waitFor();
      await operator.getByRole('heading', { name: '插件管理', exact: true })
        .waitFor({ state: 'detached' }).catch(() => {});
      const forbidden = await operator.evaluate(async value => {
        const bytes = Uint8Array.from(atob(value), char => char.charCodeAt(0));
        const form = new FormData();
        form.append('file', new File([bytes], 'denied.zip', { type: 'application/zip' }));
        const preflight = await fetch('/api/sakura/plugins/install/preflight',
          { method: 'POST', credentials: 'same-origin', body: form });
        const confirm = await fetch('/api/sakura/plugins/install/confirm', {
          method: 'POST', credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token: 'x' }),
        });
        return {
          preflight: { status: preflight.status, body: await preflight.json() },
          confirm: { status: confirm.status, body: await confirm.json() },
        };
      }, filePayload(fixtures.retryNew));
      assert.deepEqual(forbidden.preflight, {
        status: 403, body: { detail: '需要管理员权限', code: 'forbidden' } });
      assert.deepEqual(forbidden.confirm, {
        status: 403, body: { detail: '需要管理员权限', code: 'forbidden' } });
      await shot(operator, 'desktop-operator-forbidden', sizes.desktop);
    } finally {
      await operator.close();
    }
  } finally {
    await admin.close();
  }
}

(async () => {
  const market = await startMarket();
  const marketUrl = `http://127.0.0.1:${market.port}/index.json`;
  const live = await startBackend(marketUrl);
  const browser = await chromium.launch();
  const fixtures = {
    zipNew: pluginZip('zip_new', 'ZIP 新插件', '1.0.0', SIMPLE_SOURCE('zip_new', 'ZIP 新插件', '1.0.0')),
    mobileNew: pluginZip('mobile_new', '手机 ZIP 插件', '1.0.0', SIMPLE_SOURCE('mobile_new', '手机 ZIP 插件', '1.0.0')),
    retryNew: pluginZip('retry_new', '重试 ZIP 插件', '1.0.0', SIMPLE_SOURCE('retry_new', '重试 ZIP 插件', '1.0.0')),
    raceNew: pluginZip('race_new', '并发 ZIP 插件', '1.0.0', SIMPLE_SOURCE('race_new', '并发 ZIP 插件', '1.0.0')),
  };
  try {
    console.log(`Backend: ${live.url}`);
    console.log(`Market: ${marketUrl}`);
    console.log(`Fixture root: ${live.fixture}`);
    await desktopZipFlow(browser, live, fixtures);
    await mobileZipFlow(browser, live, fixtures);
    await marketFlow(browser, live);
    await failureAndPermissionFlow(browser, live, fixtures, market);
    console.log(`Screenshots: ${shots}`);
  } finally {
    await browser.close();
    live.stop();
    await new Promise(resolve => market.server.close(resolve));
    await rm(fixtureParent, { recursive: true, force: true });
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
