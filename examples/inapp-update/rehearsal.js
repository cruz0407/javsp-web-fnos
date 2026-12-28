'use strict';

// Offline model only. No host commands, network adapter or persistence.
const scenarios = new Map([
  ['success', '正常更新'],
  ['signature', '发布签名无效'],
  ['device', '设备映射未知'],
  ['freeze', '外部写入未确认停止'],
  ['snapshot', '快照不可恢复'],
  ['hardware', '候选冷启动硬解失败'],
  ['health', '放写前健康复查失败'],
  ['drift', '放写前配置漂移'],
  ['restore', '候选失败且旧版健康检查失败'],
  ['startup', '放写后启动超时'],
  ['reopen', '新版健康但外部入口恢复失败'],
]);

// Matches the rollback stage allowlist in scripts/fnos_cutover.py. A reversible
// journal alone is insufficient: the site and original data must still match.
function recovery(stage) {
  if (stage === 'restored') return 'review-old';
  const reversible = ['stopping', 'swapping', 'starting', 'ready', 'restoring', 'checking-old'];
  return reversible.includes(stage) ? 'rollback' : 'manual';
}

function* failure(journal, scenario) {
  if (scenario === 'drift') return yield 'manual';
  const action = recovery(journal);
  if (action === 'manual') {
    return yield journal === 'released' || journal === 'live' ? 'reconcile' : 'manual';
  }
  if (action === 'rollback') {
    yield 'restoring';
    yield 'checking-old';
    if (scenario === 'restore') return yield 'manual';
    yield 'restored';
  }
  yield 'reopen';
  yield 'recovered';
}

function* rehearse(scenario) {
  if (!scenarios.has(scenario)) throw new RangeError('Unknown rehearsal');
  yield 'prepare';
  if (scenario === 'signature') return yield 'untrusted';
  yield 'doctor';
  if (scenario === 'device') return yield 'blocked';
  yield 'freeze';
  if (scenario === 'freeze') return yield 'manual';
  yield 'stopping';
  yield 'snapshot';
  if (scenario === 'snapshot') return yield* failure('stopping', scenario);
  yield 'starting';
  yield 'verify';
  if (scenario === 'hardware' || scenario === 'restore') return yield* failure('starting', scenario);
  yield 'ready';
  if (scenario === 'health' || scenario === 'drift') return yield* failure('ready', scenario);
  // Record possible writes BEFORE attempting writable startup, not after health.
  yield 'released';
  if (scenario === 'startup') return yield* failure('released', scenario);
  yield 'live';
  yield 'reopen';
  if (scenario === 'reopen') return yield* failure('live', scenario);
  yield 'success';
}

function createRunner(emit, pause) {
  let busy = false;
  return async function run(scenario) {
    if (busy) return false;
    busy = true;
    try {
      for (const stage of rehearse(scenario)) {
        emit(stage);
        await pause();
      }
      return true;
    } finally {
      busy = false;
    }
  };
}

if (typeof module !== 'undefined') module.exports = { createRunner, recovery };
