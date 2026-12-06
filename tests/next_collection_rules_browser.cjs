const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = path.resolve(root, process.env.NEXT_COLLECTION_SCREENSHOTS || 'docs/previews/next-collection-judge');
const sizes = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port)],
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
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) {
    child.kill();
    throw error;
  }
}

async function login(page, url, username = 'preview-admin') {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill(username);
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

async function openRules(page, url) {
  await page.goto(`${url}/next#/settings?tab=collection`);
  await page.getByRole('heading', { name: '合集判定规则', exact: true }).waitFor();
}

function threshold(page) { return page.getByLabel('合集时长阈值（分钟）'); }
function prefixes(page) { return page.locator('textarea[name="number_features"]'); }
function tags(page) { return page.locator('textarea[name="tag_names"]'); }

async function shot(page, size, name) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), page.viewportSize().width, `${size} ${name} overflows`);
  await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
}

async function saveAndReload(page, thresholdValue) {
  await threshold(page).fill(String(thresholdValue));
  await page.getByRole('button', { name: '保存规则', exact: true }).click();
  await page.getByText('合集判定规则已保存。').waitFor();
  await page.reload();
  await page.getByRole('heading', { name: '合集判定规则', exact: true }).waitFor();
  await page.waitForFunction(value => document.querySelector('input[name="duration_threshold_minutes"]')?.value === String(value), thresholdValue);
}

async function adminFlow(browser, size, viewport) {
  const live = await start(8122);
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(`${size}: ${error.message}`));
  try {
    await login(page, live.url);
    await openRules(page, live.url);
    assert.equal(await threshold(page).inputValue(), '300', `${size}: upstream default threshold is shown`);
    assert.match(await prefixes(page).inputValue(), /OFJE/, `${size}: default prefixes are shown`);
    assert.match(await tags(page).inputValue(), /精选合集/, `${size}: configured tags are shown`);
    await shot(page, size, 'settings-collection-rules');

    // Empty threshold is blocked by native form validation before any request.
    await threshold(page).fill('');
    assert.equal(await threshold(page).evaluate(input => input.checkValidity()), false, `${size}: empty threshold is invalid`);
    await page.getByRole('button', { name: '保存规则', exact: true }).click();
    assert.equal(await page.getByText('合集判定规则已保存。').count(), 0, `${size}: empty threshold is not saved`);
    await threshold(page).fill('300');
    // Client validation remains in the form and does not send an invalid list.
    await prefixes(page).fill('A'.repeat(201));
    await page.getByRole('button', { name: '保存规则', exact: true }).click();
    await page.getByText('番号前缀单项不能超过 200 个字符').waitFor();
    await prefixes(page).fill('OFJE\nDVAJ\nCJOB\nREBD\nTAG');
    await tags(page).fill('精选合集\nVR');
    await saveAndReload(page, 280);
    assert.match(await prefixes(page).inputValue(), /TAG/, `${size}: saved prefixes read back after reload`);
    assert.match(await tags(page).inputValue(), /VR/, `${size}: saved tags read back after reload`);
    await shot(page, size, 'settings-collection-rules-saved');

    // A manual decision must survive a later rule change and recompute.
    await page.goto(`${live.url}/next#/library?q=DEMO-004`);
    await page.locator('.poster-card a').first().click();
    await page.getByTestId('film-title').waitFor();
    await page.getByText('管理与诊断', { exact: true }).click();
    await page.locator('.film-collection').getByRole('button', { name: '标记非合集' }).click();
    await page.getByText('已保存人工判定。').waitFor();
    await openRules(page, live.url);
    await threshold(page).fill('500');
    await page.getByRole('button', { name: '保存并重算', exact: true }).click();
    await page.getByText(/规则已保存并重算 \d+ 部影片；人工标记保持不变。/).waitFor();
    await page.goto(`${live.url}/next#/film/preview-004`);
    await page.waitForFunction(() => document.querySelector('.collection-chip')?.textContent === '非合集 · 人工');
    assert.equal(await page.locator('.collection-chip').textContent(), '非合集 · 人工', `${size}: manual decision survives new rules and recompute`);

    if (size === 'desktop') {
      const operator = await browser.newPage({ viewport });
      try {
        operator.setDefaultTimeout(12000);
        await login(operator, live.url, 'preview');
        assert.equal(await operator.getByRole('link', { name: '系统设置', exact: true }).count(), 0, 'operator sees no settings link');
        await operator.goto(`${live.url}/next#/settings?tab=collection`);
        await operator.getByText('权限不足', { exact: true }).waitFor();
        const status = await operator.evaluate(async () => (await fetch('/api/library/collection/rules', {
          method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ tag_names: ['VR'] }),
        })).status);
        assert.equal(status, 403, 'operator cannot update rules through the API');
      } finally {
        await operator.close();
      }
    }
    assert.deepEqual(errors, [], `${size}: no page errors`);
  } finally {
    await page.close();
    live.stop();
  }
}

(async () => {
  await mkdir(output, { recursive: true });
  const browser = await chromium.launch();
  try {
    for (const [size, viewport] of Object.entries(sizes)) await adminFlow(browser, size, viewport);
    console.log(`Collection rule screenshots: ${output}`);
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
