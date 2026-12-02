import { action, chips, esc, failure, filmMetadata, heading, list, nav, poster, skeleton, state, taskRoute, taskTitle, wireArtwork } from './ui.mjs';

const pageSize = 12;
const groupSize = 120;
const initial = () => ({ query: '', sort: 'created_at:desc', groupBy: '', group: undefined, offset: 0 });
let filters = initial();
export function resetLibrary() { filters = initial(); }

const sorts = [['created_at:desc', '最近入库'], ['created_at:asc', '最早入库'], ['publish_date:desc', '发行日期 · 最新'], ['publish_date:asc', '发行日期 · 最早']];
const groups = [['', '全部影片'], ['actress', '演员'], ['year', '发行年份'], ['producer', '厂商'], ['library', '媒体库']];
const options = (entries, selected) => entries.map(([key, name]) => `<option value="${esc(key)}"${selected === key ? ' selected' : ''}>${esc(name)}</option>`).join('');

function filmCard(task) {
  const metadata = filmMetadata(task);
  const title = esc(taskTitle(task));
  const labels = [...list(metadata.actress), ...list(metadata.tags || metadata.genre)].slice(0, 3);
  return `<article class="poster-card"><a href="#${taskRoute('film', task.id)}" aria-label="${title}${metadata.dvdid ? ` · ${esc(metadata.dvdid)}` : ''}">${poster(task, true)}<div class="poster-caption"><h2>${title}</h2><p>${esc(labels.join(' · ') || metadata.publish_date?.slice(0, 4) || '资料待补充')}</p></div></a></article>`;
}

