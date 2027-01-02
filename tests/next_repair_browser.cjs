// 324 · Conversion & repair center real browser regression.
//
// Runs the real Go backend with the real tools (ffmpeg/ffprobe/mkvmerge 104)
// over neutral synthetic fixtures generated into an isolated temporary root
// (JAVSP_REPAIR_TEST_SANDBOX=1 is test-only; production replacement is Linux
// fd-anchored). Verifies the admin flow, confirmations, auto-delete/retain,
// restore/cleanup, failure retry, queue pause, operator denial, old-API
// degrade, Lumen light/dark/mobile contrast and screenshots.
//
// Run from repo root:
//   JAVSP_GO_BIN=... PYTHON=python JAVSP_FFMPEG=... JAVSP_FFPROBE=... \
//   JAVSP_MKVMERGE=... NEXT_REPAIR_SCREENSHOTS=docs/reports/repair-ui \
//     node tests/next_repair_browser.cjs
const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const fsp = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const root = path.resolve(__dirname, '..');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || path.join(root, 'frontend/node_modules/playwright'));
const output = process.env.NEXT_REPAIR_SCREENSHOTS && path.resolve(root, process.env.NEXT_REPAIR_SCREENSHOTS);
const port = Number(process.env.NEXT_REPAIR_PORT || 18972);
const origin = `http://127.0.0.1:${port}`;
const repairsPath = '/api/library/video-repairs';
const compatPath = '/api/library/video-compatibility';
const chromePath = process.env.JAVSP_CHROMIUM || undefined;

const shell = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark"><link rel="stylesheet" href="/assets/next/app.css">
<script>try{var t=localStorage.getItem('javsp-theme');if(t!=='light'&&t!=='dark')t=matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light';document.documentElement.dataset.theme=t;}catch(e){}</script>
<script type="module" src="/assets/next/app.js"></script></head><body><div id="app"></div></body></html>`;

function rgb(value) {
  const text = String(value).trim();
  if (text.startsWith('#')) {
    const full = text.slice(1).length === 3 ? text.slice(1).split('').map(c => c + c).join('') : text.slice(1);
    return [0, 2, 4].map(index => parseInt(full.slice(index, index + 2), 16));
  }
  const parts = (text.match(/[\d.]+/g) || []).map(Number);
  return parts.slice(0, 3);
}
function luminance(channels) {
  const [r, g, b] = channels.map(value => {
    const channel = value / 255;
    return channel <= 0.03928 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
function contrast(foreground, background) {
  const [light, dark] = [luminance(rgb(foreground)), luminance(rgb(background))].sort((a, b) => b - a);
  return (light + 0.05) / (dark + 0.05);
}

async function buildBundle() {
  const viteEntry = require.resolve('vite', { paths: [path.join(root, 'frontend')] });
  const { build } = await import(pathToFileURL(viteEntry).href);
  const bundle = await build({ root: path.join(root, 'frontend'), logLevel: 'error', build: { write: false } });
  return new Map(bundle.output.map(file => [`/assets/next/${file.fileName}`, file]));
}

async function startBackend() {
  const tmp = await fsp.mkdtemp(path.join(os.tmpdir(), 'javsp-repair-'));
  const dataDir = path.join(tmp, 'data');
  const mediaRoot = path.join(tmp, 'media');
  const novnc = path.join(tmp, 'novnc');
  await fsp.mkdir(dataDir, { recursive: true });
  await fsp.mkdir(mediaRoot, { recursive: true });
  await fsp.mkdir(novnc, { recursive: true });
  const python = process.env.PYTHON?.trim() || 'python';
  const fixture = spawnSync(python, [path.join(root, 'scripts/next_go_repair_fixture.py'), path.join(tmp, 'clips'),
    '--seed-data-dir', dataDir, '--media-root', mediaRoot, '--browser-seconds', '3', '--seconds', '3'], { encoding: 'utf8' });
  if (fixture.status !== 0) throw new Error(`repair fixture failed: ${fixture.stderr || fixture.stdout}`);

  let goBin = process.env.JAVSP_GO_BIN;
  if (!goBin) {
    goBin = path.join(tmp, process.platform === 'win32' ? 'javsp-go.exe' : 'javsp-go');
    const built = spawnSync(process.env.GO || 'go', ['build', '-trimpath', '-o', goBin, '.'],
      { cwd: path.join(root, 'go'), encoding: 'utf8' });
    if (built.status !== 0) throw new Error(`go build failed: ${built.stderr || built.stdout}`);
  }
  // 327: no repair-specific env is required. The feature switch is the admin
  // UI policy (default off) and the root is auto-derived from the trusted
  // configured media directory (JAVSP_FNOS_MEDIA_DIRS, as in the fnos compose).
  const env = { ...process.env, JAVSP_WEB_HOST: '127.0.0.1', JAVSP_WEB_PORT: String(port),
    JAVSP_REPAIR_ENABLED: '', JAVSP_REPAIR_ROOT: '',
    JAVSP_FNOS_MEDIA_DIRS: mediaRoot, JAVSP_REPAIR_TEST_SANDBOX: '1' };
  const child = spawn(goBin, ['--data-dir', dataDir, '--web-dir', path.join(root, 'javsp_web/web'),
    '--vendor-dir', path.join(root, 'vendor/JavSP'), '--novnc-dir', novnc, '--python', python,
    '--no-scheduler', '--no-task-workers'], { cwd: root, env, stdio: ['ignore', 'pipe', 'pipe'] });
  let logs = '';
  child.stdout.setEncoding('utf8').on('data', d => { logs += d; });
  child.stderr.setEncoding('utf8').on('data', d => { logs += d; });
  const stop = async () => {
    child.kill();
    await new Promise(resolve => { child.once('exit', resolve); setTimeout(resolve, 2000); });
    await fsp.rm(tmp, { recursive: true, force: true }).catch(() => {});
  };
  try {
    for (let attempt = 0; attempt < 200; attempt++) {
      if (child.exitCode !== null) break;
      const health = await fetch(`${origin}/health`).catch(() => null);
      if (health?.ok) return { stop, dataDir, mediaRoot, tmp };
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw new Error(`Go backend did not start on ${port}: ${logs}`);
  } catch (error) { await stop(); throw error; }
}

async function installRoutes(page, assets, logo, override) {
  await page.route('**/*', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname === '/' || url.pathname === '/next') return route.fulfill({ contentType: 'text/html', body: shell });
    const asset = assets.get(url.pathname);
    if (asset) return route.fulfill(asset.type === 'chunk' ? { contentType: 'text/javascript', body: asset.code } : { contentType: 'text/css', body: asset.source });
    if (url.pathname === '/assets/javsp-logo.png') return route.fulfill({ contentType: 'image/png', body: logo });
    if (override) {
      const handled = await override(route, url, request);
      if (handled) return;
    }
    return route.continue();
  });
}

async function login(page, username, password) {
  await page.goto(`${origin}/next#/library`);
  await page.getByLabel('用户名').fill(username);
  await page.getByLabel('密码').fill(password);
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor({ timeout: 10000 });
}

async function shot(page, name, fullPage = true) {
  if (!output) return;
  await page.evaluate(async () => {
    for (const img of document.images) img.loading = 'eager';
    await Promise.all([...document.images].map(img => img.complete ? Promise.resolve()
      : new Promise(resolve => {
        img.addEventListener('load', resolve, { once: true });
        img.addEventListener('error', resolve, { once: true });
        setTimeout(resolve, 1500);
      })));
  });
  await page.evaluate(() => {
    window.scrollTo(0, 0);
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  await page.waitForTimeout(50);
  await fsp.mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, `${name}.png`), animations: 'disabled', fullPage });
}

