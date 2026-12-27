// Run via npm run test:browser:ui271; reuse its in-memory build and preset fixture.
import assert from 'node:assert/strict';

const button = (page, name) => page.getByRole('button', { name, exact: true });

async function downloads(page, origin) {
  const a = `magnet:?xt=urn:btih:${'a'.repeat(40)}`;
  const b = `magnet:?xt=urn:btih:${'b'.repeat(40)}`;
  const jobs = ['slow', 'fast'].map(id => ({
    id, name: id, status: 'local_done', stage: '完成', progress: { percent: 100 },
    updated_at: 1, files: [], scrape: { status: 'none' },
  }));
  const creates = [], refreshes = [];
  const resolveGate = Promise.withResolvers(), refreshGate = Promise.withResolvers();
  await page.route(`${origin}/api/download-manager/**`, async route => {
    const req = route.request();
    const path = new URL(req.url()).pathname.slice('/api/download-manager/'.length);
    if (path === 'settings') return route.fulfill({ json: { connected: true, enabled: true, service_url: '' } });
    if (path === 'resolve') {
      const { magnet } = req.postDataJSON();
      if (magnet === a) await resolveGate.promise;
      const title = magnet === a ? 'old' : 'current';
      return route.fulfill({ json: { success: true, title, url: magnet, hasSubfiles: true, files: [
        { fileIndex: magnet === a ? 2 : 7, fileName: `${title}.mp4`, fileSize: 100, selected: true },
        { fileIndex: 9, fileName: 'extra.txt', fileSize: 10, selected: false },
      ] } });
    }
    if (path === 'jobs' && req.method() === 'POST') {
      creates.push(req.postDataJSON());
      return route.fulfill({ status: 201, json: { job: { id: 'created' } } });
    }
    if (path === 'jobs') return route.fulfill({ json: { jobs } });
    if (path.endsWith('/refresh')) {
      const id = path.split('/')[1];
      refreshes.push(id);
      if (id === 'slow') await refreshGate.promise;
      return route.fulfill({ json: { job: jobs.find(job => job.id === id) } });
    }
    return route.fallback();
  });
  try {
    await page.goto(`${origin}/#/downloads?tab=magnet`);
    const input = page.getByLabel('磁力链接');
    const resolve = button(page, '下一步：解析任务');
    await input.fill(a);
    const first = page.waitForRequest('**/download-manager/resolve');
    await resolve.click();
    const pending = await first;
    assert.equal(pending.postDataJSON().magnet, a);
    assert.ok(await input.isDisabled());
    // Simulate a queued input event despite the UI lock. Use the native setter
    // so React receives the change and invalidates the pending request.
    await input.evaluate((node, value) => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(node, value);
      node.dispatchEvent(new Event('input', { bubbles: true }));
    }, b);
    await resolve.click();
    const selected = page.getByLabel('选择 current.mp4');
    await selected.waitFor();
    const finished = page.waitForEvent('requestfinished', req => req === pending);
    resolveGate.resolve();
    await finished;
    // Let the late response's React update render before checking the selection.
    await page.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))));
    assert.ok(await selected.isChecked());
    await button(page, '立即添加').click();
    await page.getByText('已提交下载作业 created').waitFor();
    assert.equal(creates.length, 1);
    assert.equal(creates[0].magnet, b);
    assert.deepEqual(creates[0].selection.file_indexes, [7]);

    const refresh = id => button(page.getByRole('article').filter({ hasText: id }), '刷新阶段');
    const slow = refresh('slow'), fast = refresh('fast');
    const started = page.waitForRequest('**/jobs/slow/refresh');
    await slow.click();
    await started;
    await fast.click();
    await page.getByText('已更新作业状态').waitFor();
    assert.ok(await fast.isEnabled());
    assert.ok(await slow.isDisabled(), 'finishing fast must not unlock slow');
    await slow.evaluate(node => node.click());
    refreshGate.resolve();
    await slow.and(page.locator(':enabled')).waitFor();
    assert.deepEqual(refreshes, ['slow', 'fast']);
  } finally {
    resolveGate.resolve();
    refreshGate.resolve();
  }
}

async function forbidden(page, origin) {
  const paths = [];
  page.on('request', request => paths.push(new URL(request.url()).pathname));
  await page.route(`${origin}/api/downloads`, route => route.fulfill({ json: { downloaders: [] } }));
  await page.goto(`${origin}/#/downloads?tab=settings`);
  await page.getByRole('heading', { name: '权限不足' }).waitFor();
  await page.getByText('只有管理员可以访问下载联动设置。').waitFor();
  assert.equal(await button(page, '刷新下载').count(), 0);
  assert.ok(!paths.includes('/api/downloads'));
  const list = page.waitForResponse(`${origin}/api/downloads`);
  await page.getByRole('link', { name: '返回下载任务' }).click();
  await list;
  await page.waitForURL(`${origin}/#/downloads`);
  assert.ok(!paths.includes('/null'));
}

async function collections(page, origin) {
  await page.route(`${origin}/api/tasks/overview-groups**`, route => route.fulfill({ json: { groups: [], total: 0 } }));
  for (const [by, target] of [['actress', '/library?by=actress'], ['series', '/library']]) {
    await page.goto(`${origin}/#/library?by=${by}&group=Sample`);
    await page.locator('.collection-header').getByRole('link', { name: '返回影片库' }).click();
    await page.waitForURL(`${origin}/#${target}`);
    await page.locator('.collection-header').waitFor({ state: 'detached' });
  }
}

