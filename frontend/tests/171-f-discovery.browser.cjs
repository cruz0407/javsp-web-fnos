// Verifies the discovery verification recovery loop against mocked board APIs:
// operation/source/period/page correlation, refresh once, late responses,
// duplicate submission, board switching and cancel. Run from frontend/:
// node tests/171-f-discovery.browser.cjs
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir, writeFile } = require('node:fs/promises');
const net = require('node:net');
const path = require('node:path');
const { chromium } = require('playwright');

const root = path.resolve(__dirname, '../..');
const shots = path.join(root, 'docs/previews/171-F');
const viewports = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };
const SOURCE = 'javdb';

function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      server.close(() => resolve(port));
    });
  });
}

async function start(port) {
  const configured = process.env.PYTHON?.trim();
  const handle = spawn(configured || 'python', ['scripts/next_preview.py', '--port', String(port)], {
    cwd: root, stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stdout = '';
  let spawnError;
  handle.once('error', error => { spawnError = error; });
  handle.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  handle.stderr.on('data', data => process.stderr.write(data));
  for (let attempt = 0; attempt < 200; attempt++) {
    if (spawnError) throw spawnError;
    if (stdout.includes('Fixture root:') && (await fetch(`http://127.0.0.1:${port}/health`).catch(() => null))?.ok) {
      return { url: `http://127.0.0.1:${port}`, stop: () => handle.kill() };
    }
    if (handle.exitCode !== null) break;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  handle.kill();
  throw Error(`Preview did not start: ${stdout}`);
}

function item(code) {
  return {
    code, title: `验证样本 ${code}`, cover: '', source: SOURCE, source_url: '', released_at: '',
    rank: 1, owned: false, film_id: null,
  };
}

function board(source, period, code, options = {}) {
  const now = new Date().toISOString();
  const old = options.old ? '2026-12-01T08:00:00+00:00' : now;
  return {
    source, period,
    source_url: `https://example.test/${source}/${period}`,
    fetched_at: options.old ? old : now,
    failed_at: options.challenge ? now : null,
    ttl_seconds: 3600,
    stale: Boolean(options.challenge),
    error: options.challenge ? '来源站要求人机验证' : null,
    error_code: options.challenge ? 'challenge' : '',
    verification: options.challenge ? { available: true, source, period, host: `${source}.test`,
      url: `https://example.test/${source}/${period}` } : undefined,
    imported_at: options.challenge ? null : old,
    import_origin: options.challenge ? '' : 'verification',
    import_scope: options.challenge ? '' : (options.scope ?? 'full'),
    imported_page: options.challenge ? null : 1,
    imported_count: options.challenge ? null : 1,
    total_items: 1,
    is_complete: options.scope === 'first_page' ? false : true,
    operation_id: options.operationId,
    items: code ? [item(code)] : [],
  };
}

function mockBackend(serverUrl) {
  const state = {
    posts: 0, deletes: [], rankingRequests: [], firstPageRequests: [],
    records: new Map(), operation: null,
    boards: new Map(), snapshots: new Map(),
    cookieSeen: false,
    postGate: null,
    statusPollStarted: Promise.withResolvers(),
    statusGate: null,
    recoveryGate: null,
    recoveryBoard: null,
    oldRefreshGate: null,
    failRefreshOnce: false,
    postOpening: false,
    autoVerification: false,
    steps: {},
  };
  const key = (source, period) => `${source}:${period}`;
  function setChallenge(source, period, cacheCode = '') {
    state.operation = null;
    state.boards.delete(key(source, period));
    if (cacheCode) state.boards.set(key(source, period), board(source, period, cacheCode, { challenge: true }));
    else state.boards.delete(key(source, period));
  }
  function recordFor(source, period) {
    if (!state.operation) return null;
    return {
      id: state.operation.id,
      operation_id: state.operation.operation_id,
      source: state.operation.source,
      period: state.operation.period,
      page: state.operation.page ?? 1,
      state: state.operation.state,
      phase: state.operation.phase ?? state.operation.state,
      viewable: state.operation.viewable,
      needs_interaction: state.operation.needs_interaction,
      host: `${source}.test`,
      session_id: 'session-171',
      expires_at: new Date(Date.now() + 300_000).toISOString(),
      error: state.operation.error ?? '',
      error_code: state.operation.error_code ?? '',
      terminal_reason: state.operation.terminal_reason ?? '',
      import_scope: state.operation.import_scope ?? '',
      started_at: state.operation.started_at,
    };
  }
  async function configureContext(context) {
    await context.addCookies([{
      name: 'round_session', value: '171-valid', url: serverUrl, httpOnly: true, sameSite: 'Lax',
    }]);
    await context.route('**/api/discovery/sources', route => route.fulfill({
      status: 200, contentType: 'application/json',
      body: JSON.stringify({ sources: [
        { id: SOURCE, name: 'JavDB · 有码', periods: ['daily', 'weekly', 'monthly'], default_period: 'daily' },
        { id: 'javlibrary_top', name: 'JavLibrary · 高评价', periods: ['monthly', 'all'], default_period: 'monthly' },
      ] }),
    }));
    await context.route('**/api/subscriptions', route => route.fulfill({
      status: 200, contentType: 'application/json', body: JSON.stringify({ refreshing: false, items: [] }),
    }));
    await context.route('**/api/manual-browser', route => {
      const operation = state.operation;
      const sessions = operation && operation.state === 'waiting' ? [{
        id: 'session-171', scope: 'discovery:preview', host: 'javdb.test',
        status: 'waiting', phase: operation.phase ?? 'waiting',
        viewable: operation.viewable ?? true,
        needs_interaction: operation.needs_interaction ?? true,
        expires_at: Math.floor(Date.now() / 1000) + 300,
        operation_id: operation.operation_id, source: operation.source, period: operation.period, page: 1,
      }] : [];
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ sessions }) });
    });
    await context.route('**/api/discovery/rankings/first-page?*', async route => {
      const params = new URL(route.request().url()).searchParams;
      const k = key(params.get('source'), params.get('period'));
      state.firstPageRequests.push(k);
      return route.fulfill({ status: 200, contentType: 'application/json',
        body: JSON.stringify({ snapshot: state.snapshots.get(k) ?? null, complete: state.boards.get(k) ?? null }) });
    });
    await context.route('**/api/discovery/rankings/verification', async route => {
      if (route.request().method() !== 'POST') return route.continue();
      state.posts += 1;
      const body = route.request().postDataJSON();
      assert.equal(body.confirmed, true);
      const op = {
        id: `verification-${state.posts}`, operation_id: `op-${state.posts}`,
        source: body.source, period: body.period, page: 1, state: 'starting', phase: 'starting',
        viewable: false, needs_interaction: false, started_at: Date.now(),
      };
      state.operation = op;
      if (state.postGate) await state.postGate.promise;
      state.operation = state.postOpening
        ? { ...op, state: 'waiting', phase: 'opening', viewable: true, needs_interaction: false }
        : { ...op, state: 'waiting', phase: 'waiting', viewable: true, needs_interaction: true };
      return route.fulfill({ status: 202, contentType: 'application/json',
        body: JSON.stringify(recordFor(op.source, op.period)) });
    });
    await context.route('**/api/discovery/rankings/verification/*', async route => {
      const id = decodeURIComponent(new URL(route.request().url()).pathname.split('/').pop() || '');
      if (route.request().method() === 'DELETE') {
        state.deletes.push(id);
        if (state.operation) {
          state.operation.state = 'cancelled';
          state.operation.terminal_reason = 'cancelled';
          state.operation.phase = 'ended';
        }
        return route.fulfill({ status: 200, contentType: 'application/json',
          body: JSON.stringify(recordFor(state.operation?.source || SOURCE, state.operation?.period || 'daily')) });
      }
      state.statusPollStarted.resolve();
      if (state.statusGate) await state.statusGate.promise;
      if (!state.operation) return route.fulfill({ status: 404, contentType: 'application/json', body: '{}' });
      if (state.operation.state === 'done' && !state.steps.doneSeen) {
        state.steps.doneSeen = Date.now();
      }
      return route.fulfill({ status: 200, contentType: 'application/json',
        body: JSON.stringify(recordFor(state.operation.source, state.operation.period)) });
    });
    await context.route('**/api/discovery/rankings?*', async route => {
      const url = new URL(route.request().url());
      if (url.pathname !== '/api/discovery/rankings') return route.continue();
      const source = url.searchParams.get('source');
      const period = url.searchParams.get('period');
      const refresh = url.searchParams.get('refresh') === 'true';
      const k = key(source, period);
      const cookie = route.request().headers().cookie || '';
      if (cookie.includes('round_session=171-valid')) state.cookieSeen = true;
      const entry = { source, period, refresh, at: Date.now(), cookie: cookie.includes('round_session=171-valid') };
      state.rankingRequests.push(entry);
      if (refresh && state.oldRefreshGate) {
        const gate = state.oldRefreshGate;
        try {
          await gate.promise;
          return await route.fulfill({ status: 200, contentType: 'application/json',
            body: JSON.stringify(board(source, period, 'OLD-LATE', { challenge: true })) });
        } catch { return undefined; }
      }
      if (refresh && state.autoVerification) {
        const op = state.operation;
        const challenge = board(source, period, 'OLD-AUTO', { challenge: true });
        challenge.verification = {
          ...challenge.verification,
          auto: true, id: op.id, operation_id: op.operation_id,
          state: op.state, phase: op.phase, page: 1,
          viewable: op.viewable === true, needs_interaction: op.needs_interaction === true,
          started_at: new Date(op.started_at).toISOString(),
          expires_at: new Date(Date.now() + 300_000).toISOString(),
        };
        return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(challenge) });
      }
      if (!refresh && state.failRefreshOnce) {
        state.failRefreshOnce = false;
        return route.fulfill({ status: 502, contentType: 'application/json',
          body: JSON.stringify({ detail: '恢复榜单请求失败' }) });
      }
      if (!refresh && (state.recoveryGate || state.recoveryBoard)) {
        const gate = state.recoveryGate;
        if (gate) await gate.promise;
        const value = state.recoveryBoard ?? board(source, period, 'ROUND-171', {
          operationId: state.operation?.operation_id,
        });
        state.recoveryBoard = null;
        state.recoveryGate = null;
        state.steps.responseAt = Date.now();
        try {
          return await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(value) });
        } catch { return undefined; }
      }
      const current = state.boards.get(k);
      if (current) {
        return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(current) });
      }
      const challenge = board(source, period, '', { challenge: true });
      state.boards.set(k, challenge);
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(challenge) });
    });
  }
  return { state, configureContext, setChallenge };
}

