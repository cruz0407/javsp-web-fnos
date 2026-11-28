/* Scraping workspace: live queue context, inline inspection and fnOS handoff. */
(function(root,factory){
  const ui=factory();
  if(typeof module==='object' && module.exports) module.exports=ui;
  else root.JavspWorkspace=ui;
})(typeof window==='undefined'?globalThis:window,function(){
  'use strict';
  const labels={queued:'排队中',running:'刮削中',succeeded:'已完成',failed:'失败',cancelled:'已停止'};
  function statusLabel(task){
    if(task.incremental_outcome)return {review:'待检查 · 未执行',deferred:'暂缓 · 未执行',complete:'已完整 · 跳过',repair:'待补图 · 未刮削'}[task.incremental_outcome]||'检查完成';
    if(task.task_type==='artwork_repair')return {running:'正在补图',queued:'等待补图',succeeded:'补图完成',failed:'补图失败',cancelled:'补图已停止'}[task.status]||'待检查';
    if(task.task_type==='scan' && task.status==='running')return '扫描中';
    if(task.task_type==='scan' && task.status==='succeeded')return '扫描完成';
    return labels[task.status] || '未知状态';
  }
  function logText(task){
    if(task.task_type==='scan'&&task.scan?.decisions?.length){
      const lines=(task.log_tail||[]).join('\n');
      return lines+'\n\n智能判断明细：\n'+task.scan.decisions.map(d=>`[${d.label}] ${d.name}\n  ${d.reason}`).join('\n')+(task.scan.decisions_total>task.scan.decisions.length?'\n明细已截断，完整分类计数见扫描结果。':'');
    }
    if(task.log_entries?.length)return task.log_entries.map(entry=>String(entry.message || '')+(entry.detail?'\n  '+entry.detail:'')).join('\n');
    return task.log_tail?.length?task.log_tail.join('\n'):'暂无日志，任务开始后会持续更新。';
  }
  function syncSummary(payload){
    if(payload.syncing)return '飞牛同步正在执行';
    if(payload.auto_sync_pending)return '刮削结果已就绪，等待合并同步';
    if(payload.last_run?.error)return '上次同步失败，请查看同步结果';
    const run=payload.last_run;
    if(run)return `${run.dry_run?'上次试运行：预计更新':'上次同步：更新'} ${Number(run.updated)||0} · 跳过 ${Number(run.skipped)||0} · 失败 ${Number(run.failed)||0}`;
    return '尚无同步记录，首次使用请先检查路径并试运行';
  }
  function createController({api,reloadTasks}){
    const $=id=>document.getElementById(id);
    const state={active:false,selected:null,logRevision:0,syncRevision:0,logRequest:null,requestTask:null};
    function highlight(){document.querySelectorAll('[data-task-card]').forEach(row=>row.classList.toggle('workspace-task-selected',row.dataset.taskCard===state.selected));}
    async function inspect(id,background=false){
      if(!id)return;
      if(state.logRequest && state.requestTask===id)return state.logRequest;
      const changed=state.selected!==id;
      state.selected=id;state.requestTask=id;
      const revision=++state.logRevision;
      $('workspace-inspector').hidden=false;
      if(!background || changed){
        $('workspace-inspector-message').textContent='正在读取任务详情…';
        if(changed){
          $('workspace-task-log').textContent='正在读取日志…';
          $('workspace-inspector-name').textContent='正在读取任务…';
          $('workspace-inspector-path').textContent='';
          $('workspace-inspector-status').textContent='';
          $('workspace-inspector-stop').hidden=true;
          $('workspace-inspector-retry').hidden=true;
        }
      }
      highlight();
      state.logRequest=(async()=>{
        try{
          const task=await api('/api/tasks/'+encodeURIComponent(id));
          if(!state.active || revision!==state.logRevision || state.selected!==id)return;
          $('workspace-inspector-name').textContent=task.file_name || task.name || task.title || '任务详情';
          $('workspace-inspector-status').textContent=statusLabel(task);
          $('workspace-inspector-path').textContent=task.input_directory || '未记录路径';
          $('workspace-inspector-message').textContent=task.error || (task.status==='running'?'任务正在运行，日志持续更新。':'点击任务列表中的「日志」切换查看其他任务。');
          $('workspace-inspector-message').classList.toggle('is-error',!!task.error);
          const log=$('workspace-task-log');
          const follow=changed || log.scrollHeight-log.scrollTop-log.clientHeight<48;
          const content=logText(task);
          if(log.textContent!==content){log.textContent=content;if(follow)log.scrollTop=log.scrollHeight;}
          const active=['running','queued'].includes(task.status);
          $('workspace-inspector-stop').hidden=!active;
          $('workspace-inspector-stop').setAttribute('data-workspace-cancel',id);
          $('workspace-inspector-retry').hidden=!['failed','cancelled'].includes(task.status);
          $('workspace-inspector-retry').setAttribute('data-retry-scrape',id);
        }catch(error){
          if(state.active && revision===state.logRevision){
            $('workspace-inspector-message').textContent='日志读取失败：'+error.message+'；可刷新重试。';
            $('workspace-inspector-message').classList.toggle('is-error',true);
          }
        }finally{if(revision===state.logRevision)state.logRequest=null;}
      })();
      return state.logRequest;
    }
    async function refreshSync(){
      const revision=++state.syncRevision;
      try{
        const payload=await api('/api/fnos-bridge/status');
        if(!state.active || revision!==state.syncRevision)return;
        $('workspace-sync-mode').textContent=payload.settings?.auto_sync_after_scrape?'刮削后自动同步已开启':'刮削后自动同步已关闭';
        $('workspace-sync-state').textContent=syncSummary(payload);
        $('workspace-sync-state').classList.toggle('is-error',!!payload.last_run?.error);
        $('workspace-sync-dot').setAttribute('data-state',payload.syncing?'running':payload.last_run?.error?'failed':'ready');
      }catch(error){if(state.active && revision===state.syncRevision)$('workspace-sync-state').textContent='同步状态暂不可用，可进入飞牛同步检查。';}
    }
    function updateTasks(payload){
      window.JavspWorkflowController?.updateTasks(payload);
      const metrics=payload.metrics || {};
      for(const key of ['executing','queued','failed','succeeded'])$('workspace-count-'+key).textContent=metrics[key] ?? '—';
      $('workspace-total').textContent=metrics.total ?? '—';
      const clear=document.getElementById('clear-completed-tasks');
      if(clear){clear.textContent=`清除已完成（${Number(metrics.succeeded)||0}）`;clear.disabled=!Number(metrics.succeeded);}
      const clearFailed = $('clear-failed-tasks');
      if (clearFailed) {
        const count = Number(metrics.failed) || 0;
        clearFailed.textContent = `清除失败记录（${count}）`;
        clearFailed.disabled = !count || clearFailed.dataset.busy === 'true';
      }
      document.querySelectorAll('[data-workspace-status]').forEach(button=>button.setAttribute('aria-pressed',String(button.dataset.workspaceStatus===($('task-filter-status')?.value || ''))));
      highlight();
      if(!state.selected){const task=(payload.items || []).find(item=>['running','queued'].includes(item.status)) || (payload.items || []).find(item=>item.status==='failed') || payload.items?.[0];if(task)inspect(task.id);}
    }
    function refresh(){return Promise.allSettled([refreshSync(),state.selected?inspect(state.selected,true):Promise.resolve()]);}
    function removed(id){
      if(state.selected!==id)return;
      state.selected=null;state.logRevision++;state.logRequest=null;state.requestTask=null;
      $('workspace-inspector').hidden=true;
      $('workspace-inspector-name').textContent='选择一个任务';
      $('workspace-inspector-path').textContent='';
      $('workspace-inspector-status').textContent='';
      $('workspace-task-log').textContent='';
      $('workspace-inspector-message').textContent='';
      $('workspace-inspector-stop').hidden=true;
      $('workspace-inspector-retry').hidden=true;
    }
    function activate(){state.active=true;return refresh();}
    function deactivate(){state.active=false;state.logRevision++;state.syncRevision++;state.logRequest=null;}
    async function submitted(result){
      const id=result.tasks?.[0]?.id || result.task_id;
      if(id)await inspect(id);
      if(window.matchMedia?.('(max-width: 900px)').matches)$('workspace-queue')?.scrollIntoView?.({block:'start',behavior:'smooth'});
    }
    $('workspace-inspector-refresh').addEventListener('click',()=>{if(state.selected)inspect(state.selected);});
    $('workspace-reload').addEventListener('click',()=>{reloadTasks();refresh();});
    return {activate,deactivate,updateTasks,inspect,submitted,refresh,removed};
  }
  return {statusLabel,logText,syncSummary,createController};
});
