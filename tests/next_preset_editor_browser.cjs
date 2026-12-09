const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { mkdir } = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../frontend/node_modules/playwright');

const root = path.resolve(__dirname, '..');
const output = process.env.NEXT_PRESET_SCREENSHOTS && path.resolve(root, process.env.NEXT_PRESET_SCREENSHOTS);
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
    for (let attempt = 0; attempt < 150; attempt++) {
      if (spawnError) throw spawnError;
      const fixture = stdout.match(/Fixture root: (.+)\r?\n/)?.[1].trim();
      if (fixture && (await fetch(`${url}/health`).catch(() => null))?.ok) return { url, fixture, stop: () => child.kill() };
      if (child.exitCode !== null) break;
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw Error(`Preview did not start on ${port}: ${stdout}`);
  } catch (error) { child.kill(); throw error; }
}

async function verify(browser, live, size, viewport) {
  const page = await browser.newPage({ viewport });
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const request = page.context().request;
  const heading = name => page.getByRole('heading', { name, exact: true }).first();
  async function shot(name) {
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, `${name} overflows ${size}`);
    if (output) await page.screenshot({ path: path.join(output, `${size}-${name}.png`), animations: 'disabled' });
  }
  async function scrollTo(locator) {
    await locator.scrollIntoViewIfNeeded();
    await page.waitForTimeout(120);
  }
  async function waitForPresetName(expected) {
    await page.waitForFunction(name => {
      const label = [...document.querySelectorAll('.preset-meta label')].find(item => item.textContent.includes('预设名称'));
      return label?.querySelector('input')?.value === name;
    }, expected);
  }
  async function login(username) {
    await page.goto(`${live.url}/next`);
    await page.getByLabel('用户名').fill(username);
    await page.getByLabel('密码').fill('javsp-local-preview');
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await heading('影片库').waitFor();
  }
  const stamp = `${size}-${Date.now()}`;
  const yamlName = `YAML 旧预设 ${stamp}`;
  const formName = `表单旧预设 ${stamp}`;
  let yamlId = '';
  let formId = '';
  try {
    await login('preview-admin');
    await page.goto(`${live.url}/#/scrape?tab=presets`);
    await heading('刮削预设').waitFor();
    await page.getByLabel('预设名称').waitFor();

    const yamlContent = [
      '# 保留注释：切换模式前保存应保持原文',
      'crawler:',
      '  selection:',
      '    normal: [avsox, javlib]',
      '  future_flag: true',
      '  cookies:',
      '    javdb: keep-session',
      'network:',
      '  retry: 4',
      'summarizer:',
      '  move_files: false',
      '',
    ].join('\n');
    const yamlResponse = await request.post(`${live.url}/api/presets`, {
      data: { name: yamlName, mode: 'yaml', content: yamlContent, task_concurrency: 3 },
    });
    assert.equal(yamlResponse.status(), 200);
    yamlId = (await yamlResponse.json()).id;
    const formResponse = await request.post(`${live.url}/api/presets`, {
      data: { name: formName, mode: 'form', form: {
        network: { retry: 6 }, crawler: { future_form_key: 'keep-form' }, summarizer: { move_files: false },
        translator: { translation_engines: [{ name: 'google' }, { name: 'mymemory' }] },
      }, task_concurrency: 2 },
    });
    assert.equal(formResponse.status(), 200);
    formId = (await formResponse.json()).id;

    await page.reload();
    await heading('刮削预设').waitFor();
    await page.getByRole('button', { name: new RegExp(yamlName) }).click();
    await waitForPresetName(yamlName);
    assert.equal(await page.getByLabel('配置来源').inputValue(), 'yaml');
    const rawYaml = await page.getByLabel('配置 YAML').inputValue();
    assert.match(rawYaml, /保留注释/);
    assert.match(rawYaml, /future_flag: true/);
    const unknown = page.locator('.preset-unknown');
    await unknown.waitFor();
    assert.match(await unknown.evaluate(element => element.textContent), /crawler\.future_flag/);
    assert.match(await unknown.evaluate(element => element.textContent), /crawler\.cookies/);
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.getByText('预设已保存。').waitFor();
    const rawPreserved = (await (await request.get(`${live.url}/api/presets`)).json()).find(item => item.id === yamlId);
    assert.equal(rawPreserved.mode, 'yaml');
    assert.equal(rawPreserved.content, yamlContent);
    await scrollTo(page.getByLabel('配置 YAML'));
    await shot('preset-yaml');

    await page.getByLabel('配置来源').selectOption('form');
    await page.getByRole('button', { name: '网络', exact: true }).click();
    await page.getByLabel('网络重试次数').waitFor();
    assert.equal(await page.getByLabel('网络重试次数').inputValue(), '4');
    assert.match(await unknown.evaluate(element => element.textContent), /crawler\.future_flag/);
    await page.getByLabel('网络重试次数').fill('5');
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.getByText('预设已保存。').waitFor();
    const savedList = await (await request.get(`${live.url}/api/presets`)).json();
    const savedYaml = savedList.find(item => item.id === yamlId);
    assert.equal(savedYaml.mode, 'form');
    assert.equal(savedYaml.form.network.retry, 5);
    assert.equal(savedYaml.form.crawler.future_flag, true);
    assert.deepEqual(savedYaml.form.crawler.cookies, { javdb: 'keep-session' });
    await unknown.locator('summary').click();
    await scrollTo(unknown);
    await shot('preset-form-unknown');

    await page.getByLabel('网络重试次数').fill('-1');
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    const alert = page.getByText(/请修正 \d+ 项后再保存。/);
    await alert.waitFor();
    assert.match(await page.locator('.preset-errors').innerText(), /网络重试次数/);
    assert.match(await page.locator('.preset-errors').innerText(), /不能小于 0/);
    const afterFailure = await (await request.get(`${live.url}/api/presets`)).json();
    assert.equal(afterFailure.find(item => item.id === yamlId).form.network.retry, 5);
    await scrollTo(page.locator('.preset-errors'));
    await shot('preset-validation');

    await page.getByRole('button', { name: new RegExp(formName) }).click();
    await waitForPresetName(formName);
    assert.equal(await page.getByLabel('任务并发').inputValue(), '2');
    await page.getByRole('button', { name: '网络', exact: true }).click();
    assert.equal(await page.getByLabel('网络重试次数').inputValue(), '6');
    assert.match(await unknown.evaluate(element => element.textContent), /crawler\.future_form_key/);
    await scrollTo(page.locator('.preset-tab-panel'));
    await shot('preset-form');

    await page.getByRole('button', { name: '影片分类', exact: true }).click();
    await page.locator('.preset-media-rule').first().waitFor();
    assert.ok(await page.locator('.preset-media-rule').count() >= 1);
    await scrollTo(page.locator('.preset-media-types'));
    await shot('preset-media-types');

    await page.getByRole('button', { name: '爬虫', exact: true }).click();
    await page.locator('.preset-crawler-group').first().waitFor();
    assert.ok(await page.locator('.preset-crawler-group').count() >= 1);
    await scrollTo(page.locator('.preset-crawler-group').first());
    const crawlerPicker = page.locator('.preset-crawler-group').first().getByRole('combobox');
    await crawlerPicker.fill('Jav321');
    const fixOption = page.locator('.preset-source-options [role="option"]', { hasText: 'jav321fix' }).first();
    await fixOption.waitFor();
    assert.match(await fixOption.innerText(), /Jav321（修复版）/);
    await shot('preset-crawler-picker');
    await fixOption.click();
    assert.equal(await page.locator('.preset-crawler-group').first().locator('.preset-tag code', { hasText: 'jav321fix' }).count(), 1);
    await shot('preset-crawler');

    await page.getByRole('button', { name: '图片与字幕', exact: true }).click();
    const fc2Stills = page.getByLabel('FC2 本地剧照');
    await fc2Stills.waitFor();
    assert.equal(await fc2Stills.isChecked(), false, 'old preset defaults FC2 local stills off');
    assert.equal(await page.getByLabel('本地剧照张数').inputValue(), '8');
    await fc2Stills.check();
    await page.getByLabel('本地剧照张数').fill('6');
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.getByText('预设已保存。').waitFor();
    const fc2Saved = (await (await request.get(`${live.url}/api/presets`)).json()).find(item => item.id === formId);
    assert.deepEqual(fc2Saved.form.summarizer.fc2_stills, { enabled: true, count: 6 });
    await scrollTo(page.locator('.preset-tab-panel'));
    await shot('preset-fc2-stills');

    await page.getByRole('button', { name: '翻译器', exact: true }).click();
    await page.locator('.preset-engine-row').first().waitFor();
    assert.equal(await page.locator('.preset-engine-row').count(), 2);
    assert.equal(await page.locator('.preset-engine-row select').first().inputValue(), 'google');
    await page.getByRole('button', { name: '上移第 2 个翻译引擎' }).click();
    assert.equal(await page.locator('.preset-engine-row select').first().inputValue(), 'mymemory');
    await page.getByLabel('要添加的翻译引擎').selectOption('google');
    await page.getByRole('button', { name: '添加引擎', exact: true }).click();
    assert.equal(await page.locator('.preset-engine-row').count(), 3);
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.getByText('预设已保存。').waitFor();
    let chainSaved = (await (await request.get(`${live.url}/api/presets`)).json()).find(item => item.id === formId);
    assert.deepEqual(chainSaved.form.translator.translation_engines.map(engine => engine.name),
      ['mymemory', 'google', 'google']);
    await scrollTo(page.locator('.preset-engine-chain'));
    await shot('preset-translator-chain');
    await page.getByRole('button', { name: '删除第 3 个翻译引擎' }).click();
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.getByText('预设已保存。').waitFor();
    chainSaved = (await (await request.get(`${live.url}/api/presets`)).json()).find(item => item.id === formId);
    assert.deepEqual(chainSaved.form.translator.translation_engines.map(engine => engine.name),
      ['mymemory', 'google']);

    await page.getByRole('button', { name: '影片简介', exact: true }).click();
    const fetchCopy = page.getByLabel('抓取日文简介', { exact: true });
    const translateCopy = page.getByLabel('翻译简介为简体中文');
    await fetchCopy.waitFor();
    await fetchCopy.check();
    await translateCopy.check();
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.getByText('预设已保存。').waitFor();
    const copySaved = (await (await request.get(`${live.url}/api/presets`)).json()).find(item => item.id === formId);
    assert.deepEqual(copySaved.form.copywriting,
      { fetch: true, translate: true, copy_crawlers: ['dmm', 'jav321'] });
    assert.equal(await page.locator('.preset-copy-row').count(), 2);
    const picker = page.getByRole('combobox', { name: '添加文案爬虫', exact: true });
    await picker.fill('AirAV');
    const option = page.locator('.preset-source-options [role="option"]').first();
    await option.waitFor();
    assert.match(await option.innerText(), /AirAV（修复版）/);
    await shot('preset-copy-picker');
    await picker.press('Enter');
    assert.equal(await page.locator('.preset-copy-row').count(), 3);
    await page.getByRole('button', { name: '上移第 3 个文案爬虫' }).click();
    await page.getByRole('button', { name: '上移第 2 个文案爬虫' }).click();
    assert.match(await page.locator('.preset-copy-row').first().innerText(), /AirAV/);
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.getByText('预设已保存。').waitFor();
    const orderedCopy = (await (await request.get(`${live.url}/api/presets`)).json()).find(item => item.id === formId);
    assert.deepEqual(orderedCopy.form.copywriting.copy_crawlers, ['airavfix', 'dmm', 'jav321']);
    await scrollTo(page.locator('.preset-copy-chain'));
    await shot('preset-copy-crawlers');
    await page.getByRole('button', { name: /默认配置/ }).click();
    await waitForPresetName('默认配置');
    await page.getByRole('button', { name: new RegExp(formName) }).click();
    await waitForPresetName(formName);
    await page.getByRole('button', { name: '影片简介', exact: true }).click();
    assert.match(await page.locator('.preset-copy-row').first().innerText(), /AirAV/);
    for (const label of ['删除第 3 个文案爬虫', '删除第 2 个文案爬虫', '删除第 1 个文案爬虫']) {
      await page.getByRole('button', { name: label }).click();
    }
    await page.getByText(/文案爬虫列表为空/).waitFor();
    await page.getByRole('button', { name: '恢复默认文案爬虫' }).click();
    assert.equal(await page.locator('.preset-copy-row').count(), 2);
    await fetchCopy.uncheck();
    await page.getByRole('button', { name: '保存预设', exact: true }).click();
    await page.locator('.preset-errors').getByText(/请先启用抓取日文简介/).waitFor();
    await fetchCopy.check();

    await page.getByRole('button', { name: /默认配置/ }).click();
    await waitForPresetName('默认配置');
    await page.getByLabel('配置来源').selectOption('yaml');
    await page.getByLabel('配置 YAML').waitFor();
    assert.ok((await page.getByLabel('配置 YAML').inputValue()).length > 0);
    await scrollTo(page.getByLabel('配置 YAML'));
    await shot('preset-yaml-default');

    await request.delete(`${live.url}/api/presets/${encodeURIComponent(yamlId)}`);
    await request.delete(`${live.url}/api/presets/${encodeURIComponent(formId)}`);

    await page.context().clearCookies();
    await login('preview');
    await page.goto(`${live.url}/#/scrape?tab=presets`);
    await heading('刮削预设').waitFor();
    await page.getByLabel('预设名称').waitFor();
    assert.equal(await page.getByRole('button', { name: '保存预设', exact: true }).count(), 0);
    assert.equal(await page.getByLabel('配置来源').isDisabled(), true);
    await shot('preset-readonly');
    assert.deepEqual(errors, []);
    console.log(`${size}: preset form, legacy YAML, unknown keys, validation, switching, media types, crawlers, translation chain, YAML and read-only passed`);
  } finally {
    if (yamlId) await request.delete(`${live.url}/api/presets/${encodeURIComponent(yamlId)}`).catch(() => undefined);
    if (formId) await request.delete(`${live.url}/api/presets/${encodeURIComponent(formId)}`).catch(() => undefined);
    await page.close();
  }
}

(async () => {
  if (output) await mkdir(output, { recursive: true });
  const port = Number(process.env.NEXT_PRESET_PORT || 18999);
  const live = await start(port);
  let browser;
  try {
    browser = await chromium.launch();
    await verify(browser, live, 'desktop', sizing.desktop);
    await verify(browser, live, 'mobile', sizing.mobile);
  } finally {
    await browser?.close();
    live.stop();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
