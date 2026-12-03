/* Run against an isolated server with an old-source-fixture preset and fixture crawlers. */
const assert = require('node:assert/strict');
const {setTimeout: delay} = require('node:timers/promises');
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const base = process.env.JAVSP_TEST_URL || 'http://127.0.0.1:18796';
const retired = ['airav', 'jav321', 'javbus', 'javdb'];

async function main() {
  const browser = await chromium.launch({headless: true});
  try {
    const context = await browser.newContext();
    const auth = await context.request.post(base + '/api/auth/login', {data: {username: 'admin', password: 'admin'}});
    assert.equal(auth.status(), 200);
    const page = await context.newPage();
    await page.route('**/*', route => new URL(route.request().url()).origin === base ? route.continue() : route.abort());
    await page.goto(base + '/classic#crawler-config');
    await page.locator('[data-crawler-code-name="jabusfix"]').waitFor();
    for (const name of retired) assert.equal(await page.locator(`[data-crawler-code-name="${name}"]`).count(), 0);
    const sources = await (await context.request.get(base + '/api/crawler-config/names')).json();
    assert.deepEqual(sources.crawlers.filter(source => source.name === 'jabusfix'), [{name: 'jabusfix', kind: 'custom'}]);
    for (const name of ['jav321fix', 'javdbfix', 'airavfix', 'javlibfix']) {
      assert.deepEqual(sources.crawlers.filter(source => source.name === name), [{name, kind: 'built_in'}]);
    }
    await page.locator('[data-panel="crawler-config"] [data-workspace-go="presets"]').click();
    await page.locator('[data-preset="old-source-fixture"]').click();
    await page.locator('[data-preset-tab="crawler"]').click();
    const normal = page.locator('[data-crawler-group="normal"]');
    const tags = await normal.locator('[data-crawler-value]').evaluateAll(nodes => nodes.map(node => node.dataset.crawlerValue));
    assert.deepEqual(tags, ['jabusfix', 'jav321fix', 'airavfix', 'javlib']);
    for (const name of retired) assert.equal(await page.locator(`datalist option[value="${name}"]`).count(), 0);
    assert.match(await page.locator('#preset-message').innerText(), /javlibfix.*javlib/);
    await page.locator('[data-preset="default"]').click();
    await page.locator('[data-preset-tab="crawler"]').click();
    const defaults = await normal.locator('[data-crawler-value]').evaluateAll(nodes => nodes.map(node => node.dataset.crawlerValue));
    for (const name of ['jabusfix', 'javdbfix', 'jav321fix']) assert.ok(defaults.includes(name));
    for (const name of ['airavfix', 'javlibfix']) {
      assert.ok(!defaults.includes(name));
      assert.equal(await normal.locator(`datalist option[value="${name}"]`).count(), 1);
    }
    const tested = await context.request.post(base + '/api/crawler-config/test', {
      data: {name:'jabusfix', input_value:'TEST-001', preset_id:'old-source-fixture'},
    });
    assert.equal(tested.status(), 200);
    assert.equal((await tested.json()).data.title, 'Owned browser fixture');
    const presets = await (await context.request.get(base + '/api/presets')).json();
    const workerPreset = presets.find(preset => preset.id === 'old-worker-fixture');
    assert.ok(workerPreset);
    const created = await context.request.post(base + '/api/tasks', {data: {
      input_directory: workerPreset.form_values.scanner.input_directory,
      preset_id: workerPreset.id, skip_scraped: false,
    }});
    assert.equal(created.status(), 202, await created.text());
    const deadline = Date.now() + 15000;
    let completed;
    while (Date.now() < deadline) {
      const {items} = await (await context.request.get(base + '/api/tasks?limit=20')).json();
      const child = items.find(task => task.task_type !== 'scan' && task.preset_id === workerPreset.id);
      if (child && ['succeeded', 'failed', 'cancelled'].includes(child.status)) {
        completed = await (await context.request.get(base + `/api/tasks/${child.id}`)).json();
        break;
      }
      await delay(100);
    }
    assert.ok(completed, 'Expected the legacy worker fixture to finish');
    assert.equal(completed.status, 'succeeded', completed.error || completed.log_tail.join('\n'));
    assert.deepEqual(Object.keys(completed.progress.crawler_details), ['jabusfix']);
    assert.equal(completed.progress.crawler_details.jabusfix.status, 'success');
    assert.equal(completed.cover_count, 1);
    console.log('Crawler migration browser fixture passed: catalog, custom override, preset order, warning, options, offline crawler execution.');
  } finally {
    await browser.close();
  }
}
main().catch(error => { console.error(error); process.exitCode = 1; });
