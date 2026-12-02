import { action, activeTask, chips, esc, failure, facts, filmMetadata, heading, leaf, nav, openDialog, state, syncDescription, taskRoute, taskState, taskUrl } from './ui.mjs';

const policyLabels = { never: '保留已有文件', always: '允许覆盖已有文件', larger: '体积更大时覆盖', newer: '修改时间更新时覆盖' };
const imageLabels = { pending: '等待处理', downloading: '下载中', running: '处理中', completed: '已保存', done: '已保存', failed: '失败', duplicate: '已剔除 · 重复图片', rolled_back: '已回滚', skipped: '已跳过' };
const pageSize = 12;
const listPath = offset => `/api/tasks?view=manual&limit=${pageSize}&offset=${offset}`;

function filenameNumber(path) {
  return leaf(path).match(/(?:FC2[-_ ]*(?:PPV[-_ ]*)?\d{5,}|[a-z]{2,12}[-_]\d{2,8}|\d{6}[-_]\d{2,4})/i)?.[0]?.toUpperCase() || '';
}

function renderDecisions(items) {
  return items.length ? `<ul class="decisions">${items.slice(0, 100).map(item => `<li><div class="section-heading"><strong>${esc(item.name || leaf(item.path))}</strong><span class="chip ${['review', 'deferred'].includes(item.state) ? 'warning' : ''}">${esc(item.label || '待检查')}</span></div><p>${esc(item.reason || '未记录原因')}</p>${item.path ? `<code>${esc(item.path)}</code>` : ''}${item.nfo ? `<p class="hint">已有 NFO · ${esc(item.nfo)}</p>` : ''}</li>`).join('')}</ul>${items.length > 100 ? '<p class="hint">展示前 100 条，检查包含全部文件。</p>' : ''}` : '<p>此范围没有支持的视频文件。</p>';
}

function taskMarkup(task) {
  const images = task.progress?.images || {};
  const output = task.progress?.output || {};
  const decisions = task.scan?.decisions || [];
  const files = task.file_organizer?.organized_files || [];
  const thumbnailStates = Object.entries(images.fanart_results || {});
  return `<div class="section-heading"><h2>${esc(task.file_name || task.name || '整理任务')}</h2><span class="chip">${taskState(task)}</span></div>
    ${facts([['番号', filmMetadata(task).dvdid || filenameNumber(task.input_directory)], ['源路径', task.input_directory], ['预设', task.preset_name || task.preset_id], ['实际整理目录', output.save_dir]])}
    ${task.error ? `<p class="error-text" role="alert">${esc(task.error)}</p>` : ''}
    ${task.incremental_reason ? `<p>${esc(task.incremental_reason)}</p>` : ''}
    ${task.metadata_override || task.backfill ? '<p class="notice">此任务有人工提供的资料。</p>' : ''}
    ${files.length ? `<details><summary>实际输出文件（${files.length}）</summary><ul>${files.map(file => `<li><code>${esc(file)}</code></li>`).join('')}</ul></details>` : ''}
    ${task.scan ? `<p>${esc(task.scan.message)}</p><p>创建 ${Number(task.scan.created_tasks) || 0} 个子任务</p>${decisions.length ? `<h3>扫描判断</h3>${renderDecisions(decisions)}` : ''}` : `<h3>图片进度</h3><p>封面优先 · ${esc(imageLabels[images.cover_status] || images.cover_status || '无进度记录')}</p><p>剧照已保存 ${Number(images.fanart_done) || 0} / ${Number(images.fanart_total) || 0}</p>${thumbnailStates.length ? `<ol class="picture-progress">${thumbnailStates.map(([index, item]) => `<li>第 ${esc(index)} 张 · ${esc(imageLabels[item.status] || item.status)}${item.error ? `（${esc(item.error)}）` : ''}</li>`).join('')}</ol>` : ''}${images.errors?.length ? `<ul class="error-text">${images.errors.filter(item => item.kind === 'cover' || !images.fanart_results?.[item.current]).map(item => `<li>${esc(item.error)}</li>`).join('')}</ul>` : ''}`}
    <div class="actions">${task.status === 'succeeded' && task.task_type !== 'scan' ? nav(taskRoute('film', task.id), '查看影片详情') : ''}${['failed', 'cancelled'].includes(task.status) ? nav(taskRoute('organize', task.id), '检查路径并重试') : ''}${task.image_retry_available || task.image_retry_running ? action(task.image_retry_running ? '正在重试图片…' : '重试失败图片', 'image-retry', '', task.image_retry_running) : ''}${action('刷新任务', 'task-refresh')}</div>
    <p id="task-action-status" role="status"></p>
    ${task.log_entries?.length || task.log_tail?.length ? `<details data-task-log><summary>任务日志</summary><pre>${esc(task.log_entries?.length ? task.log_entries.map(item => [item.message, item.detail].filter(Boolean).join(' · ')).join('\n') : task.log_tail.join('\n'))}</pre></details>` : ''}`;
}