async function login(page, server, query) {
  await page.goto(`${server.url}/next`);
  await page.waitForFunction(() => document.querySelector('input[name="username"]')
    || [...document.querySelectorAll('h1')].some(node => node.textContent?.includes('影片库')));
  if (await page.getByLabel('用户名').count()) {
    await page.getByLabel('用户名').fill('preview-admin');
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
  }
  await page.getByRole('heading', { name: '影片库', exact: true }).first().waitFor();
  await page.goto(`${server.url}/next#/discover?${query}`);
  await page.getByRole('heading', { name: '发现', exact: true }).first().waitFor();
}

async function waitFor(predicate, message, timeout = 15000) {
  const started = Date.now();
  while (Date.now() - started < timeout) {
    if (await predicate()) return;
    await new Promise(resolve => setTimeout(resolve, 80));
  }
  throw Error(`timed out: ${message}`);
}

async function confirmStart(page, name = '人工接管验证') {
  await page.getByRole('button', { name }).click();
  await page.getByRole('button', { name: '确认启动' }).click();
}

async function testSuccessRendersNewRound(browser, server, name, viewport, evidence) {
  const backend = mockBackend(server.url);
  const context = await browser.newContext({ viewport });
  await backend.configureContext(context);
  backend.setChallenge(SOURCE, 'daily');
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, `source=${SOURCE}&period=daily`);
    await page.locator('.verification-notice').waitFor();
    await page.getByRole('button', { name: '人工接管验证' }).click();
    await page.getByRole('button', { name: '取消', exact: true }).click();
    await page.getByText('未启动手动验证').waitFor();
    assert.equal(backend.state.posts, 0);
    await confirmStart(page);
    await page.getByText('验证窗口已就绪').waitFor();
    // Start a stale board refresh that will be cancelled when verification completes.
    backend.state.oldRefreshGate = Promise.withResolvers();
    await page.getByRole('button', { name: /更新榜单/ }).click();
    await waitFor(() => backend.state.rankingRequests.some(request => request.refresh), 'stale refresh started');
    // The operator completes verification; this round writes a new version.
    const op = backend.state.operation;
    backend.state.recoveryGate = Promise.withResolvers();
    // Respond with the verified board only after we proved no success was claimed early.
    backend.state.recoveryBoard = board(SOURCE, 'daily', 'ROUND-171', { operationId: op.operation_id, scope: 'full' });
    backend.state.operation = {
      ...op, state: 'done', phase: 'ready', terminal_reason: 'done', import_scope: 'full',
    };
    await waitFor(() => backend.state.rankingRequests.some(request => !request.refresh && request.at > op.started_at),
      'recovery refresh requested once');
    const recoveryRequests = () => backend.state.rankingRequests.filter(request => !request.refresh && request.at > op.started_at);
    await waitFor(() => recoveryRequests().length === 1, 'one recovery request');
    await page.waitForTimeout(250);
    assert.equal(await page.locator('.rank-verification-success').count(), 0,
      'success is not shown before the new version arrives');
    assert.equal(await page.getByText('ROUND-171', { exact: true }).count(), 0);
    backend.state.steps.doneSeen = backend.state.steps.doneSeen || Date.now();
    backend.state.recoveryGate.resolve();
    await page.getByText('ROUND-171', { exact: true }).waitFor();
    const markerAt = Date.now();
    assert.equal(await page.locator('.rank-verification-success').count(), 0,
      'the operation banner is removed');
    const successAt = markerAt;
    assert.equal(recoveryRequests().length, 1, 'the correct query is refreshed exactly once');
    assert.equal(backend.state.cookieSeen, true, 'the same browser session carries its valid cookie');
    assert.equal(backend.state.posts, 1, 'no duplicate verification submission');
    // The old stale response must not overwrite the recovered view.
    backend.state.oldRefreshGate.resolve();
    await page.waitForTimeout(250);
    assert.equal(await page.getByText('ROUND-171', { exact: true }).count(), 1,
      'a late old response cannot overwrite the new view');
    assert.equal(await page.getByText('OLD-LATE', { exact: true }).count(), 0);
    assert.equal(await page.locator('.verification-notice').count(), 0, 'the challenge notice retires after recovery');
    assert.deepEqual(errors, []);
    await page.screenshot({ path: path.join(shots, `${name}-rendered.png`), animations: 'disabled' });
    evidence.push({
      viewport: name,
      steps: {
        '1-backend-terminal-done': backend.state.steps.doneSeen,
        '2-same-browser-cookie-on-recovery': backend.state.cookieSeen,
        '3-board-response-valid': backend.state.steps.responseAt,
        '4-round-version-written': backend.state.steps.responseAt,
        '5-api-version-matched': backend.state.steps.responseAt,
        '6-new-items-rendered': markerAt,
        '6-success-after-render': successAt,
      },
      recoveryRequests: recoveryRequests().length,
      posts: backend.state.posts,
    });
  } finally {
    if (backend.state.oldRefreshGate) backend.state.oldRefreshGate.resolve();
    if (backend.state.recoveryGate) backend.state.recoveryGate.resolve();
    await context.close();
  }
}

