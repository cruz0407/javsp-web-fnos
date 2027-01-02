// 343 · Clear repair list rows (repair queue/history) real browser check.
//
// Starts the real Go backend (empty data dir, no mkvmerge required for this
// scenario) and loads the real frontend bundle built by Vite. The repair list
// itself is served by an isolated route override that models the exact API
// snapshot shape (old failed batch + active + backup-retained rows), while the
// real backend endpoint POST /api/library/video-repairs/clear is exercised via
// the browser context request (auth/confirm contract). Verifies the confirm
// step, request payload, loading/disabled, refreshed list, active and backup
// retention, empty/disabled state, error display, batch-filter cleanup,
// keyboard/touch/overflow/contrast and light/dark 1440/390 screenshots.
//
// Run from repo root:
//   GO=... PLAYWRIGHT_MODULE=... NEXT_REPAIR_CLEAR_SCREENSHOTS=docs/reports/343-clear-repair-list \
//     node tests/next_repair_clear_browser.cjs
const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const fsp = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const root = path.resolve(__dirname, '..');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || path.join(root, 'frontend/node_modules/playwright'));
const output = process.env.NEXT_REPAIR_CLEAR_SCREENSHOTS && path.resolve(root, process.env.NEXT_REPAIR_CLEAR_SCREENSHOTS);
const port = Number(process.env.NEXT_REPAIR_CLEAR_PORT || 18973);
const origin = `http://127.0.0.1:${port}`;
const repairsPath = '/api/library/video-repairs';
const compatPath = '/api/library/video-compatibility';
const chromePath = process.env.JAVSP_CHROMIUM || undefined;

const shell = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark"><link rel="stylesheet" href="/assets/next/app.css">
<script>try{var t=localStorage.getItem('javsp-theme');if(t!=='light'&&t!=='dark')t=matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light';document.documentElement.dataset.theme=t;}catch(e){}</script>
<script type="module" src="/assets/next/app.js"></script></head><body><div id="app"></div></body></html>`;

function rgb(value) {
  const text = String(value).trim();
  if (text.startsWith('#')) {
    const full = text.slice(1).length === 3 ? text.slice(1).split('').map(c => c + c).join('') : text.slice(1);
    return [0, 2, 4].map(index => parseInt(full.slice(index, index + 2), 16));
  }
  const parts = (text.match(/[\d.]+/g) || []).map(Number);
  return parts.slice(0, 3);
}
function luminance(channels) {
  const [r, g, b] = channels.map(value => {
    const channel = value / 255;
    return channel <= 0.03928 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
function contrast(foreground, background) {
  const [light, dark] = [luminance(rgb(foreground)), luminance(rgb(background))].sort((a, b) => b - a);
  return (light + 0.05) / (dark + 0.05);
}

async function buildBundle() {
  const viteEntry = require.resolve('vite', { paths: [path.join(root, 'frontend')] });
  const { build } = await import(pathToFileURL(viteEntry).href);
  const bundle = await build({ root: path.join(root, 'frontend'), logLevel: 'error', build: { write: false } });
  return new Map(bundle.output.map(file => [`/assets/next/${file.fileName}`, file]));
}

async function startBackend() {
  const tmp = await fsp.mkdtemp(path.join(os.tmpdir(), 'javsp-repair-clear-'));
  const dataDir = path.join(tmp, 'data');
  const mediaRoot = path.join(tmp, 'media');
  const novnc = path.join(tmp, 'novnc');
  await fsp.mkdir(dataDir, { recursive: true });
  await fsp.mkdir(mediaRoot, { recursive: true });
  await fsp.mkdir(novnc, { recursive: true });
  let goBin = process.env.JAVSP_GO_BIN;
  if (!goBin) {
    goBin = path.join(tmp, process.platform === 'win32' ? 'javsp-go.exe' : 'javsp-go');
    const built = spawnSync(process.env.GO || 'go', ['build', '-trimpath', '-o', goBin, '.'],
      { cwd: path.join(root, 'go'), encoding: 'utf8' });
    if (built.status !== 0) throw new Error(`go build failed: ${built.stderr || built.stdout}`);
  }
  const env = { ...process.env, JAVSP_WEB_HOST: '127.0.0.1', JAVSP_WEB_PORT: String(port),
    JAVSP_REPAIR_ENABLED: '', JAVSP_REPAIR_ROOT: '',
    JAVSP_FNOS_MEDIA_DIRS: mediaRoot, JAVSP_REPAIR_TEST_SANDBOX: '1' };
  const child = spawn(goBin, ['--data-dir', dataDir, '--web-dir', path.join(root, 'javsp_web/web'),
    '--vendor-dir', path.join(root, 'vendor/JavSP'), '--novnc-dir', novnc, '--python', process.env.PYTHON?.trim() || 'python',
    '--no-scheduler', '--no-task-workers'], { cwd: root, env, stdio: ['ignore', 'pipe', 'pipe'] });
  let logs = '';
  child.stdout.setEncoding('utf8').on('data', d => { logs += d; });
  child.stderr.setEncoding('utf8').on('data', d => { logs += d; });
  const stop = async () => {
    child.kill();
    await new Promise(resolve => { child.once('exit', resolve); setTimeout(resolve, 2000); });
    await fsp.rm(tmp, { recursive: true, force: true }).catch(() => {});
  };
  try {
    for (let attempt = 0; attempt < 300; attempt++) {
      if (child.exitCode !== null) break;
      const health = await fetch(`${origin}/health`).catch(() => null);
      if (health?.ok) return { stop, dataDir, mediaRoot };
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw new Error(`Go backend did not start on ${port}: ${logs}`);
  } catch (error) { await stop(); throw error; }
}

async function installRoutes(page, assets, logo, override) {
  await page.route('**/*', async route => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname === '/' || url.pathname === '/next') return route.fulfill({ contentType: 'text/html', body: shell });
    const asset = assets.get(url.pathname);
    if (asset) return route.fulfill(asset.type === 'chunk' ? { contentType: 'text/javascript', body: asset.code } : { contentType: 'text/css', body: asset.source });
    if (url.pathname === '/assets/javsp-logo.png') return route.fulfill({ contentType: 'image/png', body: logo });
    if (override) {
      const handled = await override(route, url, request);
      if (handled) return;
    }
    return route.continue();
  });
}

async function login(page, username, password) {
  await page.goto(`${origin}/next#/library`);
  await page.getByLabel('用户名').fill(username);
  await page.getByLabel('密码').fill(password);
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor({ timeout: 15000 });
}

