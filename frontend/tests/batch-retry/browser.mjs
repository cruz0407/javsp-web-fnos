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
const singleQueued = { tasks: [{ id: 'retry-single', status: 'queued', task_type: 'scan' }], count: 1, scan: true, skipped: [] };
const singleSkipped = {
  tasks: [], count: 0, scan: true,
  skipped: [{ id: 'failed-ready', name: '失败影片 A.mp4', reason: '已提交重试，请等待扫描完成' }],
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
    assert.equal((await page.request.post(new URL('/api/__fixture/reset?dataset=main', url).href)).status(), 200);

    let mode = 'partial';
    const posts = [];
    await page.route('**/api/tasks/retry-batch', route => {
      if (route.request().method() !== 'POST') return route.continue();
      posts.push(route.request().postDataJSON());
      if (mode === 'failure') return route.fulfill({ status: 503, json: { detail: '批量重试服务暂不可用' } });
      const body = { partial, 'all-skipped': allSkipped, 'single-success': singleQueued, 'single-skipped': singleSkipped }[mode] ?? partial;
      return route.fulfill({ status: 202, json: body });
    });

    const shot = async name => {
      await page.locator('.scrape-queue').evaluate(element => {
        element.style.scrollMarginTop = '70px';
        element.scrollIntoView({ block: 'start' });
      });
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width, `${size} ${name} overflows`);
      if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
    };
    const metric = label => page.locator('.scrape-metrics .button').filter({ hasText: label });

    await page.goto(url + '#/scrape');
    await page.getByRole('heading', { name: '任务与进度', exact: true }).waitFor();
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();
    assert.equal(await page.getByRole('heading', { name: '定时同步', exact: true }).count(), 1);

    // Status filters keep all existing statuses and show global counts.
    assert.deepEqual(await page.locator('.filter-bar select option').allTextContents(),
      ['全部（15）', '已取消（1）', '执行中（0）', '排队中（0）', '失败（4）', '已完成（10）']);
    assert.match(await metric('全部').innerText(), /^15\b/);
    assert.match(await metric('失败').innerText(), /^4\b/);
    assert.equal(await page.getByRole('button', { name: '清理已完成', exact: true }).isDisabled(), false);
    assert.equal(await page.getByRole('button', { name: '清理失败', exact: true }).isDisabled(), false);

    const boxes = page.locator('.scrape-task-select input');
    assert.equal(await boxes.count(), 2, `${size} only failed or stopped idle tasks offer selection`);
    assert.equal(await page.getByLabel('选择重试 补图中 C.mp4', { exact: true }).count(), 0);
    assert.equal(await page.getByLabel('选择重试 搜索封面 D.mp4', { exact: true }).count(), 0);
    assert.equal(await page.getByLabel('选择重试 媒体记录 F', { exact: true }).count(), 0);
    assert.equal(await page.getByRole('button', { name: '重试所选任务', exact: true }).isDisabled(), true);

    // Fanart progress renders without a cover status; cover status is a separate label.
    const fanart = page.locator('.scrape-tasks > li[data-task-id="fanart-only"]');
    assert.match(await fanart.innerText(), /已处理 4\/6 张/);
    assert.doesNotMatch(await fanart.innerText(), /封面/);

    const selectA = page.getByLabel('选择重试 失败影片 A.mp4', { exact: true });
    const clearSelection = page.getByRole('button', { name: '清除勾选任务', exact: true });
    const bulkRetry = page.getByRole('button', { name: '重试所选任务', exact: true });
    let cancelRequests = 0;
    page.on('request', request => {
      if (request.method() === 'POST' && new URL(request.url()).pathname.endsWith('/cancel')) cancelRequests += 1;
    });

    // 清除勾选任务 drops every selected ID at once without touching the tasks themselves.
    await selectA.check();
    await page.getByText('已选 1 / 50', { exact: true }).waitFor();
    assert.equal(await page.locator('.scrape-task-main.is-selected').count(), 1, `${size} checked card is highlighted`);
    await clearSelection.click();
    await page.getByText('已选 0 / 50', { exact: true }).waitFor();
    assert.equal(await selectA.isChecked(), false, `${size} clearing unchecks the card`);
    assert.equal(await page.locator('.scrape-task-main.is-selected').count(), 0, `${size} clearing drops the card highlight`);
    assert.equal(await bulkRetry.isDisabled(), true, `${size} clearing disables bulk retry`);
    assert.equal(await clearSelection.isDisabled(), true, `${size} clearing disables the clear action`);
    assert.match(await metric('失败').innerText(), /^4\b/, `${size} clearing leaves task states alone`);
    assert.equal(posts.length, 0, `${size} clearing submits no retry`);
    assert.equal(cancelRequests, 0, `${size} clearing cancels nothing`);
    await shot('selection-cleared');

    // Re-checking after a clear works, and cross-page selections are cleared from another page.
    await selectA.check();
    await page.getByText('已选 1 / 50', { exact: true }).waitFor();
    assert.equal(await page.locator('.scrape-selection').count(), 1);
    await page.getByRole('button', { name: '下一页', exact: true }).click();
    await page.getByText('第 13–15 条，共 15 条', { exact: true }).waitFor();
    assert.equal(await page.getByText('已选 1 / 50', { exact: true }).count(), 1, `${size} cross-page selection survives paging`);
    await clearSelection.click();
    assert.equal(await page.locator('.scrape-selection').count(), 0, `${size} clearing the remote selection hides the bulk bar`);
    await page.getByRole('button', { name: '上一页', exact: true }).click();
    assert.equal(await selectA.isChecked(), false, `${size} cleared remote selection does not come back`);
    await page.getByText('已选 0 / 50', { exact: true }).waitFor();

    // Search keeps a live selection; clearing while filtered also leaves no checked card behind.
    await selectA.check();
    await page.getByText('已选 1 / 50', { exact: true }).waitFor();
    await page.getByLabel('搜索任务').fill('失败影片 A');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();
    assert.equal(await page.getByText('已选 1 / 50', { exact: true }).count(), 1);
    assert.equal(await selectA.isChecked(), true);
    await clearSelection.click();
    await page.getByText('已选 0 / 50', { exact: true }).waitFor();
    await page.getByLabel('搜索任务').fill('');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.getByText('第 1–12 条，共 15 条', { exact: true }).waitFor();
    assert.equal(await page.locator('.scrape-task-main.is-selected').count(), 0);
    await Promise.all([
      page.waitForResponse(response => response.url().includes('/api/tasks?') && response.status() === 200),
      page.getByRole('button', { name: '刷新任务', exact: true }).click(),
    ]);
    assert.equal(await page.locator('.scrape-task-select input:checked').count(), 0, `${size} refresh does not revive a cleared selection`);
    assert.equal(await page.getByText(/已选 [1-9]/).count(), 0);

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

    // Single retry parses the batch payload instead of trusting HTTP 202.
    const rowA = page.locator('.scrape-tasks > li[data-task-id="failed-ready"]');
    mode = 'single-success';
    await rowA.getByRole('button', { name: '重试', exact: true }).click();
    await page.getByText('已提交重试，新的扫描任务会出现在列表中。', { exact: true }).waitFor();
    assert.deepEqual(posts.at(-1).ids, ['failed-ready']);
    mode = 'single-skipped';
    await rowA.getByRole('button', { name: '重试', exact: true }).click();
    await page.getByText('重试未提交：已提交重试，请等待扫描完成', { exact: true }).waitFor();
    assert.deepEqual(posts.at(-1).ids, ['failed-ready']);
    assert.equal(posts.length, 5);
    await shot('single-retry-skipped');
    await clearSelection.click();
    await page.getByText('已选 0 / 50', { exact: true }).waitFor();

    // Global filters still work while selected; a filter with nothing retryable hides the bulk bar.
    await metric('已取消').click();
    await page.getByText('已停止影片 B.mp4', { exact: true }).waitFor();
    assert.equal(await page.locator('.filter-bar select').inputValue(), 'cancelled');
    assert.match(await metric('全部').innerText(), /^15\b/);
    await metric('全部').click();
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();
    await page.locator('.filter-bar select').selectOption('succeeded');
    await page.getByText('已完成影片 E.mp4', { exact: true }).waitFor();
    assert.equal(await page.locator('.scrape-selection').count(), 0, `${size} empty selection and no retryable tasks hide the bar`);
    assert.equal(await page.getByRole('button', { name: '选择本页可重试', exact: true }).count(), 0);
    await page.locator('.filter-bar select').selectOption('');
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();

    // A selection made under one filter is cleared from another filter without residue.
    await selectA.check();
    await page.getByText('已选 1 / 50', { exact: true }).waitFor();
    await page.locator('.filter-bar select').selectOption('cancelled');
    await page.getByText('已停止影片 B.mp4', { exact: true }).waitFor();
    assert.equal(await page.getByText('已选 1 / 50', { exact: true }).count(), 1, `${size} filter switch keeps the remote selection`);
    await clearSelection.click();
    await page.getByText('已选 0 / 50', { exact: true }).waitFor();
    await page.locator('.filter-bar select').selectOption('failed');
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();
    assert.equal(await selectA.isChecked(), false, `${size} filtered clear leaves no checked card`);
    assert.equal(await page.locator('.scrape-task-select input:checked').count(), 0);
    await page.locator('.filter-bar select').selectOption('');
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();

    // Clearing deletes only the selected IDs and never leaves a stale selection.
    await page.getByLabel('选择重试 失败影片 A.mp4', { exact: true }).check();
    await page.getByText('已选 1 / 50', { exact: true }).waitFor();
    let clearAttempts = 0;
    await page.route('**/api/tasks/failed/clear', route => {
      clearAttempts += 1;
      if (clearAttempts === 1) return route.fulfill({ status: 500, json: { detail: '清理服务暂不可用' } });
      return route.continue();
    });
    await page.getByRole('button', { name: '清理失败', exact: true }).click();
    const clearDialog = page.getByRole('dialog');
    await clearDialog.getByRole('button', { name: '确认清理', exact: true }).click();
    await clearDialog.getByRole('alert').getByText('清理服务暂不可用', { exact: true }).waitFor();
    assert.equal(clearAttempts, 1);
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();
    assert.match(await metric('失败').innerText(), /^4\b/, `${size} failed records survive a 500`);
    assert.equal(await clearDialog.count(), 1, `${size} clear dialog stays open after a 500`);
    assert.equal(await page.getByText('已清理失败记录。', { exact: true }).count(), 0);
    await shot('clear-failed-error');
    await clearDialog.getByRole('button', { name: '确认清理', exact: true }).click();
    await page.getByText('已清理失败记录。', { exact: true }).waitFor();
    assert.equal(clearAttempts, 2);
    await clearDialog.waitFor({ state: 'detached' });
    await page.unroute('**/api/tasks/failed/clear');
    assert.equal(await page.getByText('已选 0 / 50', { exact: true }).count(), 1);
    assert.equal(await page.locator('.scrape-task-main.is-selected').count(), 0);
    assert.match(await metric('失败').innerText(), /^2\b/, `${size} busy failures remain listed`);
    assert.equal(await page.getByRole('button', { name: '清理失败', exact: true }).isDisabled(), false);
    for (const id of ['failed-busy', 'failed-cover-busy']) {
      assert.equal((await page.request.delete(new URL(`/api/tasks/${id}`, url).href)).status(), 200);
    }
    await page.getByRole('button', { name: '刷新任务', exact: true }).click();
    await page.waitForFunction(() => [...document.querySelectorAll('.scrape-metrics .button')]
      .some(button => button.textContent?.includes('失败') && button.textContent.trim().startsWith('0')));
    assert.match(await metric('失败').innerText(), /^0\b/);
    assert.equal(await page.getByRole('button', { name: '清理失败', exact: true }).isDisabled(), true, `${size} clear failed disabled at zero`);
    await page.getByRole('button', { name: '清理已完成', exact: true }).click();
    await page.getByRole('dialog').getByRole('button', { name: '确认清理', exact: true }).click();
    await page.getByText('已清理完成记录。', { exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: '清理已完成', exact: true }).isDisabled(), true, `${size} clear completed disabled at zero`);
    assert.equal((await page.request.delete(new URL('/api/tasks/cancelled-ready', url).href)).status(), 200);
    await page.getByRole('button', { name: '刷新任务', exact: true }).click();
    await page.getByText('暂无刮削任务', { exact: true }).waitFor();
    assert.equal(await page.locator('.scrape-selection').count(), 0);
    assert.equal(await page.getByRole('button', { name: '清理已完成', exact: true }).isDisabled(), true);
    assert.equal(await page.getByRole('button', { name: '清理失败', exact: true }).isDisabled(), true);
    await shot('empty-queue');

    // A task created after deletion does not resurrect any old checkbox.
    assert.equal((await page.request.post(new URL('/api/__fixture/add', url).href, { data: { task_id: 'new-after-delete' } })).status(), 200);
    await page.getByRole('button', { name: '刷新任务', exact: true }).click();
    await page.locator('.scrape-tasks > li[data-task-id="new-after-delete"]').waitFor();
    assert.equal(await page.locator('.scrape-task-select input:checked').count(), 0);
    assert.equal(await page.getByText(/已选 [1-9]/).count(), 0);

    // 13 tasks: page 2 holds the only failed task; clearing it must clamp back to page 1.
    assert.equal((await page.request.post(new URL('/api/__fixture/reset?dataset=pagination', url).href)).status(), 200);
    await page.reload();
    await page.getByText('分页影片 01.mp4', { exact: true }).waitFor();
    await page.getByLabel('搜索任务').fill('分页');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.getByText('第 1–12 条，共 13 条', { exact: true }).waitFor();
    const rawBefore = await (await page.request.get(new URL('/api/tasks?view=all&limit=12&offset=12&query=%E5%88%86%E9%A1%B5', url).href)).json();
    assert.deepEqual([rawBefore.offset, rawBefore.total, rawBefore.items.length], [12, 13, 1], `${size} API accepts page 2`);
    await page.getByRole('button', { name: '下一页', exact: true }).click();
    await page.getByText('第 13–13 条，共 13 条', { exact: true }).waitFor();
    await page.getByText('分页影片 13.mp4', { exact: true }).waitFor();
    await page.getByRole('button', { name: '上一页', exact: true }).click();
    await page.getByText('第 1–12 条，共 13 条', { exact: true }).waitFor();
    await page.getByRole('button', { name: '下一页', exact: true }).click();
    await page.getByText('分页影片 13.mp4', { exact: true }).waitFor();

    const pageTwoRequests = [];
    const recordPageTwo = request => {
      if (request.url().includes('/api/tasks?') && request.url().includes('offset=12')) pageTwoRequests.push(request.url());
    };
    page.on('request', recordPageTwo);
    await page.getByRole('button', { name: '清理失败', exact: true }).click();
    await page.getByRole('dialog').getByRole('button', { name: '确认清理', exact: true }).click();
    await page.getByText('已清理失败记录。', { exact: true }).waitFor();
    await page.getByText('第 1–12 条，共 12 条', { exact: true }).waitFor();
    page.off('request', recordPageTwo);
    assert.ok(pageTwoRequests.length > 0, `${size} page 2 was requested before clamping`);
    const rawAfter = await (await page.request.get(new URL('/api/tasks?view=all&limit=12&offset=12&query=%E5%88%86%E9%A1%B5', url).href)).json();
    assert.deepEqual([rawAfter.offset, rawAfter.total, rawAfter.items.length], [0, 12, 12], `${size} API clamps page 2 to page 1`);
    assert.equal(await page.getByLabel('搜索任务').inputValue(), '分页');
    assert.equal(await page.locator('.filter-bar select').inputValue(), '');
    assert.equal(await page.getByRole('button', { name: '下一页', exact: true }).isDisabled(), true);
    assert.equal(await page.getByRole('button', { name: '上一页', exact: true }).isDisabled(), true);
    await shot('pagination-clamped');

    assert.deepEqual(errors, []);
    await page.close();
    console.log(`${size}: 计数/批量栏/跨页与搜索选择/单条重试结果/清理禁用/删除后新建/空队列/末页清理回退通过`);
  }

  const operator = await browser.newPage({ viewport: { width: 390, height: 844 } });
  assert.equal((await operator.request.post(new URL('/api/auth/login', url).href, { data: {
    username: 'preview-operator', password: 'isolated-preview-password',
  } })).status(), 200);
  await operator.goto(url + '#/scrape');
  await operator.getByRole('heading', { name: '任务与进度', exact: true }).waitFor();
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