async function presets(page, origin, fixtureForm) {
  const yaml = value => `network:\n  flaresolverr_timeout: ${value}\n`;
  const saves = [], conversions = [];
  let preset = { id: 'sample', name: 'Sample', task_concurrency: 1, mode: 'form', form: fixtureForm };
  const converted = structuredClone(fixtureForm);
  converted.network.flaresolverr_timeout = '45';
  await page.route(`${origin}/api/presets`, route => route.fulfill({ json: [preset] }));
  await page.route(`${origin}/api/presets/convert`, route => {
    const { mode, content } = route.request().postDataJSON();
    if (mode === 'form') return route.fulfill({ json: { content: yaml(20) } });
    conversions.push(content);
    if (content === yaml(45)) return route.fulfill({ json: { form: converted } });
    const invalid = structuredClone(fixtureForm);
    invalid.network.flaresolverr_timeout = 40.5;
    return route.fulfill({ json: { form: invalid } });
  });
  await page.route(`${origin}/api/presets/sample`, route => {
    const body = route.request().postDataJSON();
    saves.push(body);
    preset = { ...preset, ...body, form: converted };
    return route.fulfill({ json: preset });
  });
  await page.goto(`${origin}/#/presets`);
  await page.getByLabel('配置来源').selectOption({ label: 'config.yml' });
  const editor = page.getByLabel('配置 YAML');
  const save = button(page, '保存预设');
  await editor.fill(yaml(40.5));
  await save.click();
  await page.locator('.preset-errors').getByText(/请输入整数/).waitFor();
  assert.equal(saves.length, 0);
  await editor.fill(yaml(45));
  await save.click();
  await page.getByText('预设已保存。').waitFor();
  assert.equal(await page.getByText(/请输入整数/).count(), 0);
  assert.deepEqual(conversions, [yaml(40.5), yaml(45)]);
  assert.deepEqual(saves, [{ name: 'Sample', task_concurrency: 1, mode: 'yaml', content: yaml(45) }]);
}

async function hardware(page, origin) {
  const probes = [], writes = [];
  await page.route(`${origin}/api/ffmpeg/settings`, route => {
    if (route.request().method() === 'PUT') {
      writes.push(route.request().postDataJSON());
      return route.fulfill({ status: 500, json: { detail: '策略保存失败' } });
    }
    return route.fulfill({ json: { mode: 'vaapi', source: 'setting', modes: ['none', 'auto', 'vaapi'],
      platform: 'test', ffmpeg: 'ffmpeg', effective: { hardware: false }, backends: [] } });
  });
  await page.route(`${origin}/api/ffmpeg/verify`, route => {
    probes.push(route.request().postDataJSON());
    return route.fulfill({ json: { ok: false, mode: 'vaapi', backend: 'none', elapsed_ms: 1, error: '探测失败' } });
  });
  await page.goto(`${origin}/#/settings?tab=ffmpeg`);
  await page.getByRole('button', { name: /验证硬解$/ }).click();
  await page.getByRole('alert').getByText('探测失败').waitFor();
  assert.deepEqual(probes, [{ mode: 'vaapi', reprobe: true }]);
  assert.deepEqual(writes, []);
  const select = page.getByLabel('硬件解码策略');
  assert.equal(await select.inputValue(), 'vaapi');
  await select.selectOption('auto');
  await button(page, '保存设置').click();
  await page.getByRole('alert').filter({ hasText: '策略保存失败' }).waitFor();
  assert.deepEqual(writes, [{ mode: 'auto' }]);
  assert.match(await page.locator('.ffmpeg-facts').innerText(), /保存的策略\s*指定 VAAPI/);
  assert.equal(await page.getByText(/已保存：/).count(), 0);
}

export async function verifyRecentFixes(browser, origin, viewport, fixtureForm) {
  for (const scenario of [downloads, forbidden, collections, presets, hardware]) {
    const page = await browser.newPage({ viewport });
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.route('**/*', route => {
      const url = new URL(route.request().url());
      if (url.origin !== origin) return route.abort();
      if (url.pathname === '/api/auth/me') return route.fulfill({ json: { username: 'sample', role: scenario === forbidden ? 'operator' : 'admin' } });
      if (url.pathname === '/api/tasks') return route.fulfill({ json: { items: [], metrics: {}, total: 0, offset: 0, limit: 12 } });
      if (url.pathname === '/api/image-search/settings') return route.fulfill({ json: { enabled: false } });
      if (url.pathname === '/api/copy-crawlers') return route.fulfill({ json: { sources: [], defaults: [] } });
      if (url.pathname.startsWith('/api/')) return route.fulfill({ status: 404, json: { detail: 'mock' } });
      return route.continue();
    });
    try {
      await scenario(page, origin, fixtureForm);
      assert.deepEqual(errors, []);
    } catch (error) {
      throw new Error(`${scenario.name} (${viewport.width}px): ${errors.join('; ')}`, { cause: error });
    } finally {
      await page.close();
    }
  }
}
