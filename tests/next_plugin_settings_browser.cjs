const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const { mkdir, readFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const shots = process.env.NEXT_PLUGIN_SCREENSHOTS && path.resolve(root, process.env.NEXT_PLUGIN_SCREENSHOTS);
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

async function shot(page, name, viewport) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows`);
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, `${name}.png`), animations: 'disabled' });
}

async function login(page, username) {
  await page.goto(`${page.baseURL}/next#/library`);
  await page.getByLabel('用户名').fill(username);
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

function card(page, name) {
  return page.locator('article.plugin-card').filter({ hasText: name });
}

async function openEditor(page, name) {
  const item = card(page, name);
  await item.getByRole('button', { name: '配置', exact: true }).click();
  await item.getByRole('button', { name: '保存插件配置', exact: true }).waitFor();
  return item;
}

async function jsonConfig(fixture) {
  return JSON.parse(await readFile(path.join(fixture, 'sakura-plugins.json'), 'utf8'));
}

async function adminFlow(browser, live, size, viewport, mobile) {
  const page = await browser.newPage({ viewport });
  page.baseURL = live.url;
  page.setDefaultTimeout(20000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, 'preview-admin');
    await page.goto(`${live.url}/next#/settings?section=plugins`);
    await page.getByRole('heading', { name: '系统设置', exact: true }).waitFor();
    assert.equal(await page.getByRole('link', { name: '插件管理', exact: true }).getAttribute('aria-current'), 'page');
    await page.goto(`${live.url}/next#/settings?tab=plugins`);
    await page.getByRole('heading', { name: '系统设置', exact: true }).waitFor();
    const tab = page.getByRole('link', { name: '插件管理', exact: true });
    assert.equal(await tab.getAttribute('aria-current'), 'page');
    await page.getByRole('heading', { name: '示例设置插件', exact: true }).waitFor();

    const body = await page.locator('body').innerText();
    assert.ok(body.includes('旧版接口插件'), 'incompatible fixture is listed');
    assert.ok(body.includes('Host API 版本不匹配'), 'incompatible reason is shown');
    assert.ok(body.includes('缺少文件'), 'missing-file fixture is shown');
    assert.ok(body.includes('目录缺失'), 'orphan config is shown');
    assert.ok(!body.includes('preview-secret-value'), 'stored secret is not rendered');
    assert.ok(!body.includes('preview-json-token'), 'opaque JSON token is not rendered');
    assert.ok(!body.includes('https://example.invalid/chart'), 'opaque JSON value is not rendered');
    await shot(page, `${size}-plugin-list`, viewport);

    const settings = await openEditor(page, '示例设置插件');
    const label = settings.getByLabel('Label', { exact: true });
    const limit = settings.getByLabel('Limit', { exact: true });
    const mode = settings.getByLabel('Mode', { exact: true });
    const apiKey = settings.getByLabel('Api Key', { exact: true });
    assert.equal(await label.inputValue(), mobile ? '浏览器来源' : '旧配置来源');
    assert.equal(await limit.inputValue(), mobile ? '9' : '7');
    assert.equal(await mode.inputValue(), mobile ? 'full' : 'fast');
    assert.equal(await apiKey.inputValue(), '');
    assert.equal(await apiKey.getAttribute('placeholder'), '已设置，留空保留');
    assert.ok(await settings.getByRole('checkbox', { name: /榜单/ }).isChecked());
    assert.ok(await settings.getByRole('checkbox', { name: /元数据/ }).isDisabled());
    assert.ok(await settings.getByRole('checkbox', { name: /联网权限/ }).isEnabled());
    assert.equal(await settings.getByRole('checkbox', { name: /联网权限/ }).isChecked(), mobile);
    await shot(page, `${size}-plugin-editor`, viewport);

    const nextLabel = mobile ? '手机来源' : '浏览器来源';
    await label.fill(nextLabel);
    await limit.fill('9');
    await mode.selectOption('full');
    await apiKey.fill(mobile ? 'mobile-secret-value' : 'browser-secret-value');
    await settings.getByRole('checkbox', { name: /联网权限/ }).check();
    await settings.getByRole('button', { name: '保存插件配置', exact: true }).click();
    await page.getByRole('status').filter({ hasText: '已保存，下一次插件调用生效。' }).waitFor();
    assert.ok(!(await page.locator('body').innerText()).includes(mobile ? 'mobile-secret-value' : 'browser-secret-value'));

    const config = await jsonConfig(live.fixture);
    assert.equal(config.example_settings.settings.label, nextLabel);
    assert.equal(config.example_settings.settings.limit, 9);
    assert.equal(config.example_settings.settings.mode, 'full');
    assert.equal(config.example_settings.settings.api_key, mobile ? 'mobile-secret-value' : 'browser-secret-value');
    assert.equal(config.example_settings.settings.legacy_note, '保留我');
    assert.equal(config.example_settings.network, true);
    assert.equal(config.example_settings.ranking, true);
    assert.deepEqual(config.other_plugin, { metadata: true, settings: { token: 'other-secret' } });
    assert.deepEqual(config.example_json, mobile
      ? { metadata: false, ranking: false, actor_movies: false, network: false,
          settings: { feed: 'https://example.invalid/chart', note: '新 JSON 配置',
                      token: 'browser-json-token' } }
      : { ranking: false, settings: { feed: 'https://example.invalid/chart', note: '旧 JSON 配置',
                                      token: 'preview-json-token' } });

    await page.reload();
    await page.getByRole('heading', { name: '系统设置', exact: true }).waitFor();
    const reopened = await openEditor(page, '示例设置插件');
    assert.equal(await reopened.getByLabel('Label', { exact: true }).inputValue(), nextLabel);
    assert.equal(await reopened.getByLabel('Api Key', { exact: true }).inputValue(), '');
    assert.equal(await reopened.getByLabel('Api Key', { exact: true }).getAttribute('placeholder'), '已设置，留空保留');
    assert.ok(await reopened.getByRole('checkbox', { name: /联网权限/ }).isChecked());
    await shot(page, `${size}-plugin-saved`, viewport);

    const json = await openEditor(page, '示例 JSON 插件');
    const editor = json.getByLabel('插件设置 JSON', { exact: true });
    assert.equal(await editor.inputValue(), '{}');
    assert.ok(!(await json.innerText()).includes('preview-json-token'));
    assert.ok(!(await json.innerText()).includes('https://example.invalid/chart'));

    const note = mobile ? '手机 JSON' : '新 JSON 配置';
    await editor.fill(JSON.stringify({ note }, null, 2));
    await json.getByRole('button', { name: '保存插件配置', exact: true }).click();
    await page.getByRole('status').filter({ hasText: '已保存，下一次插件调用生效。' }).waitFor();
    const afterNote = await jsonConfig(live.fixture);
    assert.deepEqual(afterNote.example_json.settings, {
      feed: 'https://example.invalid/chart', note,
      token: mobile ? 'browser-json-token' : 'preview-json-token',
    });
    assert.equal(afterNote.example_settings.settings.api_key, mobile ? 'mobile-secret-value' : 'browser-secret-value');
    assert.deepEqual(afterNote.other_plugin, { metadata: true, settings: { token: 'other-secret' } });

    const nextToken = mobile ? 'mobile-json-token' : 'browser-json-token';
    assert.equal(await editor.inputValue(), '{}');
    await editor.fill(JSON.stringify({ token: nextToken }, null, 2));
    await json.getByRole('button', { name: '保存插件配置', exact: true }).click();
    await page.getByRole('status').filter({ hasText: '已保存，下一次插件调用生效。' }).waitFor();
    const afterToken = await jsonConfig(live.fixture);
    assert.deepEqual(afterToken.example_json.settings, {
      feed: 'https://example.invalid/chart', note, token: nextToken,
    });
    assert.ok(!(await page.locator('body').innerText()).includes(nextToken));
    const marker = createHash('sha256').update(nextToken).digest('hex').slice(0, 8);
    const detailResponse = await page.request.get(`${live.url}/api/sakura/plugins/example_json`);
    const detailText = await detailResponse.text();
    assert.ok(!detailText.includes(nextToken), 'detail response does not echo the new token');
    const detail = JSON.parse(detailText);
    assert.equal(detail.settings_hidden, true);
    assert.deepEqual(detail.settings, {});
    assert.equal(detail.settings_summary.field_count, 3);
    assert.ok(detail.diagnostics.boards[0].name.includes(marker), 'next plugin call received the explicit token');

    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function operatorFlow(browser, live) {
  const context = await browser.newContext({ viewport: sizes.desktop });
  const page = await context.newPage();
  page.baseURL = live.url;
  page.setDefaultTimeout(20000);
  try {
    await login(page, 'preview');
    const response = await page.request.get(`${live.url}/api/sakura/plugins`);
    assert.equal(response.status(), 403);
    await page.goto(`${live.url}/next#/settings?tab=plugins`);
    await page.getByRole('heading', { name: '权限不足', exact: true }).waitFor();
  } finally {
    await context.close();
  }
}

(async () => {
  const live = await start(Number(process.env.NEXT_PLUGIN_PORT || 18996));
  const browser = await chromium.launch();
  try {
    await adminFlow(browser, live, 'desktop', sizes.desktop, false);
    await adminFlow(browser, live, 'mobile', sizes.mobile, true);
    await operatorFlow(browser, live);
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