function showTask(context, target, id, refreshList) {
  const { signal, request, error } = context;
  let task;
  let timer;
  let running = false;
  signal.addEventListener('abort', () => clearTimeout(timer), { once: true });
  async function load() {
    if (running || signal.aborted) return;
    running = true;
    clearTimeout(timer);
    if (!task) target.innerHTML = state('正在读取任务', '获取处理进度…', { kind: 'pending' });
    try {
      const value = await request(taskUrl(id));
      if (signal.aborted) return;
      if (JSON.stringify(value) !== JSON.stringify(task)) {
        const wasOpen = target.querySelector('[data-task-log]')?.open;
        const focused = target.contains(document.activeElement) && document.activeElement.dataset.action;
        target.innerHTML = taskMarkup(value);
        if (wasOpen && target.querySelector('[data-task-log]')) target.querySelector('[data-task-log]').open = true;
        if (focused) [...target.querySelectorAll('[data-action]')].find(button => button.dataset.action === focused)?.focus();
      }
      if (activeTask(value)) timer = setTimeout(load, 2500);
      else if (task && activeTask(task)) refreshList();
      task = value;
    } catch (err) {
      error(err, e => { task = undefined; target.innerHTML = failure('任务加载失败', e, 'task-refresh'); });
    } finally { running = false; }
  }
  target.addEventListener('click', async event => {
    const button = event.target.closest('button');
    if (button?.dataset.action === 'task-refresh') { load(); return; }
    if (button?.dataset.action !== 'image-retry') return;
    button.disabled = true;
    try {
      await request(`${taskUrl(id)}/images/retry`, {});
      target.querySelector('#task-action-status').textContent = '已提交图片重试。';
      clearTimeout(timer);
      timer = setTimeout(load, 1000);
    } catch (err) {
      error(err, e => { target.querySelector('#task-action-status').textContent = e.message; button.disabled = false; });
    }
  });
  load();
}

