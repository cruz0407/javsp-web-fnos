// Verifies the ZIP install and market tabs with contract fake responses.
// Run from the repo root: node tests/next_plugin_install_market_browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const shots = process.env.NEXT_PLUGIN_INSTALL_SCREENSHOTS && path.resolve(root, process.env.NEXT_PLUGIN_INSTALL_SCREENSHOTS);
const sizes = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python',
    ['scripts/next_preview.py', '--port', String(port), '--empty', '--plugins'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 200; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) {
        return { url, fixture, stop: () => child.kill() };
      }
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) {
    child.kill();
    throw error;
  }
}

async function login(page, username) {
  await page.goto(`${page.baseURL}/next#/library`);
  await page.getByLabel('用户名').fill(username);
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

function marketIndex(search) {
  const entries = [
    { plugin_id: 'example_settings', name: '示例设置插件', version: '1.3.0',
      description: '市场中的新版本。', source: 'official', installed_version: '1.2.0' },
    { plugin_id: 'market_new', name: '市场新插件', version: '0.9.0',
      description: '尚未安装的市场插件。', source: 'official', installed_version: null },
    { plugin_id: 'market_current', name: '已最新插件', version: '2.0.0',
      description: '版本一致，无需更新。', source: 'community', installed_version: '2.0.0' },
  ];
  const matched = search ? entries.filter(entry => `${entry.name} ${entry.plugin_id}`.includes(search)) : entries;
  return { source: 'official', updated_at: '2026-12-06T09:30:00Z', entries: matched };
}

function zipPreflight(filename) {
  const dropped = filename.includes('dragged');
  const update = filename.includes('update');
  const blocked = filename.includes('blocked');
  return {
    token: `zip-${filename}`,
    action: update ? 'update' : 'install',
    plugin: { id: 'zip_demo', name: dropped ? '拖拽插件' : update ? 'ZIP 更新插件' : 'ZIP 测试插件',
      version: '1.0.0', description: '来自 ZIP 的预检结果。' },
    compatibility: blocked ? { ok: false, reasons: ['需要 Host API 19，当前为 18'] } : { ok: true, reasons: [] },
    installed: update,
  };
}

function marketPreflight(body) {
  const update = body.plugin_id === 'example_settings';
  return {
    token: `market-${body.plugin_id}`,
    action: update ? 'update' : 'install',
    plugin: { id: body.plugin_id, name: update ? '示例设置插件' : '市场新插件', version: body.version, description: '市场预检结果。' },
    compatibility: { ok: true, reasons: [] },
    installed: update,
  };
}

async function installRoutes(page, state) {
  await page.route('**/api/sakura/**', async route => {
    const request = route.request();
    const url = new URL(request.url());
    const method = request.method();
    if (method === 'GET' && url.pathname === '/api/sakura/plugins') {
      state.pluginListGets += 1;
      return route.continue();
    }
    if (method === 'GET' && url.pathname === '/api/sakura/market') {
      const search = url.searchParams.get('search') || '';
      state.marketSearches.push(search);
      if (state.marketMode === 'offline') return route.abort('failed');
      if (state.marketMode === 'error') {
        return route.fulfill({ status: 503, contentType: 'application/json',
          body: JSON.stringify({ detail: '市场索引暂不可用' }) });
      }
      return route.fulfill({ status: 200, contentType: 'application/json',
        body: JSON.stringify(marketIndex(search)) });
    }
    if (method === 'POST' && url.pathname === '/api/sakura/plugins/install/preflight') {
      state.zipPreflights += 1;
      const contentType = request.headers()['content-type'] || '';
      assert.match(contentType, /multipart\/form-data; boundary=/, 'ZIP preflight is multipart');
      const body = await request.postDataBuffer();
      const filename = /filename="([^"]+)"/.exec(body.toString('utf8'))?.[1] || '';
      assert.match(filename, /\.zip$/, 'multipart body carries the ZIP file');
      state.zipNames.push(filename);
      if (state.zipMode === 'error') {
        return route.fulfill({ status: 400, contentType: 'application/json',
          body: JSON.stringify({ detail: '插件包缺少 manifest.json' }) });
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(zipPreflight(filename)) });
    }
    if (method === 'POST' && url.pathname === '/api/sakura/market/install/preflight') {
      const body = JSON.parse(request.postData() || '{}');
      state.marketPreflights.push(body);
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(marketPreflight(body)) });
    }
    if (method === 'POST' && url.pathname === '/api/sakura/plugins/install/confirm') {
      const body = JSON.parse(request.postData() || '{}');
      state.confirms.push(body);
      if (state.confirmMode === 'error') {
        return route.fulfill({ status: 500, contentType: 'application/json',
          body: JSON.stringify({ detail: '安装写入失败，请重试' }) });
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ ok: true }) });
    }
    return route.continue();
  });
}

