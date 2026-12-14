/**
 * Real-desktop acceptance for the manual verification wiring.
 *
 * Runs against `tests/manual_acceptance_app.py` inside the application image:
 * Chromium, Xvfb, x11vnc and noVNC are the container's own components, and the
 * remote page is a controllable local challenge fixture. The operator solves
 * that challenge by clicking inside the noVNC canvas through Playwright, so the
 * proof is a real desktop interaction, not a mocked browser.
 *
 * Environment:
 *   ACCEPTANCE_URL        default http://127.0.0.1:8090
 *   ACCEPTANCE_SHOTS      optional screenshot directory
 */
const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { mkdir, writeFile } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const base = (process.env.ACCEPTANCE_URL || 'http://127.0.0.1:8090').replace(/\/$/, '');
const shots = process.env.ACCEPTANCE_SHOTS;
const container = process.env.ACCEPTANCE_CONTAINER;
const desktopTimings = [];

const socketLog = [];
const admin = { username: 'accept-admin', password: 'accept-pass' };
const operator = { username: 'accept-operator', password: 'accept-pass' };

async function waitFor(check, label, timeout = 60_000, interval = 250) {
  const end = Date.now() + timeout;
  let last;
  while (Date.now() < end) {
    try {
      last = await check();
      if (last) return last;
    } catch (error) {
      last = error;
    }
    await new Promise(resolve => setTimeout(resolve, interval));
  }
  throw Error(`${label} timed out (last: ${last instanceof Error ? last.message : JSON.stringify(last)})`);
}

async function session(page) {
  const response = await page.request.post(`${base}/api/auth/login`, { data: admin });
  assert.equal(response.status(), 200, 'admin login');
}

async function openApp(page) {
  await page.goto(`${base}/next#/discover`, { waitUntil: 'domcontentloaded' });
  // The shell renders one brand per breakpoint (sidebar / mobile header); only
  // one of them is visible at any width, and .first() can be the hidden one.
  await page.locator('a.brand:visible').first().waitFor();
}

async function state(page) {
  const response = await page.request.get(`${base}/__accept/state`);
  assert.equal(response.status(), 200, 'acceptance state');
  return response.json();
}

async function shot(page, name) {
  if (!shots) return;
  await mkdir(shots, { recursive: true });
  await page.screenshot({ path: path.join(shots, name), animations: 'disabled' });
}

async function copyTask(page, code, source = 'challengefix', timeout = 35) {
  const response = await page.request.post(`${base}/__accept/copy`, { data: { code, source, timeout } });
  assert.equal(response.status(), 200, `copy task ${code}`);
  return (await response.json()).task_id;
}

async function taskRecord(page, id) {
  const response = await page.request.get(`${base}/__accept/task/${encodeURIComponent(id)}`);
  assert.equal(response.status(), 200, 'fixture task');
  return response.json();
}

async function waitTerminal(page, id, timeout = 75_000) {
  try {
    return await waitFor(async () => {
      const record = await taskRecord(page, id);
      return ['succeeded', 'failed', 'cancelled'].includes(record.status) ? record : null;
    }, `task ${id} terminal`, timeout);
  } catch (error) {
    const record = await taskRecord(page, id).catch(reason => ({ error: String(reason) }));
    const stacks = await page.request.get(`${base}/__accept/stacks`)
      .then(response => response.json()).catch(reason => ({ error: String(reason) }));
    throw Error(`${error.message}: ${JSON.stringify(record).slice(0, 600)} stacks: ${JSON.stringify(stacks).slice(0, 3000)}`);
  }
}

async function ignoreTerminalSessions(context) {
  // B1 returns redacted ended/failed rows for 60s; consumers must ignore them
  // when rendering active sessions. This branch predates the F frontend update.
  await context.route('**/api/manual-browser', async route => {
    if (route.request().method() !== 'GET') return route.continue();
    const response = await route.fetch();
    const payload = await response.json();
    payload.sessions = (payload.sessions || []).filter(row =>
      !['ended', 'failed'].includes(row.phase) && !['ended', 'failed'].includes(row.status));
    await route.fulfill({
      status: response.status(),
      contentType: 'application/json',
      body: JSON.stringify(payload),
    });
  });
}