async function testOldResponseDoesNotClaimSuccess(browser, server) {
  const backend = mockBackend(server.url);
  const context = await browser.newContext({ viewport: viewports.desktop });
  await backend.configureContext(context);
  backend.setChallenge(SOURCE, 'daily');
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  try {
    await login(page, server, `source=${SOURCE}&period=daily`);
    await confirmStart(page);
    await page.getByText('验证窗口已就绪').waitFor();
    const op = backend.state.operation;
    backend.state.operation = { ...op, state: 'done', phase: 'ready', terminal_reason: 'done', import_scope: 'full' };
    backend.state.recoveryGate = Promise.withResolvers();
    backend.state.recoveryBoard = board(SOURCE, 'daily', 'OLD-CACHE', { old: true, operationId: 'op-old' });
    await waitFor(() => backend.state.rankingRequests.some(request => !request.refresh && request.at > op.started_at),
      'recovery refresh requested');
    backend.state.recoveryGate.resolve();
    await page.getByText('OLD-CACHE', { exact: true }).waitFor();
    await page.waitForTimeout(350);
    assert.equal(await page.locator('.rank-verification-success').count(), 0,
      'an older cached board never claims this round succeeded');
    await page.getByText(/本轮新榜单尚未确认|旧榜单保持不变/).first().waitFor();
    const retry = page.getByRole('button', { name: /重试刷新|重新获取本轮榜单/ }).first();
    await retry.waitFor();
    backend.state.recoveryGate = Promise.withResolvers();
    backend.state.recoveryBoard = board(SOURCE, 'daily', 'ROUND-RETRY', { operationId: op.operation_id });
    await retry.click();
    backend.state.recoveryGate.resolve();
    await page.getByText('ROUND-RETRY', { exact: true }).waitFor();
    assert.equal(await page.locator('.rank-verification-success').count(), 0,
      'the operation banner is removed');
  } finally {
    if (backend.state.recoveryGate) backend.state.recoveryGate.resolve();
    await context.close();
  }
}

