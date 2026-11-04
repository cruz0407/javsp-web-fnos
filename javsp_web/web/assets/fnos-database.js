/* Explicit database browsing and reviewed single-record metadata edits. */
(function(root,factory){const db=factory();if(typeof module==='object'&&module.exports)module.exports=db;else root.JavspDatabase=db;})(typeof window==='undefined'?globalThis:window,function(){
  'use strict';
  const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const labels={title:'片名',original_title:'原片名',sort_title:'排序名称',overview:'影片简介',runtime:'时长',release_date:'发行日期',adult:'成人标记',content_ratings:'内容分级',name:'姓名',original_name:'原名',biography:'人物简介',birthday:'出生日期',deathday:'逝世日期',place_of_birth:'出生地',gender:'性别标记',guid:'标识',path:'影片路径',type:'类型',update_time:'更新时间',item_guid:'影片标识',person_guid:'演员标识',tag:'标签'};
  const numeric=new Set(['runtime','adult','gender']);
  const cell=v=>v===null?'<span class="fdb-null">NULL</span>':v===''?'<span class="fdb-null">空字符串</span>':esc(v);
  function changesFor(record,values){
    const changes={};
    for(const column of record.columns.filter(c=>c.editable)){
      const key=column.name;
      if(!Object.hasOwn(values,key))continue;
      const value=values[key];const old=record.values[key];
      if(value===old || (numeric.has(key)&&value!==null&&old!==null&&Number(value)===Number(old)))continue;
      changes[key]=value;
    }
    return changes;
  }
  function diffMarkup(record,changes){return Object.entries(changes).map(([key,value])=>`<article class="fdb-diff-row"><strong>${esc(labels[key]||key)}</strong><div><small>原值</small><p>${cell(record.values[key])}</p></div><div><small>新值</small><p>${cell(value)}</p></div></article>`).join('');}
  function rowActions(data,row,index){
    if(!data.editable&&!data.deletable)return '';
    const disabled=row.key===null?' disabled':'';
    return `<td class="fdb-actions-col">${data.editable?`<button type="button" class="icon-button" data-fdb-edit="${index}"${disabled}>编辑资料</button>`:''}${data.deletable?`<button type="button" class="fdb-delete-button" data-fdb-delete="${index}"${disabled}>删除记录</button>`:''}</td>`;
  }
  function createController(request){
    const $=id=>document.getElementById('fdb-'+id);
    const state={active:false,table:'',tables:[],data:null,offset:0,limit:25,q:'',sort:'',direction:'asc',loading:false,seq:0,columns:new Map(),record:null,saving:false,review:false,discardAction:null,opening:0,deletePlan:null,deleting:false};
    const endpoint='/api/fnos-bridge/database/';
    function message(id,text,error=false){$(id).textContent=text;$(id).classList.toggle('is-error',error);}
    function setLoading(value){state.loading=value;$('table-area').setAttribute('aria-busy',String(value));$('table-area').inert=value;$('refresh').disabled=value;$('prev').disabled=value||state.offset===0;$('next').disabled=value||!state.data||state.offset+state.limit>=state.data.total;}
    function chosenColumns(){
      if(!state.columns.has(state.table)){
        const names=state.data.columns.map(c=>c.name);
        const preferred=['title','name','original_title','type','path','runtime','release_date','guid','item_guid','person_guid','tag'];
        state.columns.set(state.table,new Set([...preferred.filter(n=>names.includes(n)),...names].slice(0,8)));
      }
      return state.data.columns.filter(c=>state.columns.get(state.table).has(c.name));
    }
    function render(){
      const data=state.data;const columns=chosenColumns();
      $('table-hint').textContent=data.editable?'资料字段可编辑；标识、路径和关联信息只读。点击“编辑资料”查看全部字段。':data.readonly_reason;
      $('column-options').innerHTML=data.columns.map(c=>`<label><input type="checkbox" data-fdb-column="${esc(c.name)}"${columns.some(x=>x.name===c.name)?' checked':''}><span>${esc(labels[c.name]||c.name)}<small>${esc(c.name)}</small></span></label>`).join('');
      $('table-area').innerHTML=data.rows.length?`<table class="fdb-table"><caption class="fdb-sr">${esc(state.table)} · 当前页 ${data.rows.length} 条</caption><thead><tr>${columns.map(c=>`<th scope="col" aria-sort="${state.sort===c.name?(state.direction==='asc'?'ascending':'descending'):'none'}"><button type="button" data-fdb-sort="${esc(c.name)}">${esc(labels[c.name]||c.name)}<span aria-hidden="true">${state.sort===c.name?(state.direction==='asc'?' ↑':' ↓'):' ↕'}</span><small>${esc(c.name)}</small></button></th>`).join('')}${data.editable||data.deletable?'<th scope="col" class="fdb-actions-col">操作</th>':''}</tr></thead><tbody>${data.rows.map((row,i)=>`<tr>${columns.map(c=>`<td title="${esc(row.values[c.name])}"><div>${cell(row.values[c.name])}</div></td>`).join('')}${rowActions(data,row,i)}</tr>`).join('')}</tbody></table>`:'<p class="console-empty">'+(state.q?'没有匹配的记录，试试其他关键词。':'此表暂无记录。')+'</p>';
      $('count').textContent=`共 ${data.total} 条`+(data.total?` · 显示 ${state.offset+1}–${state.offset+data.rows.length}`:'');
      $('page').textContent=`${Math.floor(state.offset/state.limit)+1} / ${Math.max(1,Math.ceil(data.total/state.limit))}`;
      setLoading(false);
    }
    async function load(resetTables=false){
      if(!state.active)return;
      const seq=++state.seq;setLoading(true);message('message','正在读取数据库…');
      try{
        if(resetTables||!state.tables.length){
          const meta=await request(endpoint+'tables');if(seq!==state.seq||!state.active)return;
          state.tables=meta.tables;
          $('source').textContent=`${meta.database} · 备份位置：${meta.backup_directory}`;
          if(!meta.tables.some(t=>t.name===state.table))state.table=meta.tables.find(t=>t.name==='item')?.name||meta.tables[0]?.name||'';
          $('table').innerHTML=meta.tables.map(t=>`<option value="${esc(t.name)}">${esc(t.label)}${t.label!==t.name?' · '+esc(t.name):''}${t.editable?'':' · 只读'}</option>`).join('');$('table').value=state.table;
        }
        if(!state.table){state.data=null;$('table-area').innerHTML='<p class="console-empty">数据库中没有可浏览的数据表。</p>';$('count').textContent='0 条';message('message','未找到用户数据表。');return;}
        const params=new URLSearchParams({table:state.table,q:state.q,limit:String(state.limit),offset:String(state.offset),sort:state.sort,direction:state.direction});
        const data=await request(endpoint+'rows?'+params);
        if(seq!==state.seq||!state.active)return;
        state.data=data;
        if(state.offset&&state.offset>=data.total){state.offset=Math.max(0,(Math.ceil(data.total/state.limit)-1)*state.limit);return load();}
        render();message('message',`已读取 ${state.tables.find(t=>t.name===state.table)?.label||state.table}。`);
      }catch(error){if(seq===state.seq&&state.active){state.data=null;$('table-area').innerHTML='<p class="console-empty">读取失败。检查数据库挂载后，点击“刷新数据”重试。</p>';$('count').textContent='—';$('page').textContent='—';message('message',error.message,true);}}
      finally{if(seq===state.seq)setLoading(false);}
    }
    function inputValues(){
      const values={};
      for(const column of state.record?.columns.filter(c=>c.editable)||[]){
        const input=$('fields').querySelector(`[data-fdb-input="${CSS.escape(column.name)}"]`);
        const nullBox=$('fields').querySelector(`[data-fdb-null="${CSS.escape(column.name)}"]`);
        if(input){
          const original=state.record.values[column.name];
          values[column.name]=nullBox?.checked?null:input.value===String(original??'')&&original!==null?original:numeric.has(column.name)?(input.value===''?NaN:Number(input.value)):input.value;
        }
      }
      return values;
    }
    const changes=()=>state.record?changesFor(state.record,inputValues()):{};
    const dirty=()=>Object.keys(changes()).length>0;
    function setReview(value){state.review=value;$('review').hidden=!value;$('back').hidden=!value;$('fields').inert=value;$('submit').textContent=value?'确认保存到数据库':'预览修改';}
    function renderEditor(record){
      state.record=record;setReview(false);$('discard').hidden=true;state.discardAction=null;
      $('editor-title').textContent=record.values.title||record.values.name||record.key;
      $('record-key').textContent=`${record.table} · ${record.key}`;
      $('fields').innerHTML=record.columns.filter(c=>c.editable).map(c=>{
        const key=c.name;const value=record.values[key];const long=['overview','biography'].includes(key);const num=numeric.has(key)&&(value===null||value===''||Number.isFinite(Number(value)));
        return `<div class="fdb-field${long?' fdb-field-wide':''}"><label for="fdb-value-${esc(key)}">${esc(labels[key]||key)}<small>${esc(key)}${key==='runtime'?' · 分钟':''}</small></label>${long?`<textarea rows="5"`:`<input type="${num?'number':'text'}"${num?` min="0" max="${key==='adult'?1:key==='gender'?3:100000}" step="1"`:''}`} id="fdb-value-${esc(key)}" data-fdb-input="${esc(key)}" maxlength="100000"${value===null?' disabled':''}${!long?` value="${esc(value)}"`:''}>${long?esc(value)+'</textarea>':''}${c.nullable?`<label class="fdb-null-control"><input type="checkbox" data-fdb-null="${esc(key)}"${value===null?' checked':''}>设为 NULL（无值）</label>`:''}</div>`;
      }).join('');
      $('readonly').innerHTML=record.columns.filter(c=>!c.editable).map(c=>`<div><dt>${esc(labels[c.name]||c.name)} <small>${esc(c.name)}</small></dt><dd>${cell(record.values[c.name])}</dd></div>`).join('');
      message('editor-message','修改后先预览，再确认保存。');
    }
    async function openEditor(key){
      const opening=++state.opening;const table=state.table;
      message('message','正在读取完整记录…');
      try{
        const record=await request(endpoint+'record?'+new URLSearchParams({table,key}));
        if(opening!==state.opening||!state.active||table!==state.table)return;
        renderEditor(record);$('editor').showModal();message('message','记录已打开。');
      }catch(error){if(opening===state.opening)message('message',error.message,true);}
    }
    async function openDelete(key){
      const opening=++state.opening;const table=state.table;
      message('message','正在检查删除范围与关联…');
      try{
        const plan=await request(endpoint+'delete-preview?'+new URLSearchParams({table,key}));
        if(opening!==state.opening||!state.active||table!==state.table)return;
        state.deletePlan=plan;
        $('delete-target').innerHTML=[['记录',plan.title||plan.key],['数据表',plan.table],['标识',plan.key],...(plan.path?[['影片路径',plan.path]]:[])].map(([name,value])=>`<div><dt>${esc(name)}</dt><dd>${cell(value)}</dd></div>`).join('');
        $('delete-related').innerHTML='<h3>将清理的关联</h3>'+(plan.related.length?plan.related.map(r=>`<p><code>${esc(r.table)}</code><span>${Number(r.count)} 条</span></p>`).join(''):'<p>没有需要清理的关联记录。</p>');
        $('delete-confirm').disabled=!plan.allowed;
        message('delete-message',plan.allowed?'确认后备份并删除这条数据库记录。':'暂不能删除：'+plan.blocked.join('；'),!plan.allowed);
        $('delete-dialog').showModal();message('message','删除范围已读取。');
      }catch(error){if(opening===state.opening)message('message','无法预览删除：'+error.message,true);}
    }
    function closeDelete(){if(state.deleting)return;$('delete-dialog').close();state.deletePlan=null;}
    async function confirmDelete(){
      const plan=state.deletePlan;if(!plan?.allowed||state.deleting)return;
      state.deleting=true;$('delete-confirm').disabled=true;$('delete-cancel').disabled=true;$('delete-close').disabled=true;
      $('delete-confirm').textContent='正在备份并删除…';message('delete-message','正在备份数据库并删除记录，请稍候…');
      try{
        const result=await request(endpoint+'record',{method:'DELETE',body:JSON.stringify({table:plan.table,key:String(plan.key),revision:plan.revision})});
        $('delete-dialog').close();state.deletePlan=null;
        await load();message('message',`已删除 ${plan.table} 中的 1 条记录，清理 ${result.related_deleted} 条关联。媒体文件已保留。备份：${result.backup}`);
      }catch(error){message('delete-message','删除失败：'+error.message,true);}
      finally{state.deleting=false;$('delete-confirm').textContent='删除数据库记录';$('delete-confirm').disabled=!state.deletePlan?.allowed;$('delete-cancel').disabled=false;$('delete-close').disabled=false;}
    }
    function askDiscard(action){
      if(state.saving)return;
      if(!dirty()){action();return;}
      state.discardAction=action;$('discard').hidden=false;$('keep').focus();
    }
    function closeEditor(){askDiscard(()=>{$('editor').close();state.record=null;});}
    function setSaving(value){state.saving=value;$('submit').disabled=value;$('back').disabled=value;$('reload').disabled=value;$('close').disabled=value;$('fields').inert=value||state.review;}
    async function submit(event){
      event.preventDefault();if(state.saving||!state.record)return;
      const changed=changes();if(!Object.keys(changed).length){message('editor-message','尚无修改。');return;}
      if(Object.values(changed).some(v=>typeof v==='number'&&!Number.isFinite(v))){message('editor-message','请填写有效整数；无值请使用 NULL。',true);return;}
      if(!state.review){$('diff').innerHTML=diffMarkup(state.record,changed);setReview(true);$('review').scrollIntoView({block:'nearest'});return;}
      setSaving(true);message('editor-message','正在备份并保存，请稍候…');
      try{
        const result=await request(endpoint+'record',{method:'PATCH',body:JSON.stringify({table:state.record.table,key:String(state.record.key),revision:state.record.revision,changes:changed})});
        $('editor').close();state.record=null;
        await load();message('message',result.backup?`已保存 ${result.changed.length} 个字段。备份：${result.backup}`:'记录未发生变化。');
      }catch(error){setReview(false);message('editor-message','保存失败：'+error.message+' 草稿已保留；可重新读取后再编辑。',true);}
      finally{setSaving(false);}
    }
    $('filter').addEventListener('submit',event=>{event.preventDefault();state.q=$('search').value.trim();state.offset=0;load();});
    $('table').addEventListener('change',()=>{state.table=$('table').value;state.offset=0;state.q='';state.sort='';$('search').value='';load();});
    $('refresh').addEventListener('click',()=>load(true));
    $('reset').addEventListener('click',()=>{state.q='';state.sort='';state.direction='asc';state.offset=0;$('search').value='';load();});
    $('size').addEventListener('change',()=>{state.limit=Number($('size').value);state.offset=0;load();});
    $('prev').addEventListener('click',()=>{state.offset=Math.max(0,state.offset-state.limit);load();});
    $('next').addEventListener('click',()=>{state.offset+=state.limit;load();});
    $('table-area').addEventListener('click',event=>{
      const sort=event.target.closest('[data-fdb-sort]');
      if(sort){state.direction=state.sort===sort.dataset.fdbSort&&state.direction==='asc'?'desc':'asc';state.sort=sort.dataset.fdbSort;state.offset=0;load();return;}
      const edit=event.target.closest('[data-fdb-edit]');if(edit&&!state.loading)openEditor(String(state.data.rows[Number(edit.dataset.fdbEdit)].key));
      const remove=event.target.closest('[data-fdb-delete]');if(remove&&!state.loading)openDelete(String(state.data.rows[Number(remove.dataset.fdbDelete)].key));
    });
    $('column-options').addEventListener('change',event=>{
      const name=event.target.dataset.fdbColumn;if(!name)return;
      const selected=state.columns.get(state.table);if(event.target.checked)selected.add(name);else if(selected.size>1)selected.delete(name);
      render();
    });
    $('editor-form').addEventListener('submit',submit);
    $('fields').addEventListener('change',event=>{const name=event.target.dataset.fdbNull;if(name)$('fields').querySelector(`[data-fdb-input="${CSS.escape(name)}"]`).disabled=event.target.checked;});
    $('close').addEventListener('click',closeEditor);
    $('editor').addEventListener('cancel',event=>{event.preventDefault();closeEditor();});
    $('keep').addEventListener('click',()=>{$('discard').hidden=true;state.discardAction=null;});
    $('abandon').addEventListener('click',()=>{const action=state.discardAction;state.discardAction=null;$('discard').hidden=true;action?.();});
    $('back').addEventListener('click',()=>setReview(false));
    $('reload').addEventListener('click',()=>askDiscard(async()=>{
      setSaving(true);
      try{const record=await request(endpoint+'record?'+new URLSearchParams({table:state.record.table,key:String(state.record.key)}));renderEditor(record);}
      catch(error){message('editor-message','重新读取失败：'+error.message,true);}
      finally{setSaving(false);}
    }));
    $('delete-cancel').addEventListener('click',closeDelete);$('delete-close').addEventListener('click',closeDelete);
    $('delete-dialog').addEventListener('cancel',event=>{event.preventDefault();closeDelete();});
    $('delete-confirm').addEventListener('click',confirmDelete);
    window.addEventListener('beforeunload',event=>{if(dirty()||state.saving||state.deleting){event.preventDefault();event.returnValue='';}});
    return {
      activate(){state.active=true;load(true);if(state.record&&!$('editor').open)$('editor').showModal();},
      deactivate(){state.active=false;state.seq++;state.opening++;setLoading(false);if($('editor').open)$('editor').close();if($('delete-dialog').open)$('delete-dialog').close();if(!state.deleting)state.deletePlan=null;}
    };
  }
  return {cell,changesFor,diffMarkup,rowActions,createController};
});
