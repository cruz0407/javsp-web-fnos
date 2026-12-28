'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { createRunner, recovery } = require('../examples/inapp-update/rehearsal.js');

async function trace(scenario) {
  const stages = [];
  const run = createRunner(stage => stages.push(stage), async () => {});
  await run(scenario);
  return stages;
}

test('success needs a verified backup, cold check, write fence and external reopening', async () => {
  assert.deepEqual(await trace('success'), [
    'prepare', 'doctor', 'freeze', 'stopping', 'snapshot', 'starting', 'verify',
    'ready', 'released', 'live', 'reopen', 'success',
  ]);
});

test('untrusted release or unknown device check never freezes the old service', async () => {
  assert.deepEqual(await trace('signature'), ['prepare', 'untrusted']);
  assert.deepEqual(await trace('device'), ['prepare', 'doctor', 'blocked']);
});

test('an uncertain freeze must not stop the container or claim the site is open', async () => {
  assert.deepEqual(await trace('freeze'), ['prepare', 'doctor', 'freeze', 'manual']);
});

test('a failed snapshot never starts the candidate', async () => {
  const stages = await trace('snapshot');
  assert.ok(!stages.includes('starting'));
  assert.deepEqual(stages.slice(-5), ['restoring', 'checking-old', 'restored', 'reopen', 'recovered']);
});

test('configuration drift blocks rollback as well as promotion', async () => {
  assert.deepEqual((await trace('drift')).slice(-2), ['ready', 'manual']);
});

test('cold hardware or final health failure with unchanged inputs returns to old version', async () => {
  for (const scenario of ['hardware', 'health']) {
    const stages = await trace(scenario);
    assert.ok(stages.includes('verify'));
    assert.ok(!stages.includes('released'));
    assert.deepEqual(stages.slice(-5), ['restoring', 'checking-old', 'restored', 'reopen', 'recovered']);
  }
});

test('old health failure leaves the site frozen', async () => {
  assert.deepEqual((await trace('restore')).slice(-3), ['restoring', 'checking-old', 'manual']);
});

test('possible writes forbid restoring even when live or reopening fails', async () => {
  for (const scenario of ['startup', 'reopen']) {
    const stages = await trace(scenario);
    assert.ok(stages.includes('released'));
    assert.ok(!stages.includes('restoring'));
    assert.equal(stages.at(-1), 'reconcile');
  }
});

test('journal recovery denies unknown or ambiguous stages and does not repeat restoration', () => {
  for (const stage of ['stopping', 'swapping', 'starting', 'ready', 'restoring', 'checking-old']) {
    assert.equal(recovery(stage), 'rollback');
  }
  assert.equal(recovery('restored'), 'review-old');
  for (const stage of ['released', 'live', 'other', undefined, null]) {
    assert.equal(recovery(stage), 'manual');
  }
});

test('a second click cannot interleave transactions; a new demo can run after completion', async () => {
  const stages = [];
  const run = createRunner(stage => stages.push(stage), async () => {});
  const first = run('success');
  assert.equal(await run('device'), false);
  await first;
  assert.equal(stages.filter(stage => stage === 'prepare').length, 1);
  await run('signature');
  assert.equal(stages.at(-1), 'untrusted');
});

test('unknown input cannot default to successful upgrade', async () => {
  await assert.rejects(trace('unknown'), RangeError);
});
