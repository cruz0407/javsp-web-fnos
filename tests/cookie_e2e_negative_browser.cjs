/**
 * 171-C isolated discovery negative UI checks (cookie fixture).
 *
 * Runs against tests/manual_acceptance_app.py's local cookie station through
 * the real discovery UI and noVNC desktop. Covers cancel, board switch with a
 * late verification result, and an empty board failure that keeps the old
 * board and succeeds on retry. No Cookie values, tokens or page bodies are
 * recorded.
 */
const assert = require('node:assert/strict');
const { mkdir, writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const base = (process.env.ACCEPTANCE_URL || 'http://127.0.0.1:8090').replace(/\/$/, '');
const shots = process.env.ACCEPTANCE_SHOTS;
const label = process.env.COOKIE_E2E_LABEL || 'negative';
const admin = { username: 'accept-admin', password: 'accept-pass' };

const evidence = {
  fixture: 'isolated-local-cookie-station',
  real_site: false,
  redaction: 'no cookie values, tokens, or page bodies recorded',
  checks: {},
  timings: {},
};

function nowMs() { return Date.now(); }

async function waitFor(check, timeoutMs = 20_000, interval = 150) {
  const end = nowMs() + timeoutMs;
  let last;
  while (nowMs() < end) {
    try { last = await check(); if (last) return last; } catch (error) { last = error; }
    await new Promise(resolve => setTimeout(resolve, interval));
  }
  return null;
}

async function safeWait(promise, timeoutMs = 12_000) {
  const started = nowMs();
  let timer;
  try {
    await Promise.race([
      promise,
      new Promise((_, reject) => { timer = setTimeout(() => reject(new Error('timeout')), timeoutMs); }),
    ]);
    return nowMs() - started;
  } catch { return null; } finally { clearTimeout(timer); }
}

async function station(page) {
  const response = await page.request.get(`${base}/__cookie/state`);
  assert.equal(response.status(), 200, 'fixture state');
  return response.json();
}

async function acceptState(page) {
  const response = await page.request.get(`${base}/__accept/state`);
  assert.equal(response.status(), 200, 'accept state');
  return response.json();
}

async function reset(page, scenario = 'normal') {
  const response = await page.request.post(`${base}/__cookie/scenario`,
    { data: { scenario, reset: true } });
  assert.equal(response.status(), 200, `fixture reset ${scenario}`);
  return station(page);
}

async function openBoard(page) {
  await page.goto(`${base}/next#/discover?source=javlibrary_top&period=monthly`,
    { waitUntil: 'domcontentloaded' });
  // Each negative scenario starts from a clean client wait state; the F UI
  // resumes stored waits across SPA/hash navigation by design.
  await page.evaluate(() => {
    try {
      for (const key of Object.keys(localStorage)) {
        if (key.startsWith('javsp-web.ranking-verification')
            || key.startsWith('javsp-web.manual-verification')
            || key.startsWith('javsp-web.manual-viewer')) localStorage.removeItem(key);
      }
    } catch { /* private storage */ }
  });
  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.locator('a.brand:visible').first().waitFor({ timeout: 15_000 });
  await page.getByText('OLD-001', { exact: true }).first().waitFor({ state: 'visible', timeout: 20_000 });
}

async function waitWaiting(page) {
  return waitFor(async () => {
    const state = await acceptState(page);
    return (state.sessions || []).some(row => String(row.scope || '').startsWith('discovery:')
      && row.status === 'waiting');
  }, 30_000);
}

async function waitVerification(page, source, period, states, timeoutMs = 25_000) {
  return waitFor(async () => {
    const state = await acceptState(page);
    const row = (state.verification || [])
      .filter(item => item.source === source && item.period === period).at(-1);
    return row && states.includes(row.state) ? row : null;
  }, timeoutMs);
}

async function openCenter(page) {
  const dialog = page.locator('dialog.manual-verification-dialog');
  const deadline = nowMs() + 25_000;
  while (nowMs() < deadline) {
    if (await dialog.isVisible().catch(() => false)) {
      await dialog.waitFor({ state: 'visible', timeout: 5_000 });
      return dialog;
    }
    const openButton = page.getByRole('button', { name: '在验证中心打开' }).first();
    if (await openButton.isVisible().catch(() => false)) {
      await openButton.click({ timeout: 2_000 }).catch(() => {});
      await page.waitForTimeout(150);
      continue;
    }
    const badge = page.locator('.manual-verification-badge');
    if (await badge.isVisible().catch(() => false)) {
      await badge.click({ timeout: 2_000 }).catch(() => {});
    }
    await page.waitForTimeout(150);
  }
  throw new Error('manual verification center did not open');
}

async function sampleCenter(frame) {
  return frame.locator('canvas').evaluate(canvas => {
    if (!canvas.width || !canvas.height) return null;
    const context = canvas.getContext('2d');
    if (!context) return null;
    for (const y of [0.3, 0.5, 0.7]) {
      for (const x of [0.3, 0.5, 0.7]) {
        const data = context.getImageData(Math.floor(canvas.width * x), Math.floor(canvas.height * y), 1, 1).data;
        if (data[0] + data[1] + data[2] > 0) return true;
      }
    }
    return null;
  }).catch(() => null);
}

async function desktopFrame(dialog) {
  const iframe = dialog.locator('iframe');
  await iframe.waitFor({ state: 'attached', timeout: 25_000 });
  const frame = dialog.frameLocator('iframe');
  await frame.locator('canvas').waitFor({ state: 'attached', timeout: 30_000 });
  for (let attempt = 0; attempt < 120; attempt++) {
    if (await sampleCenter(frame)) return frame;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  return frame;
}

async function clickCenter(frame, page) {
  const canvas = frame.locator('canvas');
  for (let attempt = 0; attempt < 40; attempt++) {
    const box = await canvas.boundingBox({ timeout: 1_000 }).catch(() => null);
    if (box && box.width > 50 && box.height > 50) {
      await canvas.click({ position: { x: box.width / 2, y: box.height / 2 }, timeout: 5_000 });
      return;
    }
    await page.waitForTimeout(250);
  }
  throw new Error('noVNC canvas was not clickable');
}

async function shot(page, name) {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, name), animations: 'disabled' }).catch(() => {});
}

