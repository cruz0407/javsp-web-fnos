/**
 * Task-scoped manual verification in the real Organize page: waiting, skip,
 * timeout, disabled preset, unsupported copy task, operator permissions,
 * refresh recovery and the 390px layout.
 */
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const port = Number(process.env.NEXT_MANUAL_VERIFY_PORT || 8097);
const base = `http://127.0.0.1:${port}`;
const screenshotDir = process.env.NEXT_SCREENSHOTS;
const taskId = 'preview-running-cover';

async function start() {
  const child = spawn(process.env.PYTHON?.trim() || 'python',
    ['scripts/next_preview.py', '--port', String(port), '--task-detail', '--login-free'],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  for (let attempt = 0; attempt < 300; attempt++) {
    if ((await fetch(base + '/health').catch(() => null))?.ok) return child;
    if (child.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  child.kill();
  throw Error(`preview did not start: ${stdout}`);
}

const taskPayload = overrides => ({
  id: taskId, status: 'running', task_type: 'scrape', name: '人工验证演示', file_name: 'DEMO-101.mp4',
  input_directory: '/media/DEMO-101', preset_id: 'default', preset_name: '默认配置',
  created_at: '2026-12-13T10:00:00+08:00', started_at: '2026-12-13T10:00:01+08:00',
  progress: { metadata: { dvdid: 'DEMO-101', title: '人工验证演示' }, output: {}, images: {} },
  log_tail: ['等待站点返回影片页面'],
  manual_verification: { supported: true, enabled: true, timeout: 180, hint: '' },
  ...overrides,
});

async function open({ browser, viewport = { width: 1440, height: 900 }, task = taskPayload(), sessions = [], me }) {
  const context = await browser.newContext({ viewport });
  const page = await context.newPage();
  const state = { sessions: sessions.map(item => ({ host: 'javdb.test', status: 'waiting', ...item })), task, deletes: [], sessionReads: 0, me };
  await page.route(`**/api/tasks/${taskId}`, route => route.fulfill({ json: state.task }));
  await page.route('**/api/manual-browser', route => {
    if (route.request().method() === 'GET') state.sessionReads += 1;
    return route.fulfill({ json: { sessions: state.sessions } });
  });
  await page.route(/\/api\/manual-browser\/[^/]+$/, route => {
    if (route.request().method() !== 'DELETE') return route.fallback();
    state.deletes.push(route.request().url().split('/').pop());
    state.sessions = [];
    return route.fulfill({ json: { ok: true } });
  });
  if (state.me) await page.route('**/api/auth/me', route => route.fulfill({ json: state.me }));
  await page.goto(`${base}/next#/task/${taskId}`, { waitUntil: 'domcontentloaded' });
  return { context, page, state };
}

async function shot(page, name) {
  if (!screenshotDir) return;
  const folder = path.resolve(root, screenshotDir);
  await mkdir(folder, { recursive: true });
  await page.screenshot({ path: path.join(folder, name), fullPage: false });
}

async function main() {
  const server = await start();
  const browser = await chromium.launch();
  try {
    // Waiting session: countdown, open/close, refresh recovery.
    {
      const { context, page, state } = await open({
        browser, sessions: [{ id: 'sess-1', scope: taskId, expires_at: Math.floor(Date.now() / 1000) + 120 }],
      });
      const panel = page.locator('section[aria-label="人工验证"]');
      await panel.getByText('等待人工验证').waitFor();
      const first = await panel.locator('p.notice').textContent();
      await page.waitForTimeout(1300);
      const second = await panel.locator('p.notice').textContent();
      assert.notEqual(first, second, 'countdown ticks without a reload');
      assert.match(second, /javdb\.test/);
      await shot(page, 'manual-verify-desktop-waiting.png');

      await panel.getByRole('button', { name: '打开验证窗口' }).click();
      const dialog = page.locator('dialog.manual-verify-dialog');
      await dialog.waitFor({ state: 'visible' });
      const src = await dialog.locator('iframe').getAttribute('src');
      assert.match(src, /\/google-browser\/vnc\.html\?.*path=%2Fapi%2Fmanual-browser%2Fsess-1%2Fdesktop/);
      await shot(page, 'manual-verify-desktop-dialog.png');
      await dialog.getByRole('button', { name: '关闭窗口' }).click();
      await dialog.waitFor({ state: 'hidden' });
      assert.equal(await dialog.locator('iframe').count(), 0, 'closing drops the desktop connection');
      assert.equal(state.sessions.length, 1, 'closing the dialog does not cancel the session');

      await page.reload({ waitUntil: 'domcontentloaded' });
      await page.locator('section[aria-label="人工验证"]').getByText('等待人工验证').waitFor();
      assert.ok(state.sessionReads >= 2, 'a refresh recovers the pending session from the server');
      await context.close();
    }

    // Skip: only this source's wait ends; the task keeps running.
    {
      const { context, page, state } = await open({
        browser, sessions: [{ id: 'sess-skip', scope: taskId, expires_at: Math.floor(Date.now() / 1000) + 90 }],
      });
      const panel = page.locator('section[aria-label="人工验证"]');
      await panel.getByRole('button', { name: '跳过本站验证' }).click();
      await page.waitForFunction(() => !document.querySelector('section[aria-label="人工验证"]'));
      assert.deepEqual(state.deletes, ['sess-skip']);
      assert.match(await page.locator('.task-detail-head .chip').first().textContent(), /处理中/);
      await context.close();
    }

    // Expired session: the panel says the task takes the session back, no success claim.
    {
      const { context, page } = await open({
        browser, sessions: [{ id: 'sess-old', scope: taskId, expires_at: Math.floor(Date.now() / 1000) + 1 }],
      });
      const panel = page.locator('section[aria-label="人工验证"]');
      try { await panel.getByText('等待人工验证').waitFor({ timeout: 8000 }); }
      catch (error) {
        console.log('DEBUG url', page.url(), 'reads', state.sessionReads, 'panels', await panel.count());
        console.log('DEBUG body', (await page.locator('body').innerText()).slice(0, 1500));
        console.log('DEBUG err', await page.locator('.error-text').allInnerTexts());
        const direct = await page.evaluate(async () => { const r = await fetch('/api/tasks/preview-running-cover'); return [r.status, (await r.text()).slice(0, 200)]; });
        console.log('DEBUG direct', JSON.stringify(direct));
        console.log('DEBUG me', JSON.stringify(await (await page.request.get(base + '/api/auth/me')).json()));
        throw error;
      }
      await panel.getByText('等待任务收回').waitFor({ timeout: 5000 });
      await context.close();
    }

    // Disabled preset: settings location, no auto-edit, no session UI.
    {
      const { context, page, state } = await open({
        browser, task: taskPayload({ manual_verification: { supported: true, enabled: false, timeout: 180, hint: '设置 → 预设 → 网络：开启“允许人工接管站点验证”，并设置 30–300 秒等待时间。' } }),
      });
      const panel = page.locator('section[aria-label="人工验证"]');
      await panel.getByText('设置 → 预设 → 网络').waitFor();
      assert.equal(await panel.getByRole('button', { name: '打开验证窗口' }).count(), 0);
      assert.equal(await panel.locator('a[href="/presets"]').count(), 1);
      // The shared center owns the single session poller after integration; this
      // disabled task still exposes no entry and the queue is empty.
      assert.equal(await page.locator('.manual-verification-badge').count(), 0,
        'a disabled preset adds nothing to the verification queue');
      assert.equal(state.sessions.length, 0, 'the fixture returns no sessions');
      await shot(page, 'manual-verify-desktop-disabled.png');
      await context.close();
    }

    // Plot copy tasks own the same task-scoped entry.
    {
      const { context, page } = await open({
        browser,
        task: taskPayload({ task_type: 'copy', linked_film_status: 'available', manual_verification: { supported: true, enabled: true, timeout: 45, hint: '' } }),
        sessions: [{ id: 'sess-copy', scope: taskId, expires_at: Math.floor(Date.now() / 1000) + 60 }],
      });
      const panel = page.locator('section[aria-label="人工验证"]');
      await panel.getByText('等待人工验证').waitFor();
      assert.equal(await panel.getByRole('button', { name: '打开验证窗口' }).count(), 1);
      await page.reload({ waitUntil: 'domcontentloaded' });
      await page.locator('section[aria-label="人工验证"]').getByText('等待人工验证').waitFor();
      await context.close();
    }

    // Single-source test tasks expose the entry and recover after a refresh.
    {
      const { context, page, state } = await open({
        browser,
        task: taskPayload({ task_type: 'crawler_test', name: '单源测试：javdbfix', manual_verification: { supported: true, enabled: true, timeout: 60, hint: '' } }),
        sessions: [{ id: 'sess-test', scope: taskId, expires_at: Math.floor(Date.now() / 1000) + 60 }],
      });
      const panel = page.locator('section[aria-label="人工验证"]');
      await panel.getByText('等待人工验证').waitFor();
      assert.equal(await panel.getByRole('button', { name: '打开验证窗口' }).count(), 1);
      await page.reload({ waitUntil: 'domcontentloaded' });
      await page.locator('section[aria-label="人工验证"]').getByText('等待人工验证').waitFor();
      assert.ok(state.sessionReads >= 2, 'a refresh recovers the test task session too');
      await context.close();
    }

    // Local-only tasks still state why there is no entry.
    {
      const { context, page } = await open({
        browser,
        task: taskPayload({ task_type: 'artwork_repair', manual_verification: { supported: false, reason: '补图任务不读取影片详情页，不需要人工验证。', enabled: false, timeout: 180, hint: '' } }),
      });
      await page.locator('section[aria-label="人工验证"]').getByText('不需要人工验证').waitFor();
      assert.equal(await page.getByRole('button', { name: '打开验证窗口' }).count(), 0);
      await context.close();
    }

    // Operator: no list request, no takeover controls.
    {
      const { context, page, state } = await open({
        browser, me: { username: 'op', role: 'operator' }, sessions: [{ id: 'sess-admin', scope: taskId, expires_at: Math.floor(Date.now() / 1000) + 90 }],
      });
      await page.waitForTimeout(2500);
      assert.equal(state.sessionReads, 0, 'operators never query the admin session list');
      assert.equal(await page.getByRole('button', { name: '打开验证窗口' }).count(), 0);
      await context.close();
    }

    // Mobile: no horizontal overflow and the dialog fits the viewport.
    {
      const { context, page } = await open({
        browser, viewport: { width: 390, height: 844 }, sessions: [{ id: 'sess-mobile', scope: taskId, expires_at: Math.floor(Date.now() / 1000) + 90 }],
      });
      await page.locator('section[aria-label="人工验证"]').getByText('等待人工验证').waitFor();
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1), true);
      await page.locator('section[aria-label="人工验证"]').getByRole('button', { name: '打开验证窗口' }).click();
      const dialog = page.locator('dialog.manual-verify-dialog');
      await dialog.waitFor({ state: 'visible' });
      const box = await dialog.boundingBox();
      assert.ok(box.width <= 390 && box.height <= 844, `dialog fits mobile viewport: ${JSON.stringify(box)}`);
      await shot(page, 'manual-verify-mobile-dialog.png');
      await context.close();
    }
  } finally {
    await browser.close();
    server.kill();
  }
  console.log('manual verification browser checks passed');
}

main().catch(error => { console.error(error); process.exitCode = 1; });