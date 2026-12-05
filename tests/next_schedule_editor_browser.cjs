const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const shots = process.env.NEXT_SCHEDULE_EDITOR_SCREENSHOTS && path.resolve(root, process.env.NEXT_SCHEDULE_EDITOR_SCREENSHOTS);

async function shot(page, name) {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, `${name}.png`), animations: 'disabled' });
}

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port), '--empty'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 150; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(url + '/health').catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) { child.kill(); throw error; }
}

async function login(page) {
  await page.getByLabel('用户名').fill('preview-admin');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '整理与刮削', exact: true }).waitFor();
}

const editor = page => page.locator('#workbench-schedule .preset-editor');
const rules = page => page.locator('#workbench-schedule .preset-list > li');
const newButton = page => page.getByRole('button', { name: '新建定时规则', exact: true });
const saveButton = page => page.getByRole('button', { name: '保存规则', exact: true });
const presetField = page => page.getByLabel('刮削预设');

function waitForPresetReady(page) {
  return page.waitForFunction(() => {
    const button = [...document.querySelectorAll('#workbench-schedule button')].find(item => item.textContent?.includes('保存规则'));
    const select = document.querySelector('#workbench-schedule select');
    return Boolean(button && !button.disabled && select && !select.disabled);
  });
}

function failPresets(page) {
  const state = { failing: true };
  page.route('**/api/presets', async route => {
    if (new URL(route.request().url()).pathname !== '/api/presets') return route.continue();
    if (state.failing) {
      await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ detail: '预设存储暂时不可用' }) });
      return;
    }
    await route.continue();
  });
  return state;
}