function markerCode(marker, rank = 1) {
  return `R${marker}-${String(rank).padStart(3, '0')}`;
}

async function minimizeCenter(page) {
  const minimize = page.getByRole('button', { name: '最小化' }).first();
  if (!(await minimize.isVisible().catch(() => false))) return false;
  await minimize.click({ timeout: 2_000 }).catch(() => {});
  await page.waitForTimeout(100);
  return true;
}

async function clickAboveCenter(page, locator) {
  for (let attempt = 0; attempt < 12; attempt++) {
    await minimizeCenter(page);
    try {
      await locator.click({ timeout: 1_500 });
      return true;
    } catch { /* the verification center may have just opened over the page */ }
    await page.waitForTimeout(150);
  }
  if (await locator.isVisible().catch(() => false)) {
    await locator.click();
    return true;
  }
  return false;
}

async function selectBoard(page, value) {
  const select = page.locator('.rank-controls select').first();
  for (let attempt = 0; attempt < 12; attempt++) {
    await minimizeCenter(page);
    try {
      await select.selectOption(value, { timeout: 1_500 });
      return;
    } catch { /* a backend needs_interaction prompt can pop over the select */ }
    await page.waitForTimeout(150);
  }
  await select.selectOption(value);
}

async function cancelButton(page) {
  const button = page.getByRole('button', { name: '取消验证' }).first();
  if (!(await button.isVisible().catch(() => false))) return false;
  return clickAboveCenter(page, button);
}

