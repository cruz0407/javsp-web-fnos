import { action, activeTask, artworkUrl, chips, esc, facts, failure, filmMetadata, heading, httpLink, list, nav, openDialog, poster, state, syncDescription, taskRoute, taskState, taskTitle, taskUrl, wireArtwork } from './ui.mjs';

function reportedNfo(task) {
  if (task.availability?.nfo === false) return '索引报告缺少 NFO';
  const file = task.file_organizer?.generated_files?.find(value => /\.nfo$/i.test(value));
  if (file) return `任务报告已生成 · ${file}`;
  return task.availability?.nfo ? '索引报告已存在' : '无 NFO 记录';
}

export function film(ctx, id) {
  const { outlet, request, signal, error } = ctx;
  const url = taskUrl(id);
  let task;
  let timer;
  let retrying = false;
  const clearTimer = () => clearTimeout(timer);
  signal.addEventListener('abort', clearTimer, { once: true });
  outlet.innerHTML = `<div class="breadcrumbs">${nav('library', '← 影片库', 'back-link')}</div><div id="film-detail"></div>`;
  const detail = outlet.querySelector('#film-detail');

  function imageControls(task) {
    const running = task.image_retry_running;
    return `<div class="actions">${action(running ? '正在重试图片…' : '重试失败图片', 'retry-artwork', '', running || !task.image_retry_available || retrying)}</div>`;
  }

  function render() {
    const meta = filmMetadata(task);
    const title = esc(taskTitle(task));
    const tags = [...list(meta.actress), ...list(meta.tags || meta.genre)];
    const folder = task.progress?.output?.save_dir;
    const stills = Number(task.fanart_count) || 0;
    const actions = [action('查找播放入口', 'playback', 'primary'),
      task.task_type !== 'media' && task.input_directory && nav(taskRoute('organize', task.id), '准备重新刮削'),
      folder && action('复制文件夹路径', 'copy')];
    detail.innerHTML = `<article class="panel film-hero">${poster(task)}<div class="film-description">
      <p class="film-code">${esc(meta.dvdid || '未识别番号')}</p><h1>${title}</h1>
      <div class="chips">${chips(tags)}<span class="chip">${taskState(task)}</span>${task.metadata_override ? '<span class="chip">人工资料</span>' : ''}</div>
      ${facts([['发行日期', meta.publish_date], ['制作商', meta.producer], ['发行商', meta.publisher], ['导演', meta.director], ['NFO', reportedNfo(task)], ['整理目录', folder]])}
      <div class="actions">${actions.filter(Boolean).join('')}</div><p class="hint">播放由绑定的媒体服务打开。仅在返回有效匹配时显示外部链接。</p><div id="film-action-result" role="status"></div></div></article>
      <section class="panel"><div class="section-heading"><h2>剧照</h2><span>${stills} 张</span></div>
      <div id="film-images">${stills ? `<div class="stills">${Array.from({ length: stills }, (_, i) => `<button type="button" class="still" data-still="${i}" aria-label="查看剧照 ${i + 1}"><img data-artwork src="${esc(artworkUrl(task, 'fanart', i))}" alt="" loading="lazy"><span hidden>剧照加载失败</span></button>`).join('')}</div>` : '<p>暂无剧照。</p>'}${imageControls(task)}<p id="retry-result" role="status"></p></div></section>
      <section class="panel"><h2>飞牛同步</h2><p>服务仅报告全库状态。</p><p id="film-sync" role="status">正在读取同步状态…</p><a class="button" href="/#fnos-bridge">打开同步工作台 ↗</a></section>`;
    wireArtwork(detail);
    loadSync();
  }

  async function loadSync() {
    const target = detail.querySelector('#film-sync');
    try { target.textContent = syncDescription(await request('/api/fnos-bridge/status')); }
    catch (err) { error(err, e => { if (target.isConnected) target.innerHTML = `${esc(e.message)} ${action('重试同步状态', 'sync')}`; }); }
  }

  async function load() {
    clearTimer();
    if (!task) detail.innerHTML = state('正在加载影片', '读取资料与图片。', { kind: 'pending' });
    try {
      task = await request(url);
      if (signal.aborted) return;
      render();
      if (activeTask(task)) timer = setTimeout(load, 3500);
    } catch (err) {
      error(err, e => { detail.innerHTML = failure('影片详情加载失败', e); });
    }
  }

  detail.addEventListener('click', async event => {
    const button = event.target.closest('button');
    if (!button) return;
    const key = button.dataset.action;
    if (button.dataset.still !== undefined) {
      const index = Number(button.dataset.still);
      const image = esc(artworkUrl(task, 'fanart', index));
      openDialog(`剧照 ${index + 1}`, `<img class="lightbox-image" data-artwork src="${image}" alt="剧照 ${index + 1}"><p hidden>剧照加载失败。</p>`);
      wireArtwork(document.querySelector('#dialog'));
      return;
    }
    if (key === 'retry') { load(); return; }
    if (key === 'sync') { loadSync(); return; }
    if (key === 'copy' || key === 'playback') {
      const result = detail.querySelector('#film-action-result');
      button.disabled = true;
      result.textContent = key === 'playback' ? '正在查询绑定媒体库…' : '';
      try {
        if (key === 'copy') {
          await navigator.clipboard.writeText(task.progress.output.save_dir);
          result.textContent = '已复制文件夹路径。';
        } else {
          const data = await request(`${url}/playback`);
          const links = data.links.map(link => [httpLink(link.url), link.name]).filter(([target]) => target);
          result.innerHTML = links.length ? `<div class="actions">${links.map(([target, name]) => `<a class="button" href="${esc(target)}" target="_blank" rel="noopener noreferrer">${esc(name)} ↗</a>`).join('')}</div>` : '未找到可用的外部播放入口。';
        }
      } catch (err) {
        error(err, e => { result.textContent = key === 'copy' ? '无法访问剪贴板，请手动复制上方路径。' : `播放入口不可用 · ${e.message}`; });
      } finally { button.disabled = false; }
    } else if (key === 'retry-artwork' && !retrying) {
      retrying = button.disabled = true;
      const result = detail.querySelector('#retry-result');
      try {
        await request(`${url}/images/retry`, {});
        if (signal.aborted) return;
        result.textContent = '已开始重试，正在更新图片状态。';
        clearTimer();
        timer = setTimeout(load, 1250);
      } catch (err) {
        error(err, e => { result.textContent = e.message; button.disabled = false; });
      } finally { retrying = false; }
    }
  });
  load();
}