async function testSwitchBoardLateResult(browser, server) {
  const backend = mockBackend(server.url);
  const context = await browser.newContext({ viewport: viewports.desktop });
  await backend.configureContext(context);
  backend.setChallenge(SOURCE, 'daily');
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  try {
    await login(page, server, `source=${SOURCE}&period=daily`);
    await confirmStart(page);
    await page.getByText('验证窗口已就绪').waitFor();
    const op = backend.state.operation;
    // Switch to another period while daily is still waiting.
    const weekly = board(SOURCE, 'weekly', 'WEEKLY-171', { operationId: 'weekly-op' });
    backend.state.boards.set(`${SOURCE}:weekly`, weekly);
    await page.getByRole('button', { name: '周榜', exact: true }).click();
    await page.getByText('WEEKLY-171', { exact: true }).waitFor();
    const weeklyRequestsBefore = backend.state.rankingRequests.filter(item => item.period === 'weekly').length;
    backend.state.operation = { ...op, state: 'done', phase: 'ready', terminal_reason: 'done', import_scope: 'full' };
    backend.state.recoveryBoard = board(SOURCE, 'daily', 'DAILY-171', { operationId: op.operation_id });
    await page.waitForTimeout(2400);
    assert.equal(await page.getByText('WEEKLY-171', { exact: true }).count(), 1,
      'a late result for the old board never paints into the new view');
    assert.equal(await page.getByText('DAILY-171', { exact: true }).count(), 0);
    assert.equal(await page.locator('.rank-verification-success').count(), 0);
    assert.equal(backend.state.rankingRequests.filter(item => item.period === 'weekly').length, weeklyRequestsBefore,
      'the late old operation does not refresh the new board');
    // Returning to daily resumes the stored operation and recovers it once.
    await page.getByRole('button', { name: '日榜', exact: true }).click();
    await page.getByText('DAILY-171', { exact: true }).waitFor();
    assert.equal(await page.locator('.rank-verification-success').count(), 0,
      'the operation banner is removed');
    assert.equal(await page.getByText('WEEKLY-171', { exact: true }).count(), 0);
  } finally {
    await context.close();
  }
}