async function assertNoOverflow(page, label) {
  const sizes = await page.evaluate(() => ({ scrollWidth: document.documentElement.scrollWidth, innerWidth: window.innerWidth }));
  assert.ok(sizes.scrollWidth <= sizes.innerWidth + 1, `${label}: horizontal overflow ${JSON.stringify(sizes)}`);
}

async function assertDialogNoOverflow(page, label) {
  const audit = await page.locator('.repair-dialog').evaluate(el => {
    const rect = el.getBoundingClientRect();
    const overflow = [];
    for (const node of el.querySelectorAll('*')) {
      const style = getComputedStyle(node);
      if (style.display === 'none' || style.visibility === 'hidden') continue;
      const box = node.getBoundingClientRect();
      if (box.width === 0 && box.height === 0) continue;
      if (box.right > rect.right + 1 || box.left < rect.left - 1) {
        overflow.push({ tag: node.tagName, cls: node.className, left: Math.round(box.left), right: Math.round(box.right) });
      }
    }
    const small = [];
    if (window.innerWidth <= 820) {
      for (const node of el.querySelectorAll('.repair-check, .repair-dialog-more > summary, .repair-dialog-actions .button, .repair-dialog-close')) {
        const box = node.getBoundingClientRect();
        if (box.width === 0 && box.height === 0) continue;
        if (box.height < 43.5) small.push({ cls: node.className, height: Math.round(box.height * 10) / 10 });
      }
    }
    return {
      scrollWidth: el.scrollWidth, clientWidth: el.clientWidth,
      rect: { left: Math.round(rect.left), right: Math.round(rect.right), top: Math.round(rect.top), bottom: Math.round(rect.bottom) },
      innerWidth: window.innerWidth, innerHeight: window.innerHeight,
      overflow, small,
    };
  });
  assert.ok(audit.scrollWidth <= audit.clientWidth + 1, `${label}: dialog horizontal overflow ${JSON.stringify(audit)}`);
  assert.ok(audit.rect.left >= 0 && audit.rect.right <= audit.innerWidth + 1, `${label}: dialog outside viewport ${JSON.stringify(audit)}`);
  assert.deepEqual(audit.overflow, [], `${label}: child overflows dialog horizontally ${JSON.stringify(audit.overflow)}`);
  assert.deepEqual(audit.small, [], `${label}: dialog touch targets below 44px ${JSON.stringify(audit.small)}`);
}

async function assertContrast(page, selectors, label) {
  const values = await page.evaluate(list => list.map(selector => {
    const element = document.querySelector(selector);
    if (!element) return null;
    const style = getComputedStyle(element);
    let node = element;
    let background = 'rgba(0, 0, 0, 0)';
    while (node) {
      const candidate = getComputedStyle(node).backgroundColor;
      if (candidate && candidate !== 'transparent' && !candidate.startsWith('rgba(0, 0, 0, 0')) { background = candidate; break; }
      node = node.parentElement;
    }
    return { selector, color: style.color, background };
  }), selectors);
  for (const entry of values) {
    assert.ok(entry, `${label}: missing ${entry?.selector}`);
    assert.ok(contrast(entry.color, entry.background) >= 4.5, `${label}: contrast ${entry.selector} ${entry.color} on ${entry.background} = ${contrast(entry.color, entry.background).toFixed(2)}`);
  }
}

async function pollCompat(request, predicate, label, timeout = 20000) {
  const started = Date.now();
  let last;
  while (Date.now() - started < timeout) {
    const response = await request.get(`${origin}${compatPath}`);
    if (response.ok()) { last = await response.json(); if (predicate(last)) return last; }
    await new Promise(resolve => setTimeout(resolve, 120));
  }
  throw new Error(`${label} timed out; last=${JSON.stringify(last)?.slice(0, 400)}`);
}

async function pollRepairs(request, predicate, label, timeout = 30000) {
  const started = Date.now();
  let last;
  while (Date.now() - started < timeout) {
    const response = await request.get(`${origin}${repairsPath}`);
    if (response.ok()) { last = await response.json(); if (predicate(last)) return last; }
    await new Promise(resolve => setTimeout(resolve, 150));
  }
  throw new Error(`${label} timed out; last=${JSON.stringify(last)?.slice(0, 500)}`);
}

async function apiPost(request, pathName, data) {
  const response = await request.post(`${origin}${pathName}`, { data, headers: { Origin: origin } });
  const body = await response.json().catch(() => ({}));
  if (!response.ok()) throw new Error(`${pathName} ${response.status()}: ${JSON.stringify(body)}`);
  return body;
}

async function setPolicy(request, patch) {
  const root = await (await request.get(`${origin}${repairsPath}`)).json();
  const data = { request_id: `browser-${Date.now()}-${Math.random().toString(16).slice(2, 8)}`, version: root.policy.version, ...patch };
  return apiPost(request, `${repairsPath}/settings`, data);
}


async function repairOneViaDialog(page, filmCode) {
  await page.goto(`${origin}/next#/compatibility`);
  await page.locator('.compat-item').first().waitFor({ timeout: 15000 });
  const row = page.locator('.compat-item', { hasText: filmCode });
  await row.waitFor({ timeout: 10000 });
  await row.getByRole('button', { name: '无损修复' }).click();
  await page.locator('.repair-dialog').waitFor({ timeout: 10000 });
  return row;
}

