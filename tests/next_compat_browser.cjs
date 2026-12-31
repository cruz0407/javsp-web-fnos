// 319 · Direct-play compatibility (missing ctts + B frames) browser regression.
//
// Runs the real Go production backend with a neutral isolated fixture (tiny
// synthetic MP4/MOV files + tasks.json) and the built React frontend. Verifies
// the admin/operator API visibility rules, library/card badges, the problem
// list with filters, film-detail warning, rescan invalidation, empty/loading/
// error states, Lumen light/dark contrast, mobile layout and screenshots.
//
// Run from repo root:
//   JAVSP_GO_BIN=/path/to/javsp-go NEXT_COMPAT_SCREENSHOTS=docs/reports/319-ctts-marking \
//     node tests/next_compat_browser.cjs
const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const fsp = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const root = path.resolve(__dirname, '..');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || path.join(root, 'frontend/node_modules/playwright'));
const output = process.env.NEXT_COMPAT_SCREENSHOTS && path.resolve(root, process.env.NEXT_COMPAT_SCREENSHOTS);
const port = Number(process.env.NEXT_COMPAT_PORT || 18971);
const origin = `http://127.0.0.1:${port}`;
const compatPath = '/api/library/video-compatibility';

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
  const parts = text.match(/[\d.]+/g).map(Number);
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
  return new Map(bundle.output.map(file => ['/assets/next/' + file.fileName, file]));
}

async function startBackend() {
  const dataDir = await fsp.mkdtemp(path.join(os.tmpdir(), 'javsp-compat-data-'));
  const novnc = await fsp.mkdtemp(path.join(os.tmpdir(), 'javsp-compat-novnc-'));
  const fixture = spawnSync(process.env.PYTHON?.trim() || 'python',
    [path.join(root, 'scripts/next_go_compat_fixture.py'), dataDir], { encoding: 'utf8' });
  if (fixture.status !== 0) throw new Error(`compat fixture failed: ${fixture.stderr || fixture.stdout}`);

  let goBin = process.env.JAVSP_GO_BIN;
  let builtBin = false;
  if (!goBin) {
    goBin = path.join(os.tmpdir(), `javsp-go-compat-${process.pid}${process.platform === 'win32' ? '.exe' : ''}`);
    const built = spawnSync(process.env.GO || 'go', ['build', '-trimpath', '-o', goBin, '.'],
      { cwd: path.join(root, 'go'), encoding: 'utf8' });
    if (built.status !== 0) {
      throw new Error(`go build failed (set JAVSP_GO_BIN): ${built.stderr || built.stdout}`);
    }
    builtBin = true;
  }
  const child = spawn(goBin, [
    '--data-dir', dataDir,
    '--web-dir', path.join(root, 'javsp_web/web'),
    '--vendor-dir', path.join(root, 'vendor/JavSP'),
    '--novnc-dir', novnc,
    '--python', process.env.PYTHON?.trim() || 'python',
    '--no-scheduler', '--no-task-workers',
  ], {
    cwd: root,
    env: { ...process.env, JAVSP_WEB_HOST: '127.0.0.1', JAVSP_WEB_PORT: String(port) },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let logs = '';
  child.stdout.setEncoding('utf8').on('data', data => { logs += data; });
  child.stderr.setEncoding('utf8').on('data', data => { logs += data; });
  const stop = async () => {
    child.kill();
    await new Promise(resolve => { child.once('exit', resolve); setTimeout(resolve, 2000); });
    await fsp.rm(dataDir, { recursive: true, force: true }).catch(() => {});
    await fsp.rm(novnc, { recursive: true, force: true }).catch(() => {});
    if (builtBin) await fsp.rm(goBin, { force: true }).catch(() => {});
  };
  try {
    for (let attempt = 0; attempt < 200; attempt++) {
      if (child.exitCode !== null) break;
      const health = await fetch(`${origin}/health`).catch(() => null);
      if (health?.ok) return { stop, dataDir };
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw new Error(`Go preview did not start on ${port}: ${logs}`);
  } catch (error) {
    await stop();
    throw error;
  }
}

async function installRoutes(page, assets, logo, override) {
  await page.route('**/*', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname === '/' || url.pathname === '/next') {
      return route.fulfill({ contentType: 'text/html', body: shell });
    }
    const asset = assets.get(url.pathname);
    if (asset) {
      return route.fulfill(asset.type === 'chunk'
        ? { contentType: 'text/javascript', body: asset.code }
        : { contentType: 'text/css', body: asset.source });
    }
    if (url.pathname === '/assets/javsp-logo.png') {
      return route.fulfill({ contentType: 'image/png', body: logo });
    }
    if (override && url.pathname === compatPath && request.method() === 'GET') {
      return override(route, url);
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

async function shot(page, name) {
  if (!output) return;
  await fsp.mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, `${name}.png`), animations: 'disabled', fullPage: true });
}

async function pollSnapshot(request, predicate, label, timeout = 15000) {
  const started = Date.now();
  let last;
  while (Date.now() - started < timeout) {
    const response = await request.get(`${origin}${compatPath}`);
    if (response.ok()) {
      last = await response.json();
      if (predicate(last)) return last;
    }
    await new Promise(resolve => setTimeout(resolve, 120));
  }
  throw new Error(`${label} timed out; last=${JSON.stringify(last)?.slice(0, 500)}`);
}

async function assertNoOverflow(page, label) {
  const sizes = await page.evaluate(() => ({
    scrollWidth: document.documentElement.scrollWidth,
    innerWidth: window.innerWidth,
  }));
  assert.ok(sizes.scrollWidth <= sizes.innerWidth + 1, `${label}: horizontal overflow ${JSON.stringify(sizes)}`);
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
      if (candidate && candidate !== 'transparent' && !candidate.startsWith('rgba(0, 0, 0, 0')) {
        background = candidate;
        break;
      }
      node = node.parentElement;
    }
    return { selector, color: style.color, background };
  }), selectors);
  for (const entry of values) {
    assert.ok(entry, `${label}: missing ${entry?.selector}`);
    assert.ok(contrast(entry.color, entry.background) >= 4.5,
      `${label}: contrast ${entry.selector} ${entry.color} on ${entry.background} = ${contrast(entry.color, entry.background).toFixed(2)}`);
  }
}