async function shot(page, name, viewport) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows horizontally`);
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, `${name}.png`), animations: 'disabled' });
}

async function desktopFlow(browser, live, state) {
  const page = await browser.newPage({ viewport: sizes.desktop });
  page.baseURL = live.url;
  page.setDefaultTimeout(20000);
  const errors = [];
  const dialogs = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('dialog', dialog => { dialogs.push(dialog.message()); void dialog.dismiss(); });
  await installRoutes(page, state);
  try {
    await login(page, 'preview-admin');
    await page.goto(`${live.url}/next#/settings?tab=plugins`);
    await page.getByRole('heading', { name: '插件管理', exact: true }).waitFor();
    await page.getByRole('tab', { name: '已安装', exact: true }).waitFor();
    assert.equal(await page.getByRole('tab', { name: '已安装', exact: true }).getAttribute('aria-selected'), 'true');
    await page.getByRole('heading', { name: '示例设置插件', exact: true }).waitFor();
    assert.ok((await page.locator('body').innerText()).includes('旧版接口插件'), 'existing diagnostics stay visible');
    await shot(page, 'desktop-installed', sizes.desktop);

    // Failed preflight shows the backend reason and can be retried.
    state.zipMode = 'error';
    await page.locator('input[type="file"]').setInputFiles({ name: 'demo-plugin.zip', mimeType: 'application/zip', buffer: Buffer.from('fake zip') });
    await page.getByRole('alert').filter({ hasText: '插件包缺少 manifest.json' }).waitFor();
    state.zipMode = 'ok';
    await page.getByRole('button', { name: '重试预检', exact: true }).click();
    const review = page.getByRole('region', { name: '插件安装预检' });
    await review.waitFor();
    assert.ok((await review.innerText()).includes('ZIP 测试插件'));
    assert.ok((await review.innerText()).includes('v1.0.0'));
    assert.ok((await review.innerText()).includes('兼容性检查通过'));
    await shot(page, 'desktop-zip-review', sizes.desktop);
    await review.getByRole('button', { name: '取消', exact: true }).click();
    await review.waitFor({ state: 'detached' });
    assert.equal(state.confirms.length, 0, 'cancel never confirms an install');
    await page.getByRole('status').filter({ hasText: '已取消，未安装插件。' }).waitFor();

    // Drag highlight and drop.
    const dropzone = page.locator('.plugin-dropzone');
    await dropzone.evaluate(element => {
      const transfer = new DataTransfer();
      transfer.items.add(new File(['dragged zip'], 'dragged-plugin.zip', { type: 'application/zip' }));
      element.dispatchEvent(new DragEvent('dragenter', { bubbles: true, cancelable: true, dataTransfer: transfer }));
      element.dispatchEvent(new DragEvent('dragover', { bubbles: true, cancelable: true, dataTransfer: transfer }));
    });
    assert.match(await dropzone.getAttribute('class'), /is-dragging/);
    const getsBefore = state.pluginListGets;
    await dropzone.evaluate(element => {
      const transfer = new DataTransfer();
      transfer.items.add(new File(['dragged zip'], 'dragged-plugin.zip', { type: 'application/zip' }));
      element.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: transfer }));
    });
    await page.getByRole('region', { name: '插件安装预检' }).waitFor();
    assert.ok((await page.getByRole('region', { name: '插件安装预检' }).innerText()).includes('拖拽插件'));
    assert.match(await dropzone.getAttribute('class') || '', /^(?!.*is-dragging).*$/);
    await page.getByRole('button', { name: '确认安装', exact: true }).click();
    await page.getByRole('status').filter({ hasText: '插件已安装，插件列表已刷新。' }).waitFor();
    assert.deepEqual(state.confirms.at(-1), { token: 'zip-dragged-plugin.zip' });
    assert.ok(state.pluginListGets > getsBefore, 'successful install refreshes the mounted plugin list');

    // Keyboard-only file selection reaches the same ZIP preflight.
    const chooserPromise = page.waitForEvent('filechooser');
    await page.getByRole('button', { name: '选择 ZIP 文件', exact: true }).focus();
    await page.keyboard.press('Enter');
    const chooser = await chooserPromise;
    await chooser.setFiles({ name: 'update-plugin.zip', mimeType: 'application/zip', buffer: Buffer.from('keyboard zip') });
    await page.getByRole('region', { name: '插件安装预检' }).waitFor();
    assert.ok((await page.getByRole('region', { name: '插件安装预检' }).innerText()).includes('确认更新插件'));
    assert.ok((await page.getByRole('region', { name: '插件安装预检' }).innerText()).includes('ZIP 更新插件'));
    await page.getByRole('button', { name: '确认更新', exact: true }).waitFor();
    await page.getByRole('button', { name: '取消', exact: true }).click();

    // Incompatible ZIPs show the reason and cannot be confirmed.
    await page.locator('input[type="file"]').setInputFiles({ name: 'blocked-plugin.zip', mimeType: 'application/zip', buffer: Buffer.from('blocked zip') });
    const blockedReview = page.getByRole('region', { name: '插件安装预检' });
    await blockedReview.waitFor();
    assert.ok((await blockedReview.innerText()).includes('需要 Host API 19，当前为 18'));
    assert.ok(await blockedReview.getByRole('button', { name: '确认安装', exact: true }).isDisabled());
    await blockedReview.getByRole('button', { name: '取消', exact: true }).click();

    // Market list, search, update and install share the review step.
    await page.getByRole('tab', { name: '插件市场', exact: true }).click();
    await page.getByRole('heading', { name: '示例设置插件', exact: true }).waitFor();
    const marketText = await page.locator('.plugin-market').innerText();
    assert.ok(marketText.includes('official'), 'market source is shown');
    assert.ok(marketText.includes('可更新'), 'update marker is shown');
    assert.ok(marketText.includes('已装 v1.2.0'), 'installed version is shown');
    assert.ok(marketText.includes('未安装'), 'new plugin marker is shown');
    assert.ok(marketText.includes('已是最新'), 'current plugin marker is shown');
    await shot(page, 'desktop-market', sizes.desktop);

    const search = page.getByLabel('搜索插件市场', { exact: true });
    await search.fill('market_new');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.waitForFunction(() => document.querySelectorAll('.plugin-market-list .plugin-card').length === 1);
    assert.ok(state.marketSearches.includes('market_new'));
    assert.ok((await page.locator('.plugin-market-list').innerText()).includes('市场新插件'));
    await page.getByRole('button', { name: '清除', exact: true }).click();
    await page.waitForFunction(() => document.querySelectorAll('.plugin-market-list .plugin-card').length === 3);

    await page.locator('article.plugin-card').filter({ hasText: '示例设置插件' }).getByRole('button', { name: '更新', exact: true }).click();
    const updateReview = page.getByRole('region', { name: '插件安装预检' });
    await updateReview.waitFor();
    assert.ok((await updateReview.innerText()).includes('确认更新插件'));
    assert.deepEqual(state.marketPreflights.at(-1), { plugin_id: 'example_settings', version: '1.3.0' });
    await updateReview.getByRole('button', { name: '取消', exact: true }).click();
    assert.equal(state.confirms.length, 1, 'cancelling a market update does not confirm');

    const confirmsBefore = state.confirms.length;
    await page.locator('article.plugin-card').filter({ hasText: '市场新插件' }).getByRole('button', { name: '安装', exact: true }).click();
    await page.getByRole('region', { name: '插件安装预检' }).waitFor();
    assert.ok((await page.getByRole('region', { name: '插件安装预检' }).innerText()).includes('确认安装插件'));
    await page.getByRole('button', { name: '确认安装', exact: true }).click();
    await page.getByRole('status').filter({ hasText: '插件已安装，插件列表已刷新。' }).waitFor();
    assert.equal(state.confirms.length, confirmsBefore + 1);
    assert.deepEqual(state.confirms.at(-1), { token: 'market-market_new' });

    // Index failure keeps the manual ZIP path available.
    state.marketMode = 'error';
    await search.fill('broken');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.getByRole('heading', { name: '无法读取插件市场', exact: true }).waitFor();
    assert.ok((await page.locator('.plugin-market').innerText()).includes('市场索引暂不可用'));
    assert.ok((await page.locator('.plugin-market').innerText()).includes('仍可切换到“已安装”手动安装 ZIP'));
    await shot(page, 'desktop-market-error', sizes.desktop);

    state.marketMode = 'offline';
    await search.fill('offline');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.getByRole('heading', { name: '无法读取插件市场', exact: true }).waitFor();
    assert.ok((await page.locator('.plugin-market').innerText()).includes('无法连接服务'));

    state.marketMode = 'ok';
    await page.getByRole('tab', { name: '已安装', exact: true }).click();
    await page.getByRole('button', { name: '选择 ZIP 文件', exact: true }).waitFor();
    assert.deepEqual(errors, []);
    assert.deepEqual(dialogs, []);
  } finally {
    await page.close();
  }
}

