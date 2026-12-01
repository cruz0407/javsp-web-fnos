const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { test } = require('node:test');

const root = path.resolve(__dirname, '..');
const read = file => fs.readFileSync(path.join(root, file), 'utf8');
const app = () => read('javsp_web/web/assets/app.js');
const html = () => read('javsp_web/web/index.html');

function slice(source, start, end) {
  const from = source.indexOf(start);
  const to = source.indexOf(end, from + start.length);
  assert.ok(from >= 0, `missing slice start: ${start}`);
  assert.ok(to > from, `missing slice end: ${end}`);
  return source.slice(from, to);
}

const STILLS_START = '// --- Stills viewer (regressions: tests/test_film_detail_ux.cjs) ---';
const STILLS_END = '// --- end stills viewer ---';

/* A tiny DOM: only what the viewer module touches, with real event dispatch. */
function viewer({ total = 3, taskId = 'task 1' } = {}) {
  const focused = [];
  const state = { activeElement: null };
  const make = (name, selector = '') => ({
    name, selector, listeners: {}, attrs: {}, dataset: {}, children: {}, hidden: false, disabled: false,
    textContent: '', src: '', alt: '', open: false, isConnected: true, className: '',
    addEventListener(type, listener) { (this.listeners[type] ||= []).push(listener); },
    dispatch(type, extra = {}) {
      const event = Object.assign({
        type, target: this, defaultPrevented: false,
        preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.propagationStopped = true; },
      }, extra);
      (this.listeners[type] || []).forEach(listener => listener(event));
      return event;
    },
    getAttribute(name) { return name in this.attrs ? this.attrs[name] : null; },
    setAttribute(name, value) { this.attrs[name] = String(value); if (name === 'src') this.src = String(value); },
    removeAttribute(name) { delete this.attrs[name]; if (name === 'src') this.src = ''; },
    closest(selector) { return this.selector === selector ? this : null; },
    focus() { state.activeElement = this; focused.push(this.name); },
    querySelector(selector) { return this.children[selector] || null; },
    showModal() { this.open = true; },
    close() { this.open = false; this.dispatch('close'); },
  });
  const dialog = make('dialog');
  const image = make('image', '.stills-image');
  const error = make('error', '[data-stills-error]');
  const counter = make('counter', '[data-stills-counter]');
  const prev = make('prev', '[data-stills-prev]');
  const next = make('next', '[data-stills-next]');
  const closeButton = make('close', '[data-stills-close]');
  error.hidden = true;
  prev.disabled = true;
  next.disabled = true;
  dialog.children = {
    '.stills-image': image, '[data-stills-error]': error, '[data-stills-counter]': counter,
    '[data-stills-prev]': prev, '[data-stills-next]': next, '[data-stills-close]': closeButton,
  };
  const opener = make('opener');
  const context = vm.createContext({
    document: { querySelector: selector => selector === '#stills-dialog' ? dialog : null },
    encodeURIComponent,
  });
  window_context(context);
  const module = () => context.window.JavspStills;
  const load = () => vm.runInContext(slice(app(), STILLS_START, STILLS_END), context);
  const open = (index = 0, options = {}) => module().open(Object.assign({ taskId, index, total, version: 'v1', opener }, options));
  return { context, state, focused, dialog, image, error, counter, prev, next, closeButton, opener, module, load, open };
}

function window_context(context) {
  context.window = context;
}

