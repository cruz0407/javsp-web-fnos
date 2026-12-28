'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { controller, message, reasonText } = require('../scripts/personal_console/app.js');

const view = {
  current: {version: 'v1.2.3', id: 'old', healthy: true},
  ticket: 'once', csrf: 'proof', candidate: {version: 'v1.2.4', id: 'new'},
  page: {data_dir: '/data', state_dir: '/state', mounts: ['/video'],
    hardware: {configured: false, devices: 1}, candidate: {signature: 'not-configured'},
    key_configured: false, online: false},
};

test('lost reply only re-queries status and never resubmits', async () => {
  const calls = [];
  let first = true;
  const page = controller(async (path, data) => {
    calls.push([path, data]);
    if (path === '/update') throw Object.assign(new Error('lost'), {status: 503});
    if (first) { first = false; return view; }
    return {...view, ticket: undefined, job: {stage: 'apply', events: []}};
  }, () => {});
  await page.refresh();
  await page.start();
  await page.start();
  assert.deepEqual(calls.map(x => x[0]), ['/status', '/update', '/status']);
  assert.deepEqual(calls[1][1], {ticket: 'once'});
  assert.equal(calls.filter(x => x[0] === '/update').length, 1);
});

test('reasons and outcomes are explained without claiming success', () => {
  assert.match(reasonText({reason: 'drift'}), /漂移/);
  assert.match(reasonText({reason: 'tasks'}), /任务/);
  assert.match(reasonText({reason: 'space'}), /空间/);
  assert.match(reasonText({reason: 'no-candidate'}), /候选/);
  assert.doesNotMatch(message({reason: 'drift', job: {stage: 'live'}}), /更新成功/);
  assert.match(message({job: {stage: 'manual'}}), /人工/);
  assert.match(message({job: {stage: 'manual'}}), /覆盖/);
  assert.match(message({job: {stage: 'restored'}}), /旧版/);
  assert.match(message({job: {stage: 'live'}}), /开放/);
  assert.match(message({job: {stage: 'blocked'}}), /未切换/);
  assert.match(message({reason: 'no-candidate'}), /latest|固定版本|候选/);
});

test('upload ignores missing optional files and never verifies after an upload error', async () => {
  const uploaded = [];
  const requests = [];
  const shown = [];
  const page = controller(async (path, data) => {
    requests.push([path, data]);
    return view;
  }, v => shown.push(v), async (path, name, file, proof) => {
    uploaded.push([path, name, file, proof]);
    if (name === 'image.tar.gz') throw Object.assign(new Error('bad'), {status: 400, code: 'archive-mismatch'});
    return {stored: name};
  });
  await page.refresh();
  const ok = await page.verifyUpload([['release.json', {}], ['SHA256SUMS', {}],
    ['release.json.sig', null], ['image.tar.gz', {}]]);
  assert.equal(ok, false);
  assert.deepEqual(uploaded.map(x => x[1]), ['release.json', 'SHA256SUMS', 'image.tar.gz']);
  assert.deepEqual(requests.filter(x => x[0] === '/candidate/verify'), []);
  assert.ok(shown.length > 0);
  assert.equal(shown.at(-1).code, 'archive-mismatch');
});

test('online listing and fixed-version fetch do not auto retry on failure', async () => {
  const calls = [];
  const page = controller(async (path, data) => {
    calls.push([path, data]);
    if (path === '/status') return view;
    if (path === '/online/check') return {versions: ['v1.2.5', 'v1.2.4']};
    if (path === '/online/fetch') throw Object.assign(new Error('fail'), {status: 400, code: 'download-failed'});
  }, () => {});
  await page.refresh();
  assert.deepEqual(await page.onlineCheck(), ['v1.2.5', 'v1.2.4']);
  assert.equal(await page.onlineFetch('v1.2.4'), false);
  assert.equal(calls.filter(x => x[0] === '/online/fetch').length, 1);
  assert.deepEqual(calls.find(x => x[0] === '/online/fetch')[1], {version: 'v1.2.4'});
});

test('page renders scopes, disables submit until ticket, and locks after manual fence', async () => {
  const fs = require('node:fs');
  const vm = require('node:vm');
  const html = fs.readFileSync(require.resolve('../scripts/personal_console/index.html'), 'utf8');
  const elements = Object.fromEntries(Array.from(html.matchAll(/id="(\w+)"/g), ([, id]) => [id, {
    replaceChildren() {}, hidden: false, disabled: false, textContent: '', value: '', files: [],
  }]));
  const calls = [];
  const manual = {...view, ticket: undefined, job: {stage: 'manual', events: [['apply', 1]]},
    candidate: undefined, page: {...view.page, candidate: null}};
  const results = [view, {id: 'job'}, manual];
  const context = {
    document: {querySelector: selector => elements[selector.slice(1)], createElement: () => ({})},
    clearTimeout: () => {}, setTimeout: () => 0, AbortSignal,
    location: {reload() {}},
    fetch: async (path, options) => {
      calls.push([path, options]);
      return {ok: true, json: async () => results.shift()};
    },
  };
  vm.runInNewContext(fs.readFileSync(require.resolve('../scripts/personal_console/app.js'), 'utf8'), context);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(elements.start.disabled, false);
  assert.match(elements.start.textContent, /v1\.2\.4/);
  assert.match(elements.scope.textContent, /备份范围/);
  assert.match(elements.hardware.textContent, /硬解未验证|未配置探针/);
  assert.match(elements.candidateMeta.textContent, /SHA256SUMS|发布公钥/);
  elements.start.onclick();
  assert.equal(elements.start.disabled, true);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(calls[1][1].headers['X-CSRF'], 'proof');
  assert.deepEqual(JSON.parse(calls[1][1].body), {ticket: 'once'});
  assert.equal(elements.start.disabled, true);
  assert.match(elements.notice.textContent, /人工/);
  assert.match(elements.notice.textContent, /覆盖/);
});