async function run() {
  await waitFor(async () => (await fetch(`${base}/health`)).ok, 60_000, 500);
  const browser = await chromium.launch();
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', error => pageErrors.push(String(error).slice(0, 200)));
  try {
    const login = await page.request.post(`${base}/api/auth/login`, { data: admin });
    assert.equal(login.status(), 200, 'admin login');

    // A. Cancel before the operator acts; old board stays and a retry entry exists.
    {
      const state = await reset(page, 'normal');
      await openBoard(page);
      await page.getByRole('button', { name: /人工接管验证|重新验证/ }).first().click();
      const waiting = await waitWaiting(page);
      evidence.checks.cancel_waiting = Boolean(waiting);
      const cancelled = await cancelButton(page);
      evidence.checks.cancel_button_visible = cancelled;
      const terminal = await waitVerification(page, 'javlibrary_top', 'monthly', ['cancelled']);
      evidence.checks.cancel_terminal = terminal?.state || 'pending';
      await page.getByText('OLD-001', { exact: true }).first().waitFor({ state: 'visible', timeout: 10_000 });
      evidence.checks.cancel_old_board_visible = true;
      evidence.checks.cancel_retry_entry = await page.getByRole('button', {
        name: /重新验证|人工接管验证/,
      }).first().isVisible().catch(() => false);
      const after = await station(page);
      evidence.checks.cancel_no_write = after.snapshot_count === 0
        && after.complete_first === 'OLD-001' && after.clicks === 0;
      evidence.checks.cancel_marker_absent = !(await page.getByText(markerCode(state.marker))
        .first().isVisible().catch(() => false));
      await shot(page, 'cookie-e2e-cancelled.png');
    }

    // B. Switch board while a verification waits; the late result must not paint on JavDB.
    {
      await minimizeCenter(page);
      const state = await reset(page, 'normal');
      await openBoard(page);
      await page.getByRole('button', { name: /人工接管验证|重新验证/ }).first().click();
      evidence.checks.switch_waiting = Boolean(await waitWaiting(page));
      await selectBoard(page, 'javdb');
      await page.waitForURL(/source=javdb/, { timeout: 10_000 });
      await page.locator('.verification-notice').first().waitFor({ state: 'visible', timeout: 15_000 });
      const dialog = await openCenter(page);
      const frame = await desktopFrame(dialog);
      await page.waitForTimeout(800);
      await clickCenter(frame, page);
      const done = await waitVerification(page, 'javlibrary_top', 'monthly', ['done']);
      evidence.checks.switch_old_verification_state = done?.state || 'pending';
      await page.waitForTimeout(1200);
      const javdb = await page.request.get(
        `${base}/api/discovery/rankings?source=javdb&period=monthly`).then(r => r.json());
      evidence.checks.switch_javdb_challenge = javdb.error_code === 'challenge';
      evidence.checks.switch_javdb_unpolluted = !(javdb.items || []).some(row =>
        String(row?.code || '').startsWith(`R${state.marker}-`));
      const afterSwitch = await station(page);
      evidence.checks.switch_javlibrary_marker_written =
        (afterSwitch.snapshot_first || '').startsWith(`R${state.marker}-`)
        || (afterSwitch.complete_first || '').startsWith(`R${state.marker}-`);
      evidence.checks.switch_current_view_not_overwritten = !(await page.getByText(markerCode(state.marker))
        .first().isVisible().catch(() => false));
      await shot(page, 'cookie-e2e-switch.png');
    }

    // C. Empty board fails, keeps old board and retry entry; retry succeeds.
    {
      await minimizeCenter(page);
      const emptyState = await reset(page, 'empty');
      await openBoard(page);
      await page.getByRole('button', { name: /人工接管验证|重新验证/ }).first().click();
      await waitWaiting(page);
      const dialog = await openCenter(page);
      const frame = await desktopFrame(dialog);
      await page.waitForTimeout(800);
      await clickCenter(frame, page);
      const failed = await waitVerification(page, 'javlibrary_top', 'monthly', ['failed']);
      evidence.checks.empty_failed_state = failed ? `${failed.state}:${failed.error_code}` : 'pending';
      const retryVisible = await waitFor(async () =>
        page.getByRole('button', { name: '重新验证' }).first().isVisible().catch(() => false), 12_000);
      evidence.checks.empty_retry_entry = Boolean(retryVisible);
      await page.getByText('OLD-001', { exact: true }).first().waitFor({ state: 'visible', timeout: 10_000 });
      evidence.checks.empty_old_board_visible = true;
      evidence.checks.empty_no_write = (await station(page)).snapshot_count === 0;
      await shot(page, 'cookie-e2e-empty-failed.png');

      // Retry against a normal station: new marker must render and old notice clear.
      await minimizeCenter(page);
      const normalState = await reset(page, 'normal');
      const retryButton = page.getByRole('button', { name: '重新验证' }).first();
      if (!(await clickAboveCenter(page, retryButton))) throw new Error('重新验证 button missing');
      await waitWaiting(page);
      const retryDialog = await openCenter(page);
      const retryFrame = await desktopFrame(retryDialog);
      await page.waitForTimeout(800);
      const retryStarted = nowMs();
      await clickCenter(retryFrame, page);
      const ok = await waitVerification(page, 'javlibrary_top', 'monthly', ['done']);
      evidence.checks.empty_retry_state = ok?.state || 'pending';
      const rendered = await safeWait(page.getByText(markerCode(normalState.marker), { exact: true })
        .first().waitFor({ state: 'visible', timeout: 15_000 }), 16_000);
      evidence.timings.retry_to_new_marker_ms = rendered === null ? null : nowMs() - retryStarted;
      evidence.checks.empty_retry_marker_visible = rendered !== null;
      const noticeCount = await page.locator('.verification-notice').count();
      const inlineCount = await page.locator('.rank-verification-inline').count();
      evidence.checks.empty_retry_notice_cleared = noticeCount === 0 && inlineCount === 0;
      await shot(page, 'cookie-e2e-retry.png');
    }

    evidence.checks.page_errors = pageErrors;
    evidence.outcome = Object.values(evidence.checks).every(value =>
      value === true || typeof value === 'string' || Array.isArray(value) || value === 0) ? 'passed' : 'failed';
    const required = [
      'cancel_waiting', 'cancel_button_visible', 'cancel_old_board_visible', 'cancel_retry_entry',
      'cancel_no_write', 'cancel_marker_absent', 'switch_waiting', 'switch_javdb_challenge',
      'switch_javdb_unpolluted', 'switch_javlibrary_marker_written',
      'switch_current_view_not_overwritten', 'empty_retry_entry', 'empty_old_board_visible',
      'empty_no_write', 'empty_retry_marker_visible', 'empty_retry_notice_cleared',
    ];
    const failed = required.filter(key => evidence.checks[key] !== true);
    evidence.failed_checks = failed;
    evidence.outcome = failed.length === 0 && evidence.checks.page_errors.length === 0
      && evidence.checks.cancel_terminal === 'cancelled'
      && String(evidence.checks.empty_failed_state || '').startsWith('failed:')
      && evidence.checks.empty_retry_state === 'done' ? 'passed' : 'failed';
    return evidence;
  } finally {
    await context.close();
    await browser.close();
  }
}

async function persist() {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await writeFile(path.join(shots, `cookie-e2e-${label}.json`), JSON.stringify(evidence, null, 2));
}

run().then(async ev => {
  await persist();
  console.log(JSON.stringify(ev, null, 2));
  if (ev.outcome !== 'passed') process.exitCode = 1;
}).catch(async error => {
  evidence.outcome = 'failed';
  evidence.error = String(error?.message || error).slice(0, 600);
  await persist().catch(() => {});
  console.log(JSON.stringify(evidence, null, 2));
  process.exitCode = 1;
});
