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
  assert.match(message({job:{stage:'manual'}}), /禁止覆盖/);
  assert.match(message({job:{stage:'restored'}}), /旧版/);
  assert.match(message({job:{stage:'live'}}), /已开放/);
  assert.match(message({job:{stage:'blocked'}}), /未切换/);
});