(async () => {
  const live = await start(Number(process.env.NEXT_SCHEDULE_EDITOR_PORT || 18997));
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    page.setDefaultTimeout(12000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    const presets = failPresets(page);
    await page.goto(`${live.url}/next#/scrape`);
    await login(page);

    // Default state: collapsed editor, empty list note, no rules.
    assert.equal(await editor(page).count(), 0, 'editor starts collapsed');
    assert.equal(await rules(page).count(), 0, 'starts with no rules');
    assert.match(await page.locator('#workbench-schedule').innerText(), /暂无定时同步规则/);

    // New rule expands an empty draft, but a failed preset load blocks saving.
    await newButton(page).click();
    await editor(page).waitFor();
    assert.equal(await page.getByRole('heading', { name: '新建定时规则', exact: true }).count(), 1, 'new form heading is shown');
    assert.equal(await page.getByLabel('规则名称').inputValue(), '');
    assert.equal(await page.getByLabel('扫描目录').inputValue(), '');
    assert.equal(await page.getByLabel('Cron 表达式').inputValue(), '0 2 * * *');
    await editor(page).getByRole('alert').filter({ hasText: '预设存储暂时不可用' }).waitFor();
    assert.ok(await saveButton(page).isDisabled(), 'save is disabled when presets failed');
    assert.ok(await presetField(page).isDisabled(), 'preset field is disabled when presets failed');

    // Retry restores the preset list and re-enables saving.
    presets.failing = false;
    await editor(page).getByRole('button', { name: '重试', exact: true }).click();
    await waitForPresetReady(page);
    assert.ok(await saveButton(page).isEnabled(), 'save is enabled after the preset retry');
    assert.ok(await presetField(page).isEnabled(), 'preset field is enabled after the preset retry');
    assert.equal(await presetField(page).inputValue(), 'default');

    // A second click on 新建 keeps the in-progress draft and does not duplicate the form.
    await page.getByLabel('规则名称').fill('新规则A');
    await page.getByLabel('扫描目录').fill(live.fixture);
    await page.getByLabel('Cron 表达式').fill('bad cron');
    await newButton(page).click();
    assert.equal(await editor(page).count(), 1, 'new button does not duplicate the editor');
    assert.equal(await page.getByLabel('规则名称').inputValue(), '新规则A', 'new button keeps the draft');
    assert.equal(await page.getByLabel('扫描目录').inputValue(), live.fixture, 'new button keeps the directory');

    // Failed requests keep the editor open and show the server message.
    await saveButton(page).click();
    await page.getByRole('alert').filter({ hasText: 'Cron 表达式无效' }).waitFor();
    assert.equal(await editor(page).count(), 1, 'failed save keeps the editor open');
    assert.equal(await rules(page).count(), 0, 'failed save creates no rule');

    // Successful save collapses the editor, lists the rule, and submits the shown preset.
    await page.getByLabel('Cron 表达式').fill('0 3 * * *');
    const shownPreset = await presetField(page).inputValue();
    const created = page.waitForRequest(request => new URL(request.url()).pathname === '/api/auto-scrape-schedules' && request.method() === 'POST');
    await saveButton(page).click();
    const createPayload = (await created).postDataJSON();
    assert.equal(createPayload.preset_id, shownPreset, 'save submits the shown preset');
    await page.getByRole('status').filter({ hasText: '定时同步规则已保存。' }).waitFor();
    assert.equal(await editor(page).count(), 0, 'successful save collapses the editor');
    assert.equal(await rules(page).count(), 1, 'saved rule is listed once');
    assert.match(await rules(page).first().innerText(), /新规则A[\s\S]*0 3 \* \* \*/);

    // Editing loads stored values, including the preset; cancel keeps the rule unchanged.
    await rules(page).first().getByRole('button', { name: /新规则A/ }).click();
    await page.getByRole('heading', { name: '编辑定时规则', exact: true }).waitFor();
    assert.equal(await page.getByLabel('规则名称').inputValue(), '新规则A');
    assert.equal(path.normalize(await page.getByLabel('扫描目录').inputValue()), path.normalize(live.fixture));
    assert.equal(await page.getByLabel('Cron 表达式').inputValue(), '0 3 * * *');
    assert.equal(await presetField(page).inputValue(), createPayload.preset_id, 'editing loads the saved preset');
    await page.getByLabel('规则名称').fill('未保存的改动');
    await page.getByRole('button', { name: '取消编辑', exact: true }).click();
    assert.equal(await editor(page).count(), 0, 'cancel collapses the editor');
    assert.equal(await rules(page).count(), 1, 'cancel keeps the existing rule');
    assert.match(await rules(page).first().innerText(), /新规则A/);
    assert.doesNotMatch(await rules(page).first().innerText(), /未保存的改动/);

    // Editing saves in place with the same preset instead of creating a second rule.
    await rules(page).first().getByRole('button', { name: /新规则A/ }).click();
    await page.getByLabel('规则名称').fill('规则B');
    const shownUpdatedPreset = await presetField(page).inputValue();
    const updated = page.waitForRequest(request => new URL(request.url()).pathname.startsWith('/api/auto-scrape-schedules/') && request.method() === 'PUT');
    await saveButton(page).click();
    assert.equal((await updated).postDataJSON().preset_id, shownUpdatedPreset, 'update submits the shown preset');
    await page.getByRole('status').filter({ hasText: '定时同步规则已保存。' }).waitFor();
    assert.equal(await rules(page).count(), 1, 'editing does not duplicate the rule');
    assert.match(await rules(page).first().innerText(), /规则B/);

    // Manual runs use the server reason for empty, skipped, and successful results.
    const runResults = [
      { count: 0, skipped: false, message: '未发现符合条件的影片，已跳过本次运行' },
      { count: 0, skipped: true, message: '上一次定时刮削尚未完成，已跳过本次运行' },
      { count: 3, skipped: false, message: '已创建 3 个任务' },
    ];
    let runIndex = 0;
    await page.route('**/api/auto-scrape-schedules/*/run', route => {
      if (!/\/api\/auto-scrape-schedules\/[^/]+\/run$/.test(new URL(route.request().url()).pathname)) return route.continue();
      const payload = { schedule_id: 'preview', run_id: `run-${runIndex}`, task_ids: [], ...runResults[Math.min(runIndex, runResults.length - 1)] };
      runIndex += 1;
      return route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify(payload) });
    });
    await rules(page).first().getByRole('button', { name: /规则B/ }).click();
    const runButton = page.getByRole('button', { name: '立即运行', exact: true });
    const runRefresh = () => page.waitForRequest(request => new URL(request.url()).pathname === '/api/auto-scrape-schedules' && request.method() === 'GET');

    const emptyRefresh = runRefresh();
    await runButton.click();
    await emptyRefresh;
    await page.getByRole('status').filter({ hasText: '未发现符合条件的影片，已跳过本次运行' }).waitFor();
    assert.equal(await page.getByText('已创建 0 个任务', { exact: false }).count(), 0, 'empty run does not show a zero count');
    await shot(page, 'desktop-run-empty');

    const skippedRefresh = runRefresh();
    await runButton.click();
    await skippedRefresh;
    await page.getByRole('status').filter({ hasText: '上一次定时刮削尚未完成，已跳过本次运行' }).waitFor();
    assert.equal(await page.getByText('已创建 0 个任务', { exact: false }).count(), 0, 'skipped run does not show a zero count');
    await shot(page, 'desktop-run-skipped');

    const createdRefresh = runRefresh();
    await runButton.click();
    await createdRefresh;
    await page.getByRole('status').filter({ hasText: '已创建 3 个任务。' }).waitFor();
    await shot(page, 'desktop-run-success');
    await page.getByRole('button', { name: '取消编辑', exact: true }).click();

    // Desktop has no horizontal overflow while open.
    await newButton(page).click();
    await editor(page).waitFor();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth) <= 1440, 'desktop editor overflow');
    await page.getByRole('button', { name: '取消', exact: true }).click();
    assert.equal(await editor(page).count(), 0, 'new draft cancel collapses');
    assert.deepEqual(errors, []);
    console.log('desktop: default, new, repeat, preset failure/retry, save payload, edit, cancel passed');
    await page.close();

    // Mobile: preset failure on an existing rule, retry restores its preset, save submits it.
    const mobile = await browser.newPage({ viewport: { width: 390, height: 844 } });
    mobile.setDefaultTimeout(12000);
    const mobilePresets = failPresets(mobile);
    await mobile.goto(`${live.url}/next#/scrape`);
    await login(mobile);
    assert.equal(await editor(mobile).count(), 0, 'mobile editor starts collapsed');
    await rules(mobile).first().getByRole('button', { name: /规则B/ }).click();
    await editor(mobile).waitFor();
    await editor(mobile).getByRole('alert').filter({ hasText: '预设存储暂时不可用' }).waitFor();
    assert.ok(await saveButton(mobile).isDisabled(), 'mobile save is disabled when presets failed');
    mobilePresets.failing = false;
    await editor(mobile).getByRole('button', { name: '重试', exact: true }).click();
    await waitForPresetReady(mobile);
    assert.ok(await saveButton(mobile).isEnabled(), 'mobile save is enabled after retry');
    assert.equal(await presetField(mobile).inputValue(), 'default', 'retry restores the existing rule preset');
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile editor overflow');
    await mobile.getByLabel('规则名称').fill('规则C');
    const shownMobilePreset = await presetField(mobile).inputValue();
    const mobileUpdated = mobile.waitForRequest(request => new URL(request.url()).pathname.startsWith('/api/auto-scrape-schedules/') && request.method() === 'PUT');
    await saveButton(mobile).click();
    assert.equal((await mobileUpdated).postDataJSON().preset_id, shownMobilePreset, 'mobile update submits the shown preset');
    await mobile.getByRole('status').filter({ hasText: '定时同步规则已保存。' }).waitFor();
    assert.match(await rules(mobile).first().innerText(), /规则C/);

    // Mobile run feedback keeps the server reason and fits the viewport.
    await mobile.route('**/api/auto-scrape-schedules/*/run', route => route.fulfill({
      status: 202, contentType: 'application/json',
      body: JSON.stringify({ schedule_id: 'preview', run_id: 'run-mobile', task_ids: [], count: 0, skipped: false, message: '未发现符合条件的影片，已跳过本次运行' }),
    }));
    await rules(mobile).first().getByRole('button', { name: /规则C/ }).click();
    await mobile.getByRole('button', { name: '立即运行', exact: true }).click();
    await mobile.getByRole('status').filter({ hasText: '未发现符合条件的影片，已跳过本次运行' }).waitFor();
    assert.equal(await mobile.getByText('已创建 0 个任务', { exact: false }).count(), 0);
    assert.ok(await mobile.evaluate(() => document.documentElement.scrollWidth) <= 390, 'mobile run feedback overflow');
    await shot(mobile, 'mobile-run-empty');
    console.log('mobile: preset failure/retry, existing rule preset, save payload, run reason, layout passed');
    await mobile.close();

    // Desktop with an empty preset list: no blind save for new or existing rules.
    const empty = await browser.newPage({ viewport: { width: 1440, height: 900 } });
    empty.setDefaultTimeout(12000);
    await empty.route('**/api/presets', route => new URL(route.request().url()).pathname === '/api/presets'
      ? route.fulfill({ status: 200, contentType: 'application/json', body: '[]' })
      : route.continue());
    await empty.goto(`${live.url}/next#/scrape`);
    await login(empty);
    assert.equal(await editor(empty).count(), 0, 'empty-preset editor starts collapsed');
    await newButton(empty).click();
    await editor(empty).waitFor();
    await editor(empty).getByRole('alert').filter({ hasText: '暂无可用刮削预设' }).waitFor();
    assert.ok(await saveButton(empty).isDisabled(), 'new rule cannot save without presets');
    await empty.getByRole('button', { name: '取消', exact: true }).click();
    assert.equal(await editor(empty).count(), 0);

    await rules(empty).first().getByRole('button', { name: /规则C/ }).click();
    await editor(empty).getByRole('alert').filter({ hasText: '暂无可用刮削预设' }).waitFor();
    assert.equal(await presetField(empty).inputValue(), 'default', 'existing rule preset stays visible');
    assert.ok(await saveButton(empty).isDisabled(), 'existing rule cannot save with a missing preset');
    await empty.getByRole('button', { name: '删除规则', exact: true }).click();
    await empty.getByRole('button', { name: '确认删除', exact: true }).click();
    await empty.getByRole('status').filter({ hasText: '定时同步规则已删除。' }).waitFor();
    await rules(empty).first().waitFor({ state: 'detached' });
    assert.equal(await editor(empty).count(), 0, 'delete collapses the editor');
    assert.equal(await rules(empty).count(), 0, 'delete removes the rule');
    assert.match(await empty.locator('#workbench-schedule').innerText(), /暂无定时同步规则/);
    console.log('desktop empty presets: new and existing rules block save, delete returns to empty');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exit(1); });
