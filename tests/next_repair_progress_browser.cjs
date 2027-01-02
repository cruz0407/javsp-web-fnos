// 359 · Segmented total repair progress real browser check.
//
// Starts the real Go backend (empty data dir, no mkvmerge needed) for login and
// loads the real Vite bundle. The repair snapshot is served by an isolated
// route override so each backend stage/percentage pair renders a current job.
// Verifies segment widths/gaps/order, current/completed/pending fills, aria and
// title labels, overall fallback, cleaning's unmeasured bar, paused mapping,
// details legend, keyboard focus, contrast, touch targets, no horizontal
// overflow and light/dark 1440/390 screenshots.
//
// Run from repo root:
//   GO=... NEXT_REPAIR_PROGRESS_SCREENSHOTS=docs/reports/359-segmented-progress \
//     node tests/next_repair_progress_browser.cjs
const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const fsp = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const root = path.resolve(__dirname, '..');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || path.join(root, 'frontend/node_modules/playwright'));
const output = process.env.NEXT_REPAIR_PROGRESS_SCREENSHOTS && path.resolve(root, process.env.NEXT_REPAIR_PROGRESS_SCREENSHOTS);
const port = Number(process.env.NEXT_REPAIR_PROGRESS_PORT || 18974);
const origin = `http://127.0.0.1:${port}`;
const repairsPath = '/api/library/video-repairs';
const compatPath = '/api/library/video-compatibility';
const chromePath = process.env.JAVSP_CHROMIUM || undefined;
const weights = [3, 16, 20, 26, 2, 8, 10, 8, 2, 2, 2, 1];
const stages = ['preflight', 'extract', 'rebuild', 'remux', 'verify', 'output_digest', 'backing_up', 'backup_digest', 'replacing', 'post_verify', 'refresh', 'cleaning'];
const names = { preflight: '预检', extract: '抽流', rebuild: '重建时间戳', remux: '回封', verify: '快速校验', output_digest: '计算候选摘要', backing_up: '备份并核对原片', backup_digest: '复读校验备份', replacing: '原子替换', post_verify: '替换后快速校验', refresh: '刷新兼容性', cleaning: '清理备份' };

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
  const tmp = await fsp.mkdtemp(path.join(os.tmpdir(), 'javsp-repair-progress-'));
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
      if (health?.ok) return { stop };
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

async function login(page) {
  await page.goto(`${origin}/next#/library`);
  await page.getByLabel('用户名').fill('admin');
  await page.getByLabel('密码').fill('admin');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor({ timeout: 15000 });
}