async function shot(page, name, fullPage = true) {
  if (!output) return;
  await page.evaluate(async () => {
    for (const img of document.images) img.loading = 'eager';
    await Promise.all([...document.images].map(img => img.complete ? Promise.resolve()
      : new Promise(resolve => {
        img.addEventListener('load', resolve, { once: true });
        img.addEventListener('error', resolve, { once: true });
        setTimeout(resolve, 1000);
      })));
  });
  await page.evaluate(() => { window.scrollTo(0, 0); if (document.activeElement instanceof HTMLElement) document.activeElement.blur(); });
  await page.waitForTimeout(60);
  await fsp.mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, `${name}.png`), animations: 'disabled', fullPage });
}

async function assertNoOverflow(page, label) {
  const sizes = await page.evaluate(() => ({ scrollWidth: document.documentElement.scrollWidth, innerWidth: window.innerWidth }));
  assert.ok(sizes.scrollWidth <= sizes.innerWidth + 1, `${label}: horizontal overflow ${JSON.stringify(sizes)}`);
}

async function assertContrast(page, selectors, label) {
  const values = await page.evaluate(list => list.map(selector => {
    const element = document.querySelector(selector);
    if (!element) return null;
    const style = getComputedStyle(element);
    let node = element;
    let background = 'rgba(0, 0, 0, 0)';
    while (node) {
      const candidate = getComputedStyle(node).backgroundColor;
      if (candidate && candidate !== 'transparent' && !candidate.startsWith('rgba(0, 0, 0, 0')) { background = candidate; break; }
      node = node.parentElement;
    }
    return { selector, color: style.color, background };
  }), selectors);
  for (const entry of values) {
    assert.ok(entry, `${label}: missing ${entry?.selector}`);
    assert.ok(contrast(entry.color, entry.background) >= 4.5,
      `${label}: contrast ${entry.selector} ${entry.color} on ${entry.background} = ${contrast(entry.color, entry.background).toFixed(2)}`);
  }
}

const ACTIVE_STATUSES = ['queued', 'running', 'verifying', 'backing_up', 'replacing', 'post_verifying',
  'refreshing', 'cleaning', 'paused', 'restoring', 'refresh_pending', 'awaiting_playback',
  'needs_attention', 'cleanup_failed', 'cleanup_unknown'];
const CLEARABLE_STATUSES = ['success', 'failed', 'skipped', 'cancelled', 'interrupted'];
const BACKUP_STATES = ['ready', 'cleanup_intent', 'cleanup_failed', 'cleanup_unknown'];
const isClearable = job => CLEARABLE_STATUSES.includes(job.status) && ['none', 'deleted'].includes(job.backup_state);

function makeJob(id, batch_id, status, extra = {}) {
  return {
    id, batch_id, film_id: `film-${id}`, version: 2, status, stage: '', stage_done: 0, stage_total: 0,
    stage_pct: 0, overall_pct: 100, attempt: 1, code: '', backup_state: 'none', allowed_actions: [],
    created_at: '2026-12-30T08:00:00Z', updated_at: '2026-12-30T08:00:00Z', finished_at: '2026-12-30T08:00:00Z',
    ...extra,
  };
}

