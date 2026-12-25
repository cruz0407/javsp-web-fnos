const assert = require('node:assert/strict');
const { createServer } = require('node:http');
const { readFile, stat } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require('../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const webDir = path.join(root, 'javsp_web', 'web');
const linkedDir = { local_path: '/video', service_path: '/vol1/1000/飞牛影视/11' };

function nowSeconds() {
  return Math.floor(Date.now() / 1000);
}

function createFixtureState() {
  const settings = {
    enabled: false,
    service_url: '',
    connected: false,
    client_id: '',
    client_name: '',
    linked_dir: linkedDir,
    auto_scrape: false,
    preset_id: 'default',
    poll_interval_seconds: 10,
    stability_seconds: 15,
  };
  const jobs = [];
  const calls = [];
  const bodies = [];
  const counters = { activeRefreshCalls: 0, clearCalls: 0 };
  const state = { pairStatus: 'disconnected', pairMessage: '', pairExpiresAt: 0 };

  function currentPair() {
    if (settings.connected) {
      return {
        status: 'approved', connected: true, service_url: settings.service_url,
        linked_dir: linkedDir, client_id: settings.client_id, client_name: settings.client_name,
      };
    }
    return {
      status: state.pairStatus, connected: false,
      expires_at: state.pairExpiresAt || undefined,
      service_url: settings.service_url || undefined,
      linked_dir: linkedDir, message: state.pairMessage,
    };
  }

  function settingsView() {
    return { ...settings, pair: currentPair() };
  }

  return {
    settings,
    jobs,
    calls,
    bodies,
    counters,
    state,
    approvePair() {
      settings.connected = true;
      settings.enabled = true;
      settings.client_id = 'javsp-browser-1';
      settings.client_name = 'JavSP';
      state.pairStatus = 'approved';
      state.pairMessage = '';
    },
    rejectPair(message) {
      state.pairStatus = 'rejected';
      state.pairMessage = message || '光鸭管理员拒绝了连接请求';
    },
    expirePair() {
      state.pairStatus = 'expired';
      state.pairMessage = '配对请求已过期，请重新连接光鸭';
    },
    handler(request, body) {
      const url = new URL(request.url, 'http://127.0.0.1');
      const pathname = url.pathname;
      calls.push(`${request.method} ${pathname}`);
      bodies.push({ method: request.method, pathname, body });
      if (request.method === 'GET' && pathname === '/api/auth/me') {
        return [200, { username: 'preview-admin', display_name: '预览管理员', role: 'admin' }];
      }
      if (request.method === 'GET' && pathname === '/api/download-manager/settings') {
        return [200, settingsView()];
      }
      if (request.method === 'PUT' && pathname === '/api/download-manager/settings') {
        if (typeof body.service_url === 'string') settings.service_url = body.service_url.trim();
        settings.auto_scrape = Boolean(body.auto_scrape);
        settings.preset_id = String(body.preset_id || 'default');
        settings.poll_interval_seconds = Number(body.poll_interval_seconds || 10);
        settings.stability_seconds = Number(body.stability_seconds || 15);
        return [200, settingsView()];
      }
      if (request.method === 'POST' && pathname === '/api/download-manager/pair') {
        const serviceUrl = String(body.service_url || '').trim();
        if (!/^https?:\/\/[^\s]+$/i.test(serviceUrl)) {
          return [400, { detail: '光鸭服务地址必须是 http(s) URL' }];
        }
        settings.service_url = serviceUrl;
        state.pairStatus = 'pending';
        state.pairMessage = '等待光鸭管理员确认';
        state.pairExpiresAt = nowSeconds() + 300;
        return [200, currentPair()];
      }
      if (request.method === 'GET' && pathname === '/api/download-manager/pair/status') {
        return [200, currentPair()];
      }
      if (request.method === 'DELETE' && pathname === '/api/download-manager/pair') {
        state.pairStatus = 'disconnected';
        state.pairMessage = '已取消等待光鸭确认';
        state.pairExpiresAt = 0;
        return [200, { ...currentPair(), status: 'disconnected', message: '已取消等待光鸭确认' }];
      }
      if (request.method === 'DELETE' && pathname === '/api/download-manager/connection') {
        settings.connected = false;
        settings.enabled = false;
        settings.client_id = '';
        settings.client_name = '';
        state.pairStatus = 'disconnected';
        state.pairMessage = '';
        state.pairExpiresAt = 0;
        return [200, { status: 'disconnected', connected: false, service_url: settings.service_url, linked_dir: linkedDir, remote_revoked: true, message: '' }];
      }
      if (request.method === 'GET' && pathname === '/api/download-manager/jobs') {
        if (url.searchParams.get('refresh') === 'active') {
          counters.activeRefreshCalls++;
          for (const job of jobs) {
            if (['local_done', 'failed', 'cancelled'].includes(job.status)) continue;
            job.progress = { completed_files: 1, verified_files: 0, total_files: 2, percent: 50 };
            job.files = [{
              file_id: 'f1', file_name: 'ABC-123-A.mp4', size: 10,
              service_path: `${linkedDir.service_path}/gy-browser-1/ABC-123-A.mp4`, local_path: '',
              state: 'downloading', verified_size: 0,
            }];
            job.updated_at = nowSeconds();
          }
        }
        return [200, { jobs }];
      }
      if (request.method === 'DELETE' && /^\/api\/download-manager\/jobs\/[^/]+$/.test(pathname)) {
        const id = decodeURIComponent(pathname.split('/').pop());
        const index = jobs.findIndex(item => item.id === id);
        if (index < 0) return [404, { detail: '下载作业不存在' }];
        const job = jobs[index];
        if (!['local_done', 'failed', 'cancelled'].includes(job.status)) {
          return [409, { detail: '活动或未结束的下载作业不能清除' }];
        }
        if (['submitting', 'needs_review'].includes(job.scrape?.status)) {
          return [409, { detail: '该作业的刮削待核对，不能清除' }];
        }
        jobs.splice(index, 1);
        counters.clearCalls++;
        return [200, { cleared: [id], skipped: [], jobs }];
      }
      if (request.method === 'POST' && pathname === '/api/download-manager/jobs/clear') {
        const ids = Array.isArray(body.ids) ? body.ids.map(String) : jobs.map(item => item.id);
        const cleared = [];
        const skipped = [];
        for (const id of ids) {
          const index = jobs.findIndex(item => item.id === id);
          if (index < 0) { skipped.push({ id, reason: '本地任务记录不存在或已清除' }); continue; }
          const job = jobs[index];
          if (!['local_done', 'failed', 'cancelled'].includes(job.status)) {
            skipped.push({ id, reason: '活动或未结束的下载作业不能清除' }); continue;
          }
          if (['submitting', 'needs_review'].includes(job.scrape?.status)) {
            skipped.push({ id, reason: '该作业的刮削待核对，不能清除' }); continue;
          }
          jobs.splice(index, 1);
          cleared.push(id);
        }
        counters.clearCalls++;
        return [200, { cleared, skipped, jobs }];
      }
      if (request.method === 'POST' && pathname === '/api/download-manager/resolve') {
        if (!settings.connected) return [403, { detail: '请先连接光鸭' }];
        const magnet = String(body.magnet || '');
        if (!magnet.startsWith('magnet:') || !magnet.includes('urn:btih:')) {
          return [400, { detail: '仅支持磁力链接 (magnet:)' }];
        }
        return [200, {
          success: true, type: 'bt', title: 'ABC-123', totalSize: 3000, formattedTotalSize: '2.9 KB',
          url: magnet, hasSubfiles: true,
          files: [
            { fileIndex: 0, fileName: 'ABC-123-A.mp4', fileSize: 2000, formattedSize: '2.0 KB', selected: true },
            { fileIndex: 1, fileName: 'ABC-123-B.mp4', fileSize: 1000, formattedSize: '1.0 KB', selected: false },
          ],
        }];
      }
      if (request.method === 'POST' && pathname === '/api/download-manager/jobs') {
        if (!settings.connected) return [403, { detail: '请先连接光鸭' }];
        const magnet = String(body.magnet || '');
        if (!magnet.startsWith('magnet:') || !magnet.includes('urn:btih:')) {
          return [400, { detail: '仅支持磁力链接 (magnet:)' }];
        }
        const landing = `${linkedDir.service_path}/gy-browser-1`;
        const job = {
          id: 'gy-browser-1',
          name: String(body.name || 'ABC-123'),
          magnet_hash: 'browser-hash',
          status: 'downloading',
          stage: '下载到本地',
          cloud_task_id: 'cloud-browser-1',
          target_dir: linkedDir.service_path,
          landing_dir: landing,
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
            { file_id: 'f1', file_name: 'ABC-123-A.mp4', size: 10, service_path: `${linkedDir.service_path}/gy-browser-1/ABC-123-A.mp4`, local_path: `${linkedDir.local_path}/gy-browser-1/ABC-123-A.mp4`, state: 'verified', verified_size: 10 },
            { file_id: 'f2', file_name: 'ABC-123-B.mp4', size: 12, service_path: `${linkedDir.service_path}/gy-browser-1/ABC-123-B.mp4`, local_path: `${linkedDir.local_path}/gy-browser-1/ABC-123-B.mp4`, state: 'verified', verified_size: 12 },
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

async function runViewport(browser, name, width, height) {
  const { fixture, server, url } = await startServer();
  const page = await browser.newPage({ viewport: { width, height } });
  const pageErrors = [];
  page.on('pageerror', error => pageErrors.push(error.stack || String(error)));
  page.setDefaultTimeout(12000);
  try {
    await page.goto(`${url}/#/downloads`);
    await page.getByRole('heading', { name: '下载管理', exact: true }).waitFor();
    await page.getByRole('link', { name: '磁链下载', exact: true }).click();
    await page.waitForURL('**#/downloads?tab=magnet');
    await page.getByRole('heading', { name: '光鸭联动设置', exact: true }).waitFor();

    // Removed manual token and directory fields must never appear.
    for (const label of ['联动令牌', '服务端下载根目录', 'JavSP 本地根目录', '服务端目标目录']) {
      assert.equal(await page.getByLabel(label).count(), 0, `${name}: removed field still present: ${label}`);
    }
    assert.equal(await page.locator('input[type="password"]').count(), 0, `${name}: unexpected password/token field`);
    // Submission is disabled with a clear reason before connecting.
    await page.getByText('请先连接光鸭').first().waitFor();
    assert.equal(await page.getByRole('button', { name: '下一步：解析任务' }).count(), 0, `${name}: submit visible before connect`);
    // Read-only linked directory shows the derived scrape location pair.
    await page.getByText('/video', { exact: true }).waitFor();
    await page.getByText('/vol1/1000/飞牛影视/11', { exact: true }).waitFor();

    // Bad address is rejected and explained.
    await page.getByLabel('光鸭服务地址').fill('ftp://bad-address');
    await page.getByRole('button', { name: '连接光鸭', exact: true }).click();
    await page.getByText('光鸭服务地址必须是 http(s) URL').waitFor();

    // Connect -> waiting for Guangyapan administrator confirmation with countdown.
    await page.getByLabel('光鸭服务地址').fill('http://127.0.0.1:8998');
    await page.getByRole('button', { name: '连接光鸭', exact: true }).click();
    await page.getByText(/等待光鸭管理员确认/).first().waitFor();
    await page.getByText(/剩余 \d+:\d{2}/).first().waitFor();
    await page.getByRole('button', { name: '取消等待', exact: true }).waitFor();

    // Cancel waiting clears the pending state and allows retrying.
    await page.getByRole('button', { name: '取消等待', exact: true }).click();
    await page.getByText('已取消等待光鸭确认').first().waitFor();
    await page.getByRole('button', { name: '连接光鸭', exact: true }).waitFor();

    // Reject path surfaces the reason and stays disconnected.
    await page.getByRole('button', { name: '连接光鸭', exact: true }).click();
    await page.getByText(/等待光鸭管理员确认/).first().waitFor();
    fixture.rejectPair('管理员拒绝连接测试');
    await page.getByText('管理员拒绝连接测试').first().waitFor({ timeout: 8000 });
    await page.getByRole('button', { name: '连接光鸭', exact: true }).waitFor();

    // Expire path surfaces the reason and allows retrying.
    await page.getByRole('button', { name: '连接光鸭', exact: true }).click();
    await page.getByText(/等待光鸭管理员确认/).first().waitFor();
    fixture.expirePair();
    await page.getByText(/配对请求已过期/).first().waitFor({ timeout: 8000 });
    await page.getByRole('button', { name: '连接光鸭', exact: true }).waitFor();

    // Admin approves on Guangyapan -> JavSP flips to connected automatically.
    await page.getByRole('button', { name: '连接光鸭', exact: true }).click();
    await page.getByText(/等待光鸭管理员确认/).first().waitFor();
    fixture.approvePair();
    await page.getByText(/已连接光鸭/).first().waitFor({ timeout: 10000 });
    // Connected settings auto-collapse to a compact summary with an expand button.
    await page.getByRole('button', { name: '展开设置', exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: '断开连接' }).count(), 0, `${name}: settings should start collapsed when connected`);
    assert.equal(await page.getByLabel('光鸭服务地址').count(), 0, `${name}: collapsed settings must not render the form`);
    await page.getByText('http://127.0.0.1:8998', { exact: true }).waitFor();
    await page.getByText(`${linkedDir.local_path} → ${linkedDir.service_path}`, { exact: true }).waitFor();

    // Manual expand/collapse keeps working; expanded keeps every setting/action.
    await page.getByRole('button', { name: '展开设置', exact: true }).click();
    await page.getByRole('button', { name: '收起设置', exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: '连接光鸭' }).count(), 0, `${name}: connect button still visible when connected`);
    assert.equal(await page.getByLabel('光鸭服务地址').isDisabled(), true, `${name}: service url editable while connected`);
    await page.getByRole('button', { name: '收起设置', exact: true }).click();
    await page.getByRole('button', { name: '展开设置', exact: true }).waitFor();
    await page.getByRole('button', { name: '展开设置', exact: true }).click();
    await page.getByRole('button', { name: '断开连接', exact: true }).waitFor();

    // Settings save keeps auto-scrape and advanced fields; no token is sent.
    await page.getByText('高级设置').click();
    await page.getByLabel('刮削预设 ID').waitFor();
    await page.getByLabel('下载本地完成且校验通过后自动精确刮削').check();
    await page.getByRole('button', { name: '保存设置', exact: true }).click();
    await page.getByText('已保存下载管理配置').first().waitFor();
    assert.equal(fixture.settings.auto_scrape, true);

    // Connected: two-step resolve -> default selection -> same-name folder -> submit.
    await page.getByRole('heading', { name: '粘贴磁链提交', exact: true }).waitFor();
    await page.getByLabel('磁力链接').fill('magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=Browser');
    await page.getByLabel('显示名称（可选）').fill('浏览器测试');
    await page.getByRole('button', { name: '下一步：解析任务', exact: true }).click();
    await page.getByText('共 2 个文件').waitFor();
    assert.equal(await page.getByLabel('任务名称').inputValue(), '浏览器测试');
    assert.equal(await page.getByRole('checkbox', { name: '选择 ABC-123-A.mp4' }).isChecked(), true);
    assert.equal(await page.getByRole('checkbox', { name: '选择 ABC-123-B.mp4' }).isChecked(), false);
    await page.getByText('已选1项', { exact: true }).waitFor();
    await page.getByRole('checkbox', { name: /同名文件夹/ }).check();
    await page.getByText(/将创建同名文件夹/).waitFor();
    assert.match(await page.locator('p', { hasText: '将创建同名文件夹' }).innerText(), /ABC-123-A/, `${name}: folder preview must show the selected file name without extension`);
    await page.getByRole('button', { name: '立即添加', exact: true }).click();
    await page.getByText('已提交下载作业 gy-browser-1').waitFor();
    const submitBody = fixture.bodies.filter(entry => entry.method === 'POST' && entry.pathname === '/api/download-manager/jobs').pop();
    assert.deepEqual(submitBody.body.selection, { file_indexes: [0], file_names: [] });
    assert.equal(submitBody.body.wrap_folder, true);
    assert.equal(submitBody.body.wrap_folder_name, 'ABC-123-A');
    assert.equal(submitBody.body.name, '浏览器测试');
    await page.getByText('浏览器测试', { exact: true }).waitFor();
    await page.getByText('下载到本地', { exact: true }).waitFor();
    // Active jobs offer no clear action.
    assert.equal(await page.getByRole('button', { name: /清除已结束记录|清除记录/ }).count(), 0, `${name}: active job exposed a clear action`);

    // Progress auto-syncs without clicking 刷新阶段.
    const refreshBefore = fixture.counters.activeRefreshCalls;
    await page.getByText(/50%/).first().waitFor({ timeout: 9000 });
    await page.getByText('文件清单（1）').waitFor();
    assert.ok(fixture.counters.activeRefreshCalls > refreshBefore, `${name}: active refresh was not polled`);
    assert.equal(await page.getByText(/50%/).first().isVisible(), true);

    await page.getByRole('button', { name: '刷新阶段', exact: true }).click();
    await page.getByText('下载完成，刮削待核对', { exact: true }).waitFor();
    // Terminal jobs stop the high-frequency active refresh.
    await page.waitForTimeout(500);
    const refreshAfterDone = fixture.counters.activeRefreshCalls;
    await page.waitForTimeout(3000);
    assert.equal(fixture.counters.activeRefreshCalls, refreshAfterDone, `${name}: terminal job kept polling refresh=active`);
    await page.getByText(/刮削待核对：已有同源扫描任务 task-abc/).waitFor();
    await page.getByRole('link', { name: '查看刮削任务', exact: true }).waitFor();
    await page.getByRole('button', { name: '核对并恢复刮削', exact: true }).click();
    await page.getByText('已提交精确刮削（任务 task-abc，复用已有任务）').waitFor();
    assert.equal(await page.getByRole('button', { name: '核对并恢复刮削' }).count(), 0, `${name}: recovery button hides after submitted`);

    // Disconnect clears the connection; settings auto-expand again and jobs stay visible.
    await page.getByRole('button', { name: '断开连接', exact: true }).click();
    await page.getByText('已断开光鸭连接').first().waitFor();
    await page.getByText('请先连接光鸭').first().waitFor();
    assert.equal(await page.getByRole('button', { name: '下一步：解析任务' }).count(), 0, `${name}: submit visible after disconnect`);
    await page.getByText('浏览器测试', { exact: true }).waitFor();
    await page.getByRole('button', { name: '连接光鸭', exact: true }).waitFor();
    assert.equal(await page.getByLabel('光鸭服务地址').isDisabled(), false, `${name}: disconnected settings must auto-expand`);
    assert.equal(fixture.settings.connected, false);
    assert.equal(fixture.calls.includes('DELETE /api/download-manager/connection'), true);

    // Clear finished local record: confirmation first, cancel makes no request.
    assert.equal(await page.getByRole('button', { name: '清除记录', exact: true }).count(), 1, `${name}: terminal job should offer single clear`);
    await page.getByRole('button', { name: '清除已结束记录（1）', exact: true }).click();
    await page.getByText(/只从 JavSP 本地任务列表移除这些记录/).waitFor();
    await page.getByRole('button', { name: '取消', exact: true }).click();
    assert.equal(fixture.jobs.length, 1, `${name}: cancel closed confirmation without clearing`);
    assert.equal(fixture.counters.clearCalls, 0);
    const cancelCallsBeforeClear = fixture.calls.filter(call => call.includes('/cancel')).length;
    await page.getByRole('button', { name: '清除已结束记录（1）', exact: true }).click();
    await page.getByRole('button', { name: '确认清除记录', exact: true }).click();
    await page.getByText(/已清除 1 条本地任务记录/).waitFor();
    assert.equal(fixture.jobs.length, 0, `${name}: cleared job still in fixture`);
    assert.equal(fixture.counters.clearCalls, 1, `${name}: clear request not sent once`);
    assert.equal(await page.getByText('浏览器测试', { exact: true }).count(), 0, `${name}: cleared job still rendered`);
    assert.equal(fixture.calls.filter(call => call.includes('/cancel')).length, cancelCallsBeforeClear, `${name}: clear must not cancel remote job`);
    assert.equal(fixture.calls.some(call => call.startsWith('POST /api/download-manager/jobs/gy-browser-1/scrape')), true);

    // Never send legacy token/directory fields from the browser.
    for (const entry of fixture.bodies) {
      const text = JSON.stringify(entry.body || {});
      for (const forbidden of ['token', 'root_map', 'allowed_roots', 'service_target_dir', 'credential']) {
        assert.equal(text.includes(`"${forbidden}"`), false, `${name}: browser sent removed field ${forbidden} on ${entry.method} ${entry.pathname}`);
      }
    }
    assert.ok(fixture.calls.includes('POST /api/download-manager/pair'), 'pair start not called');
    assert.ok(fixture.calls.includes('GET /api/download-manager/pair/status'), 'pair status not polled');
    assert.ok(fixture.calls.includes('DELETE /api/download-manager/pair'), 'pair cancel not called');
    assert.ok(fixture.calls.includes('PUT /api/download-manager/settings'), 'settings not saved');
    assert.ok(fixture.calls.includes('POST /api/download-manager/jobs'), 'job not submitted');
    assert.deepEqual(pageErrors, [], `${name}: page errors`);
    console.log(`${name}: 光鸭配对等待/取消/拒绝/过期/自动已连接/断开/无令牌字段 浏览器验证通过`);
  } finally {
    await page.close();
    await new Promise(resolve => server.close(resolve));
  }
}

async function main() {
  const appJs = path.join(webDir, 'assets', 'next', 'app.js');
  await stat(appJs).catch(() => {
    throw new Error('missing built frontend assets: run npm --prefix frontend run build first');
  });
  const browser = await chromium.launch({ headless: true });
  try {
    await runViewport(browser, 'desktop', 1440, 900);
    await runViewport(browser, 'mobile', 390, 844);
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  console.error(error);
  process.exit(1);
});