async function confirmDialog(page, { autoDelete }) {
  const dialog = page.locator('.repair-dialog');
  const submit = dialog.getByRole('button', { name: /确认修复 \d+ 个/ });
  await submit.waitFor({ timeout: 20000 });
  assert.equal(await submit.isDisabled(), true, 'submit must stay disabled until the single confirmation is checked');
  const checks = dialog.locator('input[type=checkbox]');
  assert.equal(await checks.count(), 1, '340: dialog must show exactly one consolidated confirmation checkbox');
  assert.equal(await checks.first().isChecked(), false, '340: confirmation must not be pre-checked');
  await checks.first().check();
  assert.equal(await submit.isDisabled(), false);
  const [batchRequest] = await Promise.all([
    page.waitForRequest(req => req.method() === 'POST' && req.url().includes('/api/library/video-repairs/batches'), { timeout: 15000 }),
    submit.click(),
  ]);
  const batchPayload = batchRequest.postDataJSON();
  assert.equal(batchPayload.confirm_backup, true, '340: single confirmation must map confirm_backup=true');
  assert.equal(batchPayload.confirm_stopped, true, '340: single confirmation must map confirm_stopped=true');
  assert.equal(batchPayload.confirm_auto_delete, Boolean(autoDelete),
    '340: single confirmation must map confirm_auto_delete to preview auto-delete policy (false in retain mode)');
  await page.waitForURL(/\/next#\/repairs\?batch=/, { timeout: 15000 });
  const batchId = new URL(page.url().replace('#/', '')).searchParams.get('batch');
  assert.ok(batchId, 'batch query parameter must be present for reload restore');
  try {
    await page.locator('[data-batch-id]').first().waitFor({ timeout: 15000 });
  } catch (error) {
    console.error('batch page debug:', (await page.locator('main').innerText()).slice(0, 1500));
    console.error('url:', page.url());
    throw error;
  }
  return batchId;
}

async function main() {
  const assets = await buildBundle();
  const logo = await fsp.readFile(path.join(root, 'javsp_web/web/assets/javsp-logo.png'));
  const server = await startBackend();
  const browser = await chromium.launch(chromePath ? { executablePath: chromePath } : undefined);
  const failures = [];
  try {
    const adminContext = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce', serviceWorkers: 'block' });
    await adminContext.setExtraHTTPHeaders({});
    const adminPage = await adminContext.newPage();
    adminPage.on('pageerror', error => failures.push(error.message));
    await installRoutes(adminPage, assets, logo);
    await login(adminPage, 'admin', 'admin');

    // Compatibility scan with 3 risky films (2 rate groups) + 1 no-B + safe + mkv + missing.
    await pollCompat(adminContext.request, s => !s.scan.running && s.summary.total === 7 && s.summary.risky === 3, 'initial compat scan');

    // Navigation: admin sees 转换与修复; queue starts disabled so compatibility has no repair controls.
    assert.equal(await adminPage.locator('.sidebar nav a', { hasText: '转换与修复' }).count(), 1);
    await adminPage.goto(`${origin}/next#/compatibility`);
    await adminPage.locator('.compat-item').first().waitFor({ timeout: 15000 });
    await adminPage.locator('#repair-queue-controls').waitFor({ timeout: 10000 });
    assert.match(await adminPage.locator('.repair-center').innerText(), /修复队列 · 未启用/);
    assert.equal(await adminPage.locator('.compat-item input[type=checkbox]').count(), 0, 'no repair selection before queue enabled');
    assert.equal(await adminPage.getByRole('button', { name: '无损修复' }).count(), 0);

    // Repairs page: default off policy, enable queue via UI switch, resource/hardware panels visible.
    await adminPage.locator('.sidebar nav a', { hasText: '转换与修复' }).click();
    await adminPage.getByRole('heading', { name: '转换与修复', exact: true }).waitFor({ timeout: 10000 });
    // 327: no env required; default state is clearly "not enabled, admin can enable".
    await adminPage.locator('[data-repair-state="disabled"]').waitFor({ timeout: 10000 });
    const defaultBanner = await adminPage.locator('[data-repair-state="disabled"]').innerText();
    assert.match(defaultBanner, /未启用/);
    assert.equal(await adminPage.locator('.repair-policy').getAttribute('open'), null);
    assert.equal(await adminPage.locator('.repair-summary-grid, .compat-stat').count(), 0);
    assert.doesNotMatch(defaultBanner, /JAVSP_REPAIR_ENABLED=0/, 'default-off must not blame deployment env');
    await adminPage.getByLabel('修复队列总开关').waitFor({ timeout: 10000 });
    assert.equal(await adminPage.locator('[data-deployment-gate]').getAttribute('data-deployment-gate'), 'auto');
    assert.match(await adminPage.locator('[data-deployment-gate]').textContent(), /由管理员中心控制.*自动推导（媒体目录）/);
    assertNoOverflow(adminPage, 'repairs-default-disabled-1440');
    await shot(adminPage, 'repairs-default-disabled-light-1440');
    await adminPage.locator('.repair-toggle input[type=checkbox]').first().click();
    try {
      await adminPage.locator('[data-repair-state="enabled"]').waitFor({ timeout: 10000 });
      await adminPage.getByText('修复队列 · 已启用').waitFor({ timeout: 10000 });
    } catch (error) {
      console.error('queue toggle failed; page text:', (await adminPage.locator('main').innerText()).slice(0, 1200));
      throw error;
    }
    await Promise.all([
      adminPage.waitForResponse(response => new URL(response.url()).pathname === repairsPath && response.ok()),
      adminPage.getByRole('button', { name: '刷新', exact: true }).click(),
    ]);
    await adminPage.locator('details.repair-policy summary').press('Enter');
    assert.match(await adminPage.locator('details.repair-policy').innerText(), /硬解|VAAPI|CPU/);
    assert.match(await adminPage.locator('details.repair-policy').innerText(), /硬编/);
    assert.match(await adminPage.locator('.repair-policy summary').innerText(), /剩余空间/);
    assertNoOverflow(adminPage, 'repairs-light-1440');
    await assertContrast(adminPage, ['.repair-toggle', '.repair-note', '.repair-policy summary strong'], 'repairs-light');
    await shot(adminPage, 'repairs-policy-light-1440');

    // Film detail deep link opens the merged workspace with that film preselected.
    await adminPage.goto(`${origin}/next#/film/repair-risky-main`);
    await adminPage.locator('.film-compat-alert').waitFor({ timeout: 10000 });
    await adminPage.locator('.film-compat-alert').getByRole('link', { name: '在转换与修复中查看' }).click();
    await adminPage.getByRole('heading', { name: '转换与修复', exact: true }).waitFor({ timeout: 10000 });
    await adminPage.waitForURL(/\/next#\/repairs\?film=repair-risky-main/, { timeout: 10000 });
    await adminPage.locator('.compat-card-selected').waitFor({ timeout: 10000 });
    assert.match(await adminPage.locator('.compat-selected-count').innerText(), /已选 1 个/);
    assert.match(await adminPage.locator('.compat-item[data-selected="true"]').innerText(), /远山待修片/);
    await adminPage.locator('.compat-item[data-selected="true"] input[type=checkbox]').uncheck();
    await adminPage.locator('.compat-card-selected').waitFor({ state: 'detached', timeout: 5000 });

    // 333 merged workspace: cover wall is the primary area, selection bar & concise dialog.
    await adminPage.goto(`${origin}/next#/compatibility`);
    await adminPage.getByRole('heading', { name: '转换与修复', exact: true }).waitFor({ timeout: 10000 });
    assert.match(adminPage.url(), /#\/repairs/, 'admin compatibility route enters the merged workspace');
    await adminPage.locator('.compat-item').first().waitFor({ timeout: 15000 });
    await adminPage.getByText('全选高风险').waitFor({ timeout: 10000 });
    await adminPage.locator('.compat-item[data-film-id="repair-risky-high"]').scrollIntoViewIfNeeded();
    await adminPage.waitForFunction(() => {
      const img = document.querySelector('.compat-item[data-film-id="repair-risky-high"] .film-cover img');
      return Boolean(img && img.complete && img.naturalWidth > 0);
    }, null, { timeout: 10000 });
    const mergedCovers = await adminPage.evaluate(() => {
      const card = document.querySelector('.compat-item[data-film-id="repair-risky-high"]');
      const img = card?.querySelector('.film-cover img');
      return { src: img?.getAttribute('src') || '', width: img?.naturalWidth || 0, title: card?.querySelector('.compat-item-title')?.textContent || '' };
    });
    assert.match(mergedCovers.src, /\/api\/tasks\/repair-risky-high\/cover\/0/, 'merged wall loads covers through the existing artwork API');
    assert.ok(mergedCovers.width > 0, 'cover poster rendered');
    assert.match(mergedCovers.title, /海岸待修片/);
    await assertContrast(adminPage, ['.compat-item-title a', '.compat-section-title p', '.compat-code', '.compat-badge-risk'], 'merged-light');
    await shot(adminPage, 'redesign-merged-light-1440');
    const preRow = adminPage.locator('.compat-item', { hasText: 'DEMO-701' });
    await preRow.locator('input[type=checkbox]').check();
    await adminPage.locator('.compat-card-selected').waitFor({ timeout: 5000 });
    assert.match(await adminPage.locator('.compat-selected-count').innerText(), /已选 1 个/);
    assert.match(await adminPage.locator('.compat-item[data-selected="true"]').innerText(), /海岸待修片/);
    await assertContrast(adminPage, ['.compat-selected-count', '.compat-badge-risk'], 'merged-selected-light');
    await shot(adminPage, 'redesign-selected-light-1440');
    await adminPage.getByRole('button', { name: /无损修复所选 \(1\)/ }).click();
    const previewDialog = adminPage.locator('.repair-dialog');
    await previewDialog.waitFor({ timeout: 15000 });
    await previewDialog.locator('.repair-dialog-summary-line').waitFor({ timeout: 20000 });
    const previewText = await previewDialog.innerText();
    assert.match(previewText, /可修复 1 个/);
    assert.match(previewText, /29\.97 fps/);
    assert.doesNotMatch(previewText, /2997\/100/, '340: default dialog must not expose raw rational frame rate');
    assert.match(previewText, /不重新编码/);
    assert.equal(await previewDialog.locator('.repair-dialog-stat, .repair-dialog-policy').count(), 0,
      '340: no stat cards or verbose policy panel in the default dialog');
    assert.equal(await previewDialog.locator('input[type=checkbox]').count(), 1, '340: exactly one confirmation checkbox');
    assert.equal(await previewDialog.locator('details.repair-dialog-more').getAttribute('open'), null,
      '340: backup/schedule technical details are collapsed by default');
    assert.doesNotMatch(previewText, /0700\/0600|原片同卷受保护目录/);
    await previewDialog.locator('details.repair-dialog-more > summary').click();
    assert.match(await previewDialog.locator('details.repair-dialog-more').innerText(), /原片同卷受保护目录/);
    assert.match(await previewDialog.locator('details.repair-dialog-more').innerText(), /0700\/0600/);
    await previewDialog.locator('details.repair-dialog-more > summary').click();
    await assertContrast(adminPage, ['.repair-dialog-title p', '.repair-dialog-summary-line', '.repair-dialog-notice', '.repair-dialog .repair-check span'], 'dialog-light');
    await shot(adminPage, 'redesign-dialog-light-1440', false);
    await adminPage.evaluate(() => { document.documentElement.dataset.theme = 'dark'; });
    await assertContrast(adminPage, ['.repair-dialog-title p', '.repair-dialog-summary-line', '.repair-dialog-notice', '.repair-dialog .repair-check span'], 'dialog-dark');
    await shot(adminPage, 'redesign-dialog-dark-1440', false);
    await adminPage.setViewportSize({ width: 390, height: 844 });
    await assertNoOverflow(adminPage, 'dialog-dark-390');
    await assertDialogNoOverflow(adminPage, 'dialog-dark-390');
    await shot(adminPage, 'redesign-dialog-dark-390', false);
    await adminPage.evaluate(() => { document.documentElement.dataset.theme = 'light'; });
    await assertNoOverflow(adminPage, 'dialog-light-390');
    await assertDialogNoOverflow(adminPage, 'dialog-light-390');
    await shot(adminPage, 'redesign-dialog-light-390', false);
    await adminPage.setViewportSize({ width: 320, height: 568 });
    await assertNoOverflow(adminPage, 'dialog-light-320');
    await assertDialogNoOverflow(adminPage, 'dialog-light-320');
    await shot(adminPage, 'redesign-dialog-light-320', false);
    await adminPage.setViewportSize({ width: 1440, height: 900 });
    await previewDialog.getByRole('button', { name: '关闭确认框' }).focus();
    await adminPage.keyboard.press('Escape');
    await adminPage.locator('.repair-dialog').waitFor({ state: 'detached', timeout: 5000 });
    assert.equal(await adminPage.getByRole('button', { name: /预检并无损修复所选/ }).evaluate(button => document.activeElement === button), true);
    await preRow.locator('input[type=checkbox]').uncheck();
    await adminPage.locator('.compat-card-selected').waitFor({ state: 'detached', timeout: 5000 });

    // A) Quick proof retains the original even with the auto-delete policy: repair high-2997 via the multi-select dialog.
    await adminPage.getByText('全选高风险').waitFor({ timeout: 10000 });
    const highRow = adminPage.locator('.compat-item', { hasText: 'DEMO-701' });
    await highRow.locator('input[type=checkbox]').check();
    await adminPage.getByRole('button', { name: /无损修复所选 \(1\)/ }).click();
    const dialogA = adminPage.locator('.repair-dialog');
    await dialogA.waitFor({ timeout: 10000 });
    await dialogA.locator('.repair-dialog-summary-line').waitFor({ timeout: 20000 });
    const textA = await dialogA.innerText();
    assert.match(textA, /快速校验不逐帧解码/);
    assert.match(textA, /保留原片备份/);
    assert.match(textA, /不重新编码/);
    assert.match(await adminPage.locator('.repair-policy summary').textContent(), /低优先级/);
    assert.match(textA, /29\.97 fps/);
    assert.match(textA, /可修复 1 个/);
    assert.match(textA, /源 /);
    assert.match(textA, /峰值 /);
    assert.match(textA, /可用 /);
    assert.doesNotMatch(textA, /2997\/100|258993600000/, '340: no raw rational rate in the dialog');
    assert.doesNotMatch(textA, /0700\/0600|原片同卷受保护目录/, '340: technical backup details are collapsed by default');
    assert.equal(await dialogA.locator('.repair-dialog-stat, .repair-dialog-policy').count(), 0, '340: removed stat cards/policy panel');
    assert.equal(await dialogA.locator('input[type=checkbox]').count(), 1, '340: single confirmation checkbox');
    assert.equal(await dialogA.locator('input[type=checkbox]:checked').count(), 0, 'confirmations must not be pre-checked');
    const batchA = await confirmDialog(adminPage, { autoDelete: true });
    const rootA = await pollRepairs(adminContext.request, r => r.jobs.some(j => j.batch_id === batchA && j.status === 'success_retained'), 'quick success');
    const jobA = rootA.jobs.find(j => j.batch_id === batchA);
    assert.equal(jobA.backup_state, 'ready');
    await adminPage.goto(`${origin}/next#/repairs?batch=${batchA}&tab=history`);
    await adminPage.locator('[data-job-status="success_retained"]').waitFor({ timeout: 15000 });
    await adminPage.getByRole('button', { name: '详情' }).first().click();
    await adminPage.getByText(/快速校验通过：展示/).first().waitFor({ timeout: 10000 });
    assert.ok(await adminPage.getByRole('button', { name: /恢复原片|清理备份/ }).count() > 0, 'retained backup has actions');
    const jobRow = adminPage.locator('[data-job-id]').first();
    assert.match(await jobRow.locator('.repair-job-film').innerText(), /海岸待修片/, 'queue row shows the film title');
    await jobRow.scrollIntoViewIfNeeded();
    await adminPage.waitForFunction(() => {
      const img = document.querySelector('[data-job-id] .film-cover img');
      return Boolean(img && img.complete && img.naturalWidth > 0);
    }, null, { timeout: 10000 });
    const jobCover = await jobRow.locator('.film-cover img').evaluate(img => ({ src: img.getAttribute('src') || '', width: img.naturalWidth || 0 }));
    assert.match(jobCover.src, /\/api\/tasks\/repair-risky-high\/cover\/0/, 'queue row reuses the film poster');
    assert.ok(jobCover.width > 0, 'queue row cover image renders');
    await shot(adminPage, 'repairs-success-light-1440');
    await shot(adminPage, 'redesign-queue-light-1440');
    await pollCompat(adminContext.request, s => s.summary.risky === 2, 'risky count after auto-delete repair');

    // B) Retained mode: repair main-30000 via film detail entry; restore; then retained+cleanup.
    await setPolicy(adminContext.request, { auto_delete_verified_backup: false });
    await adminPage.goto(`${origin}/next#/film/repair-risky-main`);
    await adminPage.locator('.film-compat-alert').waitFor({ timeout: 10000 });
    await adminPage.locator('.film-compat-alert').getByRole('button', { name: '无损修复' }).click();
    await adminPage.locator('.repair-dialog').waitFor({ timeout: 10000 });
    await adminPage.locator('.repair-dialog').getByText(/保留原片备份/).first().waitFor({ timeout: 20000 });
    const textB = await adminPage.locator('.repair-dialog').innerText();
    assert.match(textB, /保留原片备份/);
    assert.doesNotMatch(textB, /自动删除/);
    assert.equal(await adminPage.locator('.repair-dialog input[type=checkbox]').count(), 1, '340: retain mode also has one checkbox');
    const batchB = await confirmDialog(adminPage, { autoDelete: false });
    const rootB = await pollRepairs(adminContext.request, r => r.jobs.some(j => j.batch_id === batchB && j.status === 'success_retained'), 'retained success');
    const jobB = rootB.jobs.find(j => j.batch_id === batchB);
    assert.equal(jobB.backup_state, 'ready');
    await adminPage.goto(`${origin}/next#/repairs?batch=${batchB}&tab=backups`);
    await adminPage.locator('[data-job-status="success_retained"]').waitFor({ timeout: 15000 });
    assert.match(await adminPage.locator('[data-job-status="success_retained"] .repair-job-film').first().innerText(), /远山待修片/);
    await shot(adminPage, 'redesign-backups-light-1440');
    await adminPage.getByRole('button', { name: '详情' }).first().click();
    // Restore (second confirmation inline).
    await adminPage.getByRole('button', { name: '恢复原片' }).click();
    await adminPage.getByRole('button', { name: '确认恢复原片' }).click();
    await adminPage.locator('[data-job-status="rolled_back"]').waitFor({ timeout: 20000 });
    await pollCompat(adminContext.request, s => s.summary.risky === 2, 'risky restored after rollback');
    // Retained again, then manual cleanup (re-runs full official audit) deletes backup.
    await adminPage.goto(`${origin}/next#/compatibility`);
    await repairOneViaDialog(adminPage, 'DEMO-702');
    const batchC = await confirmDialog(adminPage, { autoDelete: false });
    await pollRepairs(adminContext.request, r => r.jobs.some(j => j.batch_id === batchC && j.status === 'success_retained'), 'retained second success');
    await adminPage.goto(`${origin}/next#/repairs?batch=${batchC}&tab=backups`);
    await adminPage.locator('[data-job-status="success_retained"]').waitFor({ timeout: 20000 });
    await adminPage.getByRole('button', { name: '清理备份' }).click();
    await adminPage.getByRole('button', { name: '确认清理备份' }).click();
    const cleaned = await pollRepairs(adminContext.request, r => r.jobs.some(j => j.batch_id === batchC && j.status === 'success'), 'manual cleanup success');
    assert.equal(cleaned.jobs.find(j => j.batch_id === batchC).backup_state, 'deleted');
    await pollCompat(adminContext.request, s => s.summary.risky === 1, 'risky count after manual cleanup repair');

    // C) Failure + retry + queue pause + reload same batch view.
    await adminPage.goto(`${origin}/next#/repairs`);
    await adminPage.getByRole('button', { name: '暂停领取' }).click();
    await adminPage.getByRole('button', { name: '恢复领取' }).waitFor({ timeout: 10000 });
    await adminPage.goto(`${origin}/next#/compatibility`);
    await repairOneViaDialog(adminPage, 'DEMO-707');
    const batchD = await confirmDialog(adminPage, { autoDelete: false });
    await adminPage.goto(`${origin}/next#/repairs?batch=${batchD}`);
    await adminPage.locator('[data-batch-id]').first().waitFor({ timeout: 10000 });
    await adminPage.reload();
    await adminPage.locator('[data-batch-id]').first().waitFor({ timeout: 10000 });
    assert.equal(new URL(adminPage.url().replace('#/', '')).searchParams.get('batch'), batchD, 'batch view survives reload');
    // Remove the source while queued, then resume -> preflight failure SOURCE_CHANGED.
    const failureFile = path.join(server.mediaRoot, 'DEMO-707', 'DEMO-707.mp4');
    await fsp.rm(failureFile, { force: true });
    await adminPage.getByRole('button', { name: '恢复领取' }).click();
    await adminPage.getByRole('button', { name: '暂停领取' }).waitFor({ timeout: 10000 });
    const failedRoot = await pollRepairs(adminContext.request, r => r.jobs.some(j => j.batch_id === batchD && j.status === 'failed'), 'failed job', 30000);
    const failedJob = failedRoot.jobs.find(j => j.batch_id === batchD && j.status === 'failed');
    assert.ok(['SOURCE_CHANGED', 'NOT_FOUND', 'FAILED'].includes(failedJob.code) || failedJob.detail, 'failure must expose a reason');
    await adminPage.goto(`${origin}/next#/repairs?batch=${batchD}&tab=history`);
    await adminPage.locator('[data-job-status="failed"]').waitFor({ timeout: 15000 });
    const failedRow = adminPage.locator(`[data-job-id="${failedJob.id}"]`);
    await failedRow.getByRole('button', { name: '重试' }).click();
    await failedRow.getByRole('button', { name: '确认重试' }).click();
    const retryRoot = await pollRepairs(adminContext.request, r => r.jobs.some(j => j.retry_of === failedJob.id), 'retry job created', 15000);
    const retryJob = retryRoot.jobs.find(j => j.retry_of === failedJob.id);
    assert.ok(retryJob, 'retry must create a linked new job');
    // Put the source back (remains risky; not repaired again in this test).
    await fsp.copyFile(path.join(server.tmp, 'repair-fixture-clips', 'broken-main-30000.mp4'), failureFile);
    // Stop the retry job if still queued/running to leave a clean state for screenshots.
    await pollRepairs(adminContext.request, r => r.jobs.some(j => j.id === retryJob.id && ['failed', 'success', 'skipped'].includes(j.status)), 'retry settled', 30000).catch(() => null);

    // D) Operator: no repair entry, direct visit denied, no repairs API requests,
    // and ordinary users cannot flip the policy switch API.
    const created = await adminContext.request.post(`${origin}/api/users`, {
      data: { username: 'repair-viewer', password: 'viewer-pass', password_confirm: 'viewer-pass', role: 'operator' },
    });
    assert.equal(created.status(), 200);
    const operatorContext = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce', serviceWorkers: 'block' });
    const operatorPage = await operatorContext.newPage();
    operatorPage.on('pageerror', error => failures.push(error.message));
    const operatorRepairRequests = [];
    operatorContext.on('request', request => { if (request.url().includes('/api/library/video-repairs')) operatorRepairRequests.push(request.url()); });
    await installRoutes(operatorPage, assets, logo);
    await login(operatorPage, 'repair-viewer', 'viewer-pass');
    assert.equal(await operatorPage.locator('.sidebar nav a', { hasText: '转换与修复' }).count(), 0, 'operator must not see repair nav');
    await operatorPage.goto(`${origin}/next#/compatibility`);
    await operatorPage.locator('.compat-item').first().waitFor({ timeout: 15000 });
    assert.equal(await operatorPage.locator('.compat-item input[type=checkbox], .compat-actions .button:has-text("修复")').count(), 0);
    await operatorPage.goto(`${origin}/next#/repairs`);
    await operatorPage.getByText('需要管理员权限').waitFor({ timeout: 10000 });
    await operatorPage.waitForTimeout(300);
    assert.equal(operatorRepairRequests.length, 0, `operator must not request repair data: ${operatorRepairRequests.join(',')}`);
    const operatorRoot = await (await adminContext.request.get(`${origin}${repairsPath}`)).json();
    const operatorEnable = await operatorContext.request.post(`${origin}${repairsPath}/settings`, {
      data: { request_id: `operator-enable-${Date.now()}`, version: operatorRoot.policy.version, enabled: false },
      headers: { Origin: origin },
    });
    assert.equal(operatorEnable.status(), 403, 'ordinary user must not change the repair switch');
    await shot(operatorPage, 'repairs-operator-denied-1440');

    // E) Old API degrade: 404 on repairs root hides repair entry / shows unsupported card, 319 intact.
    const oldApiContext = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce', serviceWorkers: 'block', storageState: await adminContext.storageState() });
    const oldApiPage = await oldApiContext.newPage();
    oldApiPage.on('pageerror', error => failures.push(error.message));
    await installRoutes(oldApiPage, assets, logo, async (route, url, request) => {
      if (url.pathname.startsWith(repairsPath) && request.method() === 'GET') {
        await route.fulfill({ status: 404, contentType: 'application/json', body: JSON.stringify({ detail: 'Not Found' }) });
        return true;
      }
      return false;
    });
    await oldApiPage.goto(`${origin}/next#/repairs`);
        try {
      await oldApiPage.getByText('当前后端不支持转换与修复').waitFor({ timeout: 10000 });
    } catch (error) {
      console.error('old api debug:', (await oldApiPage.locator('main').innerText()).slice(0, 1500), 'url=', oldApiPage.url());
      throw error;
    }
    await oldApiPage.goto(`${origin}/next#/compatibility`);
    await oldApiPage.locator('.compat-item').first().waitFor({ timeout: 15000 });
    assert.equal(await oldApiPage.locator('.compat-item input[type=checkbox]').count(), 0, 'old backend hides repair controls');
    assert.equal(await oldApiPage.getByRole('button', { name: '无损修复' }).count(), 0);
    await shot(oldApiPage, 'compat-old-api-light-1440');
    await oldApiContext.close();

    // F) UI state coverage for 325/326 ambiguous states via isolated API override
    // (real engine flow above already covers actual verification/deletion).
    const statePage = await adminContext.newPage();
    statePage.on('pageerror', error => failures.push(error.message));
    const syntheticJob = {
      id: 'j_cleanup_failed', batch_id: 'b_partial', film_id: 'repair-risky-high', version: 4,
      status: 'cleanup_failed', stage: 'cleaning', stage_done: 0, stage_total: 0, stage_pct: 100, overall_pct: 100,
      rate: '2997/100', speed: null, eta_seconds: null, attempt: 1, code: 'CLEANUP_FAILED',
      detail: '修复通过，删除失败，原片备份仍在', backup_state: 'cleanup_failed', backup_bytes: 4096,
      allowed_actions: ['cleanup', 'restore'],
    };
    const syntheticPlayback = {
      ...syntheticJob, id: 'j_playback', status: 'awaiting_playback', code: 'AWAITING_PLAYBACK',
      detail: '已替换并校验，等待管理员确认飞牛实际直放', backup_state: 'ready', allowed_actions: ['confirm_playback', 'restore'],
    };
    await installRoutes(statePage, assets, logo, async (route, url) => {
      if (url.pathname === repairsPath) {
        await route.fulfill({ json: {
          available: true, policy: { version: 2, enabled: true, max_active: 1, priority: 'low', decode_threads: 1, io_mib_s: 0, cpu_percent: 0, rss_mib: 512, reserve_gib: 5, adaptive_yield: true, hardware_decode: 'auto', hardware_encode: 'off', window_enabled: false, window_start: '01:00', window_end: '06:00', auto_delete_verified_backup: true, require_playback: true },
          resources: { priority: { requested: 'low', observed: 'nice=19', state: 'applied' }, nice: { requested: '19', observed: '19', state: 'applied' }, io_priority: { requested: 'idle', observed: 'idle', state: 'applied' }, cgroup: { requested: 'off', observed: 'none', state: 'off' }, adaptive_yield: { requested: 'on', observed: 'system', state: 'applied' }, cpu_cap: { requested: 'off', observed: 'off', state: 'off' }, io_cap: { requested: 'off', observed: 'off', state: 'off' }, rss_watch: { requested: '512 MiB', observed: '最近 RSS 525.4 MiB', state: 'applied', over_limit: true, reason: '超过监控线；仅监控工具主进程，不是防 OOM 硬限' }, summary: '低优先级 · 全天可运行', yielding: true, wait_reason: '正为其他应用让出资源' },
          hardware: { decode: { requested: 'auto', available: true, backend: 'vaapi', state: 'available', h264: true, hevc_main8: true, hevc_main10: false, av1: false }, encode: { requested: 'off', available: false, enabled: false, state: 'unsupported', reason: '未发现 VAAPI 渲染设备' } },
          queue: { active: 1, busy_job_id: 'j_playback', counts: { awaiting_playback: 1, cleanup_failed: 1 }, wait_reason: '正为其他应用让出资源', window: '全天', enabled: true, free_bytes: 5 * 1024 ** 3, retained_bytes: 8192, recovery_notices: [] },
          batches: [{ id: 'b_partial', created_at: new Date().toISOString(), order_mode: 'selected', schedule: 'now', paused: false, cancel_requested: false, version: 1, counts: { awaiting_playback: 1, cleanup_failed: 1 }, summary: 'partial' }],
          jobs: [syntheticPlayback, syntheticJob], next_cursor: '',
        } });
        return true;
      }
      if (url.pathname === `${repairsPath}/job`) {
        const id = url.searchParams.get('id');
        const job = id === 'j_playback' ? syntheticPlayback : syntheticJob;
        await route.fulfill({ json: { job, events: [{ stage: 'post_verify', code: 'passed', at: new Date().toISOString() }], checks: { passed: true, decode_backend: 'cpu', decode_fallback: '未发现 VAAPI', source_frames: 90, candidate_frames: 90 }, backup: { state: job.backup_state, bytes: 4096, retained: true, restorable: true, can_cleanup: job.id === 'j_cleanup_failed' }, allowed_actions: job.allowed_actions } });
        return true;
      }
      return false;
    });
    await statePage.goto(`${origin}/next#/repairs`);
    await statePage.getByRole('tab', { name: /历史/ }).click();
    await statePage.locator('[data-job-status="cleanup_failed"]').waitFor({ timeout: 10000 });
    await statePage.locator('[data-batch-id="b_partial"]').waitFor({ timeout: 10000 });
    assert.match(await statePage.locator('[data-batch-id="b_partial"]').innerText(), /部分完成/);
    await statePage.locator('[data-job-status="awaiting_playback"]').first().waitFor({ timeout: 10000 });
    await statePage.getByRole('button', { name: '确认实际直放通过' }).first().waitFor({ timeout: 10000 });
    assert.match(await statePage.locator('#repair-queue-controls').innerText(), /正为其他应用让出资源|低优先级/);
    await assertNoOverflow(statePage, 'repairs-states-1440');
    await shot(statePage, 'repairs-states-light-1440');
    await statePage.locator('details.repair-policy summary').click();
    const panel = statePage.locator('details.repair-policy');
    assert.match(await panel.innerText(), /HEVC Main10 未确认/);
    assert.match(await panel.innerText(), /已采样/);
    assert.match(await panel.innerText(), /超过监控线/);
    assert.equal(await panel.locator('.repair-resource-row').count(), 7);
    for (const [width, theme] of [[1440, 'light'], [1440, 'dark'], [390, 'dark'], [320, 'light']]) {
      await statePage.setViewportSize({ width, height: 900 });
      await statePage.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
      await assertNoOverflow(statePage, `capabilities-${theme}-${width}`);
      const list = panel.locator('.repair-resource-list');
      await list.evaluate(el => el.scrollIntoView({ block: 'center' }));
      if (output) await list.screenshot({ path: path.join(output, `capabilities-${theme}-${width}.png`), animations: 'disabled' });
    }
    await statePage.close();

    // F2) Explicit deployment kill switch (JAVSP_REPAIR_ENABLED=0) state must
    // render clearly and keep the admin switch disabled.
    const disabledPage = await adminContext.newPage();
    disabledPage.on('pageerror', error => failures.push(error.message));
    await installRoutes(disabledPage, assets, logo, async (route, url) => {
      if (url.pathname === repairsPath) {
        await route.fulfill({ json: {
          available: false, reason_code: 'DEPLOYMENT_DISABLED',
          reason: '修复功能已被部署端强制禁用（部署环境变量 JAVSP_REPAIR_ENABLED=0）；如需启用请移除该强制禁用设置',
          deployment: { gate: 'disabled', root_source: 'media_dir' },
          policy: { version: 2, enabled: false, max_active: 1, priority: 'low', decode_threads: 1, io_mib_s: 0, cpu_percent: 0, rss_mib: 512, reserve_gib: 5, adaptive_yield: true, hardware_decode: 'auto', hardware_encode: 'off', window_enabled: false, window_start: '01:00', window_end: '06:00', auto_delete_verified_backup: true, require_playback: false },
          resources: { priority: { requested: 'low', observed: 'nice=19', state: 'applied' }, nice: { requested: '19', observed: '19', state: 'applied' }, io_priority: { requested: 'idle', observed: 'idle', state: 'applied' }, cgroup: { requested: 'off', observed: 'none', state: 'off' }, adaptive_yield: { requested: 'on', observed: 'system', state: 'applied' }, cpu_cap: { requested: 'off', observed: 'off', state: 'off' }, io_cap: { requested: 'off', observed: 'off', state: 'off' }, rss_watch: { requested: '512 MiB', observed: 'monitor-only', state: 'unverified' }, summary: '低优先级 · 全天可运行', yielding: false },
          hardware: { decode: { requested: 'auto', available: false, backend: 'cpu', state: 'unsupported', reason: '未发现 /dev/dri/renderD*', h264: false, hevc_main8: false, hevc_main10: false, av1: false }, encode: { requested: 'off', available: false, enabled: false, state: 'unsupported', reason: '未发现 VAAPI 渲染设备' } },
          queue: { active: 0, counts: {}, wait_reason: '修复功能已被部署端强制禁用（部署环境变量 JAVSP_REPAIR_ENABLED=0）；如需启用请移除该强制禁用设置', window: '全天可运行', enabled: false, free_bytes: 0, retained_bytes: 0, recovery_notices: [] },
          batches: [], jobs: [], next_cursor: '',
        } });
        return true;
      }
      return false;
    });
    await disabledPage.goto(`${origin}/next#/repairs`);
    await disabledPage.locator('[data-repair-state="deployment-disabled"]').waitFor({ timeout: 10000 });
    const disabledBanner = await disabledPage.locator('[data-repair-state="deployment-disabled"]').innerText();
    assert.match(disabledBanner, /修复功能已被部署端强制禁用（DEPLOYMENT_DISABLED）/);
    assert.match(disabledBanner, /JAVSP_REPAIR_ENABLED=0/);
    assert.equal(await disabledPage.locator('.repair-toggle input[type=checkbox]').isDisabled(), true, 'kill switch disables the admin toggle');
    assert.match(await disabledPage.locator('[data-deployment-gate]').textContent(), /强制禁用/);
    assertNoOverflow(disabledPage, 'repairs-deployment-disabled-1440');
    await assertContrast(disabledPage, ['.repair-banner-danger strong', '.repair-banner-danger span', '.repair-toggle'], 'repairs-deployment-disabled');
    await shot(disabledPage, 'repairs-deployment-disabled-light-1440');
    await disabledPage.close();

    // F3) 340 dialog stress case via isolated preview/compact override: 6 repairable
    // films across exact + derived near-CFR rationals (all ≈29.97 fps), 1 skipped,
    // space shortage, playback confirmation and folded technical details.
    const richContext = await browser.newContext({
      viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce', serviceWorkers: 'block',
      storageState: await adminContext.storageState(),
    });
    const richPage = await richContext.newPage();
    richPage.on('pageerror', error => failures.push(error.message));
    const richCompat = {
      summary: { total: 1, checked: 1, risky: 1, missing_ctts_only: 0, safe: 0, missing_paths: 0, unsupported: 0, errors: 0, b_frames: 1 },
      scan: { running: false, total: 1, checked: 1, scanned: 1, reused: 1, missing: 0, unsupported: 0, errors: 0, risky: 1 },
      generated_at: new Date().toISOString(),
      items: [{
        film_id: 'f1', film_ids: ['f1'], title: '简化确认框夹具', dvdid: 'DEMO-340',
        state: 'ok', reason: '缺少 ctts 且检测到 B 帧', missing_ctts: true, has_b_frames: true,
        risk: true, risk_label: '高风险', container: 'MP4', video_codec: 'H.264 High',
        detect_method: 'container', checked_at: new Date().toISOString(), size: 6430000000, mtime_ns: 1,
      }],
    };
    const richPreview = {
      preview_id: 'p_340_rich', expires_at: new Date(Date.now() + 300000).toISOString(),
      items: [
        { film_id: 'f1', eligible: true, rate: '2997/100', size_bytes: 6430000000 },
        { film_id: 'f2', eligible: true, rate: '2997/100', size_bytes: 6430000000 },
        { film_id: 'f3', eligible: true, rate: '30000/1001', size_bytes: 6430000000 },
        { film_id: 'f4', eligible: true, rate: '30000/1001', size_bytes: 6430000000 },
        { film_id: 'f5', eligible: true, rate: '258993600000/8641839451', size_bytes: 6430000000 },
        { film_id: 'f6', eligible: true, rate: '326919600000/10908326293', size_bytes: 6430000000 },
        { film_id: 'f7', eligible: false, code: 'EDIT_UNSAFE', detail: '视频编辑起点非零', size_bytes: 1000 },
      ],
      required_bytes: 38580000000, available_bytes: 16000000000, retained_bytes: 5368709120,
      auto_delete_verified_backup: true, require_playback: true, policy_version: 3,
    };
    let richBatchPayload = null;
    let failPreview = true;
    let releasePreview;
    const previewPending = new Promise(resolve => { releasePreview = resolve; });
    let releaseSubmit;
    const submitPending = new Promise(resolve => { releaseSubmit = resolve; });
    await installRoutes(richPage, assets, logo, async (route, url) => {
      if (url.pathname === compatPath && route.request().method() === 'GET') {
        await route.fulfill({ json: richCompat });
        return true;
      }
      if (url.pathname === `${repairsPath}/preview` && route.request().method() === 'POST') {
        if (failPreview) {
          await previewPending;
          failPreview = false;
          await route.fulfill({ status: 503, json: { detail: '预检服务暂不可用' } });
        } else await route.fulfill({ json: richPreview });
        return true;
      }
      if (url.pathname === `${repairsPath}/batches` && route.request().method() === 'POST') {
        richBatchPayload = route.request().postDataJSON();
        await submitPending;
        await route.fulfill({ status: 202, json: { batch_id: 'b_340_rich', jobs: [] } });
        return true;
      }
      return false;
    });
    await richPage.goto(`${origin}/next#/repairs`);
    await richPage.locator('.compat-item').first().waitFor({ timeout: 15000 });
    await richPage.locator('.compat-item', { hasText: 'DEMO-340' }).locator('input[type=checkbox]').check();
    await richPage.getByRole('button', { name: /预检并无损修复所选 \(1\)/ }).click();
    const richDialog = richPage.locator('.repair-dialog');
    await richDialog.getByText('正在进行修复预检').waitFor();
    await shot(richPage, 'preview-loading-light-1440', false);
    releasePreview();
    await richDialog.getByText('预检失败', { exact: true }).waitFor();
    await shot(richPage, 'preview-error-light-1440', false);
    await richDialog.getByRole('button', { name: '重试预检' }).click();
    await richDialog.locator('.repair-dialog-summary-line').waitFor({ timeout: 15000 });
    const richText = await richDialog.innerText();
    assert.match(richText, /可修复 6 个/);
    assert.match(richText, /源 35\.9 GiB/);
    assert.match(richText, /峰值 35\.9 GiB/);
    assert.match(richText, /可用 14\.9 GiB/);
    assert.match(richText, /跳过 1 个/);
    assert.match(richText, /已保留 5\.0 GiB/);
    assert.match(richText, /可用空间低于峰值估算/);
    assert.match(richText, /≈29\.97 fps/);
    assert.match(richText, /6 个/);
    assert.doesNotMatch(richText, /2997\/100|258993600000|326919600000/, '340: no raw rational rate even with derived near-CFR rates');
    assert.match(richText, /视频编辑起点非零/);
    assert.match(richText, /实际直放/);
    assert.match(richText, /不重新编码/);
    assert.equal(await richDialog.locator('.repair-rate-row').count(), 1, '340: display groups merge to a single ≈29.97 fps line');
    const rateTitle = await richDialog.locator('.repair-rate-row').getAttribute('title');
    assert.match(rateTitle, /2997\/100/);
    assert.match(rateTitle, /258993600000\/8641839451/);
    assert.equal(await richDialog.locator('.repair-skip-row').count(), 1);
    assert.equal(await richDialog.locator('.repair-dialog-stat, .repair-dialog-policy').count(), 0);
    assert.equal(await richDialog.locator('details.repair-dialog-more').getAttribute('open'), null);
    assert.doesNotMatch(richText, /0700\/0600|原片同卷受保护目录/);
    const richCheck = richDialog.locator('input[type=checkbox]');
    assert.equal(await richCheck.count(), 1, '340: single consolidated checkbox in the batch stress case');
    assert.equal(await richCheck.isChecked(), false);
    const richSubmit = richDialog.getByRole('button', { name: /确认修复 6 个/ });
    assert.equal(await richSubmit.isDisabled(), true);
    await richCheck.check();
    assert.equal(await richSubmit.isDisabled(), false);
    await richCheck.uncheck();
    assert.equal(await richSubmit.isDisabled(), true, '340: unchecking the single confirmation disables submit again');
    await assertContrast(richPage, ['.repair-dialog-title p', '.repair-dialog-summary-line', '.repair-dialog-notice', '.repair-dialog .repair-check span'], 'dialog-rich-light');
    await shot(richPage, 'dialog-rich-light-1440', false);
    await richPage.evaluate(() => { document.documentElement.dataset.theme = 'dark'; });
    await assertContrast(richPage, ['.repair-dialog-title p', '.repair-dialog-summary-line', '.repair-dialog-notice', '.repair-dialog .repair-check span'], 'dialog-rich-dark');
    await shot(richPage, 'dialog-rich-dark-1440', false);
    await richPage.setViewportSize({ width: 390, height: 844 });
    await assertNoOverflow(richPage, 'dialog-rich-dark-390');
    await assertDialogNoOverflow(richPage, 'dialog-rich-dark-390');
    await shot(richPage, 'dialog-rich-dark-390', false);
    await richPage.evaluate(() => { document.documentElement.dataset.theme = 'light'; });
    await assertNoOverflow(richPage, 'dialog-rich-light-390');
    await assertDialogNoOverflow(richPage, 'dialog-rich-light-390');
    await shot(richPage, 'dialog-rich-light-390', false);
    // Submitting the 6-film batch must send every eligible film id plus the same
    // consolidated confirmation mapping (batch path; real backend accept is covered above).
    await richCheck.check();
    assert.equal(await richSubmit.isDisabled(), false);
    await richSubmit.click();
    await richDialog.getByText('正在提交…').waitFor();
    await richPage.keyboard.press('Escape');
    assert.equal(await richDialog.isVisible(), true, 'cannot dismiss an in-flight submission');
    releaseSubmit();
    await richDialog.waitFor({ state: 'detached' });
    assert.ok(richBatchPayload, '340: batch submit request for 6 films must be sent');
    assert.deepEqual(richBatchPayload.film_ids, ['f1', 'f2', 'f3', 'f4', 'f5', 'f6']);
    assert.equal(richBatchPayload.preview_id, 'p_340_rich');
    assert.equal(richBatchPayload.confirm_backup, true);
    assert.equal(richBatchPayload.confirm_stopped, true);
    assert.equal(richBatchPayload.confirm_auto_delete, true);
    assert.ok(richBatchPayload.request_id, '340: idempotency request_id preserved');
    await richContext.close();

    // G) Light/dark/mobile screenshots on the real repairs page (neutral fixtures).
    const storage = await adminContext.storageState();
    const capture = async (viewport, colorScheme, prefix) => {
      const context = await browser.newContext({ storageState: storage, viewport, colorScheme, reducedMotion: 'reduce', serviceWorkers: 'block' });
      const page = await context.newPage();
      page.on('pageerror', error => failures.push(error.message));
      await installRoutes(page, assets, logo);
      await page.goto(`${origin}/next#/repairs`);
      await page.locator('#repair-queue-controls').waitFor({ timeout: 15000 });
      await page.locator('.compat-item').first().waitFor({ timeout: 15000 });
      await assertNoOverflow(page, `${prefix}-repairs`);
      await assertContrast(page, [
        '.repair-toggle', '.repair-policy summary .repair-note', '.repair-policy summary strong',
        '.compat-item-title a', '.compat-section-title p', '.compat-code',
        '.compat-badge-risk', '.compat-selected-count',
      ], `${prefix}-repairs`);
      // Keyboard focus stays visible (global :focus-visible ring, never an underline).
      await page.keyboard.press('Tab');
      const focusState = await page.evaluate(() => {
        const element = document.activeElement;
        if (!element) return null;
        const style = getComputedStyle(element);
        return { tag: element.tagName, outline: style.outlineStyle, width: style.outlineWidth };
      });
      assert.ok(focusState && focusState.outline !== 'none' && parseFloat(focusState.width) > 0,
        `${prefix}: focus outline missing ${JSON.stringify(focusState)}`);
      if (viewport.width <= 820) {
        const small = await page.evaluate(() => {
          const selectors = ['.compat-select', '.compat-card-actions .button', '.compat-select-all', '.repair-toggle',
            '.repair-toolbar-group .button', '.repair-tabs .button', '.compat-actions .button'];
          const out = [];
          for (const selector of selectors) {
            for (const element of document.querySelectorAll(selector)) {
              const rect = element.getBoundingClientRect();
              if (rect.width === 0 && rect.height === 0) continue;
              if (rect.height < 43.5) out.push({ selector, height: Math.round(rect.height * 10) / 10, text: (element.textContent || '').trim().slice(0, 16) });
            }
          }
          return out;
        });
        assert.deepEqual(small, [], `${prefix}: touch targets below 44px: ${JSON.stringify(small)}`);
      }
      await shot(page, `repairs-${prefix}`);
      await page.goto(`${origin}/next#/compatibility`);
      await page.locator('.compat-item').first().waitFor({ timeout: 15000 });
      await assertNoOverflow(page, `${prefix}-compatibility`);
      await shot(page, `compatibility-repair-${prefix}`);
      await context.close();
    };
    await capture({ width: 1440, height: 900 }, 'light', 'light-1440');
    await capture({ width: 1440, height: 900 }, 'dark', 'dark-1440');
    await capture({ width: 768, height: 1024 }, 'light', 'tablet-light-768');
    await capture({ width: 768, height: 1024 }, 'dark', 'tablet-dark-768');
    await capture({ width: 390, height: 844 }, 'light', 'mobile-light-390');
    await capture({ width: 390, height: 844 }, 'dark', 'mobile-dark-390');
    await capture({ width: 320, height: 568 }, 'light', 'mobile-light-320');
    await capture({ width: 320, height: 568 }, 'dark', 'mobile-dark-320');

    await adminContext.close();
    await operatorContext.close();
    assert.deepEqual(failures, [], 'page errors');
    console.log('repair center browser check passed: merged cover wall, selection/dialog, queue toggle, 340 single consolidated confirmation mapping, compact summary/fps/details, auto-delete/retain, cleanup/restore, failure retry, reload batch view, operator denial, old API degrade, states, focus/touch, light/dark/tablet/mobile');
  } finally {
    await browser.close().catch(() => {});
    await server.stop();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