function makeHolder({ failedBatch = true, activeJobs = true, backupJob = true } = {}) {
  const t = '2026-12-30T08:00:00Z';
  const jobs = [];
  const batches = [];
  if (failedBatch) {
    jobs.push(
      makeJob('j_failed_1', 'b_c151507e93222255', 'failed', { code: 'SOURCE_CHANGED', detail: '源文件不存在', allowed_actions: ['retry'] }),
      makeJob('j_failed_2', 'b_c151507e93222255', 'failed', { code: 'VERIFY_FAILED', detail: '全片验证未通过', allowed_actions: ['retry'] }),
      makeJob('j_failed_3', 'b_c151507e93222255', 'failed', { code: 'VERIFY_FAILED', detail: '全片验证未通过', allowed_actions: ['retry'] }),
      makeJob('j_cancelled', 'b_c151507e93222255', 'cancelled', { code: 'CANCELLED', detail: '已取消（原件未动）' }),
    );
    batches.push({ id: 'b_c151507e93222255', created_at: t, order_mode: 'selected', schedule: 'now', paused: false, cancel_requested: false, version: 1 });
  }
  if (activeJobs) {
    jobs.push(
      makeJob('j_running', 'b_active', 'running', { stage: 'remux', stage_pct: 42, overall_pct: 49, eta_seconds: 90, allowed_actions: ['pause', 'cancel'], finished_at: '' }),
      makeJob('j_queued', 'b_active', 'queued', { finished_at: '' }),
    );
    batches.push({ id: 'b_active', created_at: '2026-12-30T08:10:00Z', order_mode: 'selected', schedule: 'now', paused: false, cancel_requested: false, version: 1 });
  }
  if (backupJob) {
    jobs.push(
      makeJob('j_success', 'b_backup', 'success', { backup_state: 'deleted', backup_bytes: 2048 }),
      makeJob('j_retained', 'b_backup', 'success_retained', {
        backup_state: 'ready', backup_bytes: 4096, allowed_actions: ['restore', 'cleanup'],
        detail: '修复通过，按策略保留原片备份',
      }),
    );
    batches.push({ id: 'b_backup', created_at: '2026-12-30T08:20:00Z', order_mode: 'selected', schedule: 'now', paused: false, cancel_requested: false, version: 1 });
  }
  return { jobs, batches, posts: [], failNextClear: 0, delayMs: 0, firstRequestAt: null, clearResponseAt: null };
}

function snapshot(holder) {
  const visibleJobs = holder.jobs;
  const counts = {};
  for (const job of visibleJobs) counts[job.status] = (counts[job.status] || 0) + 1;
  const active = visibleJobs.filter(job => ACTIVE_STATUSES.includes(job.status) && job.status !== 'paused'
    && !['needs_attention', 'cleanup_failed', 'cleanup_unknown', 'refresh_pending', 'awaiting_playback'].includes(job.status)).length;
  const retainedBytes = visibleJobs.reduce((sum, job) => sum + (BACKUP_STATES.includes(job.backup_state) ? (job.backup_bytes || 0) : 0), 0);
  const batches = holder.batches.map(batch => {
    const scoped = visibleJobs.filter(job => job.batch_id === batch.id);
    const batchCounts = {};
    for (const job of scoped) batchCounts[job.status] = (batchCounts[job.status] || 0) + 1;
    const activeCount = scoped.filter(job => ['queued', 'running', 'verifying', 'backing_up', 'replacing', 'post_verifying', 'refreshing', 'cleaning', 'restoring', 'awaiting_playback'].includes(job.status)).length;
    let summary = 'pending';
    if (activeCount > 0) summary = 'active';
    else if (batchCounts.failed || batchCounts.cleanup_failed || batchCounts.cleanup_unknown || batchCounts.needs_attention) {
      summary = (batchCounts.success || batchCounts.success_retained) ? 'partial' : 'failed';
    } else if (batchCounts.cancelled && !(batchCounts.success || batchCounts.success_retained)) summary = 'cancelled';
    else if (batchCounts.success || batchCounts.success_retained) summary = 'completed';
    return { ...batch, counts: batchCounts, summary };
  });
  return {
    available: true, reason_code: '', reason: '',
    deployment: { gate: 'auto', root_source: 'media_dir' },
    policy: {
      version: 5, enabled: true, max_active: 1, priority: 'low', decode_threads: 1, io_mib_s: 0, cpu_percent: 0,
      rss_mib: 512, reserve_gib: 5, adaptive_yield: true, hardware_decode: 'auto', hardware_encode: 'off',
      window_enabled: false, window_start: '01:00', window_end: '06:00', auto_delete_verified_backup: true, require_playback: false,
    },
    resources: {
      priority: { requested: 'low', observed: 'nice=19', state: 'applied' },
      nice: { requested: '19', observed: '19', state: 'applied' },
      io_priority: { requested: 'idle', observed: 'idle', state: 'applied' },
      cgroup: { requested: 'off', observed: 'none', state: 'off' },
      adaptive_yield: { requested: 'on', observed: 'system', state: 'applied' },
      cpu_cap: { requested: 'off', observed: 'off', state: 'off' },
      io_cap: { requested: 'off', observed: 'off', state: 'off' },
      rss_watch: { requested: '512 MiB', observed: 'monitor-only', state: 'applied' },
      summary: '低优先级 · 全天可运行', yielding: !!counts.running, yield: counts.running ? { reason: 'io', io_pressure_avg10: 36, yielding: true } : { reason: 'idle' },
    },
    hardware: {
      decode: { requested: 'auto', available: false, backend: 'cpu', state: 'unsupported', reason: '未发现 /dev/dri/renderD*', h264: false, hevc_main8: false, hevc_main10: false, av1: false },
      encode: { requested: 'off', available: false, enabled: false, state: 'unsupported', reason: '未发现 VAAPI 渲染设备' },
    },
    queue: {
      active, busy_job_id: visibleJobs.some(job => job.status === 'running') ? 'j_running' : '',
      counts, wait_reason: counts.running ? '正在处理队列中的任务' : '队列空闲', window: '全天可运行', enabled: true,
      free_bytes: 80 * 1024 ** 3, retained_bytes: retainedBytes, recovery_notices: [],
    },
    batches, jobs: visibleJobs, next_cursor: '',
  };
}