export function organize(context, fromId) {
  const { outlet, request, signal, error } = context;
  const isTask = location.hash.startsWith('#task/');
  outlet.innerHTML = heading(isTask ? '整理任务' : '整理', isTask ? '查看扫描判断、封面、剧照与输出文件。' : '检查源文件与已有资料，核对预设后提交扫描。', isTask ? nav('organize', '＋ 新建整理', 'button primary') : '<a class="button" href="/#presets">管理预设 ↗</a>') + `
    <div class="organize-layout"><div class="organize-main">${isTask ? '<section id="task-inspector" class="panel"></section><p id="submission" role="status"></p>' : `
      <form id="organize-form" class="panel" aria-label="整理表单">
        <h2>源文件与预设</h2><div><label for="organize-path">源路径</label><div class="input-actions"><input id="organize-path" name="path" required placeholder="服务端的视频文件或目录"><button type="button" data-action="browse">选择路径</button></div></div>
        <label><span id="preset-label">预设</span><select name="preset" required aria-labelledby="preset-label"><option value="">正在读取预设…</option></select></label>
        <details id="file-selection"><summary>指定文件清单（可选）</summary><label>一个绝对路径一行<textarea name="files" rows="3" placeholder="留空时检查整个源路径"></textarea></label></details>
        <label class="check"><input type="checkbox" name="skip" checked>智能增量 · 保留已完成资料，优先补全</label><p class="hint">关闭增量后会重新刮削。请先核对 NFO 与预设的覆盖策略。</p>
        <div id="preset-preview"></div><div id="setup-status" role="status"></div>
        <div class="actions"><button type="submit" id="inspect">检查路径</button>${action('确认并提交', 'review-submit', 'primary', true)}</div>
        <div id="inspection" aria-live="polite"></div>
      </form>`}</div>
    <aside class="organize-side"><section class="panel"><div class="section-heading"><h2>整理记录</h2>${action('刷新', 'refresh-list')}</div><div id="task-list" aria-live="polite"></div></section>
    <section class="panel"><h2>飞牛同步</h2><p id="organize-sync" role="status">正在读取全库状态…</p><a class="button" href="/#fnos-bridge">打开同步工作台 ↗</a></section></aside></div>`;
  let offset = 0;
  let listRevision = 0;
  const tasks = outlet.querySelector('#task-list');
  async function refreshList() {
    const revision = ++listRevision;
    tasks.setAttribute('aria-busy', 'true');
    try {
      const { items, total, offset: actualOffset } = await request(listPath(offset));
      if (signal.aborted || revision !== listRevision) return;
      offset = actualOffset;
      tasks.innerHTML = items.length ? `<ul class="task-list">${items.map(task => `<li><a href="#${taskRoute('task', task.id)}"${isTask && task.id === fromId ? ' aria-current="true"' : ''}><strong>${esc(task.name || task.file_name || task.id)}</strong><span class="chip">${taskState(task)}</span></a></li>`).join('')}</ul>${total > pageSize ? `<div class="actions">${action('上一页', 'tasks-prev', '', offset === 0)}${action('下一页', 'tasks-next', '', offset + pageSize >= total)}</div>` : ''}` : '<p>暂无整理记录。</p>';
    } catch (err) {
      if (revision === listRevision) error(err, e => { tasks.innerHTML = failure('整理记录加载失败', e, 'refresh-list'); });
    } finally { if (revision === listRevision) tasks.removeAttribute('aria-busy'); }
  }
  async function refreshSync() {
    const target = outlet.querySelector('#organize-sync');
    try { target.textContent = syncDescription(await request('/api/fnos-bridge/status')); }
    catch (err) { error(err, e => { target.innerHTML = `${esc(e.message)} ${action('重试同步状态', 'sync-refresh')}`; }); }
  }
  outlet.querySelector('.organize-side').addEventListener('click', event => {
    const key = event.target.dataset.action;
    if (key === 'refresh-list') refreshList();
    else if (key === 'sync-refresh') refreshSync();
    else if (key === 'tasks-prev' || key === 'tasks-next') {
      offset += key === 'tasks-prev' ? -pageSize : pageSize;
      refreshList();
    }
  });
  refreshList();
  refreshSync();
  if (isTask) {
    showTask(context, outlet.querySelector('#task-inspector'), fromId, refreshList);
    const message = history.state?.submission;
    if (message) outlet.querySelector('#submission').textContent = message;
  } else setupOrganizer(context, fromId);
}