async function waitSession(page, predicate, label, timeout = 45_000) {
  return waitFor(async () => {
    const rows = (await state(page)).sessions;
    const found = rows.find(predicate);
    return found || null;
  }, label, timeout);
}

async function waitSessionRecord(page, predicate, label, timeout = 30_000) {
  return waitFor(async () => {
    const rows = (await state(page)).sessions;
    return rows.find(predicate) || null;
  }, label, timeout);
}

async function openCenter(page) {
  const dialog = page.locator('dialog.manual-verification-dialog');
  const deadline = Date.now() + 25_000;
  while (Date.now() < deadline) {
    if (await dialog.isVisible().catch(() => false)) {
      await dialog.waitFor({ state: 'visible' });
      return dialog;
    }
    const openButton = page.getByRole('button', { name: '在验证中心打开' }).first();
    if (await openButton.isVisible().catch(() => false)) {
      await openButton.click({ timeout: 2_000 }).catch(() => {});
      continue;
    }
    const badge = page.locator('.manual-verification-badge');
    if (await badge.isVisible().catch(() => false)) {
      await badge.click({ timeout: 2_000 }).catch(() => {});
    }
    await page.waitForTimeout(150);
  }
  throw Error('manual verification center did not open');
}

function rowFor(dialog, taskId) {
  return dialog.locator('.manual-verification-row').filter({ hasText: taskId.slice(-10) }).first();
}

async function openTaskDesktop(page, dialog, taskId) {
  const row = rowFor(dialog, taskId);
  await row.waitFor({ timeout: 45_000 });
  await row.getByRole('button').first().click();
  return desktopFrame(dialog);
}

async function desktopMemory() {
  if (!container) return null;
  const script = [
    'for p in Xvfb x11vnc; do',
    '  for c in /proc/[0-9]*/comm; do',
    '    [ "$(cat "$c")" = "$p" ] || continue',
    '    pid=${c#/proc/}; pid=${pid%/comm}',
    '    awk -v n="$p" \'/^Rss:/{r=$2}/^Pss:/{s=$2}END{print n, r+0, s+0}\' "/proc/$pid/smaps_rollup"',
    '    break',
    '  done',
    'done',
  ].join('\n');
  try {
    const output = execFileSync('docker', ['exec', container, 'sh', '-c', script],
      { encoding: 'utf8', timeout: 15_000 });
    return Object.fromEntries(output.trim().split('\n').filter(Boolean).map(line => {
      const [name, rss, pss] = line.split(/\s+/);
      return [name, { rss: Number(rss), pss: Number(pss) }];
    }));
  } catch {
    return null;
  }
}

async function desktopZombieDetails() {
  if (!container) return null;
  const script = [
    'import json, pathlib',
    'rows = []',
    'for entry in pathlib.Path("/proc").iterdir():',
    '    if not entry.name.isdigit():',
    '        continue',
    '    try:',
    '        text = (entry / "stat").read_text(encoding="utf-8", errors="replace")',
    '        tail = text[text.rindex(")") + 2:].split()',
    '        if tail[0] == "Z":',
    '            comm = text[text.index("(") + 1:text.rindex(")")]',
    '            rows.append({"pid": int(entry.name), "ppid": int(tail[1]), "comm": comm})',
    '    except (OSError, ValueError, IndexError):',
    '        pass',
    'print(json.dumps(rows))',
  ].join('\n');
  try {
    const output = execFileSync('docker', ['exec', container, 'python', '-c', script],
      { encoding: 'utf8', timeout: 15_000 });
    return JSON.parse(output.trim() || '[]');
  } catch {
    return null;
  }
}

async function desktopZombies() {
  const rows = await desktopZombieDetails();
  return Array.isArray(rows) ? rows.length : null;
}

async function runReaperTests() {
  if (!container) return null;
  try {
    const output = execFileSync('docker', ['exec', container, 'env',
      'PYTHONPATH=/app:/app/vendor/JavSP', 'python', '/app/tests/test_browser_reaping.py'],
      { encoding: 'utf8', timeout: 90_000 });
    return output.trim().split('\n').filter(Boolean).slice(-4);
  } catch (error) {
    return [String(error.stdout || ''), String(error.stderr || ''), String(error)].join('\n').slice(0, 4000);
  }
}