function applyClear(holder) {
  const cleared = holder.jobs.filter(isClearable);
  holder.jobs = holder.jobs.filter(job => !isClearable(job));
  const clearedBatches = holder.batches.filter(batch => !holder.jobs.some(job => job.batch_id === batch.id)).length;
  holder.batches = holder.batches.filter(batch => holder.jobs.some(job => job.batch_id === batch.id));
  const keptBackup = holder.jobs.filter(job => BACKUP_STATES.includes(job.backup_state)).length;
  const keptActive = holder.jobs.filter(job => ACTIVE_STATUSES.includes(job.status) && !BACKUP_STATES.includes(job.backup_state)).length;
  return {
    ok: true, cleared_jobs: cleared.length, cleared_batches: clearedBatches, cleared_events: cleared.length * 2,
    kept_active: keptActive, kept_backup: keptBackup,
    kept_other: Math.max(0, holder.jobs.length - keptBackup - keptActive), remaining_jobs: holder.jobs.length,
  };
}

async function installMock(page, assets, logo, holder) {
  await installRoutes(page, assets, logo, async (route, url, request) => {
    if (url.pathname === repairsPath && request.method() === 'GET') {
      await route.fulfill({ json: snapshot(holder) });
      return true;
    }
    if (url.pathname === `${repairsPath}/job`) {
      const id = url.searchParams.get('id');
      const job = holder.jobs.find(item => item.id === id) || makeJob(id || 'j_missing', 'b_active', 'failed');
      await route.fulfill({ json: {
        job, events: [{ stage: 'preflight', code: 'failed', at: '2026-12-30T08:00:00Z' }], checks: {},
        backup: { state: job.backup_state, bytes: job.backup_bytes || 0, retained: BACKUP_STATES.includes(job.backup_state), restorable: job.backup_state === 'ready', can_cleanup: false },
        allowed_actions: job.allowed_actions,
      } });
      return true;
    }
    if (url.pathname === compatPath && request.method() === 'GET') {
      await route.fulfill({ json: {
        summary: { total: 0, checked: 0, risky: 0, missing_ctts_only: 0, safe: 0, missing_paths: 0, unsupported: 0, errors: 0, b_frames: 0 },
        scan: { running: false, total: 0, checked: 0, scanned: 0, reused: 0, missing: 0, unsupported: 0, errors: 0, risky: 0 },
        generated_at: '2026-12-30T08:00:00Z', items: [],
      } });
      return true;
    }
    if (url.pathname === `${repairsPath}/actions` && request.method() === 'POST') {
      const payload = request.postDataJSON();
      holder.posts.push(payload);
      if (holder.posts.length === 1) {
        await route.fulfill({ status: 409, json: { detail: '版本冲突' } });
      } else {
        await new Promise(resolve => setTimeout(resolve, 300));
        Object.assign(holder.jobs.find(job => job.id === payload.id), { backup_state: 'deleted', allowed_actions: ['retry'] });
        await route.fulfill({ json: { ok: true } });
      }
      return true;
    }
    if (url.pathname === `${repairsPath}/clear` && request.method() === 'POST') {
      const payload = request.postDataJSON();
      holder.posts.push({ payload, headers: request.headers() });
      holder.firstRequestAt = Date.now();
      if (holder.failNextClear > 0) {
        holder.failNextClear -= 1;
        await route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ code: 'STORE_UNAVAILABLE', detail: '修复服务暂时不可用', retryable: true }) });
        return true;
      }
      if (holder.delayMs > 0) await new Promise(resolve => setTimeout(resolve, holder.delayMs));
      const result = applyClear(holder);
      holder.clearResponseAt = Date.now();
      await route.fulfill({ json: result });
      return true;
    }
    if (url.pathname.startsWith('/api/tasks/') && url.pathname.includes('/cover/')) {
      await route.fulfill({ contentType: 'image/png', body: logo });
      return true;
    }
    return false;
  });
}

async function newRepairsPage(browser, assets, logo, holder, { viewport, colorScheme, storageState }) {
  const context = await browser.newContext({
    storageState, viewport, colorScheme, reducedMotion: 'reduce', serviceWorkers: 'block',
  });
  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', error => pageErrors.push(error.message));
  await installMock(page, assets, logo, holder);
  await page.goto(`${origin}/next#/repairs`);
  await page.locator('#repair-queue-controls').waitFor({ timeout: 15000 });
  return { context, page, pageErrors };
}

