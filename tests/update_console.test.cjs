const test = require('node:test');
const assert = require('node:assert/strict');
const { controller, message } = require('../scripts/console/app.js');

test('lost reply: disable immediately, reconnect with status only', async () => {
  const calls = [];
  const page = controller(async (path, data) => {
    calls.push([path, data]);
    if (path === '/update') throw new Error();
    return calls.length === 1 ? { ticket: 'once', csrf: 'proof' } : { job: {stage: 'apply'} };
  }, () => {});
  await page.refresh();
  await Promise.all([page.start(), page.start()]);
  await page.refresh();
  await page.start();
  assert.deepEqual(calls.map(x => x[0]), ['/status', '/update', '/status']);
  assert.deepEqual(calls[1][1], {ticket: 'once'});
});

test('explain drift, manual fence, restored and successful outcomes separately', () => {
  assert.match(message({reason:'drift'}), /漂移/);
  assert.doesNotMatch(message({reason:'drift',job:{stage:'live'}}), /已开放/);
  assert.match(message({job:{stage:'manual'}}), /禁止覆盖/);
  assert.match(message({job:{stage:'restored'}}), /旧版/);
  assert.match(message({job:{stage:'live'}}), /已开放/);
  assert.match(message({job:{stage:'blocked'}}), /未切换/);
});

test('management page sends displayed ticket and csrf, then disables at manual fence', async () => {
  const fs = require('node:fs');
  const vm = require('node:vm');
  const html = fs.readFileSync(require.resolve('../scripts/console/index.html'), 'utf8');
  const elements = Object.fromEntries(Array.from(html.matchAll(/id="(\w+)"/g), ([, id]) => [id, {replaceChildren() {}}]));
  const calls = [];
  const current = {version: 'v1.0.0', id: 'old', healthy: true};
  const results = [{current, ticket:'once', csrf:'proof', candidate:{version:'v1.0.1',id:'new'}},
    {id:'job'}, {current, job:{stage:'manual', events:[['apply', 1]]}}];
  const context = {document: {querySelector: selector => elements[selector.slice(1)], createElement: () => ({})},
    clearTimeout, setTimeout, AbortSignal,
    fetch: async (path, options) => { calls.push([path, options]); return {ok: true, json: async () => results.shift()}; }};
  vm.runInNewContext(fs.readFileSync(require.resolve('../scripts/console/app.js'), 'utf8'), context);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(elements.start.disabled, false);
  assert.match(elements.start.textContent, /v1\.0\.1/);
  elements.start.onclick();
  assert.equal(elements.start.disabled, true);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(calls[1][1].headers['X-CSRF'], 'proof');
  assert.deepEqual(JSON.parse(calls[1][1].body), {ticket:'once'});
  assert.equal(elements.start.disabled, true);
  assert.match(elements.notice.textContent, /禁止覆盖/);
});
