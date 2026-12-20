// Desktop + mobile browser verification for the default-off image-search
// feature switch against the real Go server (half-Go deployment).
//
//   JAVSP_GO_BIN=/path/to/javsp-go node frontend/tests/image-search-toggle.browser.cjs
//   (or build first: cd go && go build -o ../.tmp/javsp-go .)
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

const root = path.resolve(__dirname, '../..');
const argv = process.argv.slice(2);
const arg = (name, fallback) => {
  const index = argv.indexOf(`--${name}`);
  return index >= 0 ? argv[index + 1] : fallback;
};
const port = Number(arg('port', 18491));
const base = `http://127.0.0.1:${port}`;
const goBinary = process.env.JAVSP_GO_BIN || arg('server', 'javsp-go');
const webDir = process.env.JAVSP_WEB_DIR || path.join(root, 'javsp_web', 'web');
const sizes = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

function startServer(dataDir) {
  const scratch = mkdtempSync(path.join(os.tmpdir(), 'javsp-go-image-search-'));
  const child = spawn(goBinary, [
    '--data-dir', dataDir,
    '--web-dir', webDir,
    '--vendor-dir', path.join(scratch, 'vendor'),
    '--novnc-dir', path.join(scratch, 'novnc'),
    '--deployment', 'exe',
    '--no-scheduler', '--no-task-workers',
  ], {
    cwd: root,
    windowsHide: true,
    env: { ...process.env, JAVSP_WEB_HOST: '127.0.0.1', JAVSP_WEB_PORT: String(port), JAVSP_BROWSER_ENGINE: 'python' },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let output = '';
  child.stdout.setEncoding('utf8').on('data', data => { output += data; });
  child.stderr.setEncoding('utf8').on('data', data => { output += data; });
  let stopped = false;
  const stop = async () => {
    if (stopped) return;
    stopped = true;
    if (child.exitCode === null) {
      child.kill();
      await new Promise(resolve => {
        const timer = setTimeout(() => { try { child.kill('SIGKILL'); } catch {} resolve(); }, 4000);
        child.once('exit', () => { clearTimeout(timer); resolve(); });
      });
    }
    rmSync(scratch, { recursive: true, force: true });
  };
  return new Promise((resolve, reject) => {
    const begin = Date.now();
    const timer = setInterval(async () => {
      if (child.exitCode !== null) { clearInterval(timer); reject(Error(`Go server exited early:\n${output}`)); return; }
      try {
        const response = await fetch(`${base}/health`);
        if (response.ok) { clearInterval(timer); resolve({ stop, log: () => output }); return; }
      } catch {}
      if (Date.now() - begin > 30000) {
        clearInterval(timer);
        await stop();
        reject(Error(`Go server did not become healthy on ${base}:\n${output}`));
      }
    }, 150);
  });
}

async function login(page, baseUrl) {
  await page.goto(`${baseUrl}/next`, { waitUntil: 'domcontentloaded' });
  await page.getByLabel('用户名').fill('admin');
  await page.getByLabel('密码').fill('admin');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor({ timeout: 15000 });
}

async function navNames(page) {
  return page.evaluate(() => [...document.querySelectorAll('.sidebar nav a')].map(link => link.textContent.trim()));
}

async function waitForFile(file, present, timeout = 10000) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    if (existsSync(file) === present) return true;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  return false;
}

async function desktopFlow(browser, dataDir) {
  const indexFile = path.join(dataDir, 'image-search.sqlite3');
  const settingsFile = path.join(dataDir, 'image-search-settings.json');
  const context = await browser.newContext({ viewport: sizes.desktop });
  const page = await context.newPage();
  const errors = [];
  const imageRequests = [];
  page.on('pageerror', error => errors.push(String(error)));
  page.on('request', request => {
    const url = new URL(request.url());
    if (url.pathname.startsWith('/api/image-search')) imageRequests.push(`${request.method()} ${url.pathname}`);
  });
  try {
    await login(page, base);
    // Default-off: the image-search entry is hidden on desktop and no index is built.
    await page.waitForTimeout(400);
    assert.deepEqual(await navNames(page).then(names => names.includes('图搜')), false, '图搜 entry hidden by default');
    assert.equal(existsSync(indexFile), false, 'default-off boot creates no index database');
    assert.equal(existsSync(settingsFile), false, 'no implicit settings file is written');

    // Deep link cannot wake the feature and does not poll the index status.
    imageRequests.length = 0;
    await page.goto(`${base}/next#/image-search`, { waitUntil: 'domcontentloaded' });
    await page.getByRole('heading', { name: '以图搜片未启用', exact: true }).waitFor();
    await page.waitForTimeout(400);
    assert.deepEqual(imageRequests.filter(entry => !entry.includes('/api/image-search/settings')), [],
      'disabled deep link must not call status/query/rebuild');
    assert.equal(existsSync(indexFile), false, 'disabled deep link creates no index database');

    // System settings exposes the switch and disabled-state cleanup entry.
    await page.goto(`${base}/next#/settings?tab=image-search`, { waitUntil: 'domcontentloaded' });
    await page.getByRole('heading', { name: '以图搜片', exact: true, level: 2 }).waitFor();
    const toggle = page.getByLabel('启用以图搜片');
    assert.equal(await toggle.isChecked(), false, 'switch is unchecked by default');
    const cleanup = page.getByRole('button', { name: '清理图搜索引', exact: true });
    assert.equal(await cleanup.isDisabled(), true, 'cleanup disabled when no index exists');

    // Explicit enable: persists, shows the entry and builds the index on demand.
    await toggle.check();
    const enabledPut = page.waitForResponse(response => response.url().endsWith('/api/image-search/settings')
      && response.request().method() === 'PUT');
    await page.getByRole('button', { name: '保存设置', exact: true }).click();
    assert.equal((await enabledPut).status(), 200);
    await page.getByText(/已启用以图搜片/).waitFor();
    await page.getByRole('link', { name: '图搜', exact: true }).first().waitFor({ timeout: 8000 });
    assert.equal(await waitForFile(indexFile, true), true, 'enable builds the index database');
    assert.equal(JSON.parse(readFileSync(settingsFile, 'utf8')).enabled, true, 'explicit enable persisted');

    // Reload keeps the enabled choice and the 图搜 page works (empty index ready).
    await page.reload({ waitUntil: 'domcontentloaded' });
    await page.getByRole('heading', { name: '以图搜片', exact: true, level: 2 }).waitFor();
    assert.equal(await page.getByLabel('启用以图搜片').isChecked(), true, 'enabled choice survives reload');
    await page.goto(`${base}/next#/image-search`, { waitUntil: 'domcontentloaded' });
    await page.getByRole('heading', { name: '图搜', exact: true, level: 1 }).waitFor();
    await page.getByText('索引就绪', { exact: true }).waitFor({ timeout: 15000 });

    // Disable: entry hides, scan stops, index is kept and the manual cleanup entry appears.
    await page.goto(`${base}/next#/settings?tab=image-search`, { waitUntil: 'domcontentloaded' });
    await page.getByRole('heading', { name: '以图搜片', exact: true, level: 2 }).waitFor();
    await page.getByLabel('启用以图搜片').uncheck();
    const disabledPut = page.waitForResponse(response => response.url().endsWith('/api/image-search/settings')
      && response.request().method() === 'PUT');
    await page.getByRole('button', { name: '保存设置', exact: true }).click();
    assert.equal((await disabledPut).status(), 200);
    await page.getByText(/已关闭以图搜片/).waitFor();
    assert.equal(await page.getByRole('link', { name: '图搜', exact: true }).count(), 0, '图搜 entry hidden after disable');
    assert.equal(existsSync(indexFile), true, 'disable keeps the existing index');
    assert.equal(JSON.parse(readFileSync(settingsFile, 'utf8')).enabled, false, 'explicit disable persisted');
    const cleanupButton = page.getByRole('button', { name: '清理图搜索引', exact: true });
    await cleanupButton.waitFor();
    assert.equal(await cleanupButton.isDisabled(), false, 'cleanup entry is available while disabled');

    // Explicit second confirmation: the confirm button stays disabled until the checkbox is checked.
    await cleanupButton.click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('heading', { name: '清理图搜索引', exact: true }).waitFor();
    const confirmButton = dialog.getByRole('button', { name: '确认清理图搜索引', exact: true });
    assert.equal(await confirmButton.isDisabled(), true, 'cleanup requires explicit confirmation');
    await dialog.getByLabel(/我已了解后果/).check();
    assert.equal(await confirmButton.isDisabled(), false);
    const cleaned = page.waitForResponse(response => response.url().endsWith('/api/image-search/index')
      && response.request().method() === 'DELETE');
    await confirmButton.click();
    const cleanedResponse = await cleaned;
    assert.equal(cleanedResponse.status(), 200);
    await page.getByText(/已清理图搜索引/).waitFor();
    assert.equal(existsSync(indexFile), false, 'manual cleanup removed the index database');
    assert.equal(existsSync(settingsFile), true, 'manual cleanup keeps the settings file');
    assert.equal(JSON.parse(readFileSync(settingsFile, 'utf8')).enabled, false, 'cleanup keeps the switch off');
    assert.equal(await page.getByRole('link', { name: '图搜', exact: true }).count(), 0, 'entry stays hidden');
    assert.deepEqual(errors, []);
    return {
      defaultHidden: true,
      deepLinkNoWake: true,
      settingsToggle: true,
      enabledIndexBuilt: true,
      disabledKeepsIndex: true,
      doubleConfirmCleanup: true,
    };
  } finally {
    await context.close();
  }
}

async function mobileFlow(browser) {
  const context = await browser.newContext({ viewport: sizes.mobile });
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(String(error)));
  try {
    await login(page, base);
    await page.waitForTimeout(400);
    // Mobile drawer navigation hides the image-search entry.
    await page.getByRole('button', { name: '菜单' }).click();
    const dialog = page.getByRole('dialog', { name: '全部导航' });
    await dialog.waitFor();
    assert.equal(await dialog.getByRole('link', { name: '图搜', exact: true }).count(), 0, 'mobile drawer hides 图搜');
    await dialog.getByRole('button', { name: '关闭菜单' }).click();
    // Settings tab is present and fits the 390px viewport, with the switch and explicit off state.
    await page.goto(`${base}/next#/settings?tab=image-search`, { waitUntil: 'domcontentloaded' });
    await page.getByRole('heading', { name: '以图搜片', exact: true, level: 2 }).waitFor();
    assert.equal(await page.getByLabel('启用以图搜片').isChecked(), false, 'mobile shows persisted off state');
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    assert.ok(overflow <= 0, `mobile settings overflow ${overflow}px`);
    await page.getByRole('button', { name: '清理图搜索引', exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: '清理图搜索引', exact: true }).isDisabled(), true,
      'mobile cleanup disabled after the index was removed');
    // Deep link on mobile still shows the disabled state without waking the index.
    await page.goto(`${base}/next#/image-search`, { waitUntil: 'domcontentloaded' });
    await page.getByRole('heading', { name: '以图搜片未启用', exact: true }).waitFor();
    assert.deepEqual(errors, []);
    return { drawerHidden: true, settingsFit: true, deepLinkDisabled: true };
  } finally {
    await context.close();
  }
}

