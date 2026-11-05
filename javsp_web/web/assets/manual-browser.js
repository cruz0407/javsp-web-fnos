(function(root,factory){
  const ui=factory();
  if(typeof module==='object'&&module.exports)module.exports=ui;
  else {root.JavspManualBrowser=ui;document.addEventListener('DOMContentLoaded',()=>ui.mount());}
})(typeof window==='undefined'?globalThis:window,function(){
  'use strict';
  const esc=value=>String(value??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  function statusMarkup(sessions){
    return `<strong>需要浏览器验证</strong><p>任务正在等待；在 NAS 浏览器中操作后将继续读取页面。</p>${sessions.map(item=>`<div class="manual-browser-row"><span>${esc(item.host)} · ${item.status==='waiting'?'等待人工验证':item.status==='opening'?'正在打开浏览器':'浏览器排队中'}</span>${item.status==='waiting'?`<button type="button" class="button primary" data-manual-open="${esc(item.id)}">打开验证窗口</button>`:''}<button type="button" class="button secondary" data-manual-cancel="${esc(item.id)}">取消验证</button></div>`).join('')}`;
  }
  function desktopUrl(id){
    if(!/^[a-zA-Z0-9_-]+$/.test(id))throw Error('验证会话无效');
    return '/google-browser/vnc.html?autoconnect=true&resize=scale&path='+encodeURIComponent('api/manual-browser/'+id+'/desktop');
  }
  function mount(){
    const banner=document.createElement('aside');banner.className='manual-browser-notice';banner.hidden=true;banner.setAttribute('aria-live','polite');
    const dialog=document.createElement('dialog');dialog.className='manual-browser-dialog';
    dialog.innerHTML='<div class="panel-heading"><div><h2>站点人工验证</h2><p>在下方 NAS 浏览器中完成验证。页面可读取后自动继续；关闭窗口不会取消任务。</p></div><button type="button" class="button secondary" data-manual-close>关闭窗口</button></div><div data-manual-screen></div><p data-manual-message role="status"></p>';
    document.body.append(banner,dialog);
    let sessions=[],active='',timer=null,last='';
    const close=()=>{active='';dialog.querySelector('[data-manual-screen]').replaceChildren();if(dialog.open)dialog.close();};
    const request=async(url,options={})=>{
      const response=await fetch(url,{credentials:'same-origin',...options});
      if(!response.ok)throw Error('验证会话不可用，请刷新或重新登录');
      return response.json();
    };
    async function poll(){
      try{
        const data=await request('/api/manual-browser');sessions=data.sessions||[];
        const signature=JSON.stringify(sessions);
        if(signature!==last){last=signature;banner.innerHTML=statusMarkup(sessions);}
        banner.hidden=sessions.length===0;
        if(active&&!sessions.some(item=>item.id===active&&item.status==='waiting'))close();
      }catch(_){sessions=[];banner.hidden=true;close();}
      finally{timer=setTimeout(poll,2000);}
    }
    banner.addEventListener('click',async event=>{
      const open=event.target.closest('[data-manual-open]');
      if(open){
        active=open.dataset.manualOpen;
        const frame=document.createElement('iframe');frame.src=desktopUrl(active);frame.title='NAS 站点验证浏览器';
        dialog.querySelector('[data-manual-screen]').replaceChildren(frame);dialog.querySelector('[data-manual-message]').textContent='';dialog.showModal();return;
      }
      const cancel=event.target.closest('[data-manual-cancel]');
      if(cancel){
        cancel.disabled=true;
        try{await request('/api/manual-browser/'+encodeURIComponent(cancel.dataset.manualCancel),{method:'DELETE'});if(active===cancel.dataset.manualCancel)close();clearTimeout(timer);poll();}
        catch(error){cancel.disabled=false;cancel.textContent=error.message;}
      }
    });
    dialog.querySelector('[data-manual-close]').addEventListener('click',close);
    dialog.addEventListener('cancel',event=>{event.preventDefault();close();});
    window.addEventListener('pagehide',()=>{clearTimeout(timer);close();});
    poll();
  }
  return {statusMarkup,desktopUrl,mount};
});