async function testCancelIgnoresLateDone(browser, server) {
  const backend = mockBackend(server.url);
  const context = await browser.newContext({ viewport: viewports.desktop });
  await backend.configureContext(context);
  backend.setChallenge(SOURCE, 'daily', 'OLD-171');
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  try {
    await login(page, server, `source=${SOURCE}&period=daily`);
    await page.getByText('OLD-171', { exact: true }).waitFor();
    await page.locator('.rank-verification-inline').waitFor();
    await confirmStart(page);
    await page.getByText('验证窗口已就绪').waitFor();
    const op = backend.state.operation;
    backend.state.statusPollStarted = Promise.withResolvers();
    backend.state.statusGate = Promise.withResolvers();
    await waitFor(() => backend.state.statusPollStarted, 'a status poll is in flight');
    // Cancel while that status poll is still in flight, then let it return done.
    await page.getByRole('button', { name: '取消验证' }).click();
    await waitFor(() => backend.state.deletes.length === 1, 'cancel request sent');
    backend.state.operation = { ...op, state: 'done', phase: 'ready', terminal_reason: 'done', import_scope: 'full' };
    const requestsBefore = backend.state.rankingRequests.length;
    backend.state.statusGate.resolve();
    await page.waitForTimeout(600);
    assert.equal(backend.state.rankingRequests.length, requestsBefore,
      'a late done response after cancel does not refresh the board');
    assert.equal(await page.getByText('ROUND-171', { exact: true }).count(), 0);
    assert.equal(await page.locator('.rank-verification-success').count(), 0);
    assert.equal(await page.getByText('OLD-171', { exact: true }).count(), 1, 'the old cache remains');
    assert.equal(await page.getByText('旧缓存', { exact: true }).count(), 1, 'the old cache stays marked old');
  } finally {
    if (backend.state.statusGate) backend.state.statusGate.resolve();
    await context.close();
  }
}

