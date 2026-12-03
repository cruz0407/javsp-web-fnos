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
const output = process.env.NEXT_MIGRATION_SCREENSHOTS && path.resolve(process.env.NEXT_MIGRATION_SCREENSHOTS);
const dataDir = await mkdtemp(path.join(os.tmpdir(), 'javsp-migration-'));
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

const item = (hash, name, managed, category, progress) => ({
  hash, name, managed, category, progress, tags: '整理', state: 'downloading', size: 1073741824,
  seeds: 12, peers: 3, download_speed: 12582912, upload_speed: 524288,
  eta: 48, ratio: 0.03, popularity: 0.52, added_on: 1796080800, completed_on: 0,
});
const torrents = [item('a', '午夜信号 · 1080p', true, '电影', 70), item('b', '海岸放映室 · 4K', true, '纪录片', 22), item('c', '隐藏的未接管任务', false, '电影', 90)];
const id = 'a'.repeat(32);
const title = '帮我诊断最近失败的整理任务';
const userTurn = { id: 'u', role: 'user', content: title };
const snapshot = (status, content, error = '') => ({
  id, title, status, error, steps: [], actions: [], turns: [userTurn,
    { id: 'a', role: 'assistant', content, status, phase: 'answering' }],
});

let vite;
let browser;
try {
  vite = await createServer({ root: frontend, configFile: false, plugins: [react()], server: {
    host: '127.0.0.1', port: 0, proxy: { '/api': { target: await backendUrl() } },
  } });
  await vite.listen();
  const url = new URL('tests/download-ai-settings/', vite.resolvedUrls.local[0]).href;
  browser = await chromium.launch();
  if (output) await mkdir(output, { recursive: true });
  for (const [size, width, height] of [['desktop', 1440, 900], ['mobile', 390, 844]]) {
    const page = await browser.newPage({ viewport: { width, height } });
    page.setDefaultTimeout(3500);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    const response = await page.request.post(new URL('/api/auth/login', url).href, { data: {
      username: 'preview-admin', password: 'isolated-preview-password',
    } });
    assert.equal(response.status(), 200);
    assert.ok((await page.context().cookies()).some(cookie => cookie.httpOnly));
    const navigate = route => page.goto(url + '#/' + route);
    const heading = name => page.getByRole('heading', { name, exact: true });
    const button = name => page.getByRole('button', { name, exact: true });
    const shot = async name => {
      await page.evaluate(() => window.scrollTo(0, 0));
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width, `${size} ${name} overflows`);
      if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
    };

    let downloadMode = 'fixture';
    await page.route('**/api/downloads', route => downloadMode === 'failure'
      ? route.fulfill({ status: 503, json: { detail: '下载服务暂不可用' } })
      : downloadMode === 'fixture' ? route.fulfill({ json: { takeover_enabled: true, downloaders: [{ id: 'test', name: '测试下载器', items: torrents }] } })
      : route.continue());
    await navigate('downloads');
    await heading('下载管理').waitFor();
    await page.getByText('午夜信号 · 1080p', { exact: true }).filter({ visible: true }).waitFor();
    assert.equal(await page.getByText('隐藏的未接管任务').count(), 0);
    await shot('downloads');
    await page.getByLabel('搜索名称').fill('海岸');
    await page.getByText('午夜信号 · 1080p', { exact: true }).filter({ visible: true }).waitFor({ state: 'hidden' });
    await page.getByText('海岸放映室 · 4K', { exact: true }).filter({ visible: true }).waitFor();
    downloadMode = 'failure';
    await button('刷新下载').click();
    await page.getByText('下载服务暂不可用').waitFor();
    downloadMode = 'empty';
    await button('重试').click();
    await heading('尚未添加下载器').waitFor();

    let reads = 0;
    let failChat = false;
    await page.route('**/api/ai/conversations', route => route.fulfill({ json: [] }));
    await page.route('**/api/ai/chat', async route => {
      const body = route.request().postDataJSON();
      assert.equal(body.message, title);
      assert.equal(body.conversation_id, failChat ? id : null);
      await route.fulfill({ status: 202, json: snapshot('running', '') });
    });
    await page.route(`**/api/ai/conversations/${id}`, route => route.fulfill({ json: failChat
      ? snapshot('failed', '已保留的回复', '模型连接已中断')
      : ++reads < 3 ? snapshot('running', '正在读取任务日志') : snapshot('completed', '已检查最近的任务日志。请先核对媒体目录的读写权限。\n\n- 检查 `media` 权限\n- [任务参考](https://docs.example.test/guide)\n- [无效链接](javascript:alert)') }));
    await navigate('ai-scrape');
    await heading('AI 助手').waitFor();
    await heading('开始新对话').waitFor();
    await page.getByLabel('向 AI 发送消息').fill(title);
    await button('发送').click();
    await page.getByText('正在读取任务日志', { exact: true }).waitFor();
    await page.getByText('已检查最近的任务日志。请先核对媒体目录的读写权限。').waitFor();
    assert.equal(await page.getByRole('link', { name: '任务参考' }).getAttribute('href'), 'https://docs.example.test/guide');
    assert.equal(await page.getByRole('link', { name: '无效链接' }).count(), 0);
    await page.getByRole('listitem').filter({ hasText: '检查 media 权限' }).waitFor();
    await shot('assistant');
    failChat = true;
    await page.getByLabel('向 AI 发送消息').fill(title);
    await button('发送').click();
    await page.getByText('模型连接已中断', { exact: true }).waitFor();
    await page.getByText('已保留的回复', { exact: true }).waitFor();

    await page.getByRole('link', { name: 'AI 设置', exact: true }).click();
    await heading('系统设置').waitFor();
    await heading('AI 接入').waitFor();
    let failUsers = true;
    await page.route('**/api/users', route => failUsers ? route.fulfill({ status: 503, json: { detail: '用户列表暂不可用' } }) : route.continue());
    await page.getByRole('link', { name: '账号管理', exact: true }).click();
    await page.getByText('用户列表暂不可用').waitFor();
    failUsers = false;
    await button('重试').click();
    await page.getByText('preview-admin', { exact: true }).waitFor();
    await shot('settings');
    const username = `local-${size}`;
    await button('添加用户').click();
    await page.getByLabel('用户名', { exact: true }).fill(username);
    await page.getByLabel('新密码', { exact: true }).fill('example-password-123');
    await page.getByLabel('确认新密码', { exact: true }).fill('example-password-123');
    await button('保存用户').click();
    await page.getByText(username, { exact: true }).waitFor();
    const created = await page.request.get(new URL('/api/users', url).href);
    assert.equal((await created.json()).find(user => user.username === username)?.role, 'operator');
    await button(`删除 ${username}`).click();
    await page.getByRole('dialog').getByRole('button', { name: '取消', exact: true }).click();
    assert.ok((await (await page.request.get(new URL('/api/users', url).href)).json()).some(user => user.username === username));
    await button(`删除 ${username}`).click();
    await button('确认删除用户').click();
    await page.getByText(username, { exact: true }).waitFor({ state: 'hidden' });
    await page.getByRole('link', { name: '下载联动', exact: true }).click();
    await button('添加映射').click();
    await page.getByLabel('下载器保存路径').last().fill(`/downloads/${size}`);
    await page.getByLabel('JavSP WEB 路径').last().fill(`/media/${size}`);
    await button('保存路径映射').click();
    await page.getByText('路径映射已保存', { exact: true }).waitFor();
    const stored = await page.request.get(new URL('/api/path-mappings', url).href);
    assert.ok((await stored.json()).mappings.some(mapping => mapping.source_path === `/downloads/${size}` && mapping.target_path === `/media/${size}`));
    assert.deepEqual(errors, []);
    await page.close();
    console.log(`${size}: 下载筛选和失败恢复、AI 增量回复和中断、账号与路径映射写入通过`);
  }
  const operator = await browser.newPage({ viewport: { width: 390, height: 844 } });
  assert.equal((await operator.request.post(new URL('/api/auth/login', url).href, { data: {
    username: 'preview-operator', password: 'isolated-preview-password',
  } })).status(), 200);
  for (const route of ['ai-scrape', 'settings']) {
    await operator.goto(url + '#/' + route);
    await operator.getByRole('heading', { name: '权限不足' }).waitFor();
  }
  await operator.goto(url + '#/downloads');
  await operator.getByRole('heading', { name: '下载管理' }).waitFor();
  assert.equal(await operator.getByRole('link', { name: '下载器连接' }).count(), 0);
  for (const restricted of ['/api/users', '/api/ai/conversations', '/api/downloads/settings']) {
    assert.equal((await operator.request.get(new URL(restricted, url).href)).status(), 403);
  }
  console.log('操作员直达权限和下载只读入口通过');
} finally {
  await browser?.close();
  await vite?.close();
  if (backend.pid && backend.exitCode === null && backend.signalCode === null) {
    backend.kill();
    await new Promise(resolve => backend.once('exit', resolve));
  }
  await rm(dataDir, { recursive: true, force: true, maxRetries: 3 });
}
