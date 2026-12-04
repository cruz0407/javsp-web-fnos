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
const output = process.env.NEXT_AI_ACCESS_SCREENSHOTS && path.resolve(process.env.NEXT_AI_ACCESS_SCREENSHOTS);
const dataDir = await mkdtemp(path.join(os.tmpdir(), 'javsp-ai-access-'));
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
try {
  vite = await createServer({ root: frontend, configFile: false, plugins: [react()], server: {
    host: '127.0.0.1', port: 0, proxy: { '/api': { target: await backendUrl() } },
  } });
  await vite.listen();
  const url = new URL('tests/ai-access-settings/', vite.resolvedUrls.local[0]).href;
  browser = await chromium.launch();
  if (output) await mkdir(output, { recursive: true });
  for (const [size, width, height] of [['desktop', 1440, 900], ['mobile', 390, 844]]) {
    const page = await browser.newPage({ viewport: { width, height } });
    page.setDefaultTimeout(5000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    const login = await page.request.post(new URL('/api/auth/login', url).href, { data: {
      username: 'preview-admin', password: 'isolated-preview-password',
    } });
    assert.equal(login.status(), 200);
    assert.ok((await page.context().cookies()).some(cookie => cookie.httpOnly));
    const reset = await page.request.put(new URL('/api/ai/settings', url).href, { data: {
      enabled: true, provider: 'compatible', model: 'preview-chat', base_url: 'https://model.example.test/v1',
      api_key: 'fixture-secret-key', timeout: 60,
    } });
    assert.equal(reset.status(), 200);

    let settingsMode = 'failure';
    let testMode = 'success';
    let releaseTest;
    let putCount = 0;
    const testBodies = [];
    await page.route('**/api/ai/settings', async route => {
      if (route.request().method() !== 'GET') { putCount += 1; return route.continue(); }
      if (settingsMode === 'failure') return route.fulfill({ status: 503, json: { detail: 'AI 配置暂不可用' } });
      return route.continue();
    });
    await page.route('**/api/ai/test', async route => {
      testBodies.push(route.request().postDataJSON());
      if (testMode === 'failure') return route.fulfill({ status: 400, json: { detail: '模型连接失败' } });
      if (testMode === 'hold') {
        await new Promise(resolve => { releaseTest = resolve; });
      }
      return route.fulfill({ json: { message: '连接成功，工具调用可用' } });
    });

    await page.goto(url + '#/ai-scrape?section=ai-access');
    await page.getByRole('heading', { name: 'AI 助手', exact: true }).waitFor();
    const panel = page.locator('.ai-access-panel');
    await panel.getByRole('heading', { name: 'AI 接入设置', exact: true }).waitFor();
    assert.equal(await panel.getByRole('button', { name: '收起设置', exact: true }).count(), 1, 'direct section link opens the panel');
    await panel.getByText('AI 配置暂不可用', { exact: true }).waitFor();
    settingsMode = 'ok';
    await panel.getByRole('button', { name: '重试', exact: true }).click();
    await panel.getByText('已保存 API 密钥，留空即可保留。', { exact: true }).waitFor();
    assert.equal(await panel.getByText('AI 配置暂不可用', { exact: true }).count(), 0);

    const key = panel.getByLabel('API 密钥', { exact: true });
    assert.equal(await key.getAttribute('type'), 'password');
    assert.equal(await key.inputValue(), '');
    assert.equal(await key.getAttribute('placeholder'), '留空保留已保存密钥');
    assert.ok(!(await page.locator('body').innerText()).includes('fixture-secret-key'), 'saved key is never rendered');
    assert.equal(await panel.getByRole('button', { name: '收起设置', exact: true }).count(), 1);

    const model = panel.getByLabel('模型名称', { exact: true });
    await model.fill('preview-model-updated');
    const beforeSave = putCount;
    await page.evaluate(() => {
      const form = document.querySelector('.ai-access-panel form');
      form.requestSubmit();
      form.requestSubmit();
    });
    await panel.getByText('AI 配置已保存', { exact: true }).waitFor();
    assert.equal(putCount - beforeSave, 1, 'double submit saves only once');
    let stored = await (await page.request.get(new URL('/api/ai/settings', url).href)).json();
    assert.equal(stored.model, 'preview-model-updated');
    assert.equal(stored.has_api_key, true, 'blank key retains the saved secret');

    await panel.getByRole('button', { name: '测试模型连接', exact: true }).click();
    await panel.getByText('连接成功，工具调用可用', { exact: true }).waitFor();
    assert.equal(testBodies.at(-1).api_key, null);
    assert.equal(testBodies.at(-1).clear_api_key, false);
    assert.equal(testBodies.at(-1).model, 'preview-model-updated');

    testMode = 'failure';
    await panel.getByRole('button', { name: '测试模型连接', exact: true }).click();
    await panel.getByText('模型连接失败', { exact: true }).waitFor();
    testMode = 'success';
    await panel.getByRole('button', { name: '测试模型连接', exact: true }).click();
    await panel.getByText('连接成功，工具调用可用', { exact: true }).waitFor();

    testMode = 'hold';
    const beforeTest = testBodies.length;
    await page.evaluate(() => {
      const button = [...document.querySelectorAll('.ai-access-panel button')].find(item => item.textContent === '测试模型连接');
      button.click();
      button.click();
    });
    await page.waitForTimeout(100);
    assert.equal(testBodies.length - beforeTest, 1, 'double click tests the connection only once');
    assert.ok(releaseTest, 'the held connection test reached the server');
    releaseTest();
    await panel.getByText('连接成功，工具调用可用', { exact: true }).waitFor();
    testMode = 'success';

    const shot = async name => {
      await page.evaluate(() => window.scrollTo(0, 0));
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width, `${size} ${name} overflows`);
      if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
    };
    await shot('assistant-ai-access');

    await panel.getByLabel('清除已保存的 API 密钥', { exact: true }).check();
    await panel.getByRole('button', { name: '保存 AI 配置', exact: true }).click();
    await page.getByRole('dialog').getByRole('button', { name: '确认清除密钥', exact: true }).click();
    await panel.getByText('尚未保存 API 密钥，需要密钥的模型服务请先填写。', { exact: true }).waitFor();
    stored = await (await page.request.get(new URL('/api/ai/settings', url).href)).json();
    assert.equal(stored.has_api_key, false);
    await shot('assistant-ai-access-empty');

    await page.goto(url + '#/settings?tab=ai');
    await page.getByRole('heading', { name: 'AI 接入设置', exact: true }).waitFor();
    await page.getByText('尚未保存 API 密钥，需要密钥的模型服务请先填写。', { exact: true }).waitFor();
    assert.deepEqual(errors, []);
    await page.close();
    console.log(`${size}: AI 接入设置保存、测试连接、密钥遮盖、空状态、失败重试与防重复通过`);
  }

  const operator = await browser.newPage({ viewport: { width: 390, height: 844 } });
  assert.equal((await operator.request.post(new URL('/api/auth/login', url).href, { data: {
    username: 'preview-operator', password: 'isolated-preview-password',
  } })).status(), 200);
  await operator.goto(url + '#/ai-scrape');
  await operator.getByRole('heading', { name: '权限不足', exact: true }).waitFor();
  assert.equal(await operator.getByText('AI 接入设置', { exact: true }).count(), 0);
  assert.equal((await operator.request.get(new URL('/api/ai/settings', url).href)).status(), 403);
  console.log('普通用户直达 AI 助手与配置接口均被拒绝');
} finally {
  await browser?.close();
  await vite?.close();
  if (backend.pid && backend.exitCode === null && backend.signalCode === null) {
    backend.kill();
    await new Promise(resolve => backend.once('exit', resolve));
  }
  await rm(dataDir, { recursive: true, force: true, maxRetries: 3 });
}
