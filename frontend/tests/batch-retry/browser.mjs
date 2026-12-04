import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdtemp, mkdir, rm } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import react from '@vitejs/plugin-react';
import { chromium } from 'playwright';
import { createServer } from 'vite';

const frontend = fileURLToPath(new URL('../../', import.meta.url));
const output = process.env.NEXT_BATCH_RETRY_SCREENSHOTS && path.resolve(process.env.NEXT_BATCH_RETRY_SCREENSHOTS);
const dataDir = await mkdtemp(path.join(os.tmpdir(), 'javsp-batch-retry-'));
const backend = spawn(process.env.PYTHON?.trim() || 'python', [fileURLToPath(new URL('backend.py', import.meta.url)), dataDir], {
  cwd: frontend, stdio: ['ignore', 'ignore', 'pipe'],
});

async function backendUrl() {
  let stderr = '';
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(Error(`Fixture startup timed out:\n${stderr}`)), 10_000);
    const failed = error => { clearTimeout(timer); reject(error); };
    backend.on('error', failed);
    backend.on('exit', code => failed(Error(`Fixture exited with ${code}:\n${stderr}`)));
    backend.stderr.on('data', data => {
      stderr += data;
      const address = stderr.match(/Uvicorn running on (http:\/\/127\.0\.0\.1:\d+)/)?.[1];
      if (address) { clearTimeout(timer); resolve(address); }
    });
  });
}

const partial = {
  tasks: [{ id: 'retry-scan', status: 'queued', task_type: 'scan', name: '扫描：失败影片 A.mp4' }],
  count: 1, scan: true,
  skipped: [{ id: 'cancelled-ready', name: '已停止影片 B.mp4', reason: '任务不再处于失败或停止状态' }],
};
const allSkipped = {
  tasks: [], count: 0, scan: true,
  skipped: [
    { id: 'failed-ready', name: '失败影片 A.mp4', reason: '已提交重试，请等待扫描完成' },
    { id: 'cancelled-ready', name: '已停止影片 B.mp4', reason: '任务不再处于失败或停止状态' },
  ],
};

