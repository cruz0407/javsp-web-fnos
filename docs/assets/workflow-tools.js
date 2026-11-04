/* Explicit queue selection and reviewed retries. */
(function(root,factory){const tools=factory();if(typeof module==='object'&&module.exports)module.exports=tools;else root.JavspWorkflow=tools;})(typeof window==='undefined'?globalThis:window,function(){
 'use strict';
 const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
 const retryable=t=>['failed','cancelled'].includes(t.status)&&t.task_type!=='media'&&!t.image_retry_running&&!t.google_cover_search_running;
 const presetKey=user=>'javsp-web.manual-preset.'+encodeURIComponent(user||'');
 const presetChoice=(presets,current,saved)=>[current,saved,presets[0]?.id].find(id=>presets.some(p=>p.id===id))||'';
 function selectionMarkup(task,selected=new Set()){
  return retryable(task)?`<label class="workflow-task-select"><input type="checkbox" data-workflow-select="${esc(task.id)}" aria-label="选择重试 ${esc(task.file_name||task.name||task.id)}"${selected.has(task.id)?' checked':''}><span>选择重试</span></label>`:'';
 }
 function inspectionMarkup(data){
  const labels={new:'新影片',complete:'已完成',repair:'待补图',review:'待检查',deferred:'暂缓处理'};
  const counts=data.counts||{};
  const summary=Object.entries(labels).map(([k,v])=>`<span class="incremental-count ${k}">${v} <b>${Number(counts[k])||0}</b></span>`).join('');
  const items=data.items||[];
  return `<div class="scrape-status-summary">检查 ${Number(data.total)||0} 个视频文件</div><div class="incremental-counts">${summary}</div><p class="workspace-hint">校验 NFO、影片身份和图片；待检查项保留原文件，不自动覆盖。实际任务按预设过滤大小、合并分 P，飞牛入库状态单独显示。</p>`+(items.length?`<details open><summary>逐项判断与原因（${items.length}）</summary><ul class="scrape-status-list incremental-decisions">${items.slice(0,100).map(item=>`<li><div><span class="incremental-label ${esc(item.state)}">${esc(item.label||labels[item.state]||'待检查')}</span><strong>${esc(item.name)}</strong></div><p>${esc(item.reason||'未记录原因')}</p></li>`).join('')}${items.length>100?'<li>仅展示前 100 条，后台仍检查全部文件。</li>':''}</ul></details>`:'<p class="muted">此范围没有支持的视频文件。</p>');
 }
 function createController({api,reloadTasks,confirmAction,submitted}){
  const selected=new Set();let items=[];let submitting=false;
  const $=id=>document.getElementById(id);
  function render(){
   $('workflow-selected-count').textContent=String(selected.size);
   $('workflow-retry-selected').disabled=submitting||!selected.size;
   $('workflow-select-page').disabled=submitting||!items.some(retryable);
   $('workflow-clear-selection').disabled=submitting||!selected.size;
   document.querySelectorAll('[data-workflow-select]').forEach(input=>{input.checked=selected.has(input.dataset.workflowSelect);input.disabled=submitting;});
  }
  $('task-table').addEventListener('change',event=>{const id=event.target.dataset.workflowSelect;if(!id||submitting)return;if(event.target.checked&&selected.size<50)selected.add(id);else selected.delete(id);render();});
  $('workflow-select-page').addEventListener('click',()=>{for(const task of items.filter(retryable)){if(selected.size>=50)break;selected.add(task.id);}render();});
  $('workflow-clear-selection').addEventListener('click',()=>{selected.clear();render();});
  $('workflow-retry-selected').addEventListener('click',()=>{
   const ids=[...selected];if(!ids.length||submitting)return;
   confirmAction({title:'批量重试失败任务',text:`按原文件清单和原预设重新刮削这 ${ids.length} 条失败/停止任务？已有 NFO 也会重新获取资料，原记录会保留。已在重试或状态变化的任务会跳过。`,confirmLabel:'提交重试',run:async()=>{
    submitting=true;render();
    try{
     const result=await api('/api/tasks/retry-batch',{method:'POST',body:JSON.stringify({ids})});
     selected.clear();await reloadTasks();
     const details=(result.skipped||[]).map(s=>`<li><strong>${esc(s.name||'所选任务')}</strong>：${esc(s.reason)}</li>`).join('');
     $('workflow-result').innerHTML=`已提交 ${Number(result.count)||0} 条重试扫描`+(details?`，跳过 ${result.skipped.length} 条。<ul>${details}</ul>`:'。原任务记录已保留。');
     if(result.tasks?.length)submitted?.(result);
    }finally{submitting=false;render();}
   }});
  });
  return {checkbox:task=>selectionMarkup(task,selected),updateTasks(payload){items=payload.items||[];const allowed=new Set(items.filter(retryable).map(t=>t.id));for(const id of selected)if(!allowed.has(id))selected.delete(id);render();}};
 }
 return {retryable,selectionMarkup,presetKey,presetChoice,inspectionMarkup,createController};
});
