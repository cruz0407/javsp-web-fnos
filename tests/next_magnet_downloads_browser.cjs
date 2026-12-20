const assert = require('node:assert/strict');
const { createServer } = require('node:http');
const { readFile, stat } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require('../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const webDir = path.join(root, 'javsp_web', 'web');

function nowSeconds() {
  return Math.floor(Date.now() / 1000);
}

function baseSettings() {
  return {
    enabled: false,
    service_url: '',
    token_set: false,
    root_map: [],
    allowed_roots: [],
    service_target_dir: '',
    auto_scrape: false,
    preset_id: 'default',
    poll_interval_seconds: 10,
    stability_seconds: 15,
  };
}

function createFixtureState() {
  const settings = baseSettings();
  const jobs = [];
  const calls = [];
  return {
    settings,
    jobs,
    calls,
    handler(request, body) {
      const url = new URL(request.url, 'http://127.0.0.1');
      const pathname = url.pathname;
      calls.push(`${request.method} ${pathname}`);
      if (request.method === 'GET' && pathname === '/api/auth/me') {
        return [200, { username: 'preview-admin', display_name: '预览管理员', role: 'admin' }];
      }
      if (request.method === 'GET' && pathname === '/api/image-search/settings') {
        return [200, { enabled: false }];
      }
      if (request.method === 'GET' && pathname === '/api/downloads') {
        return [200, { takeover_enabled: false, downloaders: [] }];
      }
      if (request.method === 'GET' && pathname === '/api/download-manager/settings') {
        return [200, settings];
      }
      if (request.method === 'PUT' && pathname === '/api/download-manager/settings') {
        const token = String(body.token || '');
        settings.enabled = Boolean(body.enabled);
        settings.service_url = String(body.service_url || '');
        settings.token_set = settings.token_set || token.length > 0;
        settings.root_map = Array.isArray(body.root_map) ? body.root_map : settings.root_map;
        settings.service_target_dir = String(body.service_target_dir || '');
        settings.auto_scrape = Boolean(body.auto_scrape);
        settings.preset_id = String(body.preset_id || 'default');
        settings.poll_interval_seconds = Number(body.poll_interval_seconds || 10);
        settings.stability_seconds = Number(body.stability_seconds || 15);
        return [200, settings];
      }
      if (request.method === 'POST' && pathname === '/api/download-manager/test') {
        return [200, { ok: true, health: { version: '1.2.18', allowed_roots_count: 1 } }];
      }
      if (request.method === 'GET' && pathname === '/api/download-manager/jobs') {
        return [200, { jobs }];
      }
      if (request.method === 'POST' && pathname === '/api/download-manager/jobs') {
        const magnet = String(body.magnet || '');
        if (!magnet.startsWith('magnet:') || !magnet.includes('urn:btih:')) {
          return [400, { detail: '仅支持磁力链接 (magnet:)' }];
        }
        if (!settings.enabled) return [403, { detail: '下载管理已关闭' }];
        const job = {
          id: 'gy-browser-1',
          name: String(body.name || 'ABC-123'),
          magnet_hash: 'browser-hash',
          status: 'downloading',
          stage: '下载到本地',
          cloud_task_id: 'cloud-browser-1',
          target_dir: settings.service_target_dir,
          landing_dir: `${settings.service_target_dir}/gy-browser-1`,
          attempts: 0,
          error: '',
          poll_error: '',
          can_retry: false,
          created_at: nowSeconds(),
          updated_at: nowSeconds(),
          progress: { completed_files: 0, verified_files: 0, total_files: 2, percent: 0 },
          files: [],
          scrape: { status: 'none', task_id: '', external_ref: '', reused: false, files: [], error: '', submitted_at: 0 },
          can_scrape: false,
        };
        jobs.unshift(job);
        return [201, { job, deduplicated: false }];
      }
      const match = pathname.match(/^\/api\/download-manager\/jobs\/([^/]+)\/(refresh|scrape)$/);
      if (request.method === 'POST' && match) {
        const job = jobs.find(item => item.id === match[1]);
        if (!job) return [404, { detail: '下载作业不存在' }];
        if (match[2] === 'refresh') {
          job.status = 'local_done';
          job.stage = '下载完成，刮削待核对';
          job.progress = { completed_files: 2, verified_files: 2, total_files: 2, percent: 100 };
          job.files = [
            { file_id: 'f1', file_name: 'ABC-123-A.mp4', size: 10, service_path: '/vol1/downloads/guangya/magnet/gy-browser-1/ABC-123-A.mp4', local_path: '/video/Downloads/guangya/magnet/gy-browser-1/ABC-123-A.mp4', state: 'verified', verified_size: 10 },
            { file_id: 'f2', file_name: 'ABC-123-B.mp4', size: 12, service_path: '/vol1/downloads/guangya/magnet/gy-browser-1/ABC-123-B.mp4', local_path: '/video/Downloads/guangya/magnet/gy-browser-1/ABC-123-B.mp4', state: 'verified', verified_size: 12 },
          ];
          job.scrape = {
            status: 'needs_review', task_id: 'task-abc', external_ref: job.id, reused: false, files: [],
            error: '已有同源扫描任务 task-abc（状态 succeeded），但文件清单不一致：已有 1 个，本次 2 个，需人工核对', submitted_at: 0,
          };
          job.can_scrape = true;
        } else {
          job.scrape = {
            status: 'submitted', task_id: 'task-abc', external_ref: job.id, reused: true,
            files: job.files.map(item => item.local_path), error: '', submitted_at: nowSeconds(),
          };
          job.can_scrape = false;
          job.stage = '已完成并刮削';
        }
        job.updated_at = nowSeconds();
        return [200, { job }];
      }
      return [404, { detail: 'Not Found' }];
    },
  };
}

async function serveStatic(request, response, webDirPath) {
  const url = new URL(request.url, 'http://127.0.0.1');
  let relative = url.pathname === '/' ? 'next.html' : url.pathname.replace(/^\/+/, '');
  if (relative.includes('..')) {
    response.writeHead(400).end('bad path');
    return true;
  }
  if (relative === 'favicon.ico') {
    response.writeHead(204).end();
    return true;
  }
  const file = path.join(webDirPath, relative);
  try {
    const info = await stat(file);
    if (!info.isFile()) return false;
    const data = await readFile(file);
    const type = file.endsWith('.js') ? 'text/javascript; charset=utf-8'
      : file.endsWith('.css') ? 'text/css; charset=utf-8'
        : file.endsWith('.html') ? 'text/html; charset=utf-8'
          : 'application/octet-stream';
    response.writeHead(200, { 'Content-Type': type, 'Content-Length': data.length });
    response.end(data);
    return true;
  } catch {
    return false;
  }
}

async function startServer() {
  const fixture = createFixtureState();
  const server = createServer(async (request, response) => {
    const chunks = [];
    for await (const chunk of request) chunks.push(chunk);
    const raw = Buffer.concat(chunks).toString('utf8');
    if (request.url.startsWith('/api/')) {
      let body = {};
      try { body = raw ? JSON.parse(raw) : {}; } catch { body = {}; }
      const [status, payload] = fixture.handler(request, body);
      const data = Buffer.from(JSON.stringify(payload));
      response.writeHead(status, { 'Content-Type': 'application/json', 'Content-Length': data.length });
      response.end(data);
      return;
    }
    if (await serveStatic(request, response, webDir)) return;
    response.writeHead(404, { 'Content-Type': 'text/plain' }).end('not found');
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const address = server.address();
  return { fixture, server, url: `http://127.0.0.1:${address.port}` };
}

async function main() {
  const appJs = path.join(webDir, 'assets', 'next', 'app.js');
  await stat(appJs).catch(() => {
    throw new Error('missing built frontend assets: run npm --prefix frontend run build first');
  });
  const { fixture, server, url } = await startServer();
  const browser = await chromium.launch({ headless: true });
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  const pageErrors = [];
  page.on('pageerror', error => pageErrors.push(error.stack || String(error)));
  page.setDefaultTimeout(10000);
  try {
    await page.goto(`${url}/#/downloads`);
    await page.getByRole('heading', { name: '下载管理', exact: true }).waitFor();
    await page.getByRole('link', { name: '磁链下载', exact: true }).click();
    await page.waitForURL('**#/downloads?tab=magnet');
    await page.getByRole('heading', { name: '光鸭联动设置', exact: true }).waitFor();
    await page.getByText('请先启用下载管理').waitFor();
    assert.equal(await page.getByRole('button', { name: '一键提交下载' }).count(), 0, 'paste submit hidden/disabled while disabled');
    assert.equal(await page.getByLabel('联动令牌').inputValue(), '', 'token is never prefilled');
    assert.equal(await page.getByLabel('联动令牌').getAttribute('type'), 'password');

    await page.getByLabel('启用下载管理').check();
    await page.getByLabel('光鸭服务地址').fill('http://127.0.0.1:8998');
    await page.getByLabel('联动令牌').fill(['browser', 'token', Date.now().toString(36)].join('-'));
    await page.getByLabel('服务端下载根目录').fill('/vol1/downloads/guangya');
    await page.getByLabel('JavSP 本地根目录').fill('/video/Downloads/guangya');
    await page.getByLabel('服务端目标目录').fill('/vol1/downloads/guangya/magnet');
    await page.getByLabel('刮削预设 ID').fill('default');
    await page.getByLabel('下载本地完成且校验通过后自动精确刮削').check();
    await page.getByRole('button', { name: '保存设置', exact: true }).click();
    await page.getByText('已保存下载管理配置').waitFor();
    await page.getByRole('button', { name: '测试已保存连接', exact: true }).click();
    await page.getByText(/连接成功：光鸭联动接口 1\.2\.18/).waitFor();

    await page.getByRole('heading', { name: '粘贴磁链提交', exact: true }).waitFor();
    await page.getByLabel('磁力链接').fill('magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=Browser');
    await page.getByLabel('显示名称（可选）').fill('浏览器测试');
    await page.getByRole('button', { name: '一键提交下载', exact: true }).click();
    await page.getByText('已提交下载作业 gy-browser-1').waitFor();
    await page.getByText('浏览器测试', { exact: true }).waitFor();
    await page.getByText('下载到本地', { exact: true }).waitFor();

    await page.getByRole('button', { name: '刷新阶段', exact: true }).click();
    await page.getByText('下载完成，刮削待核对', { exact: true }).waitFor();
    await page.getByText(/刮削待核对：已有同源扫描任务 task-abc/).waitFor();
    await page.getByRole('link', { name: '查看刮削任务', exact: true }).waitFor();
    await page.getByRole('button', { name: '核对并恢复刮削', exact: true }).click();
    await page.getByText('已提交精确刮削（任务 task-abc，复用已有任务）').waitFor();
    assert.equal(await page.getByRole('button', { name: '核对并恢复刮削' }).count(), 0, 'recovery button hides after submitted');
    await page.getByRole('link', { name: '查看刮削任务', exact: true }).waitFor();

    const state = fixture;
    assert.equal(state.settings.enabled, true);
    assert.equal(state.settings.auto_scrape, true);
    assert.ok(state.calls.includes('PUT /api/download-manager/settings'));
    assert.ok(state.calls.includes('POST /api/download-manager/jobs'));
    assert.ok(state.calls.includes('POST /api/download-manager/jobs/gy-browser-1/refresh'));
    assert.ok(state.calls.includes('POST /api/download-manager/jobs/gy-browser-1/scrape'));
    assert.equal(state.jobs.length, 1);
    assert.equal(state.jobs[0].scrape.status, 'submitted');
    assert.deepEqual(pageErrors, [], 'no page errors');
    console.log('浏览器入口验证通过：下载管理→磁链下载标签页→启用/保存/测试连接→粘贴提交→刷新待核对→核对并恢复刮削');
  } finally {
    await browser.close();
    await new Promise(resolve => server.close(resolve));
  }
}

main().catch(error => {
  console.error(error);
  process.exit(1);
});