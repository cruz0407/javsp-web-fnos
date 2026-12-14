/**
 * 171-C isolated discovery manual-verification acceptance (cookie fixture).
 *
 * Runs against `tests/manual_acceptance_app.py` inside the application image:
 * the station is local, seeded with a distinguishable old JavLibrary board, and
 * only issues its same-site HttpOnly session cookie after an operator click in
 * the remote browser. The check starts from the real discovery UI, drives the
 * real manual-verification center/noVNC desktop, and records redacted six-step
 * evidence plus timings. It never logs Cookie values, tokens, or page bodies.
 *
 * Environment:
 *   ACCEPTANCE_URL     default http://127.0.0.1:8090
 *   ACCEPTANCE_SHOTS   optional screenshot/evidence directory
 *   COOKIE_E2E_LABEL   optional round label (e.g. cold-1 / warm-1)
 */
const assert = require('node:assert/strict');
const { mkdir, writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const base = (process.env.ACCEPTANCE_URL || 'http://127.0.0.1:8090').replace(/\/$/, '');
const shots = process.env.ACCEPTANCE_SHOTS;
const label = process.env.COOKIE_E2E_LABEL || '';
const admin = { username: 'accept-admin', password: 'accept-pass' };

const evidence = {
  fixture: 'isolated-local-cookie-station',
  label,
  real_site: false,
  redaction: 'no cookie values, tokens, or page bodies recorded',
  steps: [],
  timings: {},
  checks: {},
  fixture_events: [],
};

function nowMs() { return Date.now(); }

async function waitFor(check, timeoutMs = 30_000, interval = 100) {
  const end = nowMs() + timeoutMs;
  let last;
  while (nowMs() < end) {
    try {
      last = await check();
      if (last) return last;
    } catch (error) {
      last = error;
    }
    await new Promise(resolve => setTimeout(resolve, interval));
  }
  return null;
}

async function safeWait(promise, timeoutMs = 15_000) {
  const started = nowMs();
  let timer;
  try {
    await Promise.race([
      promise,
      new Promise((_, reject) => { timer = setTimeout(() => reject(new Error('timeout')), timeoutMs); }),
    ]);
    return nowMs() - started;
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
  }
}

async function json(request, url, options) {
  const response = await request.get(url, options);
  assert.equal(response.status(), 200, `GET ${url} -> ${response.status()}`);
  return response.json();
}

async function stationState(page) {
  return json(page.request, `${base}/__cookie/state`);
}

async function acceptState(page) {
  return json(page.request, `${base}/__accept/state`);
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
    const points = [];
    for (const y of [0.1, 0.3, 0.5, 0.7, 0.9]) {
      for (const x of [0.1, 0.3, 0.5, 0.7, 0.9]) {
        const data = context.getImageData(
          Math.min(canvas.width - 1, Math.floor(canvas.width * x)),
          Math.min(canvas.height - 1, Math.floor(canvas.height * y)), 1, 1).data;
        points.push([data[0], data[1], data[2]]);
      }
    }
    return points;
  }).catch(() => null);
}

