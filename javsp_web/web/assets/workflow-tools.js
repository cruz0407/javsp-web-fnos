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
 return {retryable,selectionMarkup,presetKey,presetChoice,createController};
});
