/**
 * Real-container check for #171-R:
 * opening-stage no-control verification page -> viewer visible and painted ->
 * desktop disconnect/reconnect without DELETE -> site stall reason and old
 * board preserved -> retry -> manual completion auto-refresh, reload, refresh
 * and two-page closure. Evidence only contains timings, booleans, counts,
 * error codes and neutral fixture markers; no page bodies or credentials.
 */
const assert = require('node:assert/strict');
const { mkdir, writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const base = (process.env.ACCEPTANCE_URL || 'http://127.0.0.1:8090').replace(/\/$/, '');
const shots = process.env.ACCEPTANCE_SHOTS;
const outputPath = process.env.OPENING_STALL_EVIDENCE;
const admin = { username: 'accept-admin', password: 'accept-pass' };

const evidence = {
  fixture: 'isolated-local-cookie-station',
  redaction: 'no cookie values, tokens, page bodies, titles or request ids recorded',
  timings: {},
  checks: {},
  phase_transitions: [],
  station_events: [],
  socket_events: [],
};

const nowMs = () => Date.now();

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

async function acceptState(page) {
  const response = await page.request.get(`${base}/__accept/state`);
  assert.equal(response.status(), 200, 'acceptance state');
  return response.json();
}

async function stationState(page) {
  const response = await page.request.get(`${base}/__cookie/state`);
  assert.equal(response.status(), 200, 'fixture state');
  return response.json();
}

async function resetScenario(page, scenario) {
  const response = await page.request.post(`${base}/__cookie/scenario`,
    { data: { scenario, reset: true } });
  assert.equal(response.status(), 200, `fixture scenario ${scenario}`);
  return response.json();
}

async function shot(page, name) {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, name), animations: 'disabled' }).catch(() => {});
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
      await page.waitForTimeout(120);
      continue;
    }
    const badge = page.locator('.manual-verification-badge');
    if (await badge.isVisible().catch(() => false)) {
      await badge.click({ timeout: 2_000 }).catch(() => {});
    }
    await page.waitForTimeout(120);
  }
  throw new Error('manual verification center did not open');
}