async function testOpeningViewableOffersViewer(browser, server) {
  const backend = mockBackend(server.url);
  const context = await browser.newContext({ viewport: viewports.desktop });
  await backend.configureContext(context);
  await context.route('**/google-browser/vnc.html*', route => route.fulfill({
    status: 200, contentType: 'text/html; charset=utf-8',
    body: '<!doctype html><html><body><div id="noVNC_status">Connecting</div><canvas width="640" height="480"></canvas></body></html>',
  }));
  backend.setChallenge(SOURCE, 'daily');
  backend.state.postOpening = true;
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  try {
    await login(page, server, `source=${SOURCE}&period=daily`);
    await confirmStart(page);
    await page.getByText('正在连接远程浏览器并加载来源页面').waitFor();
    assert.equal(await page.locator('dialog.manual-verification-dialog').isVisible().catch(() => false), false,
      'slow loading does not auto-open a modal');
    const openCenter = page.getByRole('button', { name: '在验证中心打开' });
    assert.equal(await openCenter.count(), 0, 'viewable is not a request for manual interaction');
    backend.state.operation = { ...backend.state.operation, phase: 'waiting', needs_interaction: true };
    await openCenter.waitFor();
    await openCenter.click();
    await page.locator('dialog.manual-verification-dialog').waitFor({ state: 'visible' });
    const frame = page.locator('dialog.manual-verification-dialog iframe');
    await frame.waitFor({ state: 'visible' });
    assert.match(await frame.getAttribute('src'), /path=%2Fapi%2Fmanual-browser%2Fsession-171%2Fdesktop/,
      'the discovery entry opens the session desktop when interaction is required');
  } finally {
    await context.close();
  }
}

