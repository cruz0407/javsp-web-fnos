const escapeMap = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };
export const esc = value => String(value ?? '').replace(/[&<>"']/g, character => escapeMap[character]);
export const list = value => Array.isArray(value) ? value : (value ? [value] : []);
export const leaf = value => String(value || '').split(/[\\/]/).filter(Boolean).at(-1) || '';
export const nav = (route, label, cls = 'button') => `<a class="${cls}" href="#${route}">${label}</a>`;
export const action = (label, id, cls = '', disabled = false) =>
  `<button type="button" data-action="${id}" class="${cls}"${disabled ? ' disabled' : ''}>${label}</button>`;
export const heading = (title, text, extra = '') =>
  `<section class="page-header"><div><h1>${title}</h1><p>${text}</p></div>${extra}</section>`;

export class ApiError extends Error {
  constructor(status, detail) {
    super(detail);
    this.status = status;
  }
}

export async function api(path, { data, signal } = {}) {
  let response;
  try {
    response = await fetch(path, { signal, credentials: 'same-origin', ...(data === undefined ? {} : {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data),
    }) });
  } catch (error) {
    if (signal?.aborted) throw error;
    throw new ApiError(0, '无法连接服务，请检查网络后重试。');
  }
  const payload = await response.json().catch(() => null);
  if (response.ok && payload !== null) return payload;
  const detail = payload?.detail;
  const message = Array.isArray(detail) ? detail.map(item => item.msg).join('；') : detail;
  throw new ApiError(response.status, message || `服务返回 ${response.status}，请稍后重试。`);
}

export const state = (title, detail, { kind = 'empty', control = '' } = {}) =>
  `<section class="state state-${kind}" ${kind === 'error' ? 'role="alert"' : 'role="status"'}><span class="state-icon" aria-hidden="true">${({ empty: '▦', error: '!', pending: '◌', offline: '◈' })[kind]}</span><h2>${title}</h2><p>${detail}</p>${control}</section>`;
export const failure = (title, error, id = 'retry') =>
  state(title, esc(error.message), { kind: 'error', control: action('重试', id) });
export const skeleton = () => `<p class="sr-only" role="status">正在加载影片…</p><div class="poster-grid" aria-hidden="true">${'<i class="skeleton"></i>'.repeat(6)}</div>`;
export const chips = items => items.map(item => `<span class="chip">${esc(item)}</span>`).join('');
export const facts = items => `<dl class="facts">${items.map(([label, value]) => `<div><dt>${label}</dt><dd>${esc(value || '未记录')}</dd></div>`).join('')}</dl>`;
export const taskUrl = id => `/api/tasks/${encodeURIComponent(id)}`;
export const taskRoute = (page, id) => `${page}/${encodeURIComponent(id)}`;
export const artworkUrl = (task, kind, index, thumbnail = false) => `${taskUrl(task.id)}/${kind}/${index}?${new URLSearchParams({ v: task.updated_at || task.finished_at || '', ...(thumbnail ? { thumbnail: 'true' } : {}) })}`;
export const filmMetadata = task => task.progress?.metadata || {};
export const taskTitle = task => filmMetadata(task).title || task.title || task.name || task.file_name || '未命名影片';
export const taskState = task => ({ queued: '排队中', running: '处理中', succeeded: '已完成', failed: '失败', cancelled: '已取消' })[task.status] || '未记录';
export const activeTask = task => task.status === 'queued' || task.status === 'running' || task.image_retry_running;

export function wireArtwork(container) {
  for (const image of container.querySelectorAll('img[data-artwork]')) {
    const fallback = () => { image.hidden = true; image.nextElementSibling.hidden = false; };
    image.addEventListener('error', fallback, { once: true });
    if (image.complete && !image.naturalWidth) fallback();
  }
}

export function poster(task, thumbnail = false) {
  const code = esc(filmMetadata(task).dvdid);
  return `<div class="poster-image">${task.cover_count ? `<img data-artwork src="${esc(artworkUrl(task, 'cover', 0, thumbnail))}" alt=""${thumbnail ? ' loading="lazy"' : ''}>` : ''}<div class="poster-placeholder"${task.cover_count ? ' hidden' : ''}><span aria-hidden="true">▧</span>暂无封面</div>${code ? `<span class="poster-number">${code}</span>` : ''}</div>`;
}

export function openDialog(title, content, actions = []) {
  const dialog = document.querySelector('#dialog');
  if (dialog.open) dialog.close();
  dialog.innerHTML = `<form method="dialog" class="dialog-form"><h2 id="dialog-title">${title}</h2>${content}<div class="actions"><button value="cancel">${actions.length ? '取消' : '关闭'}</button>${actions.map(([label, value]) => `<button class="primary" value="${value}">${label}</button>`).join('')}</div></form>`;
  dialog.returnValue = '';
  dialog.showModal();
  return new Promise(resolve => dialog.addEventListener('close', () => resolve(dialog.returnValue), { once: true }));
}

export function httpLink(value) {
  try {
    const url = new URL(value);
    return ['http:', 'https:'].includes(url.protocol) && !url.username && !url.password ? url.href : '';
  } catch { return ''; }
}

export function syncDescription(payload) {
  if (payload.syncing) return '全库同步正在执行。';
  if (payload.auto_sync_pending) return '新刮削结果等待合并同步。';
  const run = payload.last_run;
  if (!run) return '暂无全库同步记录。';
  if (run.error) return `上次全库同步失败：${run.error}`;
  return `${run.dry_run ? '上次试运行' : '上次全库同步'} · 更新 ${run.updated ?? 0} · 跳过 ${run.skipped ?? 0} · 失败 ${run.failed ?? 0}`;
}
