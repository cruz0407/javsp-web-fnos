/* Film inspection presentation, shared by local tasks and connected media items. */
(function(root,factory){const film=factory();if(typeof module==='object'&&module.exports)module.exports=film;else root.JavspFilm=film;})(typeof window==='undefined'?globalThis:window,function(){
  'use strict';
  const esc=value=>String(value??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  function resultMarkup(task){
    const media=task.task_type==='media';
    const state=media?'媒体库影片':task.incremental_outcome?'检查后未启动刮削':task.task_type==='artwork_repair'?({succeeded:'补图完成',failed:'补图失败',running:'正在补图',queued:'等待补图',cancelled:'补图已停止'}[task.status]||'未记录状态'):({succeeded:'刮削完成',failed:'刮削失败',running:'正在刮削',queued:'等待刮削',cancelled:'刮削已停止'}[task.status]||'未记录状态');
    const sources=task.progress?.crawlers || {};
    const details=task.progress?.crawler_details || {};
    const failures=(task.progress?.images?.errors||[]).slice(-6);
    const imageErrors=failures.length?`<div role="status"><p class="film-result-error">部分图片未获取成功</p><ul>${failures.map(item=>`<li>${esc(item.kind==='fanart'?'剧照'+(item.current?' '+item.current:''):'封面')}：${esc(item.error)}</li>`).join('')}</ul></div>`:'';
    const retry=(['failed','cancelled'].includes(task.status)&&!media?`<button type="button" class="button secondary" data-retry-scrape="${esc(task.id)}">重新刮削此影片</button>`:'')+imageErrors;
    return `<aside id="film-result" class="film-result-card"><p class="film-section-label">${media?'连接来源':'处理结果'}</p><h3 class="film-result-state ${task.status==='failed'?'is-error':''}">${state}</h3>${task.error?`<p class="film-result-error" role="status">${esc(task.error)}</p>`:`<p class="film-result-note">${media?'资料来自已连接的媒体库。':'此处为 JavSP 刮削结果；飞牛入库结果请在飞牛同步中查看。'}</p>`}${retry}<div class="film-source-list">${Object.entries(sources).map(([name,status])=>{
      const detail=details[name]||details[name.replace('javsp.web.','')]||{};
      const message=detail.reason || (status==='完成'?[detail.dvdid,detail.title,detail.url].filter(Boolean).join('\n')||'数据源已完成，历史记录未保存返回字段。':status==='失败'?'历史记录未记录具体原因，请查看下方任务日志。':status==='未找到'?'该来源没有匹配记录。':'请查看任务日志了解处理过程。');
      return `<details class="film-source"><summary><strong>${esc(name.replace('javsp.web.',''))}</strong><span>${esc(status)}</span></summary><p>${esc(message)}</p></details>`;
    }).join('')||`<p class="film-result-note">${media?'此影片没有本地刮削来源记录。':'暂无数据源明细。'}</p>`}</div></aside>`;
  }
  function render(task,parts){
    const plot=task.progress?.metadata?.plot || task.plot || '';
    const subtitles = task.subtitle_files || [];
    const subtitleList = subtitles.length ? `<ul>${subtitles.map(name => `<li>${esc(name)}</li>`).join('')}</ul>` : '<p class="muted">未找到外挂字幕</p>';
    return `<div class="film-detail-overview"><div class="film-detail-primary">${parts.metadata}</div>${resultMarkup(task)}${plot?`<section class="film-plot"><h3>影片简介</h3><p>${esc(plot)}</p></section>`:''}</div><section id="film-stills" class="detail-fanarts film-detail-section"><div class="film-section-heading"><h3>影片剧照 <span>${Number(task.fanart_count)||0}</span></h3></div><div class="detail-fanart-grid">${parts.fanarts}</div></section><section id="film-subtitles" class="film-detail-section"><div class="film-section-heading"><h3>外挂字幕</h3></div>${subtitleList}</section><section id="film-files" class="film-files film-detail-section"><div class="film-section-heading"><h3>文件与图片</h3></div><dl class="film-file-data">${parts.files}</dl><div class="film-image-tools"><div>${parts.images}</div><div class="detail-image-actions">${parts.actions}</div></div></section><section id="film-record" class="film-detail-section"><div class="film-section-heading"><h3>任务日志</h3></div>${parts.logs}</section>`;
  }
  return {resultMarkup,render};
});