async function main() {
  const assets = await buildBundle();
  const logo = await fsp.readFile(path.join(root, 'javsp_web/web/assets/javsp-logo.png'));
  const server = await startBackend();
  const browser = await chromium.launch();
  const failures = [];
  try {
    const adminContext = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce', serviceWorkers: 'block' });
    const adminPage = await adminContext.newPage();
    adminPage.on('pageerror', error => failures.push(error.message));
    await installRoutes(adminPage, assets, logo);
    await login(adminPage, 'admin', 'admin');

    // Backend scan completes in the background and the library surfaces the entry.
    await pollSnapshot(adminContext.request, snapshot => !snapshot.scan.running && snapshot.summary.total === 6, 'initial scan');
    await adminPage.waitForFunction(() => document.querySelector('.compat-entry')?.textContent?.includes('风险') === false
      && document.querySelector('.compat-entry .compat-count')?.textContent === '2', null, { timeout: 15000 });
    assert.match(await adminPage.locator('.compat-notice').innerText(), /发现 2 部高风险视频/);
    await adminPage.waitForFunction(() => document.querySelectorAll('.poster-card .warning-badge').length === 2, null, { timeout: 10000 });
    const badgeState = await adminPage.evaluate(() => ({
      risky: document.querySelector('[data-film-id="compat-risky-h264"] .warning-badge')?.textContent,
      hevc: document.querySelector('[data-film-id="compat-risky-hevc"] .warning-badge')?.textContent,
      missingOnly: Boolean(document.querySelector('[data-film-id="compat-missing-only"] .warning-badge')),
      safe: Boolean(document.querySelector('[data-film-id="compat-safe"] .warning-badge')),
    }));
    assert.equal(badgeState.risky, '直放风险');
    assert.equal(badgeState.hevc, '直放风险');
    assert.equal(badgeState.missingOnly, false);
    assert.equal(badgeState.safe, false);
    await shot(adminPage, 'library-light-1440');
    await assertNoOverflow(adminPage, 'library-light');

    // Open the problem list from the library entry.
    await adminPage.locator('.compat-entry').click();
    await adminPage.getByRole('heading', { name: '播放兼容性', exact: true }).waitFor();
    await adminPage.locator('.compat-item').first().waitFor();
    assert.equal(await adminPage.locator('.compat-item').count(), 2);
    assert.match(await adminPage.locator('.compat-item-title').first().innerText(), /风险片/);
    assert.match(await adminPage.locator('.compat-item').first().innerText(), /高风险：缺 ctts \+ B 帧/);
    assert.match(await adminPage.locator('.compat-item').first().innerText(), /检测到 B 帧/);
    assert.match(await adminPage.locator('.compat-item').first().innerText(), /DEMO-501\.mp4/);
    assert.equal(await adminPage.locator('.compat-rescan').count(), 1);
    assert.equal(await adminPage.locator('.compat-stat').count(), 4);
    assert.match(await adminPage.locator('.compat-summary').innerText(), /已检测视频\s*6/);
    assert.match(await adminPage.locator('.compat-summary').innerText(), /高风险\s*2/);
    await assertNoOverflow(adminPage, 'compatibility-light');
    await assertContrast(adminPage, ['.compat-chip-risk', '.compat-item-risk .compat-reason', '.compat-stat-danger > strong'], 'compatibility-light');
    await shot(adminPage, 'compatibility-light-1440');

    // Filters keep the high-risk list separate from missing-ctts-only and skipped items.
    await adminPage.getByRole('button', { name: /^仅缺 ctts/ }).click();
    await adminPage.waitForFunction(() => document.querySelectorAll('.compat-item').length === 1);
    assert.match(await adminPage.locator('.compat-item').innerText(), /缺 ctts 但无 B 帧/);
    assert.doesNotMatch(await adminPage.locator('.compat-item').innerText(), /高风险/);
    await adminPage.getByRole('button', { name: /^跳过与异常/ }).click();
    await adminPage.waitForFunction(() => document.querySelectorAll('.compat-item').length === 2);
    const otherText = await adminPage.locator('.compat-list').innerText();
    assert.match(otherText, /路径不存在/);
    assert.match(otherText, /已跳过/);
    await adminPage.getByRole('button', { name: /^全部/ }).click();
    await adminPage.waitForFunction(() => document.querySelectorAll('.compat-item').length === 6);
    await shot(adminPage, 'compatibility-all-light-1440');
    await adminPage.getByRole('button', { name: /^高风险/ }).click();
    await adminPage.waitForFunction(() => document.querySelectorAll('.compat-item').length === 2);

    // Film detail: high-risk warning with text + icon; missing-ctts-only is not high risk.
    await adminPage.goto(`${origin}/next#/film/compat-risky-h264`);
    await adminPage.locator('.film-detail').waitFor();
    await adminPage.locator('.film-compat-alert').waitFor({ timeout: 10000 });
    assert.match(await adminPage.locator('.film-compat-alert').innerText(), /直放兼容性：缺 ctts \+ B 帧，可能抽搐/);
    assert.match(await adminPage.locator('.film-compat-alert').innerText(), /建议转码或修复 ctts/);
    assert.equal(await adminPage.locator('.film-compat-alert svg').count(), 1);
    assert.match(await adminPage.locator('.film-detail-meta').innerText(), /缺 ctts \+ B 帧/);
    await adminPage.locator('.film-management > summary').click();
    await adminPage.locator('.film-compat').waitFor();
    assert.match(await adminPage.locator('.film-compat').innerText(), /高风险：缺 ctts \+ B 帧/);
    assert.match(await adminPage.locator('.film-compat').innerText(), /DEMO-501\.mp4/);
    await assertNoOverflow(adminPage, 'film-risky-light');
    await shot(adminPage, 'film-risky-light-1440');

    await adminPage.goto(`${origin}/next#/film/compat-missing-only`);
    await adminPage.locator('.film-detail').waitFor();
    await adminPage.waitForTimeout(300);
    assert.equal(await adminPage.locator('.film-compat-alert').count(), 0, 'missing ctts without B frames must not warn');
    assert.match(await adminPage.locator('.film-detail-meta').innerText(), /缺 ctts（无 B 帧）/);
    await adminPage.locator('.film-management > summary').click();
    await adminPage.locator('.film-compat').waitFor();
    assert.match(await adminPage.locator('.film-compat').innerText(), /缺 ctts 但无 B 帧/);
    assert.doesNotMatch(await adminPage.locator('.film-compat').innerText(), /高风险/);

    await adminPage.goto(`${origin}/next#/film/compat-safe`);
    await adminPage.locator('.film-detail').waitFor();
    await adminPage.waitForTimeout(300);
    assert.equal(await adminPage.locator('.film-compat-alert').count(), 0);

    // Dark and mobile captures while the 2-risky fixture is intact.
    const storage = await adminContext.storageState();
    async function capture(viewport, colorScheme, prefix) {
      const context = await browser.newContext({ storageState: storage, viewport, colorScheme, reducedMotion: 'reduce', serviceWorkers: 'block' });
      const page = await context.newPage();
      page.on('pageerror', error => failures.push(error.message));
      await installRoutes(page, assets, logo);
      await page.goto(`${origin}/next#/compatibility`);
      await page.locator('.compat-item').first().waitFor({ timeout: 10000 });
      await assertNoOverflow(page, `${prefix}-compatibility`);
      await assertContrast(page, ['.compat-chip-risk', '.compat-item-risk .compat-reason', '.compat-stat-danger > strong'], prefix);
      await shot(page, `compatibility-${prefix}`);
      await page.goto(`${origin}/next#/film/compat-risky-hevc`);
      await page.locator('.film-compat-alert').waitFor({ timeout: 10000 });
      await assertNoOverflow(page, `${prefix}-film`);
      await shot(page, `film-risky-${prefix}`);
      await page.goto(`${origin}/next#/library`);
      await page.locator('.poster-card .warning-badge').first().waitFor({ timeout: 10000 });
      await assertNoOverflow(page, `${prefix}-library`);
      await assertContrast(page, ['.warning-badge'], prefix);
      await shot(page, `library-${prefix}`);
      await context.close();
    }
    await capture({ width: 1440, height: 900 }, 'dark', 'dark-1440');
    await capture({ width: 390, height: 844 }, 'light', 'mobile-light-390');
    await capture({ width: 390, height: 844 }, 'dark', 'mobile-dark-390');

    // Rescan: repair one risky file, force a rescan and verify the cache/UI update.
    const repaired = path.join(server.dataDir, 'media', 'DEMO-501', 'DEMO-501.mp4');
    const safeSource = path.join(server.dataDir, 'media', 'DEMO-504', 'DEMO-504.mp4');
    await fsp.copyFile(safeSource, repaired);
    const future = new Date(Date.now() + 5000);
    await fsp.utimes(repaired, future, future);
    await adminPage.goto(`${origin}/next#/compatibility`);
    await adminPage.locator('.compat-item').first().waitFor();
    const [rescanResponse] = await Promise.all([
      adminPage.waitForResponse(response => response.url().endsWith(`${compatPath}/rescan`) && response.request().method() === 'POST'),
      adminPage.locator('.compat-rescan').click(),
    ]);
    assert.equal(rescanResponse.status(), 202);
    await pollSnapshot(adminContext.request, snapshot => !snapshot.scan.running && snapshot.summary.risky === 1, 'rescan after repair');
    await adminPage.waitForFunction(() => document.querySelectorAll('.compat-item').length === 1, null, { timeout: 15000 });
    const remaining = await adminPage.locator('.compat-list').innerText();
    assert.match(remaining, /DEMO-502/);
    assert.doesNotMatch(remaining, /DEMO-501/);
    assert.match(await adminPage.locator('.compat-note').last().innerText(), /重新扫描|后台/);
    await adminPage.goto(`${origin}/next#/library`);
    await adminPage.waitForFunction(() => document.querySelector('.compat-entry .compat-count')?.textContent === '1', null, { timeout: 15000 });
    await adminPage.waitForFunction(() => document.querySelectorAll('.poster-card .warning-badge').length === 1, null, { timeout: 15000 });

    // Operator: list reads are allowed, admin rescan/path are not.
    const createUser = await adminContext.request.post(`${origin}/api/users`, {
      data: { username: 'compat-viewer', password: 'viewer-pass', password_confirm: 'viewer-pass', role: 'operator' },
    });
    assert.equal(createUser.status(), 200);
    const operatorContext = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce', serviceWorkers: 'block' });
    const operatorPage = await operatorContext.newPage();
    operatorPage.on('pageerror', error => failures.push(error.message));
    await installRoutes(operatorPage, assets, logo);
    await login(operatorPage, 'compat-viewer', 'viewer-pass');
    await operatorPage.waitForFunction(() => document.querySelector('.compat-entry'), null, { timeout: 15000 });
    await operatorPage.goto(`${origin}/next#/compatibility`);
    await operatorPage.locator('.compat-item').first().waitFor();
    assert.equal(await operatorPage.locator('.compat-rescan').count(), 0, 'operator must not see rescan');
    assert.match(await operatorPage.locator('.compat-note').first().innerText(), /仅管理员可操作/);
    assert.equal(await operatorPage.locator('.compat-path').count(), 0, 'operator must not see paths');
    assert.doesNotMatch(await operatorPage.locator('.compat-panel').innerText(), /\.mp4/);
    await shot(operatorPage, 'compatibility-operator-light-1440');

    // Loading/empty/error/zero-risk states via isolated API overrides.
    async function statePage(handler) {
      const page = await operatorContext.newPage();
      page.on('pageerror', error => failures.push(error.message));
      await installRoutes(page, assets, logo, handler);
      return page;
    }
    const emptySummary = {
      total: 0, checked: 0, risky: 0, missing_ctts_only: 0, safe: 0,
      missing_paths: 0, unsupported: 0, errors: 0, b_frames: 0,
    };
    const emptyScan = {
      running: false, total: 0, checked: 0, scanned: 0, reused: 0,
      missing: 0, unsupported: 0, errors: 0, risky: 0,
    };
    const scanning = await statePage(route => route.fulfill({
      json: {
        summary: emptySummary,
        scan: { ...emptyScan, running: true, total: 10, checked: 3 },
        generated_at: new Date().toISOString(),
        items: [],
      },
    }));
    await scanning.goto(`${origin}/next#/compatibility`);
    await scanning.getByText(/正在后台扫描… 3\/10/).waitFor();
    assert.equal(await scanning.locator('.compat-progress progress').getAttribute('value'), '3');
    assert.equal(await scanning.locator('.compat-progress progress').getAttribute('max'), '10');
    assert.match(await scanning.locator('.state').innerText(), /正在后台扫描已索引的视频/);
    await shot(scanning, 'compatibility-scanning-light-1440');
    await scanning.close();

    const emptyPage = await statePage(route => route.fulfill({
      json: { summary: emptySummary, scan: emptyScan, generated_at: new Date().toISOString(), items: [] },
    }));
    await emptyPage.goto(`${origin}/next#/compatibility`);
    await emptyPage.getByText('还没有可检测的视频').waitFor();
    await emptyPage.close();

    const errorPage = await statePage(route => route.fulfill({
      status: 500, contentType: 'application/json', body: JSON.stringify({ detail: '模拟检测服务失败' }),
    }));
    await errorPage.goto(`${origin}/next#/compatibility`);
    await errorPage.locator('.state-error').waitFor();
    assert.match(await errorPage.locator('.state-error').innerText(), /播放兼容性检测结果加载失败/);
    assert.match(await errorPage.locator('.state-error').innerText(), /模拟检测服务失败/);
    assert.equal(await errorPage.locator('.state-error .button').count(), 1);
    await shot(errorPage, 'compatibility-error-light-1440');
    await errorPage.close();

    const zeroRiskItem = {
      film_id: 'film-safe', film_ids: ['film-safe'], title: '正常影片', dvdid: 'DEMO-900',
      state: 'ok', reason: '未发现直放兼容性问题',
      missing_ctts: false, has_b_frames: false, risk: false, risk_label: '未发现直放兼容性问题',
      container: 'mp4', video_codec: 'h264', detect_method: 'h264_sps_vui_max_num_reorder_frames',
      checked_at: new Date().toISOString(), size: 100, mtime_ns: 1,
    };
    const zeroRisk = await statePage(route => route.fulfill({
      json: {
        summary: { ...emptySummary, total: 1, checked: 1, safe: 1 },
        scan: { ...emptyScan, total: 1, checked: 1, reused: 1 },
        generated_at: new Date().toISOString(),
        items: [zeroRiskItem],
      },
    }));
    await zeroRisk.goto(`${origin}/next#/compatibility`);
    await zeroRisk.getByText('未发现高风险视频').waitFor();
    await zeroRisk.getByRole('button', { name: '查看全部检测结果' }).click();
    await zeroRisk.waitForFunction(() => document.querySelectorAll('.compat-item').length === 1);
    await zeroRisk.close();

    // Delayed response verifies the initial loading state.
    const pending = await statePage(async route => {
      await new Promise(resolve => setTimeout(resolve, 600));
      return route.fulfill({
        json: { summary: emptySummary, scan: emptyScan, generated_at: new Date().toISOString(), items: [] },
      });
    });
    await pending.goto(`${origin}/next#/compatibility`, { waitUntil: 'domcontentloaded' });
    await pending.locator('.state-loading').waitFor({ timeout: 3000 });
    assert.match(await pending.locator('.state-loading').innerText(), /正在读取播放兼容性检测结果/);
    await pending.getByText('还没有可检测的视频').waitFor({ timeout: 5000 });
    await pending.close();

    await operatorContext.close();
    await adminContext.close();
    assert.deepEqual(failures, [], 'page errors');
    console.log('video compatibility browser check passed: risk badges, problem list, filters, film detail, rescan, permissions, states, light/dark/mobile');
  } finally {
    await browser.close().catch(() => {});
    await server.stop();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