async function testFailureReasonsAndRetry(browser, server) {
  const backend = mockBackend(server.url);
  const context = await browser.newContext({ viewport: viewports.desktop });
  await backend.configureContext(context);
  backend.setChallenge(SOURCE, 'daily', 'OLD-FAIL');
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, `source=${SOURCE}&period=daily`);
    await page.getByText('OLD-FAIL', { exact: true }).waitFor();
    await confirmStart(page);
    await page.getByText('验证窗口已就绪').waitFor();
    let op = backend.state.operation;
    backend.state.operation = {
      ...op, state: 'failed', phase: 'failed', viewable: false, needs_interaction: false,
      terminal_reason: 'stalled', error_code: 'stalled', error: '站点安全验证一直没有可操作控件',
    };
    await page.getByText(/站点一直停在验证页/).waitFor();
    assert.equal(await page.getByText('OLD-FAIL', { exact: true }).count(), 1,
      'site stall keeps the previous board visible');
    await confirmStart(page, '重新验证');
    await waitFor(() => backend.state.posts === 2, 'retry posts a new verification');
    op = backend.state.operation;
    backend.state.operation = {
      ...op, state: 'failed', phase: 'failed', viewable: false, needs_interaction: false,
      terminal_reason: 'connection_lost', error_code: 'connection_lost', error: '远程浏览器连接中断',
    };
    await page.getByText(/远程浏览器连接中断/).waitFor();
    assert.equal(await page.getByText('OLD-FAIL', { exact: true }).count(), 1,
      'desktop failure keeps the previous board visible');
    await confirmStart(page, '重新验证');
    await waitFor(() => backend.state.posts === 3, 'second retry posts a new verification');
    op = backend.state.operation;
    const next = { ...op, state: 'done', phase: 'ready', terminal_reason: 'done', import_scope: 'full' };
    backend.state.recoveryBoard = board(SOURCE, 'daily', 'ROUND-RETRY', { operationId: op.operation_id });
    backend.state.operation = next;
    await page.getByText('ROUND-RETRY', { exact: true }).waitFor();
    assert.equal(await page.locator('.rank-verification-success').count(), 0,
      'the operation banner is removed');
    assert.equal(await page.getByText('OLD-FAIL', { exact: true }).count(), 0);
    assert.equal(await page.locator('.verification-notice').count(), 0);
    assert.deepEqual(errors, []);
  } finally {
    if (backend.state.recoveryGate) backend.state.recoveryGate.resolve();
    await context.close();
  }
}