async function desktopFrame(dialog) {
  const started = Date.now();
  const iframe = dialog.locator('iframe');
  try {
    await iframe.waitFor({ state: 'attached', timeout: 25_000 });
  } catch (error) {
    const text = await dialog.innerText().catch(() => '');
    throw Error(`desktop iframe missing: ${text.slice(0, 600)}`);
  }
  const frame = dialog.frameLocator('iframe');
  try {
    await frame.locator('canvas').waitFor({ state: 'attached', timeout: 30_000 });
  } catch (error) {
    const src = await iframe.getAttribute('src').catch(() => '');
    const body = await frame.locator('body').evaluate(element => ({
      url: location.href, title: document.title,
      text: element.innerText.slice(0, 500), html: element.innerHTML.slice(0, 800),
    })).catch(reason => ({ error: String(reason) }));
    const page = dialog.page();
    await page.screenshot({ path: shots ? path.join(shots, 'desktop-failure.png') : undefined,
      animations: 'disabled' }).catch(() => {});
    throw Error(`noVNC canvas missing: ${JSON.stringify({ src, body })}`);
  }
  let painted = null;
  for (let attempt = 0; attempt < 100; attempt++) {
    painted = await sampleCenter(frame);
    if (painted) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  desktopTimings.push({ ms: Date.now() - started, painted: Boolean(painted) });
  return frame;
}

async function sampleCenter(frame) {
  // A 5x5 grid, not one centre pixel: the fixture challenge puts its button at
  // the exact centre, so a single sample can be the same white glyph on two
  // pages. The grid sees the page background that differs per fixture code.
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

async function clickDesktopCenter(frame) {
  const canvas = frame.locator('canvas');
  for (let attempt = 0; attempt < 30; attempt++) {
    const box = await canvas.boundingBox({ timeout: 1_000 }).catch(() => null);
    if (box && box.width > 50 && box.height > 50) {
      await canvas.click({ position: { x: box.width / 2, y: box.height / 2 }, timeout: 5_000 });
      return;
    }
    await new Promise(resolve => setTimeout(resolve, 500));
  }
  const body = await frame.locator('body').evaluate(element => ({
    text: element.innerText.slice(0, 800), html: element.innerHTML.slice(0, 1000),
  })).catch(reason => ({ error: String(reason) }));
  throw Error(`noVNC canvas stayed empty: ${JSON.stringify(body)}`);
}

async function solveUntil(page, frame, done, snapshotName) {
  await page.waitForTimeout(1200);          // first framebuffer after the RFB handshake
  const before = await sampleCenter(frame);
  let solved = false;
  for (let attempt = 0; attempt < 3 && !solved; attempt++) {
    if (await done().catch(() => false)) { solved = true; break; }
    await clickDesktopCenter(frame).catch(() => {});
    for (let tick = 0; tick < 10; tick++) {
      await page.waitForTimeout(1000);
      if (await done().catch(() => false)) { solved = true; break; }
    }
  }
  const after = await sampleCenter(frame).catch(() => null);
  if (snapshotName) await shot(page, snapshotName);
  return { before, after, solved };
}

async function dockerPorts() {
  if (!container) return null;
  try {
    return execFileSync('docker', ['port', container], { encoding: 'utf8', timeout: 10_000 })
      .trim().split('\n').filter(Boolean);
  } catch {
    return null;
  }
}

async function chartRecovered(page) {
  const chart = await page.request.get(`${base}/api/discovery/rankings?source=javdb&period=daily`)
    .then(response => response.json());
  return (chart.items || []).length > 0;
}

async function main() {
  await waitFor(() => fetch(`${base}/health`).then(response => response.ok).catch(() => false),
    'acceptance server health', 90_000);
  if (container) {
    execFileSync('docker', ['exec', container, 'sh', '-c',
      ': > /tmp/javsp-browser-reaper.trace; touch /tmp/javsp-reaper-debug'], { timeout: 10_000 });
  }
  const reaperTests = await runReaperTests();
  if (reaperTests) console.log('reaper tests:', JSON.stringify(reaperTests));
  const browser = await chromium.launch();
  const evidence = {};
  try {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    await ignoreTerminalSessions(context);
    const page = await context.newPage();
    evidence.desktop = { idle: await desktopMemory(), opens: desktopTimings,
      zombiesBefore: await desktopZombies(), reaperTests };
    const pageErrors = [];
    page.on('pageerror', error => pageErrors.push(error));
    page.on('websocket', socket => {
      const entry = { url: socket.url(), frames: 0, closed: false, error: '' };
      socketLog.push(entry);
      socket.on('framereceived', () => { entry.frames += 1; });
      socket.on('close', () => { entry.closed = true; });
      socket.on('socketerror', error => { entry.error = String(error); });
    });
    await session(page);
    await openApp(page);

    // 1. Discovery: explicit challenge, operator-free recovery of the original page.
    {
      const notice = page.locator('.verification-notice');
      await notice.waitFor({ timeout: 30_000 });
      await page.getByRole('button', { name: '人工接管验证' }).click();
      await page.getByText('验证窗口已就绪').first().waitFor({ timeout: 30_000 });
      const dialog = await openCenter(page);
      const frame = await desktopFrame(dialog);
      await shot(page, 'discovery-challenge.png');
      const pixels = await solveUntil(page, frame, () => chartRecovered(page), 'discovery-recovered.png');
      try {
        await page.getByText('恢复后的榜单条目').first().waitFor({ timeout: 30_000 });
      } catch (error) {
        const chart = await page.request.get(`${base}/api/discovery/rankings?source=javdb&period=daily`)
          .then(response => response.json()).catch(reason => ({ error: String(reason) }));
        const rows = await state(page).catch(reason => ({ error: String(reason) }));
        throw Error(`discovery did not recover: ${JSON.stringify({ pixels, error_code: chart.error_code,
          error: chart.error, verification: chart.verification, items: (chart.items || []).length, rows })}`);
      }
      assert.equal(await page.locator('.verification-notice').count(), 0, 'the notice clears after recovery');
      await waitFor(async () => (await state(page)).sessions.every(
        row => !row.scope.startsWith('discovery:') || ['ended', 'failed'].includes(row.phase)),
        'discovery session released', 30_000);
      evidence.discovery = pixels;
    }

    // 2. Copy: same-film plot write only after the operator solved the challenge.
    {
      const taskId = await copyTask(page, 'SHKD-916');
      const phases = [];
      let waitingRow = null;
      const phaseDeadline = Date.now() + 45_000;
      while (Date.now() < phaseDeadline) {
        const current = await state(page);
        const row = current.sessions.find(item => item.scope === taskId);
        if (row) {
          if (!phases.length || phases[phases.length - 1].phase !== row.phase) {
            phases.push({ phase: row.phase, viewable: row.viewable, needs: row.needs_interaction });
          }
          if (['queued', 'starting', 'opening'].includes(row.phase)) {
            assert.equal(row.viewable, false, `${row.phase} session is never viewable`);
            assert.notEqual(current.desktop, row.id, `${row.phase} session never owns the desktop viewer`);
          }
          if (row.phase === 'waiting') {
            waitingRow = row;
            break;
          }
        }
        await new Promise(resolve => setTimeout(resolve, 25));
      }
      assert.ok(waitingRow, 'copy source reaches waiting for interaction');
      assert.equal(waitingRow.viewable, true, 'waiting session owns the desktop and is viewable');
      assert.equal(waitingRow.needs_interaction, true, 'waiting session needs interaction');
      assert.ok(phases.some(item => item.phase === 'opening' || item.phase === 'starting'),
        `real session passed through opening/starting: ${JSON.stringify(phases)}`);
      evidence.opening = phases;
      await openCenter(page);
      const dialog = page.locator('dialog.manual-verification-dialog');
      const frame = await openTaskDesktop(page, dialog, taskId);
      const pixels = await solveUntil(page, frame, async () => {
        const state = await taskRecord(page, taskId);
        return ['succeeded', 'failed', 'cancelled'].includes(state.status);
      }, 'copy-recovered.png');
      const record = await waitTerminal(page, taskId);
      assert.equal(record.status, 'succeeded', `copy task succeeded: ${record.error || ''}`);
      const sessionTerminal = await waitSessionRecord(page,
        row => row.scope === taskId && row.phase === 'ended' && row.terminal_reason === 'completed',
        'completed session terminal record');
      assert.equal(sessionTerminal.viewable, false, 'terminal record is never viewable');
      assert.ok(sessionTerminal.terminal_at > 0, 'terminal record carries terminal_at');
      evidence.terminal = { completed: sessionTerminal.terminal_reason };
      if (container) {
        const afterFirst = await desktopZombies();
        const detail = afterFirst ? await desktopZombieDetails() : [];
        if (afterFirst) {
          const trace = execFileSync('docker', ['exec', container, 'sh', '-c',
            'tail -120 /tmp/javsp-browser-reaper.trace 2>/dev/null || true'],
            { encoding: 'utf8', timeout: 10_000 });
          console.log('reaper trace:', trace);
        }
        assert.equal(afterFirst, 0,
          `first completed Chromium session left defunct processes: ${JSON.stringify(detail)}`);
        evidence.desktop.zombiesAfterFirstCopy = afterFirst;
      }
      const nfo = (await state(page)).nfo['SHKD-916'];
      assert.match(nfo, /隔离验收简介：SHKD-916 的同步简介。/, 'the recovered same-film plot was written');
      assert.match(nfo, /保留标题 SHKD-916/, 'the existing title stays untouched');
      evidence.copy = { pixels, status: record.status };
      await shot(page, 'copy-written.png');
    }

    // 3. Refresh recovery: a waiting session is found again and reconnects.
    {
      const taskId = await copyTask(page, 'SHKD-916');
      const waiting = await waitSession(page, row => row.scope === taskId && row.phase === 'waiting',
        'refresh source waits');
      await openCenter(page);
      await openTaskDesktop(page, page.locator('dialog.manual-verification-dialog'), taskId);
      await waitFor(async () => (await state(page)).desktop === waiting.id, 'desktop connects before reload');
      await page.reload({ waitUntil: 'domcontentloaded' });
      await page.locator('.manual-verification-badge').waitFor({ timeout: 30_000 });
      await page.locator('dialog.manual-verification-dialog[open]').waitFor({ timeout: 30_000 });
      const frame = await desktopFrame(page.locator('dialog.manual-verification-dialog'));
      await waitFor(async () => (await state(page)).desktop === waiting.id, 'desktop reconnects after reload', 30_000);
      await solveUntil(page, frame, async () => {
        const state = await taskRecord(page, taskId);
        return ['succeeded', 'failed', 'cancelled'].includes(state.status);
      }, 'refresh-recovered.png');
      const record = await waitTerminal(page, taskId);
      assert.equal(record.status, 'succeeded');
      evidence.refresh = waiting.id;
    }

    // 4. A second source is not blocked while the first waits for the operator.
    {
      const waitingId = await copyTask(page, 'SHKD-916', 'challengefix', 120);
      await waitSession(page, row => row.scope === waitingId && row.phase === 'waiting',
        'first source is waiting');
      const plainId = await copyTask(page, 'ABCD-123', 'plainfix');
      const plain = await waitTerminal(page, plainId, 45_000);
      assert.equal(plain.status, 'succeeded', 'the second source finishes without a browser');
      const stillWaiting = (await state(page)).sessions.some(row => row.scope === waitingId);
      assert.ok(stillWaiting, 'the first source keeps its wait; the second was not charged to it');
      await page.request.delete(`${base}/api/manual-browser/${encodeURIComponent(
        (await state(page)).sessions.find(row => row.scope === waitingId).id)}`);
      await waitTerminal(page, waitingId);
      const cancelledSession = await waitSessionRecord(page,
        row => row.scope === waitingId && row.phase === 'ended' && row.terminal_reason === 'cancelled',
        'cancelled session terminal record');
      assert.equal(cancelledSession.viewable, false, 'cancelled terminal record is never viewable');
      evidence.terminal.cancelled = cancelledSession.terminal_reason;
      evidence.secondSource = { plain: plain.status, stillWaiting };
    }

    // 5. One desktop at a time: switching sessions closes the previous viewer and
    //    repaints the new page (no cross-session screen).
    {
      const firstId = await copyTask(page, 'SHKD-916', 'challengefix', 120);
      const first = await waitSession(page, row => row.scope === firstId && row.status === 'waiting',
        'first switch session');
      const dialog = await openCenter(page);
      await openTaskDesktop(page, dialog, firstId);
      await waitFor(async () => (await state(page)).desktop === first.id, 'first desktop viewer');
      const firstFrame = await desktopFrame(dialog);
      await page.waitForTimeout(1200);
      const firstPixel = await sampleCenter(firstFrame);

      // A second waiting session is queued behind the one browser. Selecting it
      // must not attach a second desktop or show the first session's screen; the
      // panel falls back to the queued hint and drops the previous viewer, while
      // the waiting session keeps its place and the single browser.
      const secondId = await copyTask(page, 'ABCD-123', 'challengefix', 120);
      const queued = await waitSession(page, row => row.scope === secondId, 'queued second session');
      assert.notEqual(queued.status, 'waiting', 'one browser serves one waiting session');
      const secondRow = rowFor(dialog, secondId);
      await secondRow.waitFor({ timeout: 30_000 });
      await secondRow.getByRole('button').first().click();
      await page.waitForTimeout(1500);
      assert.equal(await dialog.locator('iframe').count(), 0,
        'a queued session never gets a desktop connection');
      const afterQueuedSelect = await state(page);
      assert.equal(afterQueuedSelect.desktop, '',
        'switching to a queued session closes the previous viewer instead of sharing its screen');
      assert.ok(afterQueuedSelect.sessions.some(row => row.id === first.id && row.status === 'waiting'),
        'the waiting session keeps its place and the single browser');
      assert.ok(!socketLog.some(entry => entry.url.includes(`/${secondId}/desktop`)),
        'the queued session never opens a desktop socket');

      // Releasing the first session hands the single desktop to the queued one,
      // whose screen must be its own page.
      await page.request.delete(`${base}/api/manual-browser/${encodeURIComponent(first.id)}`);
      const second = await waitSession(page, row => row.scope === secondId && row.status === 'waiting',
        'queued session becomes waiting', 40_000);
      await openTaskDesktop(page, dialog, secondId);
      await waitFor(async () => (await state(page)).desktop === second.id, 'second desktop viewer');
      const secondFrame = await desktopFrame(dialog);
      await page.waitForTimeout(1200);
      const secondPixel = await sampleCenter(secondFrame);
      assert.notDeepEqual(firstPixel, secondPixel, 'the new desktop shows its own page, not the old screen');
      await shot(page, 'desktop-switch.png');
      await page.request.delete(`${base}/api/manual-browser/${encodeURIComponent(second.id)}`);
      await waitTerminal(page, firstId);
      await waitTerminal(page, secondId);
      evidence.screens = { firstPixel, secondPixel, first: firstId, second: secondId };
    }

    // 6. Wrong-film source never writes; skipping one source ends only that wait.
    {
      const wrongId = await copyTask(page, 'SHKD-916', 'wrongfix');
      await waitSession(page, row => row.scope === wrongId && row.phase === 'waiting',
        'wrong source waits');
      const dialog = await openCenter(page);
      const frame = await openTaskDesktop(page, dialog, wrongId);
      await solveUntil(page, frame, async () => {
        const state = await taskRecord(page, wrongId);
        return ['succeeded', 'failed', 'cancelled'].includes(state.status);
      }, 'wrong-solved.png');
      const wrong = await waitTerminal(page, wrongId);
      assert.equal(wrong.status, 'failed', 'a different film is not written');
      assert.match(String(wrong.error || ''), /不同|番号|code/i);

      // ABCD-123 already got a plot from the concurrent second source; cancel
      // and timeout need a code whose NFO must stay plotless.
      const cancelId = await copyTask(page, 'EFGH-321', 'challengefix');
      await waitSession(page, item => item.scope === cancelId && item.phase === 'waiting',
        'cancel source waits');
      const cancelDialog = await openCenter(page);
      const cancelRow = rowFor(cancelDialog, cancelId);
      await cancelRow.waitFor({ timeout: 45_000 });
      await cancelRow.getByRole('button', { name: /跳过/ }).click();
      await dialog.getByRole('button', { name: '确认跳过' }).click();
      const cancelled = await waitTerminal(page, cancelId);
      assert.ok(['failed', 'cancelled'].includes(cancelled.status),
        `skip ends only this source (got ${cancelled.status})`);
      assert.notEqual(cancelled.status, 'succeeded', 'a skipped verification is never a success');
      assert.doesNotMatch((await state(page)).nfo['EFGH-321'] || '', /隔离验收简介/);
      evidence.wrongAndCancel = { wrong: wrong.status, cancel: cancelled.status };
    }

    // 7. Timeout: the wait expires, the task fails and the NFO keeps no plot.
    {
      const timeoutId = await copyTask(page, 'IJKL-654', 'challengefix');
      await waitSession(page, row => row.scope === timeoutId && row.phase === 'waiting',
        'timeout source waits');
      const expired = await waitTerminal(page, timeoutId, 90_000);
      assert.equal(expired.status, 'failed', 'a timeout is a failure, never a success');
      assert.doesNotMatch((await state(page)).nfo['IJKL-654'] || '', /隔离验收简介/);
      const expiredSession = await waitSessionRecord(page,
        row => row.scope === timeoutId && row.phase === 'failed' && row.terminal_reason === 'timeout',
        'timeout session terminal record');
      assert.equal(expiredSession.viewable, false, 'timeout terminal record is never viewable');
      evidence.terminal.timeout = expiredSession.terminal_reason;
      evidence.timeout = expired.status;
    }

    assert.deepEqual(pageErrors, [], 'no page errors in the admin session');
    await context.close();

    // 8. An operator sees no entry and cannot call the session endpoints.
    {
      const operatorContext = await browser.newContext({ viewport: { width: 390, height: 844 } });
      const operatorPage = await operatorContext.newPage();
      const reads = [];
      operatorPage.on('request', request => {
        if (request.url().includes('/api/manual-browser')) reads.push(request.url());
      });
      const login = await operatorPage.request.post(`${base}/api/auth/login`, { data: operator });
      assert.equal(login.status(), 200, 'operator login');
      await operatorPage.goto(`${base}/next#/discover`, { waitUntil: 'domcontentloaded' });
      await operatorPage.locator('a.brand:visible').first().waitFor();
      await operatorPage.waitForTimeout(2500);
      assert.equal(await operatorPage.locator('.manual-verification-badge').count(), 0, 'no badge for operators');
      assert.deepEqual(reads, [], 'operators never query the session endpoint');
      const forbidden = await operatorPage.request.get(`${base}/api/manual-browser`);
      assert.equal(forbidden.status(), 403, 'session listing stays administrator-only');
      await operatorPage.screenshot({ path: shots ? path.join(shots, 'operator-mobile.png') : undefined });
      await operatorContext.close();
    }

    // 9. Mobile: the panel is a full-screen dialog with a loaded desktop.
    {
      const mobileContext = await browser.newContext({ viewport: { width: 390, height: 844 } });
      await ignoreTerminalSessions(mobileContext);
      const mobile = await mobileContext.newPage();
      await session(mobile);
      await openApp(mobile);
      const taskId = await copyTask(mobile, 'SHKD-916');
      await waitSession(mobile, row => row.scope === taskId && row.phase === 'waiting',
        'mobile source waits');
      const dialog = await openCenter(mobile);
      const box = await dialog.boundingBox();
      assert.ok(box.width >= 380, 'mobile dialog uses the full width');
      assert.equal(await mobile.evaluate(() => document.documentElement.scrollWidth), 390, 'no horizontal overflow');
      const frame = await desktopFrame(dialog);
      await shot(mobile, 'mobile-desktop.png');
      evidence.desktop.memory = await desktopMemory();
      evidence.desktop.ports = await dockerPorts();
      await mobile.request.delete(`${base}/api/manual-browser/${encodeURIComponent(
        (await state(mobile)).sessions.find(row => row.scope === taskId).id)}`);
      await waitTerminal(mobile, taskId);
      assert.ok(frame, 'mobile desktop iframe is mounted');
      await mobileContext.close();
    }

    if (container) {
      await waitFor(async () => (await desktopZombies()) === 0,
        'no defunct zombie processes remain in the container', 15_000);
      evidence.desktop.zombiesAfter = await desktopZombies();
      assert.equal(evidence.desktop.zombiesAfter, 0,
        `browser sessions must not leave defunct children in PID 1: ${JSON.stringify(await desktopZombieDetails())}`);
    } else {
      evidence.desktop.zombiesAfter = await desktopZombies();
    }

    if (shots) {
      await mkdir(shots, { recursive: true });
      await writeFile(path.join(shots, 'evidence.json'), JSON.stringify(evidence, null, 2));
    }
    console.log('manual verification container acceptance passed');
    console.log(JSON.stringify(evidence));
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  console.error(error);
  console.error('websockets:', JSON.stringify(socketLog));
  process.exit(1);
});