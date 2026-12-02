/* Run against an isolated server with an old-source-fixture preset and fixture crawlers. */
const assert = require('node:assert/strict');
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
    await page.goto(base + '/#crawler-config');
    await page.locator('[data-crawler-code-name="jabusfix"]').waitFor();
    for (const name of retired) assert.equal(await page.locator(`[data-crawler-code-name="${name}"]`).count(), 0);
    const sources = await (await context.request.get(base + '/api/crawler-config/names')).json();
    assert.deepEqual(sources.crawlers.filter(source => source.name === 'jabusfix'), [{name: 'jabusfix', kind: 'custom'}]);
    await page.locator('[data-panel="crawler-config"] [data-workspace-go="presets"]').click();
    await page.locator('[data-preset="old-source-fixture"]').click();
    await page.locator('[data-preset-tab="crawler"]').click();
    const normal = page.locator('[data-crawler-group="normal"]');
    const tags = await normal.locator('[data-crawler-value]').evaluateAll(nodes => nodes.map(node => node.dataset.crawlerValue));
    assert.deepEqual(tags, ['jabusfix', 'jav321fix', 'javlib']);
    for (const name of retired) assert.equal(await page.locator(`datalist option[value="${name}"]`).count(), 0);
    assert.match(await page.locator('#preset-message').innerText(), /airav.*airavfix/);
    const tested = await context.request.post(base + '/api/crawler-config/test', {
      data: {name:'jabusfix', input_value:'TEST-001', preset_id:'old-source-fixture'},
    });
    assert.equal(tested.status(), 200);
    assert.equal((await tested.json()).data.title, 'Owned browser fixture');
    console.log('Crawler migration browser fixture passed: catalog, custom override, preset order, warning, options, offline crawler execution.');
  } finally {
    await browser.close();
  }
}
main().catch(error => { console.error(error); process.exitCode = 1; });
