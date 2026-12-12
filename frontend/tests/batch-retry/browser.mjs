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

let vite;
let browser;
let anonymous;
try {
  const target = await backendUrl();
  vite = await createServer({ root: frontend, configFile: false, plugins: [react()], server: {
    host: '127.0.0.1', port: 0, proxy: { '/api': { target } },
  } });
  await vite.listen();
  const url = new URL('tests/batch-retry/', vite.resolvedUrls.local[0]).href;
  browser = await chromium.launch();
  if (output) await mkdir(output, { recursive: true });

  const login = async (page, username) => assert.equal((await page.request.post(new URL('/api/auth/login', url).href, { data: {
    username, password: 'isolated-preview-password',
  } })).status(), 200);
  const reset = async (page, dataset) => assert.equal((await page.request.post(
    new URL(`/api/__fixture/reset?dataset=${dataset}`, url).href)).status(), 200);

  for (const [size, width, height] of [['desktop', 1440, 900], ['mobile', 390, 844]]) {
    const page = await browser.newPage({ viewport: { width, height } });
    page.setDefaultTimeout(7000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await login(page, 'preview-admin');

    let retryMode = 'single-success';
    let retryPosts = [];
    await page.route('**/api/tasks/retry-batch', route => {
      if (route.request().method() !== 'POST') return route.continue();
      retryPosts.push(route.request().postDataJSON());
      return route.fulfill({ status: 202, json: { tasks: [{ id: 'retry-single', status: 'queued', task_type: 'scan' }], count: 1, skipped: [] } });
    });
    let clearMode = 'real';
    let clearChunk = 0;
    let clearPosts = [];
    await page.route('**/api/tasks/clear-batch', route => {
      if (route.request().method() !== 'POST') return route.continue();
      clearPosts.push(route.request().postDataJSON().ids);
      if (clearMode === 'fail-first' && clearChunk++ === 0) {
        return route.fulfill({ status: 503, json: { detail: '批量清除服务暂不可用' } });
      }
      return route.continue();
    });

    const metric = label => page.locator('.scrape-metrics .button').filter({ hasText: label });
    const selectAll = () => page.getByRole('button', { name: /全选筛选结果/ });
    const actionBar = () => page.locator('.scrape-selection');
    const shot = async name => {
      await page.locator('.scrape-queue').evaluate(element => {
        element.style.scrollMarginTop = '70px';
        element.scrollIntoView({ block: 'start' });
      });
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width, `${size} ${name} overflows`);
      if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
    };
    const chunkSizes = () => clearPosts.map(ids => ids.length);
    const resetCounters = () => { clearPosts = []; clearChunk = 0; retryPosts = []; };

    await reset(page, 'main');
    await page.goto(url + '#/scrape');
    await page.getByRole('heading', { name: '任务与进度', exact: true }).waitFor();
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();

    // Structure: status cards only, refresh beside the title, search + select-all in one row.
    assert.equal(await page.locator('.filter-bar select').count(), 0, `${size} duplicate status dropdown is gone`);
    assert.equal(await page.getByRole('button', { name: /清理已完成|清理失败/ }).count(), 0);
    assert.equal(await page.locator('.scrape-title-row').getByRole('button', { name: '刷新任务' }).count(), 1);
    assert.match(await metric('全部').innerText(), /^17\b/);
    assert.match(await metric('失败').innerText(), /^4\b/);
    assert.match(await selectAll().innerText(), /全选筛选结果（17）/);
    assert.equal(await actionBar().count(), 0, `${size} compact bar stays hidden before any selection`);
    assert.equal(await page.locator('.scrape-task-select input').count(), 11, `${size} media rows are not selectable`);
    assert.match(await page.locator('.scrape-tasks > li[data-task-id="plan-running"]').innerText(), /已检查 2\/5/);
    assert.match(await page.locator('.scrape-tasks > li[data-task-id="plan-running"]').innerText(), /扫描中/);
    assert.match(await page.locator('.scrape-tasks > li[data-task-id="plan-done"]').innerText(), /已完成/);
    await shot('unselected');

    // Status cards are the only status filter.
    await metric('已取消').click();
    await page.getByText('第 1–1 条，共 1 条', { exact: true }).waitFor();
    assert.match(await selectAll().innerText(), /全选筛选结果（1）/);
    await metric('全部').click();
    await page.getByText('第 1–12 条，共 17 条', { exact: true }).waitFor();

    // Row checkbox is independent from opening the task detail.
    const cancelledBox = page.getByLabel('选择任务 海岸 已停止 B.mp4', { exact: true });
    await cancelledBox.check();
    await page.getByText('已选 1', { exact: true }).waitFor();
    assert.equal(new URL(page.url()).hash, '#/scrape', `${size} checking a row does not navigate`);
    assert.equal(await actionBar().getByRole('button', { name: '批量重试（1）' }).count(), 1);
    assert.equal(await actionBar().getByRole('button', { name: '批量清除（1）' }).count(), 1);
    assert.equal(await page.locator('.scrape-task-main.is-selected').count(), 1);

    // Selection survives paging and can be unchecked from another page.
    await page.getByRole('button', { name: '下一页', exact: true }).click();
    await page.getByText('第 13–17 条，共 17 条', { exact: true }).waitFor();
    assert.equal(await page.getByText('已选 1', { exact: true }).count(), 1, `${size} paging keeps the selection`);
    await page.getByRole('button', { name: '上一页', exact: true }).click();
    await page.getByText('第 1–12 条，共 17 条', { exact: true }).waitFor();
    assert.equal(await cancelledBox.isChecked(), true, `${size} paging back restores the checked row`);

    // Polling and refresh never auto-select a new task.
    assert.equal((await page.request.post(new URL('/api/__fixture/add?task_id=new-after-refresh&status=cancelled&name=刷新后新建.mp4', url).href)).status(), 200);
    await page.waitForTimeout(3200);
    assert.equal(await page.getByText('已选 1', { exact: true }).count(), 1, `${size} polling keeps the selected count`);
    await page.getByRole('button', { name: '刷新任务', exact: true }).click();
    await page.locator('.scrape-tasks > li[data-task-id="new-after-refresh"]').waitFor();
    assert.equal(await page.getByText('已选 1', { exact: true }).count(), 1, `${size} refresh does not select the new task`);
    assert.equal(await page.getByLabel('选择任务 刷新后新建.mp4', { exact: true }).isChecked(), false);

    // Changing the committed status filter clears the old selection.
    await metric('已取消').click();
    await page.getByText('第 1–2 条，共 2 条', { exact: true }).waitFor();
    assert.equal(await actionBar().count(), 0, `${size} status filter clears the selection`);
    await metric('全部').click();
    await page.getByText('第 1–12 条，共 18 条', { exact: true }).waitFor();

    // Changing the committed search clears the old selection.
    await page.getByLabel('搜索任务').fill('海岸');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.getByText('第 1–1 条，共 1 条', { exact: true }).waitFor();
    assert.equal(await actionBar().count(), 0, `${size} committed search clears the selection`);
    assert.equal(await page.getByLabel('选择任务 海岸 已停止 B.mp4', { exact: true }).isChecked(), false);

    // Zero results disable select-all.
    await page.getByLabel('搜索任务').fill('不存在的影片');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.getByText('没有符合条件的任务', { exact: true }).waitFor();
    assert.equal(await selectAll().isDisabled(), true, `${size} zero results disable select-all`);
    await page.getByLabel('搜索任务').fill('');
    await page.getByRole('button', { name: '搜索', exact: true }).click();
    await page.getByText('失败影片 A.mp4', { exact: true }).waitFor();

    // Unavailable operations are disabled with a reason.
    await page.getByLabel('选择任务 已完成影片 E.mp4', { exact: true }).check();
    await page.getByText('已选 1', { exact: true }).waitFor();
    assert.equal(await actionBar().getByRole('button', { name: '批量重试（0）' }).isDisabled(), true);
    assert.match(await page.locator('.scrape-selection-hint').innerText(), /批量重试不可用/);
    assert.equal(await actionBar().getByRole('button', { name: '批量清除（1）' }).isEnabled(), true);
    await page.getByLabel('选择任务 执行中 H.mp4', { exact: true }).check();
    await page.getByText('已选 2', { exact: true }).waitFor();
    assert.equal(await actionBar().getByRole('button', { name: '批量清除（1）' }).isDisabled(), false);
    await page.getByLabel('选择任务 已完成影片 E.mp4', { exact: true }).uncheck();
    await page.getByText('已选 1', { exact: true }).waitFor();
    assert.equal(await actionBar().getByRole('button', { name: '批量清除（0）' }).isDisabled(), true);
    assert.match(await page.locator('.scrape-selection-hint').innerText(), /批量清除不可用/);
    await actionBar().getByRole('button', { name: '取消选择', exact: true }).click();
    assert.equal(await actionBar().count(), 0);

    // Clearing asks for confirmation and cancel keeps the selection untouched.
    resetCounters();
    await cancelledBox.check();
    await page.getByText('已选 1', { exact: true }).waitFor();
    await actionBar().getByRole('button', { name: /批量清除（/ }).click();
    const cancelDialog = page.getByRole('dialog');
    await cancelDialog.getByText(/保留影片、入库身份、文件、预设和人工修改/).waitFor();
    await cancelDialog.getByRole('button', { name: '取消', exact: true }).click();
    assert.equal(await page.getByText('已选 1', { exact: true }).count(), 1);
    assert.equal(clearPosts.length, 0, `${size} cancelling sends no clear request`);
    await shot('selected-one');
    await actionBar().getByRole('button', { name: '取消选择', exact: true }).click();

    // Single retry stays available in each failed row.
    await page.locator('.scrape-tasks > li[data-task-id="failed-ready"]').getByRole('button', { name: '重试', exact: true }).click();
    await page.getByText('已提交重试，新的扫描任务会出现在列表中。', { exact: true }).waitFor();
    assert.deepEqual(retryPosts.at(-1).ids, ['failed-ready']);

    // 42 records: 39 cancelled across several pages; select all snapshots every page.
    await reset(page, 'large');
    await page.reload();
    await page.getByText('第 1–12 条，共 42 条', { exact: true }).waitFor();
    await metric('已取消').click();
    await page.getByText('第 1–12 条，共 39 条', { exact: true }).waitFor();
    assert.match(await selectAll().innerText(), /全选筛选结果（39）/);
    resetCounters();
    await selectAll().click();
    await page.getByText('已选 39', { exact: true }).waitFor();
    assert.equal(await page.locator('.scrape-task-select input:checked').count(), 12, `${size} snapshot selection includes unloaded pages`);
    await actionBar().getByRole('button', { name: '批量清除（39）' }).waitFor();
    await shot('selected-39');

    await page.getByRole('button', { name: '下一页', exact: true }).click();
    await page.getByText('第 13–24 条，共 39 条', { exact: true }).waitFor();
    assert.equal(await page.getByText('已选 39', { exact: true }).count(), 1, `${size} cross-page snapshot survives paging`);
    await page.locator('.scrape-tasks .scrape-task-select input').first().uncheck();
    await page.getByText('已选 38', { exact: true }).waitFor();
    assert.equal(await actionBar().getByRole('button', { name: '批量清除（38）' }).count(), 1);

    await actionBar().getByRole('button', { name: /批量清除（/ }).click();
    const clearDialog = page.getByRole('dialog');
    await clearDialog.getByText(/清除选中的 38 条终态工作台记录/).waitFor();
    await shot('clear-confirm');
    await page.evaluate(() => {
      const button = [...document.querySelectorAll('dialog button')].find(item => item.textContent === '确认清除');
      button?.click();
      button?.click();
    });
    await page.getByText('批量清除完成：成功 38 条、跳过 0 条、失败 0 条。', { exact: true }).waitFor();
    assert.deepEqual(chunkSizes(), [38], `${size} double confirm submits one clear request`);
    assert.equal(chunkSizes().reduce((sum, value) => sum + value, 0), 38, `${size} only the 38 checked IDs were cleared`);
    assert.ok(chunkSizes().every(value => value <= 50), `${size} batches stay within 50`);
    assert.equal(await actionBar().count(), 0, `${size} successful clears drop the selection`);
    await page.getByText('第 1–1 条，共 1 条', { exact: true }).waitFor();
    assert.match(await metric('已取消').innerText(), /^1\b/);
    const remaining = await (await page.request.get(new URL('/api/tasks/selection?view=all&status=cancelled', url).href)).json();
    assert.equal(remaining.total, 1, `${size} one unselected cancelled record remains`);
    await shot('after-clear');

    // Clearing the last page clamps pagination back to the first page.
    await reset(page, 'large');
    await page.reload();
    await metric('已取消').click();
    await page.getByText('第 1–12 条，共 39 条', { exact: true }).waitFor();
    for (const expected of ['第 13–24 条，共 39 条', '第 25–36 条，共 39 条', '第 37–39 条，共 39 条']) {
      await page.getByRole('button', { name: '下一页', exact: true }).click();
      await page.getByText(expected, { exact: true }).waitFor();
    }
    resetCounters();
    await selectAll().click();
    await page.getByText('已选 39', { exact: true }).waitFor();
    await actionBar().getByRole('button', { name: /批量清除（/ }).click();
    await page.getByRole('dialog').getByRole('button', { name: '确认清除', exact: true }).click();
    await page.getByText('批量清除完成：成功 39 条、跳过 0 条、失败 0 条。', { exact: true }).waitFor();
    await page.getByText('没有符合条件的任务', { exact: true }).waitFor();
    assert.match(await metric('已取消').innerText(), /^0\b/);
    const clamped = await (await page.request.get(new URL('/api/tasks?view=all&limit=12&offset=36&status=cancelled', url).href)).json();
    assert.deepEqual([clamped.offset, clamped.total], [0, 0], `${size} empty last page clamps to offset 0`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width);

    // A concurrent status change is revalidated and kept with a reason.
    await reset(page, 'large');
    await page.reload();
    await metric('已取消').click();
    await page.getByText('第 1–12 条，共 39 条', { exact: true }).waitFor();
    resetCounters();
    await selectAll().click();
    await page.getByText('已选 39', { exact: true }).waitFor();
    assert.equal((await page.request.post(new URL('/api/__fixture/status?task_id=large-cancelled-00&status=running', url).href)).status(), 200);
    await actionBar().getByRole('button', { name: /批量清除（/ }).click();
    await page.getByRole('dialog').getByRole('button', { name: '确认清除', exact: true }).click();
    await page.getByText('批量清除完成：成功 38 条、跳过 1 条、失败 0 条。', { exact: true }).waitFor();
    await page.locator('.scrape-batch-result li').filter({ hasText: '任务执行中或排队中' }).waitFor();
    assert.equal(await page.getByText('已选 1', { exact: true }).count(), 1, `${size} skipped rows stay selected`);
    await shot('clear-partial');
    await actionBar().getByRole('button', { name: '取消选择', exact: true }).click();

    // More than 50 selected IDs are submitted in batches, and a failed batch keeps its rows.
    await reset(page, 'bulk');
    await page.reload();
    await metric('已取消').click();
    await page.getByText('第 1–12 条，共 61 条', { exact: true }).waitFor();
    resetCounters();
    clearMode = 'fail-first';
    await selectAll().click();
    await page.getByText('已选 61', { exact: true }).waitFor();
    await actionBar().getByRole('button', { name: '批量清除（61）' }).click();
    await page.getByRole('dialog').getByRole('button', { name: '确认清除', exact: true }).click();
    await page.getByText('批量清除完成：成功 11 条、跳过 0 条、失败 50 条。', { exact: true }).waitFor();
    assert.deepEqual(chunkSizes(), [50, 11], `${size} 61 IDs split without silent truncation`);
    assert.equal(await page.getByText('已选 50', { exact: true }).count(), 1, `${size} failed batch rows stay selected`);
    await shot('clear-partial-failure');
    await actionBar().getByRole('button', { name: '取消选择', exact: true }).click();
    clearMode = 'real';

    assert.deepEqual(errors, []);
    await page.close();
    console.log(`${size}: 结构/状态卡/全选快照/跨页取消/38 条清除/末页回退/并发跳过/61 条分批/部分失败保留通过`);
  }

  const operator = await browser.newPage({ viewport: { width: 390, height: 844 } });
  await login(operator, 'preview-operator');
  await reset(operator, 'main');
  await operator.goto(url + '#/scrape');
  await operator.getByRole('heading', { name: '任务与进度', exact: true }).waitFor();
  assert.equal(await operator.getByRole('heading', { name: '定时同步', exact: true }).count(), 0);
  const clear = await operator.request.post(new URL('/api/tasks/clear-batch', url).href, { data: { ids: ['cancelled-ready'] } });
  assert.equal(clear.status(), 200, await clear.text());
  assert.deepEqual((await clear.json()).deleted_ids, ['cancelled-ready']);
  const retry = await operator.request.post(new URL('/api/tasks/retry-batch', url).href, { data: { ids: ['succeeded-task'] } });
  assert.equal(retry.status(), 202);
  assert.equal((await retry.json()).count, 0);

  anonymous = await browser.newContext();
  assert.equal((await anonymous.request.post(new URL('/api/tasks/clear-batch', url).href, { data: { ids: ['failed-ready'] } })).status(), 401);
  assert.equal((await anonymous.request.post(new URL('/api/tasks/retry-batch', url).href, { data: { ids: ['failed-ready'] } })).status(), 401);
  console.log('操作员可批量清除/重试，未登录请求被拒绝通过');
} finally {
  await anonymous?.close();
  await browser?.close();
  await vite?.close();
  if (backend.pid && backend.exitCode === null && backend.signalCode === null) {
    backend.kill();
    await new Promise(resolve => backend.once('exit', resolve));
  }
  await rm(dataDir, { recursive: true, force: true, maxRetries: 3 });
}