test('still thumbnails are labelled buttons that carry their own viewer coordinates', () => {
  const source = app();
  const context = vm.createContext({
    escapeHtml: value => String(value ?? '').replace(/[&<>"']/g, character => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[character])),
    encodeURIComponent,
  });
  window_context(context);
  vm.runInContext(slice(source, 'function fanartGridMarkup(', 'async function openTaskDetail('), context);
  const markup = context.fanartGridMarkup(
    { id: 'a/b', fanart_count: 2, updated_at: '2026-10-22T10:00:00' },
    { fanart_total: 5, fanart_results: { 1: { status: 'duplicate' }, 2: { status: 'completed' }, 3: { status: 'downloading' } }, fanart_failures: [4] },
  );
  assert.match(markup, /<button type="button" class="detail-fanart" data-fanart-open="0" data-fanart-task="a\/b" data-fanart-total="2"/);
  assert.match(markup, /aria-label="放大查看剧照 1，共 2 张"/);
  assert.match(markup, /src="\/api\/tasks\/a%2Fb\/fanart\/1\?v=2026-10-22T10%3A00%3A00" loading="lazy" alt=""/);
  assert.match(markup, /剧照 1 重复跳过/);
  assert.match(markup, /剧照 2 已保存/);
  assert.match(markup, /剧照 3 原因未知/);
  assert.match(markup, /剧照 5 原因未知/);
  const running = context.fanartGridMarkup({ id: 'x', image_retry_running: true }, {
    fanart_total: 2, fanart_results: { 1: { status: 'downloading' } },
  });
  assert.match(running, /剧照 1 正在下载/);
  assert.match(running, /剧照 2 待处理/);
  assert.match(markup, /剧照 4 下载失败/);
  assert.equal((markup.match(/data-fanart-open=/g) || []).length, 2, 'only downloaded stills open the viewer');
  assert.equal(context.fanartGridMarkup({ id: 'x', fanart_count: 0 }, { fanart_total: 0 }), '<p class="muted">暂无剧照</p>');
});

test('still progress excludes explicit duplicates across scrape and retry states', () => {
  const source = app();
  const context = vm.createContext({});
  vm.runInContext(slice(source, 'function imageCountsMarkup(', 'function rememberLogScroll('), context);
  vm.runInContext(slice(source, 'function imageProgressSummary(', 'function syncTaskExpansion('), context);
  const film = require('../javsp_web/web/assets/film-detail.js');
  const duplicates = Object.fromEntries(Array.from({ length: 26 }, (_, index) => [index + 15, { status: 'duplicate' }]));
  const withFailures = { ...duplicates, 39: { status: 'failed' }, 40: { status: 'failed' } };
  const mixed = {
    fanart_total: 7,
    fanart_results: {
      1: { status: 'duplicate' }, 2: { status: 'completed' },
      3: { status: 'failed', error: '图片校验失败' }, 4: { status: 'downloading' },
      5: { status: 'duplicate' }, 6: { status: 'rolled_back' },
    },
  };
  const allExcluded = { fanart_total: 2, fanart_results: { 1: { status: 'duplicate' }, 2: { status: 'duplicate' } } };
  for (const state of [{ status: 'running' }, { status: 'succeeded', image_retry_running: true }, { status: 'succeeded' }]) {
    for (const [images, done, ratio] of [
      [mixed, 1, '1/5'], [allExcluded, 0, '0/0'], [{ fanart_total: 3 }, 1, '1/3'],
      [{ fanart_total: 40, fanart_results: duplicates }, 14, '14/14'],
      [{ fanart_total: 40, fanart_results: withFailures }, 14, '14/16'],
    ]) {
      const task = { ...state, fanart_count: done, progress: { images } };
      const counts = context.imageCountsMarkup(task, images);
      const markup = film.render(task, { images: counts, fanartProgress: context.fanartProgress(images, done) });
      assert.ok(markup.includes(`影片剧照 <span>${ratio}</span>`));
      assert.ok(markup.includes(`剧照 ${ratio}（`));
      assert.ok(context.imageProgressSummary(task).endsWith(`剧照 ${ratio}`));
    }
  }
});

test('a still opens the viewer with its own count, then steps without leaving the range', () => {
  const v = viewer({ total: 3 }); v.load();
  assert.equal(v.module().isOpen(), false);
  assert.equal(v.open(1), true);
  assert.equal(v.dialog.open, true);
  assert.equal(v.image.src, '/api/tasks/task%201/fanart/1?v=v1');
  assert.equal(v.image.alt, '剧照 2');
  assert.equal(v.counter.textContent, '2 / 3');
  assert.equal(v.prev.disabled, false);
  assert.equal(v.next.disabled, false);
  assert.equal(v.state.activeElement, v.closeButton, 'focus moves into the viewer');

  v.open(0);
  assert.equal(v.prev.disabled, true);
  assert.equal(v.module().step(-1), false, 'first still cannot step backwards');
  assert.equal(v.image.src, '/api/tasks/task%201/fanart/0?v=v1');
  v.module().step(1); v.module().step(1);
  assert.equal(v.image.src, '/api/tasks/task%201/fanart/2?v=v1');
  assert.equal(v.next.disabled, true);
  assert.equal(v.module().step(1), false, 'last still cannot step forwards');
  assert.equal(v.counter.textContent, '3 / 3');
});

test('out of range requests and empty galleries never open the viewer', () => {
  const v = viewer({ total: 2 }); v.load();
  assert.equal(v.open(9), true);
  assert.equal(v.image.src, '/api/tasks/task%201/fanart/1?v=v1', 'index is clamped to the last still');
  v.module().close();
  assert.equal(v.module().open({ taskId: '', index: 0, total: 2 }), false);
  assert.equal(v.module().open({ taskId: 'task 1', index: 0, total: 0 }), false);
  assert.equal(v.dialog.open, false);
});

test('arrow keys step the viewer and Escape closes only the viewer', () => {
  const v = viewer({ total: 3 }); v.load();
  const closed = v.dialog.dispatch('keydown', { key: 'Escape' });
  assert.equal(closed.defaultPrevented, false, 'a closed viewer must not swallow Escape');
  v.open(0);
  const right = v.dialog.dispatch('keydown', { key: 'ArrowRight' });
  assert.equal(right.defaultPrevented, true);
  assert.equal(v.image.src, '/api/tasks/task%201/fanart/1?v=v1');
  v.dialog.dispatch('keydown', { key: 'ArrowLeft' });
  assert.equal(v.image.src, '/api/tasks/task%201/fanart/0?v=v1');
  const escape = v.dialog.dispatch('keydown', { key: 'Escape' });
  assert.equal(escape.defaultPrevented, true);
  assert.equal(escape.propagationStopped, true, 'Escape must not reach the film detail dialog');
  assert.equal(v.dialog.open, false);
  assert.equal(v.module().isOpen(), false);
});

test('closing the viewer restores focus and drops the full size image', () => {
  const v = viewer({ total: 3 }); v.load();
  v.open(2);
  assert.equal(v.image.getAttribute('src'), '/api/tasks/task%201/fanart/2?v=v1');
  v.module().close();
  assert.equal(v.dialog.open, false);
  assert.equal(v.image.getAttribute('src'), null, 'stale still images are cleared');
  assert.equal(v.image.alt, '');
  assert.equal(v.state.activeElement, v.opener);
  assert.equal(v.prev.disabled, true);
  assert.equal(v.next.disabled, true);

  v.open(0);
  v.opener.isConnected = false;
  v.module().close();
  assert.equal(v.state.activeElement, v.closeButton, 'a detached thumbnail cannot take focus back');
});

test('a failing still shows a message instead of a broken frame', () => {
  const v = viewer({ total: 2 }); v.load();
  v.open(0);
  assert.equal(v.error.hidden, true);
  v.dialog.dispatch('error', { target: v.image });
  assert.equal(v.error.hidden, false);
  v.module().step(1);
  assert.equal(v.error.hidden, true, 'stepping to another still clears the error state');
});

test('switching tasks and closing the film detail tear the viewer down', () => {
  const source = app();
  const openDetail = slice(source, 'async function openTaskDetail(', 'function artworkEditor(');
  const switchLine = openDetail.slice(0, openDetail.indexOf('state.detailTask = task'));
  assert.match(switchLine, /window\.JavspStills\?\.close\(\{ restoreFocus: false \}\)/, 'a new task must not keep the previous stills');
  const detailClose = source.slice(source.indexOf("$('#task-detail-dialog')?.addEventListener('close'"));
  assert.match(detailClose, /window\.JavspStills\?\.close\(\{ restoreFocus: false \}\);/);
  const document = html();
  const viewer = slice(document, '<dialog id="stills-dialog"', '<dialog id="metadata-refresh-dialog"');
  for (const hook of ['aria-labelledby="stills-title"', 'class="stills-image"', 'data-stills-counter',
    'data-stills-prev aria-label="上一张剧照"', 'data-stills-next aria-label="下一张剧照"',
    'data-stills-close aria-label="关闭剧照查看"', 'data-stills-error role="alert"']) {
    assert.ok(viewer.includes(hook), `stills viewer is missing ${hook}`);
  }
});

test('the film detail keeps exactly one close control, inside the header', () => {
  const document = html();
  const detail = slice(document, '<dialog id="task-detail-dialog"', '<dialog id="metadata-refresh-dialog"');
  assert.equal((detail.match(/data-dialog-close/g) || []).length, 1, 'only one close affordance');
  const navigation = slice(detail, '<nav class="film-navigation"', '</nav>');
  assert.match(slice(detail, '<div class="panel-heading">', '<nav class="film-navigation"'), /class="icon-button" data-dialog-close aria-label="关闭影片详情"/, 'the close control is in the header');
  assert.doesNotMatch(navigation, /data-dialog-close/, 'section navigation contains no duplicate close control');
  const openDetail = slice(app(), 'async function openTaskDetail(', 'function artworkEditor(');
  assert.doesNotMatch(openDetail, /\.film-navigation'\)\.hidden/, 'scan tasks keep the single close entry');
  assert.match(openDetail, /\.film-navigation \[data-detail-section\]'\)\.forEach\(/, 'only the section buttons hide for scans');
});

test('privacy mode keeps the enlarged stills masked', () => {
  const cinema = read('javsp_web/web/assets/cinema.css');
  assert.match(cinema, /html\[data-privacy-mode="1"\][^{]*\.stills-image\s*\{[^}]*blur\(/);
});