async function shot(page, name, fullPage = true) {
  if (!output) return;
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

function makeJob(extra = {}) {
  const t = '2026-12-30T08:00:00Z';
  return {
    id: 'j_progress', batch_id: 'b_progress', film_id: 'film-progress', version: 2, status: 'running',
    stage: 'remux', stage_done: 42, stage_total: 100, stage_pct: 42, overall_pct: 49,
    rate: '2997/100', speed: { value: 30.2, unit: 'frame' }, eta_seconds: 90,
    attempt: 1, code: '', backup_state: 'none', allowed_actions: ['pause', 'cancel'],
    created_at: t, updated_at: t, finished_at: '', ...extra,
  };
}

function makeHolder(job) {
  return { jobs: [job], batches: [{ id: 'b_progress', created_at: '2026-12-30T08:00:00Z', order_mode: 'selected', schedule: 'now', paused: false, cancel_requested: false, version: 1 }] };
}

function snapshot(holder) {
  const jobs = holder.jobs;
  const counts = {};
  for (const job of jobs) counts[job.status] = (counts[job.status] || 0) + 1;
  const active = jobs.filter(job => ['running', 'verifying', 'backing_up', 'replacing', 'post_verifying', 'refreshing', 'cleaning', 'restoring'].includes(job.status)).length;
  const batches = holder.batches.map(batch => {
    const scoped = jobs.filter(job => job.batch_id === batch.id);
    const batchCounts = {};
    for (const job of scoped) batchCounts[job.status] = (batchCounts[job.status] || 0) + 1;
    const activeCount = scoped.filter(job => ['queued', 'running', 'verifying', 'backing_up', 'replacing', 'post_verifying', 'refreshing', 'cleaning', 'restoring', 'awaiting_playback'].includes(job.status)).length;
    return { ...batch, counts: batchCounts, summary: activeCount > 0 ? 'active' : 'pending' };
  });
  return {
    available: true, reason_code: '', reason: '', deployment: { gate: 'auto', root_source: 'media_dir' },
    policy: {
      version: 5, enabled: true, max_active: 1, priority: 'low', decode_threads: 1, io_mib_s: 0, cpu_percent: 0,
      rss_mib: 512, reserve_gib: 5, adaptive_yield: true, hardware_decode: 'auto', hardware_encode: 'off',
      window_enabled: false, window_start: '01:00', window_end: '06:00', auto_delete_verified_backup: true, require_playback: false,
    },
    resources: {
      priority: { requested: 'low', observed: 'nice=19', state: 'applied' }, nice: { requested: '19', observed: '19', state: 'applied' },
      io_priority: { requested: 'idle', observed: 'idle', state: 'applied' }, cgroup: { requested: 'off', observed: 'none', state: 'off' },
      adaptive_yield: { requested: 'on', observed: 'system', state: 'applied' }, cpu_cap: { requested: 'off', observed: 'off', state: 'off' },
      io_cap: { requested: 'off', observed: 'off', state: 'off' }, rss_watch: { requested: '512 MiB', observed: 'monitor-only', state: 'applied' },
      summary: '低优先级 · 全天可运行', yielding: false, yield: { reason: 'idle' },
    },
    hardware: {
      decode: { requested: 'auto', available: false, backend: 'cpu', state: 'unsupported', reason: '未发现 /dev/dri/renderD*', h264: false, hevc_main8: false, hevc_main10: false, av1: false },
      encode: { requested: 'off', available: false, enabled: false, state: 'unsupported', reason: '未发现 VAAPI 渲染设备' },
    },
    queue: { active, busy_job_id: active ? jobs[0].id : '', counts, wait_reason: active ? '正在处理队列中的任务' : '队列空闲', window: '全天可运行', enabled: true, free_bytes: 80 * 1024 ** 3, retained_bytes: 0, recovery_notices: [] },
    batches, jobs, next_cursor: '',
  };
}

async function installMock(page, assets, logo, holder) {
  await installRoutes(page, assets, logo, async (route, url, request) => {
    if (url.pathname === repairsPath && request.method() === 'GET') { await route.fulfill({ json: snapshot(holder) }); return true; }
    if (url.pathname === `${repairsPath}/job`) {
      const job = holder.jobs.find(item => item.id === url.searchParams.get('id')) || holder.jobs[0];
      await route.fulfill({ json: { job, events: [], checks: {}, backup: { state: job.backup_state, bytes: 0, retained: false, restorable: false, can_cleanup: false }, allowed_actions: job.allowed_actions } });
      return true;
    }
    if (url.pathname === compatPath && request.method() === 'GET') {
      await route.fulfill({ json: { summary: { total: 0, checked: 0, risky: 0, missing_ctts_only: 0, safe: 0, missing_paths: 0, unsupported: 0, errors: 0, b_frames: 0 }, scan: { running: false, total: 0, checked: 0, scanned: 0, reused: 0, missing: 0, unsupported: 0, errors: 0, risky: 0 }, generated_at: '2026-12-30T08:00:00Z', items: [] } });
      return true;
    }
    if (url.pathname.startsWith('/api/tasks/') && url.pathname.includes('/cover/')) { await route.fulfill({ contentType: 'image/png', body: logo }); return true; }
    return false;
  });
}

async function openRepairs(browser, assets, logo, holder, { width, scheme, storageState }) {
  const context = await browser.newContext({ storageState, viewport: { width, height: 900 }, colorScheme: scheme, reducedMotion: 'reduce', serviceWorkers: 'block' });
  const page = await context.newPage();
  const pageErrors = [];
  page.on('pageerror', error => pageErrors.push(error.message));
  await installMock(page, assets, logo, holder);
  await page.goto(`${origin}/next#/repairs`);
  await page.locator('#repair-queue-controls').waitFor({ timeout: 15000 });
  return { context, page, pageErrors };
}

async function segmentAudit(page) {
  return page.evaluate(() => {
    const bar = document.querySelector('.repair-progress-segments');
    if (!bar) return null;
    const barRect = bar.getBoundingClientRect();
    const segments = [...bar.querySelectorAll('.repair-progress-segment')].map(element => {
      const rect = element.getBoundingClientRect();
      const fill = element.querySelector('.repair-progress-segment-fill');
      const fillRect = fill?.getBoundingClientRect();
      return {
        stage: element.dataset.stage, state: element.dataset.state,
        unmeasured: element.dataset.unmeasured, role: element.getAttribute('role'),
        aria: element.getAttribute('aria-label'), title: element.getAttribute('title'),
        value: element.getAttribute('aria-valuenow'), 'aria-busy': element.getAttribute('aria-busy'),
        width: rect.width, left: rect.left, right: rect.right, flexGrow: getComputedStyle(element).flexGrow,
        fillWidth: fillRect ? fillRect.width : 0,
      };
    });
    const summary = document.querySelector('.repair-progress-more > summary');
    const details = document.querySelector('.repair-progress-more');
    return {
      segments, barWidth: barRect.width, barLeft: barRect.left, barRight: barRect.right,
      groupLabel: bar.getAttribute('aria-label'), tabIndex: bar.tabIndex,
      summaryText: summary?.textContent?.trim(), detailsOpen: details?.open ?? null,
      progressHeight: document.querySelector('.repair-progress')?.getBoundingClientRect().height,
      scrollWidth: document.documentElement.scrollWidth, innerWidth: window.innerWidth,
    };
  });
}

async function assertSegments(page, expected) {
  const audit = await segmentAudit(page);
  assert.ok(audit, `${expected.label}: segmented progress missing`);
  assert.equal(audit.segments.length, 12, `${expected.label}: segment count`);
  assert.equal(audit.segments.map(segment => segment.stage).join(','), stages.join(','), `${expected.label}: stage order`);
  const gapTotal = 11 * 2;
  const contentWidth = audit.barWidth - gapTotal;
  for (const [index, segment] of audit.segments.entries()) {
    const name = expected.currentLabel && segment.state === 'current' ? expected.currentLabel : names[segment.stage];
    assert.equal(segment.role, 'progressbar', `${expected.label}: ${segment.stage} role`);
    assert.equal(segment.flexGrow, String(weights[index]), `${expected.label}: ${segment.stage} weight`);
    assert.equal(segment.aria, segment.title, `${expected.label}: ${segment.stage} title matches aria`);
    assert.match(segment.aria, new RegExp(`^${name}：(已完成|未开始|进行中|当前 \\d+%)$`), `${expected.label}: ${segment.stage} aria ${segment.aria}`);
    if (index > 0) assert.ok(segment.left - audit.segments[index - 1].right >= 1.5, `${expected.label}: ${segment.stage} gap visible`);
    const expectedWidth = contentWidth * weights[index] / 100;
    assert.ok(Math.abs(segment.width - expectedWidth) <= Math.max(1.2, expectedWidth * 0.08),
      `${expected.label}: ${segment.stage} width ${segment.width.toFixed(2)} expected ~${expectedWidth.toFixed(2)}`);
  }
  assert.ok(Math.abs((audit.segments[11].right - audit.segments[0].left) - audit.barWidth) <= 1, `${expected.label}: bar spans full width`);
  assert.ok(audit.tabIndex === 0, `${expected.label}: bar focusable`);
  assert.equal(audit.detailsOpen, false, `${expected.label}: legend collapsed by default`);
  assert.ok(audit.progressHeight <= (expected.width <= 390 ? 120 : 100), `${expected.label}: progress should stay compact (${audit.progressHeight})`);
  const current = audit.segments.filter(segment => segment.state === 'current');
  assert.equal(current.length, 1, `${expected.label}: one current segment`);
  if (expected.unmeasured) {
    assert.equal(current[0].stage, 'cleaning');
    assert.equal(current[0].unmeasured, 'true');
    assert.equal(current[0].value, null, `${expected.label}: unmeasured segment has no value`);
    assert.equal(current[0].aria, '清理备份：进行中');
    assert.equal(audit.segments.filter(segment => segment.state === 'complete').length, 11);
    assert.equal(audit.groupLabel, '清理备份中');
  } else {
    assert.equal(current[0].stage, expected.currentStage, `${expected.label}: current stage`);
    assert.equal(current[0].value, String(expected.currentPct), `${expected.label}: current value`);
    assert.equal(audit.segments.filter(segment => segment.state === 'complete').length, stages.indexOf(expected.currentStage), `${expected.label}: completed count`);
    assert.equal(audit.summaryText, `各阶段 ${stages.indexOf(expected.currentStage)}/12`);
    assert.match(audit.groupLabel, /^分段总进度：/);
  }
  await assertNoOverflow(page, expected.label);
  return audit;
}

async function main() {
  const assets = await buildBundle();
  const logo = await fsp.readFile(path.join(root, 'javsp_web/web/assets/javsp-logo.png'));
  const server = await startBackend();
  const browser = await chromium.launch(chromePath ? { executablePath: chromePath } : undefined);
  try {
    const apiContext = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: 'block' });
    const apiPage = await apiContext.newPage();
    await installRoutes(apiPage, assets, logo);
    await login(apiPage);
    const storage = await apiContext.storageState();
    await apiContext.close();

    const scenarios = [
      { key: 'extract', stage: 'extract', stage_pct: 60, overall_pct: 12, eta: 130, speed: { value: 24.5, unit: 'frame' }, shots: [{ width: 1440, scheme: 'light' }, { width: 390, scheme: 'light' }] },
      { key: 'rebuild', stage: 'rebuild', stage_pct: 35, overall_pct: 26, eta: 75, speed: { value: 12.1, unit: 'step' }, shots: [{ width: 1440, scheme: 'light' }] },
      { key: 'remux', stage: 'remux', stage_pct: 42, overall_pct: 49, eta: 90, speed: { value: 30.2, unit: 'frame' }, shots: [{ width: 1440, scheme: 'light' }, { width: 1440, scheme: 'dark' }, { width: 390, scheme: 'light' }, { width: 390, scheme: 'dark' }] },
      { key: 'verify', stage: 'verify', stage_pct: 50, overall_pct: 66, eta: 20, speed: null, shots: [{ width: 1440, scheme: 'light' }, { width: 390, scheme: 'light' }] },
      { key: 'backing_up', stage: 'backing_up', stage_pct: 58, overall_pct: 80, eta: 45, speed: { value: 120.4, unit: 'bytes' }, shots: [{ width: 1440, scheme: 'light' }, { width: 1440, scheme: 'dark' }] },
      { key: 'post_verify', stage: 'post_verify', stage_pct: 50, overall_pct: 96, eta: 12, speed: null, shots: [{ width: 1440, scheme: 'light' }, { width: 390, scheme: 'dark' }] },
      { key: 'cleaning', status: 'cleaning', stage: 'cleaning', stage_pct: 0, overall_pct: 99, eta: null, speed: null, unmeasured: true, allowedActions: [], shots: [{ width: 1440, scheme: 'light' }, { width: 1440, scheme: 'dark' }, { width: 390, scheme: 'light' }, { width: 390, scheme: 'dark' }] },
    ];

    for (const scenario of scenarios) {
      for (const { width, scheme } of scenario.shots) {
        const job = makeJob({ stage: scenario.stage, stage_pct: scenario.stage_pct, overall_pct: scenario.overall_pct,
          eta_seconds: scenario.eta, speed: scenario.speed,
          ...(scenario.status ? { status: scenario.status } : {}),
          ...(scenario.allowedActions ? { allowed_actions: scenario.allowedActions } : {}) });
        const holder = makeHolder(job);
        const label = `${scenario.key}-${scheme}-${width}`;
        const { context, page, pageErrors } = await openRepairs(browser, assets, logo, holder, { width, scheme, storageState: storage });
        const controls = page.locator('#repair-queue-controls');
        await controls.locator('.repair-progress-segments').waitFor({ timeout: 10000 });
        const bodyText = await controls.innerText();
        if (scenario.unmeasured) {
          assert.match(bodyText, /清理中/);
          assert.match(bodyText, /清理备份中…/);
          assert.doesNotMatch(bodyText, /原子替换|总进度约|预计剩余|99%|回封/);
        } else {
          assert.ok(bodyText.includes(`${names[scenario.stage]} ${scenario.stage_pct}% · 总进度约 ${scenario.overall_pct}%`), `${label}: label text ${bodyText.slice(0, 120)}`);
          assert.match(bodyText, /预计剩余/);
        }
        await assertSegments(page, { label, width, currentStage: scenario.stage, currentPct: scenario.stage_pct, unmeasured: !!scenario.unmeasured });
        await assertContrast(page, ['.repair-progress-labels > span', '.repair-progress-more > summary'], `${label} labels`);
        // Keyboard focus reaches the bar and keeps a visible focus ring.
        await page.locator('.repair-progress-segments').focus();
        const focusOutline = await page.locator('.repair-progress-segments').evaluate(element => {
          const style = getComputedStyle(element);
          return { style: style.outlineStyle, width: parseFloat(style.outlineWidth) };
        });
        assert.ok(focusOutline.style !== 'none' && focusOutline.width > 0, `${label}: bar focus ring ${JSON.stringify(focusOutline)}`);
        if (width <= 390) {
          const summaryHeight = await page.locator('.repair-progress-more > summary').evaluate(element => element.getBoundingClientRect().height);
          assert.ok(summaryHeight >= 43.5, `${label}: legend summary touch target ${summaryHeight}`);
        }
        await shot(page, label);
        // Expanded legend gives every stage name and its percentage/state.
        const summary = page.locator('.repair-progress-more > summary');
        await summary.focus();
        await page.keyboard.press('Enter');
        await page.locator('.repair-progress-stages').waitFor({ timeout: 5000 });
        const items = await page.locator('.repair-progress-stages li').evaluateAll(list => list.map(item => ({ text: item.innerText.replace(/\s+/g, ' ').trim(), aria: item.getAttribute('aria-label') })));
        assert.equal(items.length, 12, `${label}: legend entries`);
        if (scenario.unmeasured) {
          assert.equal(items[11].text, '清理备份 进行中');
          assert.equal(items[11].aria, '清理备份：进行中');
        } else {
          const currentIndex = stages.indexOf(scenario.stage);
          assert.equal(items[currentIndex].text, `${names[scenario.stage]} 当前 ${scenario.stage_pct}%`);
          assert.equal(items[currentIndex].aria, `${names[scenario.stage]}：当前 ${scenario.stage_pct}%`);
          if (currentIndex > 0) assert.equal(items[0].text, '预检 已完成');
          if (currentIndex < 11) assert.equal(items[11].text, '清理备份 未开始');
        }
        await assertContrast(page, ['.repair-progress-stage-name', '.repair-progress-stage-state', '.repair-progress-stages li.is-current .repair-progress-stage-state'], `${label} legend`);
        await assertNoOverflow(page, `${label} legend-open`);
        if ((scenario.key === 'remux' && scheme === 'light' && (width === 1440 || width === 390))) {
          await shot(page, `remux-legend-open-${scheme}-${width}`);
        }
        assert.deepEqual(pageErrors, [], `${label}: page errors`);
        await context.close();
      }
    }

    // Paused job lives in the queue list; its bar still maps the saved stage.
    const pausedHolder = makeHolder(makeJob({ status: 'paused', stage: 'remux', stage_pct: 42, overall_pct: 49, allowed_actions: ['resume', 'cancel'], speed: { value: 30.2, unit: 'frame' } }));
    const paused = await openRepairs(browser, assets, logo, pausedHolder, { width: 390, scheme: 'dark', storageState: storage });
    const pausedRow = paused.page.locator('[data-job-status="paused"]');
    await pausedRow.locator('.repair-progress-segments').waitFor({ timeout: 10000 });
    const pausedText = await pausedRow.innerText();
    assert.match(pausedText, /回封 42% · 总进度约 49%/);
    assert.doesNotMatch(pausedText, /预计剩余/);
    await assertSegments(paused.page, { label: 'paused-remux-dark-390', width: 390, currentStage: 'remux', currentPct: 42, unmeasured: false });
    await assertContrast(paused.page, ['.repair-progress-labels > span'], 'paused labels');
    await shot(paused.page, 'paused-remux-dark-390');
    assert.deepEqual(paused.pageErrors, []);
    await paused.context.close();

    // Unknown newer stage and missing overall_pct must not crash or lose progress.
    const unknownHolder = makeHolder(makeJob({ stage: 'future_phase', stage_pct: 50, overall_pct: 0, eta_seconds: null, speed: null }));
    const unknown = await openRepairs(browser, assets, logo, unknownHolder, { width: 1440, scheme: 'light', storageState: storage });
    const unknownControls = unknown.page.locator('#repair-queue-controls');
    await unknownControls.locator('.repair-progress-segments').waitFor({ timeout: 10000 });
    const unknownText = await unknownControls.innerText();
    assert.match(unknownText, /future_phase 50% · 总进度约 50%/, `unknown fallback text ${unknownText.slice(0, 120)}`);
    await assertSegments(unknown.page, { label: 'unknown-light-1440', width: 1440, currentStage: 'remux', currentPct: 42, currentLabel: 'future_phase', unmeasured: false });
    const unknownCurrent = await unknownControls.locator('.repair-progress-segment.is-current').getAttribute('aria-label');
    assert.equal(unknownCurrent, 'future_phase：当前 42%');
    await assertNoOverflow(unknown.page, 'unknown-light-1440');
    assert.deepEqual(unknown.pageErrors, []);
    await shot(unknown.page, 'unknown-light-1440');
    await unknown.context.close();

    console.log('repair segmented progress browser check passed: stage weights/order, widths/gaps, completed/current/pending fill, labels/aria/title, overall fallback, unknown stage, cleaning unmeasured, paused, legend keyboard/contrast/touch/overflow, light+dark 1440/390 screenshots');
  } finally {
    await browser.close().catch(() => {});
    await server.stop();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
