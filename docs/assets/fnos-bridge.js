/* fnOS workflow controller. No dependency on scraping UI internals. */
(function (root, factory) {
  const bridge = factory();
  if (typeof module === 'object' && module.exports) module.exports = bridge;
  else root.JavspBridge = bridge;
})(typeof window === 'undefined' ? globalThis : window, function () {
  'use strict';
  const escapeHtml = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  function resultSummary(run) {
    if (!run) return '尚未执行';
    return `${run.dry_run ? '试运行：预计更新' : '正式同步：已更新'} ${Number(run.updated) || 0} · 跳过 ${Number(run.skipped) || 0} · 失败 ${Number(run.failed) || 0}`;
  }
  const canRun = state => !!state.loaded && !state.dirty && !state.busy && !state.saving;
  function createController(request) {
    const $ = id => document.getElementById('bridge-' + id);
    let databaseController = null;
    let activeTab = 'status';
    function activateDatabase() {
      databaseController ||= window.JavspDatabase.createController(request);
      databaseController.activate();
    }
    const state = { active:false, loaded:false, dirty:false, busy:false, saving:false, pendingRun:null, payload:null, timer:null, inflight:null, generation:0, runs:[], selectedRun:'' };
    const fields = {media:'media_dirs',map:'path_map',db:'trim_db',img:'trim_img_dir',cron:'cron',timeout:'http_timeout',proxy:'proxy'};
    const checks = {'after-scrape':'auto_sync_after_scrape',enabled:'enabled',backup:'backup_db',overwrite:'overwrite',artwork:'sync_artwork',subtitles:'sync_subtitles',avatars:'download_actor_images'};
    function message(id, text, error = false) { $(id).textContent = text; $(id).classList.toggle('is-error', error); }
    function updateButtons() {
      $('run').disabled = $('dry').disabled = !canRun(state);
      $('run').textContent = state.busy ? (state.pendingRun === 'dry' ? '试运行中…' : '同步中…') : '立即同步';
      $('save').disabled = !state.loaded || state.saving || !state.dirty;
      $('save').textContent = state.saving ? '保存中…' : '保存同步设置';
      $('dirty-marker').hidden = !state.dirty;
    }
    function markDirty() {
      state.dirty = true;
      message('save-message', '有未保存的修改。保存后再运行同步。');
      updateButtons();
    }
    function renderSettings(settings) {
      if (!settings || state.dirty || state.saving) return;
      for (const [id,key] of Object.entries(fields)) {
        let value = settings[key] ?? '';
        if (id === 'media') value = (settings.media_dirs || []).join(':');
        if (id === 'map') value = Object.entries(settings.path_map || {}).map(([a,b])=>`${a}=${b}`).join(',');
        $(id).value = value;
      }
      for (const [id,key] of Object.entries(checks)) $(id).checked = !!settings[key];
      $('cron-preset').value = ['5 2 * * *','0 */6 * * *','*/30 * * * *'].includes(settings.cron) ? settings.cron : '';
    }
    function time(ts, zone = 'Asia/Shanghai') {
      if (!ts) return '尚未执行';
      try { return new Date(ts * 1000).toLocaleString('zh-CN', {timeZone:zone, hour12:false}); } catch { return new Date(ts * 1000).toLocaleString('zh-CN'); }
    }
    function renderResults() {
      const run = selectedResult();
      $('result-summary').textContent = resultSummary(run)+(run?.finished_at?' · '+time(run.finished_at):'');
      $('export-result').disabled=!run;
      const filter = $('result-filter').value;
      const results = (run?.results || []).filter(item => !filter || item.status === filter);
      $('results').innerHTML = results.length ? results.map(item => `<div class="bridge-result-row"><strong>${escapeHtml(item.name)}</strong><span>${escapeHtml(item.status)}</span><p>${escapeHtml(item.detail)}</p></div>`).join('') : `<p class="console-empty">${run?.error ? escapeHtml(run.error) : run ? (filter ? '没有符合筛选条件的记录。' : '本次没有匹配结果。') : '还没有同步记录。先试运行，确认匹配关系。'}</p>`;
      if(run&&run.results_total>(run.results||[]).length)$('results').insertAdjacentHTML('beforeend',`<p class="muted">本次共 ${Number(run.results_total)} 条结果，历史明细保留前 ${(run.results||[]).length} 条；完整处理计数见上方。</p>`);
    }
    function selectedResult(){return state.selectedRun?state.runs.find(r=>r.id===state.selectedRun):state.payload?.last_run;}
    function renderHistory(runs){
      state.runs=runs;
      if(state.selectedRun&&!runs.some(r=>r.id===state.selectedRun))state.selectedRun='';
      $('history').innerHTML='<option value="">最新一次结果</option>'+runs.map(r=>`<option value="${escapeHtml(r.id)}">${escapeHtml(time(r.finished_at))} · ${r.dry_run?'试运行':'正式同步'} · 更新 ${Number(r.updated)||0} / 失败 ${Number(r.failed)||0}</option>`).join('');
      $('history').value=state.selectedRun;
      renderResults();
    }
    function render(payload) {
      state.payload = payload;
      state.loaded = true;
      state.busy = !!payload.syncing;
      const zone = payload.next_run_tz || 'Asia/Shanghai';
      $('state').textContent = state.busy ? '同步中' : payload.auto_sync_pending ? '等待合并同步' : payload.last_run?.error ? '上次同步异常' : '空闲';
      $('last').textContent = time(payload.last_run?.finished_at, zone);
      $('next').textContent = payload.enabled ? (payload.next_run_ts ? time(payload.next_run_ts, zone) : '正在计算') : '未开启定时';
      $('timezone').textContent = zone;
      const settings = payload.settings || {};
      $('automation-summary').textContent = `刮削后同步${settings.auto_sync_after_scrape ? '已开启' : '已关闭'} · 定时同步${payload.enabled ? '已开启' : '已关闭'}${payload.auto_sync_pending ? '。有刮削结果等待同步。' : ''}`;
      const pre = payload.preflight || {};
      const paths = [...(pre.media_dirs || []).map(item=>({...item,label:'媒体目录'})), ...(pre.trim_db ? [{...pre.trim_db,label:'影视数据库'}] : []), ...(pre.trim_img_dir ? [{...pre.trim_img_dir,label:'图片目录'}] : [])];
      $('preflight').innerHTML = paths.map(item=>`<div><span class="bridge-path-state ${item.exists ? 'is-ok' : 'is-error'}">${item.exists ? '已找到' : '未找到'}</span><span>${item.label}</span><code>${escapeHtml(item.path)}</code></div>`).join('') || '<p>未配置路径，请进入同步设置。</p>';
      $('pathmap').innerHTML = '<small>容器内路径 → 飞牛影视中的 NAS 路径</small>' + (Object.entries(settings.path_map || {}).map(([a,b])=>`<p><code>${escapeHtml(a)}</code><span aria-hidden="true"> → </span><code>${escapeHtml(b)}</code></p>`).join('') || '<p>尚未配置映射。</p>');
      renderSettings(settings); renderResults(); updateButtons();
      if (state.busy) message('action-message', state.pendingRun === 'dry' ? '正在试运行，不写入数据库…' : '正在同步，请稍候…');
      else if (state.pendingRun) {
        message('action-message', payload.last_run?.error || resultSummary(payload.last_run), !!payload.last_run?.error || payload.last_run?.failed > 0);
        state.pendingRun = null;
      } else if (payload.last_run?.error) message('action-message', '上次同步失败：' + payload.last_run.error, true);
      else message('action-message', paths.some(item=>!item.exists) ? '有路径未找到。请先检查挂载与同步设置，试运行可查看具体原因。' : payload.auto_sync_pending ? '刮削结果已就绪，等待合并后自动同步。' : '使用已保存的设置。建议首次先试运行，确认后立即同步。');
    }
    function schedule() {
      clearTimeout(state.timer);
      if (state.active && !document.hidden) state.timer = setTimeout(refresh, state.busy || state.pendingRun ? 1000 : 10000);
    }
    async function refresh() {
      clearTimeout(state.timer);
      if (!state.active || document.hidden) return;
      if (state.inflight) return state.inflight;
      const generation = state.generation;
      state.inflight = (async () => {
        try {
          const payload = await request('/api/fnos-bridge/status');
          if (!state.active || generation !== state.generation) return;
          render(payload);
          try{
            const history=await request('/api/fnos-bridge/history');
            if(!state.active||generation!==state.generation)return;
            renderHistory(history.runs||[]);message('history-message','保留最近 20 次执行，每次最多 200 条明细；刷新与服务重启后可继续查看。');
          }catch(error){message('history-message','历史读取失败：'+error.message+'；当前状态仍可查看。',true);}
          try {
            const logs = await request('/api/fnos-bridge/logs?limit=200');
            if (!state.active || generation !== state.generation) return;
            const box = $('logs'); const follow = box.scrollHeight - box.scrollTop - box.clientHeight < 48;
            const content = (logs.logs || []).join('\n') || '暂无日志';
            if (box.textContent !== content) { box.textContent = content; if (follow) box.scrollTop = box.scrollHeight; }
            message('log-message', '日志已更新');
          } catch (error) { message('log-message', '日志读取失败：' + error.message + '；将自动重试。', true); }
        } catch (error) {
          if (state.active && generation === state.generation) message('action-message', '状态读取失败：' + error.message + '；将自动重试。', true);
        } finally { state.inflight = null; schedule(); }
      })();
      return state.inflight;
    }
    async function run(dryRun) {
      if (!canRun(state)) return;
      state.busy = true; state.pendingRun = dryRun ? 'dry' : 'run'; updateButtons();
      message('action-message', dryRun ? '正在启动试运行…' : '正在启动同步…');
      try {
        await request('/api/fnos-bridge/run', {method:'POST', body:JSON.stringify({dry_run:dryRun})});
        // A pre-existing status request may describe the state before this POST.
        state.generation += 1;
        if (state.inflight) await state.inflight;
        await refresh();
      } catch (error) {
        state.pendingRun = null; state.busy = false; updateButtons();
        message('action-message', '启动失败：' + error.message, true); schedule();
      }
    }
    async function save(event) {
      event.preventDefault();
      if (state.saving || !state.dirty || !$('settings-form').reportValidity()) return;
      const values = {};
      for (const [id,key] of Object.entries(fields)) values[key] = id === 'timeout' ? Number($(id).value) : $(id).value.trim();
      for (const [id,key] of Object.entries(checks)) values[key] = $(id).checked;
      state.saving = true; $('settings-fields').disabled = true; updateButtons(); message('save-message', '正在保存…');
      try {
        await request('/api/fnos-bridge/config', {method:'PUT', body:JSON.stringify({settings:values})});
        state.dirty = false; state.generation += 1;
        message('save-message', '同步设置已保存。');
        if (state.inflight) await state.inflight;
      } catch (error) { message('save-message', '保存失败：' + error.message, true); }
      finally { state.saving = false; $('settings-fields').disabled = false; updateButtons(); }
      await refresh();
    }
    function activate() { state.active = true; state.generation += 1; refresh(); if (activeTab === 'database') activateDatabase(); }
    function deactivate() { state.active = false; state.generation += 1; clearTimeout(state.timer); databaseController?.deactivate(); }
    function openTab(name) {
      if (!['status','settings','logs','database'].includes(name)) return;
      activeTab = name;
      document.querySelectorAll('[data-bridge-panel]').forEach(panel=>{ panel.hidden = panel.dataset.bridgePanel !== name; });
      document.querySelectorAll('.console-tabs [data-bridge-tab]').forEach(button=>button.setAttribute('aria-current', String(button.dataset.bridgeTab === name)));
      if (name === 'database' && state.active) activateDatabase();
      else databaseController?.deactivate();
    }
    $('settings-form').addEventListener('submit', save);
    $('settings-form').addEventListener('input', markDirty);
    $('settings-form').addEventListener('change', markDirty);
    $('cron-preset').addEventListener('change', () => { if ($('cron-preset').value) $('cron').value = $('cron-preset').value; });
    $('run').addEventListener('click', ()=>run(false)); $('dry').addEventListener('click', ()=>run(true));
    $('refresh').addEventListener('click', refresh); $('result-filter').addEventListener('change', renderResults);
    $('history').addEventListener('change',()=>{state.selectedRun=$('history').value;renderResults();});
    $('export-result').addEventListener('click',()=>{
      const run=selectedResult();if(!run)return;
      const blob=new Blob([JSON.stringify(run,null,2)],{type:'application/json;charset=utf-8'});const url=URL.createObjectURL(blob);
      const link=document.createElement('a');link.href=url;link.download=`fnos-sync-${run.id||'latest'}.json`;link.click();setTimeout(()=>URL.revokeObjectURL(url),1000);
    });
    document.querySelector('[data-panel="fnos-bridge"]').addEventListener('click', event => {
      const tab = event.target.closest('[data-bridge-tab]'); if (!tab) return;
      openTab(tab.dataset.bridgeTab);
    });
    document.addEventListener('visibilitychange', () => { clearTimeout(state.timer); if (state.active && !document.hidden) refresh(); });
    window.addEventListener('beforeunload', event => { if (state.dirty) { event.preventDefault(); event.returnValue = ''; } });
    return { activate, deactivate, refresh, openTab };
  }
  return { escapeHtml, resultSummary, canRun, createController };
});