export function library(context) {
  const { outlet, request, error, signal } = context;
  outlet.innerHTML = heading('影片库', '浏览馆藏、查找影片与整理记录。', nav('organize', '＋ 整理影片', 'button primary')) + `
    <form id="library-filters" class="panel library-filters">
      <div class="search-field"><label for="film-query">搜索影片</label><div class="input-actions"><input id="film-query" name="query" type="search" placeholder="番号、标题、演员或路径" value="${esc(filters.query)}"><button type="submit">搜索</button></div></div>
      <label><span id="sort-label">排序</span><select name="sort" aria-labelledby="sort-label">${options(sorts, filters.sort)}</select></label>
      <label><span id="group-label">分组</span><select name="groupBy" aria-labelledby="group-label">${options(groups, filters.groupBy)}</select></label>
      <label${filters.groupBy ? '' : ' hidden'}><span id="group-value-label">分组值</span><select name="group" aria-labelledby="group-value-label"></select></label>
      <div id="group-status" class="group-status" hidden></div>
    </form><div id="library-results"></div>`;
  const form = outlet.querySelector('#library-filters');
  const group = form.elements.group;
  const groupStatus = outlet.querySelector('#group-status');
  const results = outlet.querySelector('#library-results');
  let groupRevision = 0;
  let resultRevision = 0;
  let groupEntries = [];
  let groupOffset = 0;
  let groupTotal = 0;

  async function loadGroups(append = false) {
    const revision = ++groupRevision;
    group.parentElement.hidden = !filters.groupBy;
    groupStatus.hidden = true;
    if (!filters.groupBy) return;
    group.disabled = true;
    if (!append) {
      groupEntries = [];
      groupOffset = 0;
      groupTotal = 0;
      group.innerHTML = '<option>正在加载…</option>';
    }
    try {
      const params = new URLSearchParams({ by: filters.groupBy, limit: groupSize, offset: groupOffset });
      const data = await request(`/api/tasks/overview-groups?${params}`);
      if (signal.aborted || revision !== groupRevision) return;
      groupEntries.push(...data.groups.map(item => [`g:${item.key}`, `${item.name}（${item.count}）`]));
      groupOffset = data.offset + data.groups.length;
      groupTotal = data.total;
      // Preserve a chosen group after returning from detail, even if it was on a later group page.
      const selected = filters.group === undefined ? '' : `g:${filters.group}`;
      const entries = [['', '全部'], ...groupEntries];
      if (selected && !entries.some(([key]) => key === selected)) entries.push([selected, filters.group || '未分类']);
      group.innerHTML = options(entries, selected);
      group.disabled = false;
      const more = groupOffset < groupTotal;
      groupStatus.hidden = !more;
      groupStatus.innerHTML = more ? action('加载更多分组', 'more-groups') : '';
    } catch (err) {
      if (revision !== groupRevision) return;
      error(err, () => {
        groupStatus.hidden = false;
        groupStatus.innerHTML = `<p role="alert">${esc(err.message)} ${action('重试分组', append ? 'more-groups' : 'retry-groups')}</p>`;
      });
    }
  }

  async function load(focus = false) {
    const revision = ++resultRevision;
    results.innerHTML = skeleton();
    results.setAttribute('aria-busy', 'true');
    const [sort, direction] = filters.sort.split(':');
    const params = new URLSearchParams({ view: 'overview', limit: pageSize, offset: filters.offset, sort, direction });
    if (filters.query) params.set('query', filters.query);
    if (filters.groupBy && filters.group !== undefined) {
      params.set('group_by', filters.groupBy);
      params.set('group', filters.group);
    }
    try {
      const { items, total, limit, offset, warnings = [] } = await request(`/api/tasks?${params}`);
      if (signal.aborted || revision !== resultRevision) return;
      filters.offset = offset;
      const alert = warnings.length ? `<div class="notice" role="status">部分媒体库未能读取。${chips(warnings.map(value => typeof value === 'string' ? value : value.error || value.message || value.name || '媒体连接失败'))} ${action('重试', 'retry')}</div>` : '';
      const filtered = filters.query || filters.group !== undefined;
      results.innerHTML = alert + (items.length ? `
        <div class="results-meta" tabindex="-1" role="status"><strong>${total}</strong> 部影片<span>${offset + 1}–${offset + items.length} 条</span></div>
        <div class="poster-grid">${items.map(filmCard).join('')}</div>
        ${total > limit ? `<nav class="pagination" aria-label="影片分页">${action('上一页', 'prev', '', offset === 0)}<span>第 ${Math.floor(offset / limit) + 1} / ${Math.ceil(total / limit)} 页</span>${action('下一页', 'next', '', offset + limit >= total)}</nav>` : ''}`
        : state(filtered ? '没有匹配的影片' : warnings.length ? '暂无可显示的影片' : '影片库为空', filtered ? '调整搜索词或分组后再试。' : '整理影片后，有资料的记录会出现在这里。', { control: filtered ? action('清除筛选', 'reset') : nav('organize', '前往整理') }));
      wireArtwork(results);
      if (focus) results.querySelector('.results-meta')?.focus();
    } catch (err) {
      if (revision === resultRevision) error(err, e => { results.innerHTML = failure('影片库加载失败', e); });
    } finally {
      if (revision === resultRevision) results.removeAttribute('aria-busy');
    }
  }

  form.addEventListener('submit', event => {
    event.preventDefault();
    filters.query = form.elements.query.value.trim();
    filters.offset = 0;
    load();
  });
  form.addEventListener('change', event => {
    const { name, value } = event.target;
    if (name === 'groupBy') {
      filters.groupBy = value;
      filters.group = undefined;
      loadGroups();
    } else if (name === 'group') filters.group = value ? value.slice(2) : undefined;
    else if (name === 'sort') filters.sort = value;
    else return;
    filters.offset = 0;
    load();
  });
  form.addEventListener('click', event => {
    const id = event.target.dataset.action;
    if (id === 'more-groups' || id === 'retry-groups') loadGroups(id === 'more-groups');
  });
  results.addEventListener('click', event => {
    const id = event.target.dataset.action;
    if (id === 'reset') { resetLibrary(); library(context); }
    else if (id === 'retry') load();
    else if (id === 'prev' || id === 'next') {
      filters.offset += id === 'prev' ? -pageSize : pageSize;
      load(true);
    }
  });
  loadGroups();
  load();
}
