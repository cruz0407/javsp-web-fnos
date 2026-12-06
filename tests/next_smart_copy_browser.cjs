const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_SMART_COPY_SCREENSHOTS && path.resolve(root, process.env.NEXT_SMART_COPY_SCREENSHOTS);
const sizing = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } };

async function start(port) {
  const url = `http://127.0.0.1:${port}`;
  const child = spawn(process.env.PYTHON?.trim() || 'python', ['scripts/next_preview.py', '--port', String(port)],
    { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let spawnError;
  child.once('error', error => { spawnError = error; });
  child.stdout.setEncoding('utf8').on('data', data => { stdout += data; });
  child.stderr.on('data', data => process.stderr.write(data));
  try {
    for (let attempt = 0; attempt < 200; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) {
    child.kill();
    throw error;
  }
}

async function login(page, url) {
  await page.goto(`${url}/next`);
  await page.getByLabel('用户名').fill('preview');
  await page.getByLabel('密码').fill('javsp-local-preview');
  await page.getByRole('button', { name: '登录', exact: true }).click();
  await page.getByRole('heading', { name: '影片库', exact: true }).waitFor();
}

const scanTask = {
  id: 'smart-copy', task_type: 'scan', status: 'succeeded', name: '扫描：智能补简介',
  input_directory: '/media', created_at: '2026-12-07T00:00:00+08:00', finished_at: '2026-12-07T00:01:00+08:00',
  scan: {
    message: '扫描完成，已创建 1 个处理任务', created_tasks: 1, discovered_files: 3,
    decisions: [
      { path: '/media/A.mp4', name: 'A.mp4', state: 'copy', label: '补简介', reason: 'NFO 缺少简介，按预设补抓 DMM/FANZA 简介' },
      { path: '/media/B.mp4', name: 'B.mp4', state: 'complete', label: '已完成', reason: '智能跳过：NFO 缺少简介；预设未开启简介抓取' },
      { path: '/media/C.mp4', name: 'C.mp4', state: 'complete', label: '已完成', reason: 'NFO 有效且对应影片，所需图片完整，跳过；NFO 简介已存在' },
    ],
  },
};

const failedCopyTask = {
  id: 'copy-fail', task_type: 'copy', status: 'failed', name: '补简介：SHKD-916.mp4', title: 'SHKD-916',
  input_directory: '/media/SHKD-916.mp4', input_files: ['/media/SHKD-916.mp4'], copywriting_enabled: true,
  created_at: '2026-12-07T00:00:00+08:00', finished_at: '2026-12-07T00:01:00+08:00',
  error: 'DMM/FANZA 未找到这个番号，请核对番号后重试。',
  progress: { metadata: { dvdid: 'SHKD-916', title: 'SHKD-916' },
    copy: { status: 'failed', error: 'DMM/FANZA 未找到这个番号，请核对番号后重试。' } },
};

const copyOffTask = {
  id: 'copy-off', task_type: 'scrape', status: 'succeeded', name: 'SHKD-916.mp4', title: 'SHKD-916',
  input_directory: '/media/SHKD-916.mp4', input_files: ['/media/SHKD-916.mp4'], copywriting_enabled: false,
  created_at: '2026-12-07T00:00:00+08:00', finished_at: '2026-12-07T00:01:00+08:00',
  progress: { metadata: { dvdid: 'SHKD-916', title: 'SHKD-916', plot: '正常刮削简介' } },
};

async function routeTask(page, task) {
  await page.route(`**/api/tasks/${task.id}`, route => route.fulfill({ json: task }));
}

async function shot(page, size, name) {
  if (!output) return;
  await mkdir(output, { recursive: true });
  await page.screenshot({ path: path.join(output, `${size}-${name}.png`), fullPage: true, animations: 'disabled' });
}

async function verify(browser, live, size) {
  const page = await browser.newPage({ viewport: sizing[size] });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await routeTask(page, scanTask);
  await routeTask(page, failedCopyTask);
  await routeTask(page, copyOffTask);
  try {
    await login(page, live.url);
    await page.goto(`${live.url}/next#task/smart-copy`);
    const scan = page.locator('.task-detail');
    await scan.getByText('A.mp4', { exact: true }).waitFor();
    assert.match(await scan.innerText(), /补简介/);
    assert.match(await scan.innerText(), /NFO 缺少简介，按预设补抓 DMM\/FANZA 简介/);
    assert.match(await scan.innerText(), /预设未开启简介抓取/);
    assert.match(await scan.innerText(), /NFO 简介已存在/);
    assert.match(await scan.innerText(), /简介阶段：补简介 1 · 预设关闭 1 · 简介已存在 1/);
    await shot(page, size, 'smart-decisions');

    await page.goto(`${live.url}/next#task/copy-fail`);
    const failed = page.locator('.task-detail');
    await failed.getByText('影片简介', { exact: true }).waitFor();
    assert.match(await failed.innerText(), /简介抓取失败/);
    assert.match(await failed.innerText(), /未找到这个番号/);
    await shot(page, size, 'copy-failed');

    await page.goto(`${live.url}/next#task/copy-off`);
    const off = page.locator('.task-detail');
    await off.getByText('影片简介', { exact: true }).waitFor();
    assert.match(await off.innerText(), /预设未开启抓取/);
    assert.match(await off.innerText(), /未执行简介阶段/);
    await shot(page, size, 'copy-disabled');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

(async () => {
  const live = await start(8134);
  const browser = await chromium.launch({ headless: true });
  try {
    await verify(browser, live, 'desktop');
    await verify(browser, live, 'mobile');
    console.log('smart copy browser checks passed');
  } finally {
    await browser.close();
    live.stop();
  }
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
});
