'use strict';
const stages = {
  prepare: '校验离线包并准备本地镜像', doctor: '核对设备、挂载、端口、硬解策略与空间',
  apply: '冻结写入、备份并验收维护实例', promote: '复验并放写，禁止手动回退',
  verify_live: '确认新版本与外部服务', verify_restored: '验收旧版与外部服务',
  manual: '需要宿主管理员对账。保持隔离，保留两侧数据和增量，禁止覆盖或重试。',
  blocked: '准备或预检未通过，未切换。请核对签名、归档、站点与磁盘空间。',
  restored: '更新未完成，已恢复旧版。请核对失败阶段后再安排窗口。',
  live: '新版本已开放。请重新打开 JavSP，核对版本、任务和硬解。',
};
const reasons = {drift: '健康或配置异常：检查容器、Compose 漂移与设备。', untrusted: '没有可用的新版本，请核对签名、版本与离线包。'};
function message(view) {
  if (view.reason === 'drift') return reasons.drift;
  if (view.job) return stages[view.job.stage] || '未知状态，停止操作并联系管理员。';
  return reasons[view.reason] || '核对版本和维护窗口，确认后将自动备份、验证并开放写入。';
}
function controller(request, show) {
  let view = {}, busy = false;
  async function perform(start) {
    if (busy || (start && !view.ticket)) return;
    busy = true;
    const previous = view;
    view = {};
    try {
      if (start) await request('/update', {ticket: previous.ticket}, previous.csrf);
      view = await request('/status');
      show(view);
    } catch (error) {
      show({error: error.status || 503});
    } finally { busy = false; }
  }
  return {refresh: () => perform(false), start: () => perform(true)};
}
if (typeof module !== 'undefined') module.exports = {controller, message};
else {
  const el = id => document.querySelector('#' + id);
  let timer, csrf;
  async function request(path, data, proof) {
    const response = await fetch(path, {method: data ? 'POST' : 'GET', body: JSON.stringify(data),
      headers: {'Content-Type': 'application/json', 'X-CSRF': proof || ''}, redirect: 'error',
      cache: 'no-store', signal: AbortSignal.timeout(60000)});
    if (!response.ok) throw response;
    return response.json();
  }
  function render(view) {
    clearTimeout(timer);
    el('start').disabled = true;
    el('login').hidden = ![401, 429].includes(view.error);
    el('panel').hidden = el('logout').hidden = Boolean(view.error);
    if (view.error) {
      const errors = {401: '请验证独立管理员身份。', 429: '尝试过多，请稍后再登录。', 409: '确认已过期或候选变化，正在重新检查。'};
      el('notice').textContent = errors[view.error] || '管理服务未配置、断线或确认异常，只会重新查询状态，不会自动提交。';
      if (el('login').hidden) timer = setTimeout(page.refresh, 5000);
      return;
    }
    csrf = view.csrf;
    el('notice').textContent = message(view);
    el('reason').textContent = view.job && view.reason === 'untrusted' ? reasons.untrusted : '';
    el('current').textContent = `${view.current.version} · ${view.current.healthy ? '健康' : '实时状态未确认'}`;
    el('digest').textContent = view.current.id;
    el('candidate').textContent = view.candidate?.version || '当前不可用';
    el('next').textContent = view.candidate?.id || '';
    el('scope').textContent = `预计停机约 ${view.minutes} 分钟。备份完整 data（含 WAL）、项目配置，并由站点快照媒体、外部库与图片。`;
    el('task').textContent = view.job ? `最近任务 · ${view.job.target} · ${view.job.id}` : '暂无任务';
    el('events').replaceChildren(...(view.job?.events || []).map(([stage, time]) => {
      const item = document.createElement('li');
      item.textContent = new Date(time * 1000).toLocaleString() + ' · ' + stages[stage];
      return item;
    }));
    el('start').textContent = '备份并更新' + (view.ticket ? '到 ' + view.candidate.version : '');
    el('start').disabled = !view.ticket;
    if (view.job && !['manual','live','restored','blocked'].includes(view.job.stage)) timer = setTimeout(page.refresh, 3000);
  }
  const page = controller(request, render);
  el('login').onsubmit = async event => {
    event.preventDefault();
    const secret = el('secret').value;
    el('secret').value = '';
    try { await request('/login', {secret}); await page.refresh(); }
    catch (error) { render({error: error.status || 503}); }
  };
  el('logout').onclick = async () => {
    try { await request('/logout', {}, csrf); location.reload(); }
    catch { el('notice').textContent = '退出未确认，请关闭私密浏览窗口。'; }
  };
  el('refresh').onclick = () => { el('start').disabled = true; page.refresh(); };
  el('start').onclick = () => { el('start').disabled = true; el('notice').textContent = '正在提交，请勿重复操作…'; page.start(); };
  page.refresh();
}
