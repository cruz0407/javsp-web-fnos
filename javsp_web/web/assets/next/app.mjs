import { api, esc, heading, failure, openDialog } from './ui.mjs';
import { library, resetLibrary } from './library.mjs';
import { film } from './film.mjs';
import { organize } from './organize.mjs';
import { waiting } from './waiting.mjs';

const outlet = document.querySelector('main');
const sidebar = document.querySelector('#sidebar');
const menu = document.querySelector('#menu-toggle');
const logout = document.querySelector('#logout');
const names = { library: '影片库', film: '影片详情', organize: '整理', task: '整理任务', discover: '发现', rankings: '排行榜', subscriptions: '订阅', 'image-search': '图搜' };
const narrow = matchMedia('(max-width: 1024px)');
let user;
let page;

function showMenu(open = false) {
  menu.hidden = !user || !narrow.matches;
  sidebar.hidden = !user || (narrow.matches && !open);
  menu.setAttribute('aria-expanded', String(Boolean(user && narrow.matches && open)));
}

menu.addEventListener('click', () => showMenu(sidebar.hidden));
narrow.addEventListener('change', () => showMenu());
document.addEventListener('keydown', event => {
  if (event.key === 'Escape' && menu.getAttribute('aria-expanded') === 'true') {
    showMenu();
    menu.focus();
  }
});
sidebar.addEventListener('click', event => {
  if (event.target.closest('[data-route]')) {
    showMenu();
    outlet.focus();
  }
});
document.querySelector('.skip').addEventListener('click', event => {
  event.preventDefault();
  outlet.focus();
});

function currentRoute() {
  const [name, rawId, rest] = location.hash.slice(1).split('/');
  if (rest !== undefined || !Object.hasOwn(names, name)) return ['library'];
  if (name !== 'film' && name !== 'task') return [name];
  try {
    const id = decodeURIComponent(rawId || '');
    if (id && !id.includes('/')) return [name, id];
  } catch { /* Invalid deep link. */ }
  return ['library'];
}

function startPage() {
  page?.abort();
  const controller = page = new AbortController();
  return {
    outlet,
    signal: controller.signal,
    request: (url, data) => api(url, { data, signal: controller.signal }),
    error(error, render) {
      if (controller.signal.aborted) return;
      if (error.status === 401) signIn();
      else render(error);
    },
  };
}

function account(value) {
  user = value;
  logout.hidden = !user;
  document.querySelector('#account').textContent = user?.username || '';
  document.body.classList.toggle('authenticated', Boolean(user));
  showMenu();
}

function signIn() {
  startPage();
  const dialog = document.querySelector('#dialog');
  if (dialog.open) dialog.close();
  account(null);
  resetLibrary();
  document.title = '登录 · JavSP WEB';
  outlet.removeAttribute('aria-busy');
  outlet.innerHTML = `<section class="login-card"><img src="/assets/javsp-logo.png" alt=""><h1>登录 JavSP WEB</h1><p>使用现有账号进入新版。</p><form><label>用户名<input name="username" autocomplete="username" required></label><label>密码<input name="password" type="password" autocomplete="current-password" required></label><button class="primary" type="submit">登录</button><p role="alert" class="error-text"></p></form></section>`;
  const form = outlet.querySelector('form');
  form.addEventListener('submit', async event => {
    event.preventDefault();
    const button = form.querySelector('button');
    const errorText = form.querySelector('[role="alert"]');
    button.disabled = true;
    errorText.textContent = '';
    try {
      account(await api('/api/auth/login', { data: { username: form.username.value.trim(), password: form.password.value } }));
      render();
    } catch (error) {
      errorText.textContent = error.message;
    } finally {
      button.disabled = false;
    }
  });
}

function render() {
  if (!user) return;
  const [name, id] = currentRoute();
  const context = startPage();
  const selected = name === 'film' ? 'library' : name === 'task' ? 'organize' : name;
  for (const link of sidebar.querySelectorAll('[data-route]')) {
    if (link.dataset.route === selected) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  }
  document.title = `${names[name]} · JavSP WEB`;
  showMenu();
  window.scrollTo(0, 0);
  if (name === 'library') library(context);
  else if (name === 'film') film(context, id);
  else if (name === 'organize' || name === 'task') organize(context, id);
  else waiting(context, name);
}

async function connect() {
  try {
    account(await api('/api/auth/me'));
    outlet.removeAttribute('aria-busy');
    render();
  } catch (error) {
    if (error.status === 401) { signIn(); return; }
    outlet.removeAttribute('aria-busy');
    outlet.innerHTML = heading('JavSP WEB', '连接本机服务') + failure('连接失败', error);
    outlet.querySelector('[data-action="retry"]').onclick = connect;
  }
}

logout.addEventListener('click', async () => {
  logout.disabled = true;
  try {
    await api('/api/auth/logout', { data: {} });
    signIn();
  } catch (error) {
    openDialog('退出失败', `<p>${esc(error.message)}</p>`);
  } finally { logout.disabled = false; }
});

window.addEventListener('hashchange', () => {
  render();
  if (user) outlet.focus({ preventScroll: true });
});
connect();