function setupOrganizer(context, fromId) {
  const { outlet, request, signal, error } = context;
  const form = outlet.querySelector('#organize-form');
  const { path, preset, files, skip } = form.elements;
  const preview = outlet.querySelector('#preset-preview');
  const setupStatus = outlet.querySelector('#setup-status');
  const inspection = outlet.querySelector('#inspection');
  const inspect = outlet.querySelector('#inspect');
  const submit = form.querySelector('[data-action="review-submit"]');
  const browseButton = form.querySelector('[data-action="browse"]');
  let presets = [];
  let revision = 0;
  let reviewed;
  let busy = false;
  let runtime;

  function presetPreview() {
    const config = presets.find(item => item.id === preset.value)?.form_values?.summarizer;
    if (!config) { preview.innerHTML = ''; return; }
    const target = config.move_files === false ? '源文件所在目录' : config.path?.output_folder_pattern || '预设未报告目录模板';
    preview.innerHTML = `<div class="destination"><strong>目标路径预览</strong><code>${esc(target)}</code>${chips([policyLabels[config.existing_file_policy] || config.existing_file_policy || '覆盖策略未报告'])}<p class="hint">最终目录取决于影片资料、命名规则和冲突策略。</p></div>`;
  }
  function invalidate() {
    revision++;
    reviewed = undefined;
    inspection.replaceChildren();
    inspect.disabled = busy || !preset.value;
    submit.disabled = true;
  }
  async function loadSetup() {
    inspect.disabled = true;
    browseButton.disabled = true;
    setupStatus.textContent = '正在读取预设…';
    try {
      let previous;
      [presets, runtime, previous] = await Promise.all([
        request('/api/presets'), request('/api/runtime'), fromId ? request(taskUrl(fromId)) : undefined,
      ]);
      if (signal.aborted) return;
      const pickPreset = previous && presets.some(item => item.id === previous.preset_id) ? previous.preset_id : presets[0]?.id;
      preset.innerHTML = presets.map(item => `<option value="${esc(item.id)}"${item.id === pickPreset ? ' selected' : ''}>${esc(item.name)}</option>`).join('');
      setupStatus.textContent = presets.length ? '' : '没有可用预设，请先在经典版创建预设。';
      if (previous) {
        path.value = previous.input_directory || '';
        files.value = (previous.input_files || []).join('\n');
        if (files.value) form.querySelector('#file-selection').open = true;
        setupStatus.textContent = '已带入原任务路径与文件清单，请核对路径和预设。' + (previous.metadata_override || previous.backfill ? '原任务包含人工资料。增量模式保留有效 NFO。关闭增量前请核对原资料，重刮不会继承旧任务中的人工字段。' : '');
      }
      browseButton.disabled = false;
      presetPreview();
      invalidate();
    } catch (err) {
      error(err, e => { setupStatus.innerHTML = `${esc(e.message)} ${action('重试读取预设', 'retry-setup')}`; });
    }
  }
  async function checkPath() {
    const current = ++revision;
    const input = path.value.trim();
    const selection = files.value.split(/\r?\n/).map(item => item.trim()).filter(Boolean);
    const payload = { input_directory: input, preset_id: preset.value, skip_scraped: skip.checked, ...(selection.length ? { input_files: selection } : {}) };
    reviewed = undefined;
    inspect.disabled = true;
    submit.disabled = true;
    inspection.innerHTML = '<p class="hint" role="status">正在检查源文件与 NFO…</p>';
    try {
      const result = await request('/api/scrape-status', { path: input, preset_id: payload.preset_id, ...(selection.length ? { input_files: selection } : {}) });
      if (signal.aborted || revision !== current) return;
      if (result.error) throw Error(result.error);
      const counts = result.counts || {};
      const risk = Boolean(counts.review || counts.deferred);
      if (result.items.length && (payload.skip_scraped || !risk)) reviewed = { payload, result };
      inspection.innerHTML = `<h3>检查结果 · ${result.total} 个视频</h3>${renderDecisions(result.items)}${risk ? `<p class="notice">${payload.skip_scraped ? '增量模式会保留待检查或暂缓的原文件。' : '先解决待检查或暂缓项，或恢复增量模式后重新检查。'}</p>` : ''}`;
      submit.disabled = !reviewed;
    } catch (err) {
      if (current === revision) error(err, e => { inspection.innerHTML = failure('路径检查失败', e, 'check-retry'); });
    } finally { if (current === revision) inspect.disabled = busy || !preset.value; }
  }
  async function confirm() {
    if (!reviewed || busy) return;
    const { payload, result } = reviewed;
    const accepted = await openDialog('确认整理扫描', `${facts([['源路径', result.path], ['预设', presets.find(item => item.id === payload.preset_id)?.name], ['检查范围', `${result.total} 个视频`]])}<p>${payload.skip_scraped ? '将使用智能增量。已有有效资料会保留，待检查项会跳过。' : '将重新获取资料并根据预设的冲突策略整理。'}</p>`, [['提交扫描', 'submit']]);
    if (accepted !== 'submit' || signal.aborted || reviewed?.payload !== payload) return;
    busy = true;
    submit.disabled = inspect.disabled = true;
    setupStatus.textContent = '正在提交扫描…';
    try {
      const response = await request('/api/tasks', payload);
      if (signal.aborted) return;
      const message = response.stopping ? '原扫描正在退出，暂未创建新任务。' : response.reused ? '同范围已有扫描，已打开原任务。' : '已提交扫描，可在任务中查看进度。';
      history.pushState({ submission: message }, '', `#${taskRoute('task', response.tasks[0].id)}`);
      window.dispatchEvent(new HashChangeEvent('hashchange'));
    } catch (err) {
      error(err, e => { setupStatus.textContent = e.message; });
    } finally {
      busy = false;
      submit.disabled = !reviewed;
      inspect.disabled = !preset.value;
    }
  }
  function choosePath(value) {
    path.value = value;
    files.value = '';
    invalidate();
    path.focus();
  }
  async function browse() {
    browseButton.disabled = true;
    try {
      if (runtime.docker) {
        let directory = '/';
        while (!signal.aborted) {
          const data = await request(`/api/path/browse?${new URLSearchParams({ path: directory })}`);
          if (signal.aborted) break;
          const entries = data.entries.map((entry, index) => `<li><button value="${index}">${entry.kind === 'directory' ? '▸ ' : ''}${esc(entry.name)}${entry.scraped ? ' · 已有资料' : ''}</button></li>`).join('');
          const choice = await openDialog('浏览服务器路径', `<code>${esc(data.path)}</code><ul class="browse-list">${data.parent !== null ? '<li><button value="parent">上一级</button></li>' : ''}${entries}</ul>`, [['选择此目录', 'directory']]);
          if (choice === 'directory') { choosePath(data.path); break; }
          if (choice === 'parent') { directory = data.parent; continue; }
          if (!/^\d+$/.test(choice)) break;
          const entry = data.entries[Number(choice)];
          if (entry.kind === 'file') { choosePath(entry.path); break; }
          directory = entry.path;
        }
      } else {
        const kind = await openDialog('本机文件选择', '<p>选择窗口会在运行 JavSP WEB 的电脑上打开。</p>', [['目录', 'directory'], ['视频文件', 'file']]);
        if (!signal.aborted && (kind === 'directory' || kind === 'file')) {
          const data = await request('/api/path/select', { kind });
          if (data.path && !signal.aborted) choosePath(data.path);
        }
      }
    } catch (err) {
      error(err, e => { setupStatus.textContent = e.message; });
    } finally { browseButton.disabled = false; }
  }
  form.addEventListener('input', invalidate);
  form.addEventListener('change', event => { if (event.target === preset) presetPreview(); });
  form.addEventListener('submit', event => { event.preventDefault(); if (!busy && !inspect.disabled) checkPath(); });
  form.addEventListener('click', event => {
    const key = event.target.dataset.action;
    if (key === 'browse') browse();
    else if (key === 'retry-setup') loadSetup();
    else if (key === 'review-submit') confirm();
    else if (key === 'check-retry') checkPath();
  });
  loadSetup();
}