async function restartFlow(browser, dataDir) {
  // Restart with explicit off: still hidden.
  let server = await startServer(dataDir);
  const context = await browser.newContext({ viewport: sizes.desktop });
  const page = await context.newPage();
  try {
    await login(page, base);
    await page.waitForTimeout(400);
    assert.equal((await navNames(page)).includes('图搜'), false, 'explicit off survives restart');
    // Switch on through the server and restart again: the entry comes back.
    const result = await page.evaluate(async () => {
      const response = await fetch('/api/image-search/settings', {
        method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ enabled: true }),
      });
      return { status: response.status, body: await response.json() };
    });
    assert.equal(result.status, 200);
    assert.equal(result.body.enabled, true);
    await server.stop();
    server = await startServer(dataDir);
    await page.goto(`${base}/next`, { waitUntil: 'domcontentloaded' });
    await page.waitForSelector('input[name="username"], .sidebar', { timeout: 15000 });
    if (await page.getByLabel('用户名').count()) await login(page, base);
    await page.getByRole('link', { name: '图搜', exact: true }).first().waitFor({ timeout: 8000 });
    assert.equal((await navNames(page)).includes('图搜'), true, 'explicit on survives restart');
    return { offSurvivesRestart: true, onSurvivesRestart: true };
  } finally {
    await context.close();
    await server.stop();
  }
}

(async () => {
  const dataDir = mkdtempSync(path.join(os.tmpdir(), 'javsp-image-search-data-'));
  mkdirSync(dataDir, { recursive: true });
  let server = await startServer(dataDir);
  const browser = await chromium.launch();
  const summary = { dataDir, desktop: null, mobile: null, restart: null };
  try {
    summary.desktop = await desktopFlow(browser, dataDir);
    summary.mobile = await mobileFlow(browser);
    await server.stop();
    server = null;
    summary.restart = await restartFlow(browser, dataDir);
    console.log(JSON.stringify(summary, null, 2));
  } finally {
    await browser.close();
    if (server) await server.stop();
    rmSync(dataDir, { recursive: true, force: true });
  }
})().catch(error => { console.error(error); process.exit(1); });