async function waitPainted(frame, timeoutMs = 25_000) {
  const started = nowMs();
  let painted = false;
  while (nowMs() - started < timeoutMs) {
    const sample = await sampleCenter(frame);
    if (sample && sample.some(([red, green, blue]) => red || green || blue)) {
      painted = true;
      break;
    }
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  return { painted, ms: nowMs() - started };
}

async function waitDesktopPainted(dialog) {
  const started = nowMs();
  const iframe = dialog.locator('iframe');
  await iframe.waitFor({ state: 'attached', timeout: 25_000 });
  const mountedMs = nowMs() - started;
  const frame = dialog.frameLocator('iframe');
  await frame.locator('canvas').waitFor({ state: 'attached', timeout: 30_000 });
  const canvasMs = nowMs() - started;
  const painted = await waitPainted(frame);
  return { frame, mountedMs, canvasMs, paintedMs: painted.ms, painted: painted.painted, totalMs: nowMs() - started };
}

async function clickCenter(frame, page) {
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

function markerCode(marker, rank) {
  return `R${marker}-${String(rank).padStart(3, '0')}`;
}

async function main() {
  const health = await waitFor(async () => {
    const response = await fetch(`${base}/health`).catch(() => null);
    return response && response.ok ? response : null;
  }, 90_000, 500);
  assert.ok(health, 'acceptance server health');
  const browser = await chromium.launch();
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await context.newPage();
  page.setDefaultTimeout(20_000);
  const pageErrors = [];
  const deleteCalls = [];
  const sockets = [];
  page.on('pageerror', error => pageErrors.push(String(error).slice(0, 160)));
  page.on('request', request => {
    if (request.method() === 'DELETE' && request.url().includes('/api/manual-browser/')) {
      deleteCalls.push({ at_ms: nowMs() });
    }
  });
  page.on('websocket', socket => {
    const url = socket.url();
    const record = {
      desktop: url.includes('/api/manual-browser/') && url.endsWith('/desktop'),
      frames: 0, closed: false, at_ms: nowMs(),
    };
    sockets.push(record);
    socket.on('framereceived', () => {
      record.frames += 1;
      if (record.frames === 1) record.first_frame_at_ms = nowMs();
    });
    socket.on('close', () => { record.closed = true; });
  });

  try {
    assert.equal((await page.request.post(`${base}/api/auth/login`, { data: admin })).status(), 200, 'admin login');
    const firstScenario = await resetScenario(page, 'stall_no_control');
    evidence.checks.fixture_marker_round_1 = typeof firstScenario.marker === 'string'
      && firstScenario.marker.length >= 4;

    await page.goto(`${base}/next#/discover?source=javlibrary_top&period=monthly`,
      { waitUntil: 'domcontentloaded' });
    await page.locator('a.brand:visible').first().waitFor({ timeout: 15_000 });
    await page.getByText('OLD-001', { exact: true }).first().waitFor({ state: 'visible', timeout: 20_000 });
    const verifyButton = page.getByRole('button', { name: '人工接管验证' }).first();
    await verifyButton.waitFor({ state: 'visible', timeout: 10_000 });
    const t0 = nowMs();
    evidence.timings.t0_verify_click = 0;
    await verifyButton.click();

    let lastTransition = '';
    let openingArchived = false;
    let viewer = null;
    let failureDetected = false;
    let reconnect = null;

    const opening = await waitFor(async () => {
      const state = await acceptState(page);
      const row = (state.sessions || []).find(item => String(item.scope || '').startsWith('discovery:')
        && !['ended', 'failed'].includes(item.phase));
      if (row) {
        const key = `${row.phase}:${row.viewable}:${row.needs_interaction}:${row.status}`;
        if (key !== lastTransition) {
          lastTransition = key;
          evidence.phase_transitions.push({
            at_ms: nowMs() - t0,
            phase: row.phase,
            viewable: Boolean(row.viewable),
            needs_interaction: Boolean(row.needs_interaction),
          });
        }
        if (row.phase === 'opening' && row.viewable === true) return row;
      }
      return null;
    }, 30_000, 80);
    assert.ok(opening, 'opening session becomes viewable');
    evidence.timings.opening_viewable_ms = nowMs() - t0;
    evidence.checks.opening_needs_interaction = opening.needs_interaction === false;
    const openNoticeButton = page.getByRole('button', { name: '在验证中心打开' }).first();
    const noticeButtonVisible = await waitFor(async () =>
      await openNoticeButton.isVisible().catch(() => false), 10_000, 100);
    evidence.checks.discovery_opening_center_entry = Boolean(noticeButtonVisible);
    assert.ok(noticeButtonVisible, 'discovery exposes the center entry while opening');
    await openNoticeButton.click();
    const dialog = await openCenter(page);
    const tViewer = nowMs();
    viewer = await waitDesktopPainted(dialog);
    evidence.timings.viewer_first_frame_ms = nowMs() - t0;
    evidence.timings.viewer_mount_ms = viewer.mountedMs;
    evidence.timings.viewer_canvas_ms = viewer.canvasMs;
    evidence.timings.viewer_paint_after_canvas_ms = viewer.paintedMs;
    evidence.checks.viewer_first_frame_painted = viewer.painted;
    assert.ok(viewer.painted, 'real noVNC canvas paints pixels during opening');
    const desktopSockets = sockets.filter(record => record.desktop);
    evidence.checks.desktop_ws_established = desktopSockets.length >= 1;
    evidence.checks.desktop_ws_received_frames = desktopSockets.some(record => record.frames > 0);
    evidence.checks.session_still_opening_viewable = (await acceptState(page)).sessions.some(row =>
      String(row.scope || '').startsWith('discovery:') && row.phase === 'opening' && row.viewable === true);
    await shot(page, 'opening-stall-first-frame.png');

    // Active desktop disconnect: close the live viewer socket; the frontend must
    // show a distinct desktop failure and keep the session alive for reconnect.
    const dropResponse = await page.request.post(`${base}/__accept/desktop/drop`);
    assert.equal(dropResponse.status(), 200, 'drop desktop websocket');
    const tDrop = nowMs();
    await page.locator('.manual-verification-desktop-failure[data-desktop-state="failed"]')
      .waitFor({ state: 'visible', timeout: 15_000 });
    failureDetected = true;
    evidence.timings.desktop_failure_detected_ms = nowMs() - tDrop;
    evidence.checks.desktop_failure_shown = failureDetected;
    evidence.checks.desktop_failure_not_cancel = deleteCalls.length === 0;
    const failedState = await acceptState(page);
    evidence.checks.session_active_after_desktop_drop = (failedState.sessions || []).some(row =>
      String(row.scope || '').startsWith('discovery:') && !['ended', 'failed'].includes(row.phase)
      && row.viewable === true);
    assert.deepEqual(deleteCalls, [], 'desktop failure must not DELETE the session');
    await shot(page, 'opening-stall-desktop-failed.png');

    const tReconnect = nowMs();
    await page.getByRole('button', { name: '重连桌面' }).click();
    reconnect = await waitDesktopPainted(dialog);
    evidence.timings.reconnect_first_frame_ms = nowMs() - tReconnect;
    evidence.checks.reconnect_first_frame_painted = reconnect.painted;
    evidence.checks.reconnect_new_socket = sockets.filter(record => record.desktop).length >= 2;
    assert.ok(reconnect.painted, 'reconnect restores a real painted frame');
    assert.deepEqual(deleteCalls, [], 'reconnect never DELETEs the session');

    // A no-control page that never progresses stays silent while opening and
    // only then enters manual waiting (B: prompt only on real stall).
    const stalled = await waitFor(async () => {
      const state = await acceptState(page);
      const session = (state.sessions || []).find(row => String(row.scope || '').startsWith('discovery:')
        && row.phase === 'waiting' && row.needs_interaction === true);
      return session || null;
    }, 35_000, 150);
    assert.ok(stalled, 'no-control opening page hands over to manual waiting');
    evidence.timings.stall_terminal_ms = nowMs() - t0;
    evidence.timings.stall_after_first_frame_ms = evidence.timings.stall_terminal_ms - evidence.timings.viewer_first_frame_ms;
    evidence.checks.stall_manual_waiting = stalled.needs_interaction === true && stalled.viewable === true;
    evidence.checks.stall_error_code = 'manual';
    evidence.checks.stall_session_reason = '';
    evidence.checks.stall_reason_visible = await page.getByRole('button', { name: '跳过此来源' })
      .first().isVisible().catch(() => false);
    assert.equal(evidence.checks.stall_manual_waiting, true);
    assert.equal(evidence.checks.stall_reason_visible, true);
    await page.getByRole('button', { name: '跳过此来源' }).first().click();
    await page.getByRole('button', { name: '确认跳过' }).first().click();
    const terminal = await waitFor(async () => {
      const state = await acceptState(page);
      const verification = (state.verification || [])
        .filter(item => item.source === 'javlibrary_top' && item.period === 'monthly').at(-1);
      const session = (state.sessions || []).find(row => String(row.scope || '').startsWith('discovery:')
        && ['ended', 'failed'].includes(row.phase));
      return verification && verification.state === 'cancelled' ? { verification, session } : null;
    }, 20_000, 150);
    assert.ok(terminal, 'skipping the stalled fallback ends the verification');
    evidence.checks.stall_error_code = terminal.verification.error_code || '';
    evidence.checks.stall_session_reason = terminal.session?.terminal_reason || '';
    evidence.checks.old_board_kept_after_stall = await page.getByText('OLD-001', { exact: true })
      .first().isVisible().catch(() => false);
    evidence.checks.retry_entry_visible = await page.getByRole('button', { name: '重新验证' })
      .first().isVisible().catch(() => false);
    evidence.checks.no_false_success_after_stall =
      (await page.locator('.rank-verification-success').count()) === 0;
    assert.equal(evidence.checks.old_board_kept_after_stall, true);
    assert.equal(evidence.checks.retry_entry_visible, true);
    assert.equal(evidence.checks.no_false_success_after_stall, true);
    await shot(page, 'opening-stall-failed.png');

    // Retry against the interactive fixture: operator click inside real noVNC
    // must auto-render the new round without reload or another click.
    const minimize = page.getByRole('button', { name: '最小化' }).first();
    if (await minimize.isVisible().catch(() => false)) await minimize.click();
    const secondScenario = await resetScenario(page, 'normal');
    const marker2 = secondScenario.marker;
    const newFirst = markerCode(marker2, 1);
    const newPage2Last = markerCode(marker2, 50);
    const tRetry = nowMs();
    await page.getByRole('button', { name: '重新验证' }).first().click();
    const waiting = await waitFor(async () => {
      const state = await acceptState(page);
      const row = (state.sessions || []).find(item => String(item.scope || '').startsWith('discovery:')
        && item.scope && item.phase === 'waiting' && item.needs_interaction === true);
      return row || null;
    }, 30_000, 100);
    assert.ok(waiting, 'retry session reaches waiting');
    evidence.timings.retry_waiting_ms = nowMs() - tRetry;
    await page.getByText('验证窗口已就绪').first().waitFor({ timeout: 15_000 });
    const retryDialog = await openCenter(page);
    const retryViewer = await waitDesktopPainted(retryDialog);
    evidence.timings.retry_viewer_first_frame_ms = nowMs() - tRetry;
    evidence.checks.retry_viewer_painted = retryViewer.painted;
    assert.ok(retryViewer.painted, 'interactive retry viewer painted');
    await page.waitForTimeout(1000);
    const clickStarted = nowMs();
    await clickCenter(retryViewer.frame, page);
    const clicked = await waitFor(async () => {
      const state = await stationState(page);
      return state.clicks >= 1 ? state : null;
    }, 15_000, 100);
    assert.ok(clicked, 'operator click accepted by fixture station');
    evidence.checks.manual_click_count = clicked.clicks;
    const done = await waitFor(async () => {
      const state = await acceptState(page);
      const row = (state.verification || [])
        .filter(item => item.source === 'javlibrary_top' && item.period === 'monthly').at(-1);
      return row && ['done', 'failed', 'expired', 'cancelled'].includes(row.state) ? row : null;
    }, 40_000, 150);
    const markerVisible = await waitFor(async () =>
      await page.getByText(newFirst, { exact: true }).first().isVisible().catch(() => false), 15_000, 100);
    evidence.timings.retry_manual_click_to_marker_ms = markerVisible ? nowMs() - clickStarted : null;
    evidence.checks.retry_done = done?.state === 'done' && !done?.error_code;
    evidence.checks.retry_marker_rendered_without_reload = Boolean(markerVisible);
    await page.getByText(newFirst, { exact: true }).first().waitFor({ state: 'visible', timeout: 10_000 });
    const page2Visible = await waitFor(async () =>
      await page.getByText(newPage2Last, { exact: true }).first().isVisible().catch(() => false), 5_000, 100);
    evidence.checks.page2_item_rendered = Boolean(page2Visible);
    evidence.checks.success_after_render = (await page.locator('.rank-verification-success').count()) === 0;
    evidence.checks.notice_cleared = (await page.locator('.verification-notice').count()) === 0
      && (await page.locator('.rank-verification-inline').count()) === 0;
    assert.equal(evidence.checks.retry_done, true);
    assert.equal(evidence.checks.retry_marker_rendered_without_reload, true);
    assert.equal(evidence.checks.notice_cleared, true);
    await shot(page, 'opening-stall-retry-recovered.png');

    const stationAfter = await stationState(page);
    evidence.station_events = (stationAfter.events || []).map(event => ({
      page: event.page, cookie_state: event.cookie_state, status: event.status, note: event.note,
    }));
    evidence.checks.page1_valid_request = (stationAfter.events || []).some(event =>
      event.page === 1 && event.cookie_state === 'valid' && event.status === 200 && event.note === 'board');
    evidence.checks.page2_valid_request = (stationAfter.events || []).some(event =>
      event.page === 2 && event.cookie_state === 'valid' && event.status === 200 && event.note === 'board');
    evidence.checks.page3_end_request = (stationAfter.events || []).some(event =>
      event.page === 3 && event.cookie_state === 'valid' && event.status === 200 && event.note === 'end');
    evidence.checks.complete_board_50 = stationAfter.complete_count === 50
      && (stationAfter.complete_first || '').startsWith(`R${marker2}-`);

    // Reload and explicit refresh stay on this round's marker.
    try {
      const reloadStarted = nowMs();
      await page.reload({ waitUntil: 'domcontentloaded' });
      await page.locator('a.brand:visible').first().waitFor({ timeout: 10_000 });
      const reloadSeen = await waitFor(async () =>
        await page.getByText(newFirst, { exact: true }).first().isVisible().catch(() => false), 12_000, 100);
      evidence.timings.reload_marker_ms = reloadSeen ? nowMs() - reloadStarted : null;
      evidence.checks.reload_keeps_marker = Boolean(reloadSeen);
    } catch (error) {
      evidence.checks.reload_keeps_marker = false;
    }
    try {
      const updateButton = page.getByRole('button', { name: /更新榜单/ }).first();
      if (await updateButton.isVisible().catch(() => false)) {
        const responseReady = page.waitForResponse(response =>
          response.url().includes('/api/discovery/rankings?')
          && response.url().includes('refresh=true'), { timeout: 15_000 }).catch(() => null);
        await updateButton.click({ timeout: 5_000 });
        const response = await responseReady;
        evidence.checks.refresh_status = response ? response.status() : null;
      }
      evidence.checks.refresh_keeps_marker = await page.getByText(newFirst, { exact: true })
        .first().isVisible().catch(() => false);
    } catch (error) {
      evidence.checks.refresh_keeps_marker = false;
    }

    const released = await waitFor(async () => {
      const state = await acceptState(page);
      return (state.sessions || []).every(row => !String(row.scope || '').startsWith('discovery:')
        || ['ended', 'failed'].includes(row.phase));
    }, 15_000, 150);
    evidence.checks.terminal_releases_desktop = Boolean(released);
    evidence.checks.page_errors = pageErrors;
    evidence.checks.delete_calls = deleteCalls.length;
    evidence.socket_events = sockets.map((record, index) => ({
      index, desktop: record.desktop, frames: record.frames, closed: record.closed,
      connected_at_ms: record.at_ms - t0,
      first_frame_at_ms: record.first_frame_at_ms ? record.first_frame_at_ms - t0 : null,
    }));

    const required = [
      'opening_needs_interaction', 'discovery_opening_center_entry', 'viewer_first_frame_painted',
      'desktop_ws_established', 'desktop_ws_received_frames', 'session_still_opening_viewable',
      'desktop_failure_shown', 'desktop_failure_not_cancel', 'session_active_after_desktop_drop',
      'reconnect_first_frame_painted', 'reconnect_new_socket', 'stall_reason_visible',
      'old_board_kept_after_stall', 'retry_entry_visible', 'no_false_success_after_stall',
      'retry_viewer_painted', 'retry_done', 'retry_marker_rendered_without_reload',
      'success_after_render', 'notice_cleared', 'page1_valid_request', 'page2_valid_request',
      'page3_end_request', 'complete_board_50', 'reload_keeps_marker', 'refresh_keeps_marker',
      'terminal_releases_desktop',
    ];
    const failed = required.filter(key => evidence.checks[key] !== true);
    evidence.failed_checks = failed;
    evidence.outcome = failed.length === 0
      && evidence.checks.delete_calls === 0
      && evidence.checks.page_errors.length === 0 ? 'passed' : 'failed';
    if (outputPath) {
      await mkdir(path.dirname(outputPath), { recursive: true });
      await writeFile(outputPath, JSON.stringify(evidence, null, 2) + '\n');
    }
    console.log(JSON.stringify({
      outcome: evidence.outcome,
      failed_checks: failed,
      timings: evidence.timings,
      stall_error_code: evidence.checks.stall_error_code,
      stall_session_reason: evidence.checks.stall_session_reason,
      delete_calls: evidence.checks.delete_calls,
      phase_transitions: evidence.phase_transitions,
      socket_events: evidence.socket_events,
    }, null, 2));
    if (evidence.outcome !== 'passed') process.exitCode = 1;
  } finally {
    await context.close();
    await browser.close();
  }
}

main().catch(async error => {
  evidence.outcome = 'failed';
  evidence.error = String(error?.message || error).slice(0, 500);
  if (outputPath) {
    try {
      await mkdir(path.dirname(outputPath), { recursive: true });
      await writeFile(outputPath, JSON.stringify(evidence, null, 2) + '\n');
    } catch {}
  }
  console.log(JSON.stringify({ outcome: evidence.outcome, error: evidence.error,
    failed_checks: evidence.failed_checks || [], checks: evidence.checks }, null, 2));
  process.exitCode = 1;
});