async function desktopFrame(dialog) {
  const started = nowMs();
  const iframe = dialog.locator('iframe');
  await iframe.waitFor({ state: 'attached', timeout: 25_000 });
  const frame = dialog.frameLocator('iframe');
  await frame.locator('canvas').waitFor({ state: 'attached', timeout: 30_000 });
  let painted = null;
  for (let attempt = 0; attempt < 150; attempt++) {
    painted = await sampleCenter(frame);
    if (painted) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  return { frame, painted: Boolean(painted), ms: nowMs() - started };
}

async function clickDesktopCenter(frame, page) {
  const canvas = frame.locator('canvas');
  for (let attempt = 0; attempt < 40; attempt++) {
    const box = await canvas.boundingBox({ timeout: 1_000 }).catch(() => null);
    if (box && box.width > 50 && box.height > 50) {
      const started = nowMs();
      await canvas.click({ position: { x: box.width / 2, y: box.height / 2 }, timeout: 5_000 });
      return nowMs() - started;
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

function addStep(number, name, ok, detail) {
  evidence.steps.push({ step: number, name, ok: Boolean(ok), detail: detail || {} });
}

function markerCode(marker, rank) {
  return `R${marker}-${String(rank).padStart(3, '0')}`;
}

function hasMarker(items, marker) {
  if (!Array.isArray(items)) return false;
  return items.some(item => typeof item?.code === 'string' && item.code.startsWith(`R${marker}-`));
}

async function run() {
  await waitFor(async () => {
    const response = await fetch(`${base}/health`);
    return response.ok;
  }, 60_000, 500);
  const browser = await chromium.launch();
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', error => pageErrors.push(String(error).slice(0, 200)));
  try {
    const login = await page.request.post(`${base}/api/auth/login`, { data: admin });
    assert.equal(login.status(), 200, 'admin login');
    const reset = await page.request.post(`${base}/__cookie/scenario`,
      { data: { scenario: 'normal', reset: true } });
    assert.equal(reset.status(), 200, 'fixture reset');
    const marker = (await stationState(page)).marker;
    evidence.marker = marker;
    const newFirst = markerCode(marker, 1);
    const newPage2Last = markerCode(marker, 50);

    const t0 = nowMs();
    await page.goto(`${base}/next#/discover?source=javlibrary_top&period=monthly`,
      { waitUntil: 'domcontentloaded' });
    await page.locator('a.brand:visible').first().waitFor({ timeout: 15_000 });
    const oldVisible = await safeWait(page.getByText('OLD-001', { exact: true }).first()
      .waitFor({ state: 'visible', timeout: 20_000 }), 21_000);
    evidence.timings.explore_old_board_ms = oldVisible === null ? null : nowMs() - t0;
    evidence.checks.old_board_visible = oldVisible !== null;

    const verifyButton = page.getByRole('button', { name: '人工接管验证' }).first();
    const verifyVisible = await safeWait(verifyButton.waitFor({ state: 'visible', timeout: 10_000 }), 11_000);
    evidence.checks.verification_entry_visible = verifyVisible !== null;
    if (verifyVisible === null) throw new Error('verification entry not visible on seeded challenge board');
    await verifyButton.click();

    const waiting = await waitFor(async () => {
      const state = await acceptState(page);
      const row = (state.sessions || []).find(item => String(item.scope || '').startsWith('discovery:'));
      return row && row.status === 'waiting' ? row : null;
    }, 30_000, 200);
    evidence.checks.session_waiting = Boolean(waiting);
    const dialog = await openCenter(page);
    const desktop = await desktopFrame(dialog);
    evidence.timings.desktop_first_frame_ms = desktop.ms;
    evidence.checks.desktop_painted = desktop.painted;
    await shot(page, 'cookie-e2e-challenge.png');

    const beforeClick = await stationState(page);
    evidence.timings.clicks_before_operator = beforeClick.clicks;
    await page.waitForTimeout(1200); // first framebuffer after RFB handshake
    const manualClickAt = nowMs();
    evidence.timings.manual_click_at = manualClickAt;
    await clickDesktopCenter(desktop.frame, page);

    const clicked = await waitFor(async () => {
      const state = await stationState(page);
      return state.clicks >= 1 ? state : null;
    }, 15_000, 100);
    addStep(1, '人工完成', Boolean(clicked), {
      clicks: clicked ? clicked.clicks : 0,
      accept_ms: clicked ? nowMs() - manualClickAt : null,
    });

    const validRequest = await waitFor(async () => {
      const state = await stationState(page);
      const ev = (state.events || []).find(event => event.cookie_state === 'valid'
        && event.status === 200 && event.note === 'board');
      return ev ? state : null;
    }, 15_000, 100);
    const page1Valid = Boolean(validRequest && (validRequest.events || []).some(
      event => event.page === 1 && event.cookie_state === 'valid' && event.status === 200 && event.note === 'board'));
    evidence.checks.page1_valid_request = page1Valid;
    addStep(2, '测试站确认同一浏览器后续请求带有效会话', page1Valid, {
      page1_valid: page1Valid,
      valid_request_ms: validRequest ? nowMs() - manualClickAt : null,
    });

    const terminal = await waitFor(async () => {
      const state = await acceptState(page);
      const row = (state.verification || [])
        .filter(item => item.source === 'javlibrary_top' && item.period === 'monthly').at(-1);
      return row && ['done', 'failed', 'expired', 'cancelled'].includes(row.state) ? row : null;
    }, 40_000, 250);
    evidence.timings.verification_done_ms = terminal ? nowMs() - manualClickAt : null;
    evidence.checks.verification_state = terminal ? terminal.state : 'pending';
    if (terminal?.error_code || terminal?.error) {
      evidence.checks.verification_error_code = terminal.error_code || '';
      evidence.checks.verification_error = terminal.error || '';
    }
    const stationAfter = await stationState(page);
    evidence.fixture_events = (stationAfter.events || []).map(event => ({
      page: event.page, cookie_state: event.cookie_state, status: event.status, note: event.note,
    }));
    const page1Board = (stationAfter.events || []).some(event =>
      event.page === 1 && event.cookie_state === 'valid' && event.status === 200 && event.note === 'board');
    const page2Valid = (stationAfter.events || []).some(event =>
      event.page === 2 && event.cookie_state === 'valid' && event.status === 200 && event.note === 'board');
    const page3Ended = (stationAfter.events || []).some(event =>
      event.page === 3 && event.cookie_state === 'valid' && event.status === 200 && event.note === 'end');
    evidence.checks.page2_valid_request = page2Valid;
    evidence.checks.page3_end_request = page3Ended;
    evidence.checks.complete_board_50 = stationAfter.complete_count === 50
      && (stationAfter.snapshot_count || 0) === 0
      && (stationAfter.complete_first || '').startsWith(`R${marker}-`);

    addStep(3, '原榜单响应有效', page1Board && terminal?.state === 'done', {
      page1_board_200: page1Board,
      verification_state: terminal?.state || 'pending',
    });

    const wroteMarker = (stationAfter.snapshot_first || '').startsWith(`R${marker}-`)
      || (stationAfter.complete_first || '').startsWith(`R${marker}-`);
    addStep(4, '解析并写入本轮数据', wroteMarker, {
      snapshot_count: stationAfter.snapshot_count,
      snapshot_scope: stationAfter.snapshot_scope,
      snapshot_marker: (stationAfter.snapshot_first || '').startsWith(`R${marker}-`),
      complete_count: stationAfter.complete_count,
      complete_marker: (stationAfter.complete_first || '').startsWith(`R${marker}-`),
    });

    const normal = await json(page.request,
      `${base}/api/discovery/rankings?source=javlibrary_top&period=monthly`);
    const firstPage = await json(page.request,
      `${base}/api/discovery/rankings/first-page?source=javlibrary_top&period=monthly`);
    const snapshot = firstPage.snapshot || null;
    const complete = firstPage.complete || null;
    const normalMarker = hasMarker(normal.items, marker);
    const snapshotMarker = hasMarker(snapshot?.items, marker);
    const completeMarker = hasMarker(complete?.items, marker);
    const completeItems = complete?.items || [];
    const normalItems = normal.items || [];
    evidence.checks.complete_board_codes = completeItems.length === 50
      && completeItems[0]?.code === markerCode(marker, 1)
      && completeItems[49]?.code === markerCode(marker, 50)
      && normalItems.length === 50
      && normalItems[0]?.code === markerCode(marker, 1)
      && normalItems[49]?.code === markerCode(marker, 50);
    evidence.checks.discovery_api = {
      normal_items: (normal.items || []).length,
      normal_marker: normalMarker,
      normal_error_code: normal.error_code || '',
      normal_stale: Boolean(normal.stale),
      normal_import_origin: normal.import_origin || '',
      snapshot_items: (snapshot?.items || []).length,
      snapshot_marker: snapshotMarker,
      snapshot_scope: snapshot?.import_scope || '',
      complete_items: (complete?.items || []).length,
      complete_marker: completeMarker,
      complete_error_code: complete?.error_code || '',
    };
    addStep(5, '发现 API 返回对应版本', normalMarker && !normal.error_code, {
      normal_marker: normalMarker,
      normal_error_code: normal.error_code || '',
      normal_items: (normal.items || []).length,
      first_page_snapshot_marker: snapshotMarker,
      first_page_complete_marker: completeMarker,
    });

    const domPresent = await safeWait(page.getByText(newFirst, { exact: true }).first()
      .waitFor({ state: 'visible', timeout: 15_000 }), 16_000);
    evidence.timings.manual_click_to_new_marker_ms = domPresent === null ? null : nowMs() - manualClickAt;
    evidence.checks.new_marker_visible = domPresent !== null;
    const page2DomPresent = await safeWait(page.getByText(newPage2Last, { exact: true }).first()
      .waitFor({ state: 'visible', timeout: 3_000 }), 4_000);
    evidence.checks.page2_item_visible = page2DomPresent !== null;
    const successPresent = await safeWait(page.locator('.rank-verification-success').first()
      .waitFor({ state: 'visible', timeout: 10_000 }), 11_000);
    const noticeCount = await page.locator('.verification-notice').count();
    const inlineCount = await page.locator('.rank-verification-inline').count();
    evidence.checks.rank_verification_success = successPresent !== null;
    evidence.checks.verification_notice_cleared = noticeCount === 0 && inlineCount === 0;
    addStep(6, '前端列表渲染本轮标记', domPresent !== null && page2DomPresent !== null
      && noticeCount === 0 && inlineCount === 0, {
      marker_visible: domPresent !== null,
      page2_item_visible: page2DomPresent !== null,
      notice_count: noticeCount,
      inline_count: inlineCount,
      success_visible: successPresent !== null,
    });
    await shot(page, 'cookie-e2e-after-verification.png');

    // Complete-board closure: both pages (and the empty page 3 terminator) were
    // fetched with the same valid session, and the API/DOM reflect the full 50.
    evidence.checks.full_two_page_closure = page2Valid && page3Ended && completeMarker
      && completeItems.length === 50 && page2DomPresent !== null;

    // The fixture's HttpOnly session cookie lives in the container browser;
    // neither the read API, the state snapshots nor the evidence may expose
    // its value, cookie headers, or raw challenge/board bodies.
    const stationSerialized = JSON.stringify(stationAfter);
    const acceptSerialized = JSON.stringify(await acceptState(page));
    const apiSerialized = JSON.stringify({ normal, firstPage });
    const evidenceSnapshot = JSON.stringify(evidence);
    const forbidden = ['jv_round_session', 'set-cookie', 'cookie-accept',
      'videothumblist', 'just a moment'];
    evidence.checks.http_only_same_site_cookie = stationAfter.sessions_issued >= 1
      && (stationAfter.events || []).some(event => event.cookie_state === 'valid' && event.status === 200);
    evidence.checks.cookie_not_leaked = forbidden.every(token =>
      !stationSerialized.toLowerCase().includes(token)
      && !acceptSerialized.toLowerCase().includes(token)
      && !apiSerialized.toLowerCase().includes(token)
      && !evidenceSnapshot.toLowerCase().includes(token));
    evidence.checks.accept_state_redacted = !acceptSerialized.toLowerCase().includes('"token"')
      && !acceptSerialized.toLowerCase().includes('authorization');

    // Warm reload of the discovery page must keep showing this round's marker.
    try {
      const reloadStarted = nowMs();
      await page.reload({ waitUntil: 'domcontentloaded' });
      await page.locator('a.brand:visible').first().waitFor({ timeout: 10_000 });
      const reloadSeen = await safeWait(page.getByText(newMarkerText(marker), { timeout: 12_000 })
        .first().waitFor({ state: 'visible', timeout: 12_000 }), 13_000);
      evidence.timings.warm_reload_marker_ms = reloadSeen === null ? null : nowMs() - reloadStarted;
      evidence.checks.warm_reload_marker = reloadSeen !== null;
    } catch (error) {
      evidence.checks.warm_reload_marker = false;
      evidence.checks.warm_reload_error = String(error?.message || error).slice(0, 200);
    }

    // Keep the dialog out of the way for the post-verification refresh check.
    try {
      const minimize = page.getByRole('button', { name: '最小化' }).first();
      if (await minimize.isVisible().catch(() => false)) await minimize.click();
      const updateButton = page.getByRole('button', { name: /更新榜单/ }).first();
      let refreshStatus = null;
      if (await updateButton.isVisible().catch(() => false)) {
        const responseReady = page.waitForResponse(response =>
          response.url().includes('/api/discovery/rankings?')
          && response.url().includes('refresh=true'), { timeout: 15_000 }).catch(() => null);
        await updateButton.click({ timeout: 5_000 });
        const response = await responseReady;
        refreshStatus = response ? response.status() : null;
      }
      const afterRefresh = await stationState(page);
      const refreshSeen = await safeWait(page.getByText(newMarkerText(marker)).first()
        .waitFor({ state: 'visible', timeout: 8_000 }), 9_000);
      evidence.checks.after_verification_refresh_marker = refreshSeen !== null;
      evidence.checks.after_verification_refresh_completed = refreshStatus === 200;
      evidence.checks.after_verification_refresh_events =
        (afterRefresh.events || []).slice(-4).map(event => ({
          page: event.page, cookie_state: event.cookie_state, status: event.status, note: event.note,
        }));
    } catch (error) {
      evidence.checks.after_verification_refresh_marker = false;
      evidence.checks.after_verification_refresh_error = String(error?.message || error).slice(0, 200);
    }
    await shot(page, 'cookie-e2e-refreshed.png');

    evidence.checks.page_errors = pageErrors;
    const firstBroken = evidence.steps.find(step => !step.ok);
    evidence.first_breakpoint = firstBroken ? { step: firstBroken.step, name: firstBroken.name,
      detail: firstBroken.detail } : null;
    evidence.all_six_steps = !firstBroken;
    const fullSuccess = !firstBroken
      && evidence.checks.verification_state === 'done'
      && !evidence.checks.verification_error_code
      && evidence.checks.page1_valid_request === true
      && evidence.checks.page2_valid_request === true
      && evidence.checks.page3_end_request === true
      && evidence.checks.complete_board_50 === true
      && evidence.checks.complete_board_codes === true
      && evidence.checks.discovery_api.complete_items === 50
      && evidence.checks.discovery_api.normal_items === 50
      && evidence.checks.discovery_api.normal_marker === true
      && evidence.checks.discovery_api.complete_marker === true
      && !evidence.checks.discovery_api.normal_error_code
      && evidence.checks.full_two_page_closure === true
      && evidence.checks.rank_verification_success === true
      && evidence.checks.verification_notice_cleared === true
      && evidence.checks.warm_reload_marker === true
      && evidence.checks.after_verification_refresh_marker === true
      && evidence.checks.after_verification_refresh_completed === true
      && evidence.checks.http_only_same_site_cookie === true
      && evidence.checks.cookie_not_leaked === true
      && evidence.checks.accept_state_redacted === true
      && evidence.checks.page_errors.length === 0;
    evidence.outcome = fullSuccess ? 'passed' : 'failed';
    return { evidence, fullSuccess };
  } finally {
    await context.close();
    await browser.close();
  }
}

function newMarkerText(marker) {
  return new RegExp(`R${marker}-\\d{3}`);
}

async function persist() {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await writeFile(path.join(shots, `cookie-e2e-${label || 'run'}.json`),
    JSON.stringify(evidence, null, 2));
}

run().then(async ({ evidence, fullSuccess }) => {
  await persist();
  console.log(JSON.stringify(evidence, null, 2));
  if (!fullSuccess) process.exitCode = 1;
}).catch(async error => {
  evidence.outcome = 'failed';
  evidence.error = String(error?.message || error).slice(0, 600);
  await persist().catch(() => {});
  console.log(JSON.stringify(evidence, null, 2));
  process.exitCode = 1;
});