async function main() {
  const assets = await buildBundle();
  const logo = await fsp.readFile(path.join(root, 'javsp_web/web/assets/javsp-logo.png'));
  const server = await startBackend();
  const browser = await chromium.launch(chromePath ? { executablePath: chromePath } : undefined);
  const failures = [];
  try {
    // Real backend contract for the new admin endpoint (empty DB: no-op clear).
    const apiContext = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: 'block' });
    const apiPage = await apiContext.newPage();
    await installRoutes(apiPage, assets, logo);
    await login(apiPage, 'admin', 'admin');
    const realClear = await apiContext.request.post(`${origin}${repairsPath}/clear`, {
      data: { request_id: `browser-real-clear-${Date.now()}`, confirm: true }, headers: { Origin: origin },
    });
    assert.equal(realClear.status(), 200, `real backend clear status=${realClear.status()}`);
    const realBody = await realClear.json();
    assert.equal(realBody.ok, true);
    assert.equal(realBody.cleared_jobs, 0);
    assert.equal(realBody.remaining_jobs, 0);
    const noConfirm = await apiContext.request.post(`${origin}${repairsPath}/clear`, {
      data: { request_id: `browser-real-clear-nc-${Date.now()}`, confirm: false }, headers: { Origin: origin },
    });
    assert.equal(noConfirm.status(), 400, 'real backend rejects missing confirm');
    const crossSite = await apiContext.request.post(`${origin}${repairsPath}/clear`, {
      data: { request_id: `browser-real-clear-cs-${Date.now()}`, confirm: true },
      headers: { Origin: 'https://evil.example', 'Sec-Fetch-Site': 'cross-site' },
    });
    assert.equal(crossSite.status(), 403, 'real backend rejects cross-site clear');
    const storage = await apiContext.storageState();
    await apiContext.close();

    // ---- Main flow: 1440 light, old failed batch + active + backup rows ----
    const mainHolder = makeHolder();
    const main = await newRepairsPage(browser, assets, logo, mainHolder, { viewport: { width: 1440, height: 900 }, colorScheme: 'light', storageState: storage });
    const page = main.page;
    assert.equal(await page.locator('#repair-queue [data-job-status="failed"]').count(), 0, 'terminal rows belong in history');
    const controls = page.locator('#repair-queue-controls');
    assert.equal(await controls.locator('.repair-progress-segments').count(), 1);
    assert.equal(await controls.locator('.repair-progress-segment').count(), 12);
    assert.equal(await controls.locator('.repair-progress-segment.is-complete').count(), 3);
    assert.equal(await controls.locator('.repair-progress-segment.is-current').getAttribute('data-stage'), 'remux');
    assert.match(await controls.innerText(), /正在让出：其他应用磁盘 I\/O 压力 36%/);
    assert.match(await controls.innerText(), /总进度约 49%.*预计剩余/s);
    await controls.getByRole('button', { name: '暂停', exact: true }).waitFor();
    await controls.getByRole('button', { name: '取消', exact: true }).click();
    await controls.getByRole('alertdialog').getByRole('button', { name: '取消', exact: true }).click();
    await page.getByRole('button', { name: '取消批次' }).click();
    await page.getByRole('alertdialog').getByRole('button', { name: '返回' }).click();
    await shot(page, 'current-light-1440');
    await controls.getByRole('button', { name: /3 项异常/ }).click();
    await page.locator('[data-batch-id="b_c151507e93222255"]').waitFor({ timeout: 15000 });
    const clearButton = page.locator('[data-repair-clear]');
    await clearButton.waitFor({ timeout: 10000 });
    assert.equal(await clearButton.textContent().then(text => text.trim()), '清除列表');
    assert.equal(await clearButton.isDisabled(), false, 'clear button enabled when terminal rows exist');
    assert.match(await clearButton.getAttribute('aria-label'), /清除列表（5 条终态记录）/);
    await assertContrast(page, ['.repair-clear-button'], 'clear-button-light');
    await assertNoOverflow(page, 'clear-list-light-1440');
    await shot(page, 'clear-list-light-1440');

    // Confirm is required; cancel sends no request.
    await clearButton.click();
    const confirmBox = page.locator('.repair-clear-confirm');
    await confirmBox.waitFor({ timeout: 5000 });
    const confirmText = await confirmBox.innerText();
    assert.match(confirmText, /只清除列表中的已完成\/失败\/已取消等终态记录/);
    assert.match(confirmText, /不删除原片、备份和备份记录/);
    assert.match(confirmText, /不影响正在运行、排队中的任务/);
    assert.match(confirmText, /所有批次共将清除 5 条列表记录/);
    assert.equal(await page.locator('.repair-dialog').count(), 0, '343 must not reuse the 340 batch dialog');
    assert.equal(mainHolder.posts.length, 0, 'opening confirmation must not send a request');
    await assertContrast(page, ['.repair-clear-confirm > span', '.repair-clear-confirm .button.primary'], 'clear-confirm-light');
    await assertNoOverflow(page, 'clear-confirm-light-1440');
    await shot(page, 'clear-confirm-light-1440');
    await confirmBox.getByRole('button', { name: '取消', exact: true }).click();
    await confirmBox.waitFor({ state: 'detached', timeout: 5000 });
    assert.equal(mainHolder.posts.length, 0, 'cancel must not send a request');
    // Keyboard: Enter on the focused clear button opens the same confirmation.
    await clearButton.focus();
    await page.keyboard.press('Enter');
    await confirmBox.waitFor({ timeout: 5000 });
    await confirmBox.getByRole('button', { name: '取消', exact: true }).click();
    await confirmBox.waitFor({ state: 'detached', timeout: 5000 });
    assert.equal(mainHolder.posts.length, 0, 'keyboard cancel sends no request');

    // Real confirm click: loading/disabled while pending, payload checked, refreshed list.
    mainHolder.delayMs = 350;
    await clearButton.click();
    await confirmBox.waitFor({ timeout: 5000 });
    await confirmBox.getByRole('button', { name: '确认清除列表' }).click();
    await page.waitForFunction(() => {
      const button = document.querySelector('[data-repair-clear]');
      return Boolean(button && button.disabled && button.textContent.includes('处理中'));
    }, null, { timeout: 5000 });
    assert.equal(await page.locator('.repair-clear-confirm .button').first().isDisabled(), true, 'confirm button disabled while pending');
    await page.locator('[data-repair-clear-result]').waitFor({ timeout: 10000 });
    await page.locator('[data-batch-id="b_c151507e93222255"]').waitFor({ state: 'detached', timeout: 10000 });
    assert.equal(mainHolder.posts.length, 1, 'exactly one clear request after confirm');
    const clearRequest = mainHolder.posts[0];
    assert.equal(clearRequest.payload.confirm, true, 'clear payload must carry confirm=true');
    assert.ok(typeof clearRequest.payload.request_id === 'string' && clearRequest.payload.request_id.length >= 8, 'clear payload carries request_id');
    assert.deepEqual(Object.keys(clearRequest.payload).sort(), ['confirm', 'request_id'], 'clear payload carries no ids/paths');
    const resultText = await page.locator('[data-repair-clear-result]').innerText();
    assert.match(resultText, /已清除 5 条任务记录、1 个空批次/);
    assert.match(resultText, /保留 2 条进行中\/排队任务/);
    assert.match(resultText, /保留 1 条与备份\/恢复相关的记录/);
    assert.match(resultText, /原片与备份均未删除/);
    // Active + backup-retained rows survive; queue/history tabs recount correctly.
    const queueSection = page.locator('#repair-queue');
    await page.getByRole('tab', { name: /历史/ }).press('ArrowLeft');
    await queueSection.locator('[data-job-status="running"]').waitFor();
    assert.equal(await queueSection.locator('[data-job-status="running"]').count(), 1, 'running job must stay');
    assert.equal(await queueSection.locator('[data-job-status="queued"]').count(), 1, 'queued job must stay');
    await page.getByRole('tab', { name: /备份/ }).click();
    await queueSection.locator('[data-job-status="success_retained"]').waitFor();
    assert.equal(await queueSection.locator('[data-job-status="success_retained"]').count(), 1, 'backup-retained job must stay');
    assert.equal(await queueSection.locator('[data-job-status="success"]').count(), 0, 'cleaned success row is cleared');
    assert.match(await page.locator('.repair-tabs').innerText(), /队列 \(2\)/);
    assert.match(await page.locator('.repair-tabs').innerText(), /历史 \(1\)/);
    assert.match(await page.locator('.repair-tabs').innerText(), /备份 \(1\)/);
    await assertContrast(page, ['.repair-clear-button', '[data-repair-clear-result]'], 'clear-result-light');
    await assertNoOverflow(page, 'clear-result-light-1440');
    await shot(page, 'clear-result-light-1440');

    // Keyboard focus ring check stays available via the global :focus-visible rule.
    await page.keyboard.press('Tab');
    const focusState = await page.evaluate(() => {
      const element = document.activeElement;
      if (!element) return null;
      const style = getComputedStyle(element);
      return { tag: element.tagName, outline: style.outlineStyle, width: style.outlineWidth };
    });
    assert.ok(focusState && focusState.outline !== 'none' && parseFloat(focusState.width) > 0,
      `focus outline missing ${JSON.stringify(focusState)}`);

    // Dark theme at 1440 on the same cleared state (screenshot) + contrast.
    await page.evaluate(() => { document.documentElement.dataset.theme = 'dark'; });
    await assertContrast(page, ['.repair-clear-button', '[data-repair-clear-result]'], 'clear-result-dark');
    await assertNoOverflow(page, 'clear-result-dark-1440');
    await shot(page, 'clear-result-dark-1440');
    // Dark populated + confirm screens for visual parity.
    const darkHolder = makeHolder();
    const dark = await newRepairsPage(browser, assets, logo, darkHolder, { viewport: { width: 1440, height: 900 }, colorScheme: 'dark', storageState: storage });
    await dark.page.getByRole('tab', { name: /历史/ }).click();
    await dark.page.locator('[data-batch-id="b_c151507e93222255"]').waitFor({ timeout: 15000 });
    await assertContrast(dark.page, ['.repair-clear-button'], 'clear-button-dark');
    await assertNoOverflow(dark.page, 'clear-list-dark-1440');
    await shot(dark.page, 'clear-list-dark-1440');
    await dark.page.locator('[data-repair-clear]').click();
    await dark.page.locator('.repair-clear-confirm').waitFor({ timeout: 5000 });
    await assertContrast(dark.page, ['.repair-clear-confirm > span', '.repair-clear-confirm .button.primary'], 'clear-confirm-dark');
    await assertNoOverflow(dark.page, 'clear-confirm-dark-1440');
    await shot(dark.page, 'clear-confirm-dark-1440');
    await dark.context.close();

    // ---- Mobile 390 light/dark: populated, confirm, result + touch targets ----
    for (const scheme of ['light', 'dark']) {
      const holder = makeHolder();
      const mobile = await newRepairsPage(browser, assets, logo, holder, { viewport: { width: 390, height: 844 }, colorScheme: scheme, storageState: storage });
      await shot(mobile.page, `current-${scheme}-390`);
      await mobile.page.getByRole('tab', { name: /历史/ }).click();
      await mobile.page.locator('[data-batch-id="b_c151507e93222255"]').waitFor({ timeout: 15000 });
      await assertNoOverflow(mobile.page, `clear-list-${scheme}-390`);
      await shot(mobile.page, `clear-list-${scheme}-390`);
      await mobile.page.locator('[data-repair-clear]').click();
      await mobile.page.locator('.repair-clear-confirm').waitFor({ timeout: 5000 });
      await assertNoOverflow(mobile.page, `clear-confirm-${scheme}-390`);
      const small = await mobile.page.evaluate(() => {
        const out = [];
        for (const selector of ['[data-repair-clear]', '.repair-clear-confirm .button']) {
          for (const element of document.querySelectorAll(selector)) {
            const rect = element.getBoundingClientRect();
            if (rect.width === 0 && rect.height === 0) continue;
            if (rect.height < 43.5) out.push({ selector, height: Math.round(rect.height * 10) / 10, text: (element.textContent || '').trim().slice(0, 16) });
          }
        }
        return out;
      });
      assert.deepEqual(small, [], `clear-${scheme}-390 touch targets below 44px: ${JSON.stringify(small)}`);
      await shot(mobile.page, `clear-confirm-${scheme}-390`);
      await mobile.page.locator('.repair-clear-confirm').getByRole('button', { name: '确认清除列表' }).click();
      await mobile.page.locator('[data-repair-clear-result]').waitFor({ timeout: 10000 });
      await mobile.page.locator('[data-batch-id="b_c151507e93222255"]').waitFor({ state: 'detached', timeout: 10000 });
      await assertNoOverflow(mobile.page, `clear-result-${scheme}-390`);
      await shot(mobile.page, `clear-result-${scheme}-390`);
      await mobile.context.close();
    }

    // 351: the button comes from allowed_actions, never from the status alone.
    const retained = makeHolder({ activeJobs: false, backupJob: false });
    Object.assign(retained.jobs[0], { code: 'CONFLICT', detail: '待替换文件扩展属性与源文件冲突', backup_state: 'ready', backup_bytes: 5 * 1024 ** 3, allowed_actions: ['retry', 'cleanup'] });
    const cleanup = await newRepairsPage(browser, assets, logo, retained, { viewport: { width: 390, height: 844 }, colorScheme: 'dark', storageState: storage });
    await cleanup.page.getByRole('tab', { name: /历史/ }).click();
    const row = cleanup.page.locator('[data-job-id="j_failed_1"]');
    const button = row.getByRole('button', { name: '清理备份', exact: true });
    await button.press('Enter');
    assert.equal(await cleanup.page.getByRole('button', { name: '清理备份', exact: true }).count(), 1);
    assert.match(await row.innerText(), /永久删除本次临时原片备份，不改动当前影片文件/);
    assert.ok((await button.boundingBox()).height >= 44);
    await assertNoOverflow(cleanup.page, 'failed cleanup');
    await shot(cleanup.page, 'failed-cleanup-dark-390');
    await row.getByRole('button', { name: '取消' }).click();
    assert.equal(retained.posts.length, 0);
    await button.click();
    const confirm = row.getByRole('button', { name: '确认清理备份' });
    await confirm.click();
    await row.getByText(/操作失败/).waitFor();
    await confirm.click();
    await row.getByText('处理中…').first().waitFor();
    await row.getByText('备份：已删除').waitFor();
    assert.equal(retained.posts.length, 2);
    const { request_id, ...payload } = retained.posts[1];
    assert.ok(request_id && request_id !== retained.posts[0].request_id);
    assert.deepEqual(payload, { action: 'cleanup', version: 2, id: 'j_failed_1', scope: 'job', confirm: true });
    assert.equal(await button.count(), 0);
    await row.getByRole('button', { name: '重试' }).waitFor();
    assert.deepEqual(cleanup.pageErrors, []);
    await cleanup.context.close();

    // 354: cleaning publishes its own non-measured stage instead of keeping the
    // failed attempt's stale 原子替换 0% / 总进度约 93%.
    const cleaningHolder = makeHolder({ failedBatch: false, backupJob: false });
    Object.assign(cleaningHolder.jobs[0], {
      status: 'cleaning', stage: 'cleaning', stage_pct: 0, overall_pct: 99,
      eta_seconds: null, allowed_actions: [], finished_at: '',
    });
    const cleaning = await newRepairsPage(browser, assets, logo, cleaningHolder, { viewport: { width: 390, height: 844 }, colorScheme: 'dark', storageState: storage });
    const cleaningControls = cleaning.page.locator('#repair-queue-controls');
    await cleaningControls.locator('[data-job-status="cleaning"]').waitFor({ timeout: 15000 });
    const cleaningText = await cleaningControls.innerText();
    assert.match(cleaningText, /清理中/);
    assert.match(cleaningText, /清理备份中…/);
    assert.doesNotMatch(cleaningText, /原子替换|总进度约|预计剩余/);
    const cleaningProgress = cleaningControls.locator('.repair-progress-segments');
    assert.equal(await cleaningProgress.count(), 1);
    assert.equal(await cleaningProgress.getAttribute('aria-label'), '清理备份中');
    assert.equal(await cleaningControls.locator('.repair-progress-segment[data-stage="cleaning"]').getAttribute('data-unmeasured'), 'true');
    assert.equal(await cleaningControls.locator('.repair-progress-segment[data-stage="cleaning"]').getAttribute('aria-valuenow'), null, 'cleaning segment must stay indeterminate');
    await assertNoOverflow(cleaning.page, 'cleaning-dark-390');
    await shot(cleaning.page, 'cleaning-dark-390');
    assert.deepEqual(cleaning.pageErrors, []);
    await cleaning.context.close();

    // ---- Empty/disabled state: only active jobs, no terminal list rows ----
    const emptyHolder = makeHolder({ failedBatch: false, activeJobs: true, backupJob: false });
    const empty = await newRepairsPage(browser, assets, logo, emptyHolder, { viewport: { width: 1440, height: 900 }, colorScheme: 'light', storageState: storage });
    const emptyButton = empty.page.locator('[data-repair-clear]');
    await emptyButton.waitFor({ timeout: 10000 });
    assert.equal(await emptyButton.isDisabled(), true, 'clear button disabled when no clearable rows exist');
    assert.match(await emptyButton.getAttribute('title'), /没有可清除的终态列表记录/);
    await empty.page.getByRole('tab', { name: /历史/ }).click();
    await empty.page.getByText('暂无历史任务').waitFor({ timeout: 10000 });
    await assertNoOverflow(empty.page, 'clear-empty-light-1440');
    await shot(empty.page, 'clear-empty-light-1440');
    await empty.page.setViewportSize({ width: 390, height: 844 });
    await assertNoOverflow(empty.page, 'clear-empty-light-390');
    await shot(empty.page, 'clear-empty-light-390');
    await empty.context.close();

    // ---- Error + retry + batch filter cleanup ----
    const errorHolder = makeHolder();
    errorHolder.failNextClear = 1;
    const errorPage = await newRepairsPage(browser, assets, logo, errorHolder, { viewport: { width: 1440, height: 900 }, colorScheme: 'light', storageState: storage });
    await errorPage.page.goto(`${origin}/next#/repairs?batch=b_c151507e93222255&tab=history`);
    await errorPage.page.locator('[data-batch-id="b_c151507e93222255"]').waitFor({ timeout: 15000 });
    assert.match(errorPage.page.url(), /batch=b_c151507e93222255/);
    await errorPage.page.locator('[data-repair-clear]').click();
    await errorPage.page.locator('.repair-clear-confirm').getByRole('button', { name: '确认清除列表' }).click();
    await errorPage.page.locator('[data-repair-clear-error]').waitFor({ timeout: 10000 });
    assert.match(await errorPage.page.locator('[data-repair-clear-error]').innerText(), /清除列表失败/);
    assert.equal(await errorPage.page.locator('[data-batch-id="b_c151507e93222255"]').count(), 1, 'failed clear keeps the list intact');
    await shot(errorPage.page, 'clear-error-light-1440');
    // Retry (state unchanged) succeeds and clears the now-empty filtered batch,
    // dropping the stale ?batch= filter from the URL.
    await errorPage.page.locator('[data-repair-clear]').click();
    await errorPage.page.locator('.repair-clear-confirm').getByRole('button', { name: '确认清除列表' }).click();
    await errorPage.page.locator('[data-repair-clear-result]').waitFor({ timeout: 10000 });
    await errorPage.page.locator('[data-batch-id="b_c151507e93222255"]').waitFor({ state: 'detached', timeout: 10000 });
    await errorPage.page.waitForFunction(() => !location.hash.includes('batch='), null, { timeout: 5000 });
    assert.equal(await errorPage.page.getByRole('button', { name: '显示全部批次' }).count(), 0, 'stale batch filter cleared after removing its batch');
    assert.equal(errorPage.pageErrors.length, 0, `page errors: ${errorPage.pageErrors.join('; ')}`);
    await errorPage.context.close();

    assert.deepEqual(main.pageErrors, [], `page errors: ${main.pageErrors.join('; ')}`);
    assert.deepEqual(failures, []);
    await main.context.close();
    console.log('repair clear-list browser check passed: confirm/cancel, payload, loading/disabled, terminal clear with active+backup retention, 354 cleaning stage label, empty/disabled state, error retry, stale batch filter cleanup, real backend contract, keyboard/touch/overflow/contrast, light/dark 1440/390 screenshots');
  } finally {
    await browser.close().catch(() => {});
    await server.stop();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