let vite;
let browser;
let anon;
try {
  vite = await createServer({ root: frontend, configFile: false, plugins: [react()], server: {
    host: '127.0.0.1', port: 0, proxy: { '/api': { target: await backendUrl() } },
  } });
  await vite.listen();
  const url = new URL('tests/batch-retry/', vite.resolvedUrls.local[0]).href;
  browser = await chromium.launch();
  await mkdir(output || dataDir, { recursive: true });

  for (const [size, width, height] of [['desktop', 1440, 900], ['mobile', 390, 844]]) {
    const page = await browser.newPage({ viewport: { width, height } });
    page.setDefaultTimeout(5000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    assert.equal((await page.request.post(new URL('/api/auth/login', url).href, { data: {
      username: 'preview-admin', password: 'isolated-preview-password',
    } })).status(), 200);

    let mode = 'partial';
    const posts = [];
    await page.route('**/api/tasks/retry-batch', route => {
      if (route.request().method() !== 'POST') return route.continue();
      posts.push(route.request().postDataJSON());
      if (mode === 'failure') return route.fulfill({ status: 503, json: { detail: '批量重试服务暂不可用' } });
      return route.fulfill({ status: 202, json: mode === 'partial' ? partial : allSkipped });
    });

    const shot = async name => {
      await page.locator('.scrape-queue').evaluate(element => {
        element.style.scrollMarginTop = '70px';
        element.scrollIntoView({ block: 'start' });
      });
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width, `${size} ${name} overflows`);
      if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
    };

    await page.goto(url + '#/scrape');
    await page.getByRole('heading', { name: '任务列表', exact: true }).waitFor();
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();
    assert.equal(await page.getByRole('heading', { name: '定时同步', exact: true }).count(), 1);

    const boxes = page.locator('.scrape-task-select input');
    assert.equal(await boxes.count(), 2, `${size} only failed or stopped idle tasks offer selection`);
    assert.equal(await page.getByLabel('选择重试 补图中 C.mp4', { exact: true }).count(), 0);
    assert.equal(await page.getByLabel('选择重试 搜索封面 D.mp4', { exact: true }).count(), 0);
    assert.equal(await page.getByLabel('选择重试 媒体记录 F', { exact: true }).count(), 0);
    assert.equal(await page.getByRole('button', { name: '重试所选任务', exact: true }).isDisabled(), true);

    await page.getByRole('button', { name: '选择本页可重试', exact: true }).click();
    await page.getByText('已选 2 / 50', { exact: true }).waitFor();
    assert.equal(await page.getByLabel('选择重试 失败影片 A.mp4', { exact: true }).isChecked(), true);
    assert.equal(await page.getByLabel('选择重试 已停止影片 B.mp4', { exact: true }).isChecked(), true);
    await shot('batch-retry-selected');

    await page.getByRole('button', { name: '重试所选任务', exact: true }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByText(/按原文件清单和原预设重新刮削这 2 条/).waitFor();
    await page.evaluate(() => {
      const button = [...document.querySelectorAll('dialog button')].find(item => item.textContent === '确认批量重试');
      button?.click();
      button?.click();
    });
    await page.getByText('已提交 1 条重试扫描。跳过 1 条：', { exact: true }).waitFor();
    await page.locator('.scrape-batch-result li').filter({ hasText: '任务不再处于失败或停止状态' }).waitFor();
    await page.waitForTimeout(120);
    assert.equal(posts.length, 1, `${size} double confirm submits once`);
    assert.deepEqual(posts[0].ids.slice().sort(), ['cancelled-ready', 'failed-ready']);
    assert.equal(await page.getByText('已选 0 / 50', { exact: true }).count(), 1);
    await shot('batch-retry-partial');

    mode = 'all-skipped';
    await page.getByRole('button', { name: '选择本页可重试', exact: true }).click();
    await page.getByRole('button', { name: '重试所选任务', exact: true }).click();
    await page.getByRole('dialog').getByRole('button', { name: '确认批量重试', exact: true }).click();
    await page.getByText('没有任务符合重试条件，未提交重试。跳过 2 条：', { exact: true }).waitFor();
    assert.equal(await page.locator('.scrape-batch-result li').count(), 2);
    assert.equal(posts.length, 2);

    mode = 'failure';
    await page.getByRole('button', { name: '选择本页可重试', exact: true }).click();
    await page.getByRole('button', { name: '重试所选任务', exact: true }).click();
    await page.getByRole('dialog').getByRole('button', { name: '确认批量重试', exact: true }).click();
    await page.getByRole('dialog').getByText('批量重试服务暂不可用', { exact: true }).waitFor();
    assert.equal(posts.length, 3);
    await page.getByRole('dialog').getByRole('button', { name: '取消', exact: true }).click();

    mode = 'partial';
    await page.locator('.filter-bar select').selectOption('succeeded');
    await page.getByText('已完成影片 E.mp4', { exact: true }).waitFor();
    assert.equal(await page.locator('.scrape-task-select').count(), 0);
    assert.equal(await page.getByRole('button', { name: '选择本页可重试', exact: true }).isDisabled(), true);

    assert.deepEqual(errors, []);
    await page.close();
    console.log(`${size}: 仅可重试任务可选、批量提交、部分跳过、全部跳过、失败保留对话框、防重复通过`);
  }

  const operator = await browser.newPage({ viewport: { width: 390, height: 844 } });
  assert.equal((await operator.request.post(new URL('/api/auth/login', url).href, { data: {
    username: 'preview-operator', password: 'isolated-preview-password',
  } })).status(), 200);
  await operator.goto(url + '#/scrape');
  await operator.getByRole('heading', { name: '任务列表', exact: true }).waitFor();
  assert.equal(await operator.getByRole('heading', { name: '定时同步', exact: true }).count(), 0);
  assert.equal(await operator.getByRole('link', { name: '系统设置', exact: true }).count(), 0);
  const retry = await operator.request.post(new URL('/api/tasks/retry-batch', url).href, { data: { ids: ['succeeded-task'] } });
  assert.equal(retry.status(), 202);
  const result = await retry.json();
  assert.equal(result.count, 0);
  assert.equal(result.skipped.length, 1);
  assert.equal((await operator.request.get(new URL('/api/users', url).href)).status(), 403);

  anon = await browser.newContext();
  assert.equal((await anon.request.post(new URL('/api/tasks/retry-batch', url).href, { data: { ids: ['failed-ready'] } })).status(), 401);
  console.log('操作员可批量重试但无管理权限，未登录请求被拒绝通过');
} finally {
  await anon?.close();
  await browser?.close();
  await vite?.close();
  if (backend.pid && backend.exitCode === null && backend.signalCode === null) {
    backend.kill();
    await new Promise(resolve => backend.once('exit', resolve));
  }
  await rm(dataDir, { recursive: true, force: true, maxRetries: 3 });
}