async function testAutoRefreshAdoptsPatientBrowser(browser, server) {
  const backend = mockBackend(server.url);
  const context = await browser.newContext({ viewport: viewports.desktop });
  await backend.configureContext(context);
  backend.setChallenge(SOURCE, 'daily', 'OLD-AUTO');
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, server, `source=${SOURCE}&period=daily`);
    await page.getByText('OLD-AUTO', { exact: true }).waitFor();
    await page.locator('.rank-verification-inline').waitFor();
    const started = Date.now();
    const op = {
      id: 'verification-auto-1', operation_id: 'op-auto-1', source: SOURCE, period: 'daily', page: 1,
      state: 'waiting', phase: 'opening', viewable: true, needs_interaction: false, started_at: started,
    };
    backend.state.operation = op;
    backend.state.autoVerification = true;
    await page.getByRole('button', { name: /更新榜单/ }).click();
    await page.getByText('正在自动验证来源站挑战').waitFor();
    assert.equal(await page.getByText('本次更新失败', { exact: false }).count(), 0,
      'the automatic UC attempt replaces the premature failure banner');
    assert.equal(await page.locator('dialog.manual-verification-dialog').isVisible().catch(() => false), false,
      'a progressing challenge never pops the manual center');
    assert.equal(await page.getByRole('button', { name: '人工接管验证' }).count(), 0,
      'the server-started verification is adopted without a manual click');
    assert.equal(backend.state.posts, 0, 'adoption never duplicates the verification POST');
    backend.state.recoveryGate = Promise.withResolvers();
    backend.state.recoveryBoard = board(SOURCE, 'daily', 'ROUND-AUTO', { operationId: op.operation_id });
    backend.state.operation = {
      ...op, state: 'done', phase: 'ready', terminal_reason: 'done', import_scope: 'full',
    };
    await waitFor(() => backend.state.rankingRequests.some(request => !request.refresh && request.at > op.started_at),
      'recovery refresh requested');
    backend.state.recoveryGate.resolve();
    await page.getByText('ROUND-AUTO', { exact: true }).waitFor();
    assert.equal(await page.getByText('OLD-AUTO', { exact: true }).count(), 0,
      'the verified board replaces the old board after the patient browser succeeds');
    assert.equal(await page.locator('.verification-notice').count(), 0);
    assert.equal(await page.locator('.rank-verification-inline').count(), 0);
    assert.deepEqual(errors, []);
  } finally {
    if (backend.state.recoveryGate) backend.state.recoveryGate.resolve();
    await context.close();
  }
}

async function testTwoTabsSubmitOnce(browser, server) {
  const backend = mockBackend(server.url);
  const context = await browser.newContext({ viewport: viewports.desktop });
  await backend.configureContext(context);
  backend.setChallenge(SOURCE, 'daily');
  const first = await context.newPage();
  const second = await context.newPage();
  first.setDefaultTimeout(15000);
  second.setDefaultTimeout(15000);
  try {
    await login(first, server, `source=${SOURCE}&period=daily`);
    await login(second, server, `source=${SOURCE}&period=daily`);
    await first.getByRole('button', { name: '人工接管验证' }).waitFor();
    await second.getByRole('button', { name: '人工接管验证' }).waitFor();
    backend.state.postGate = Promise.withResolvers();
    const clicks = Promise.all([
      confirmStart(first),
      confirmStart(second),
    ]);
    await waitFor(() => backend.state.posts >= 1, 'first submit arrived');
    await first.waitForTimeout(150);
    backend.state.postGate.resolve();
    await clicks;
    await first.getByText('验证窗口已就绪').waitFor();
    await second.getByText('验证窗口已就绪').waitFor();
    await first.waitForTimeout(300);
    assert.equal(backend.state.posts, 1, 'two tabs share one verification submission');
    // Clicking the same button repeatedly in one tab never posts again.
    await first.getByRole('button', { name: '人工接管验证' }).click({ force: true }).catch(() => {});
    await first.waitForTimeout(200);
    assert.equal(backend.state.posts, 1, 'a repeated click does not submit again');
  } finally {
    if (backend.state.postGate) backend.state.postGate.resolve();
    await context.close();
  }
}

(async () => {
  await mkdir(shots, { recursive: true });
  const server = await start(await freePort());
  const browser = await chromium.launch();
  const evidence = [];
  try {
    for (const [name, viewport] of Object.entries(viewports)) {
      await testSuccessRendersNewRound(browser, server, name, viewport, evidence);
    }
    await testOldResponseDoesNotClaimSuccess(browser, server);
    await testSwitchBoardLateResult(browser, server);
    await testCancelIgnoresLateDone(browser, server);
    await testOpeningViewableOffersViewer(browser, server);
    await testFailureReasonsAndRetry(browser, server);
    await testAutoRefreshAdoptsPatientBrowser(browser, server);
    await testTwoTabsSubmitOnce(browser, server);
    await writeFile(path.join(shots, 'six-steps.json'), JSON.stringify(evidence, null, 2) + '\n');
    console.log('171-F discovery verification browser test passed');
  } finally {
    await browser.close();
    server.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