async function mobileFlow(browser, live, state) {
  const page = await browser.newPage({ viewport: sizes.mobile });
  page.baseURL = live.url;
  page.setDefaultTimeout(20000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await installRoutes(page, state);
  try {
    await login(page, 'preview-admin');
    await page.goto(`${live.url}/next#/settings?tab=plugins`);
    await page.getByRole('heading', { name: '插件管理', exact: true }).waitFor();
    await page.getByRole('heading', { name: '示例设置插件', exact: true }).waitFor();
    await shot(page, 'mobile-installed', sizes.mobile);

    const chooserPromise = page.waitForEvent('filechooser');
    await page.getByRole('button', { name: '选择 ZIP 文件', exact: true }).click();
    const chooser = await chooserPromise;
    await chooser.setFiles({ name: 'mobile-plugin.zip', mimeType: 'application/zip', buffer: Buffer.from('mobile zip') });
    await page.getByRole('region', { name: '插件安装预检' }).waitFor();
    await shot(page, 'mobile-zip-review', sizes.mobile);
    await page.getByRole('button', { name: '取消', exact: true }).click();

    await page.getByRole('tab', { name: '插件市场', exact: true }).click();
    await page.getByRole('heading', { name: '示例设置插件', exact: true }).waitFor();
    assert.ok((await page.locator('.plugin-market').innerText()).includes('已装 v1.2.0'));
    await shot(page, 'mobile-market', sizes.mobile);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function operatorFlow(browser, live) {
  const page = await browser.newPage({ viewport: sizes.desktop });
  page.baseURL = live.url;
  page.setDefaultTimeout(20000);
  try {
    await login(page, 'preview');
    await page.goto(`${live.url}/next#/settings?tab=plugins`);
    await page.getByRole('heading', { name: '权限不足', exact: true }).waitFor();
    await page.getByRole('heading', { name: '插件管理', exact: true }).waitFor({ state: 'detached' });
  } finally {
    await page.close();
  }
}

(async () => {
  const live = await start(Number(process.env.NEXT_PLUGIN_MARKET_PORT || 18997));
  const browser = await chromium.launch();
  const state = {
    zipPreflights: 0, zipNames: [], zipMode: 'ok', confirms: [], confirmMode: 'ok',
    marketSearches: [], marketPreflights: [], marketMode: 'ok', pluginListGets: 0,
  };
  try {
    await desktopFlow(browser, live, state);
    await mobileFlow(browser, live, state);
    await operatorFlow(browser, live);
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
