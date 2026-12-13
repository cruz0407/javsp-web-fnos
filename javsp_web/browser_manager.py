"""One visible, task-scoped browser; shares the desktop lease with Google search."""
import hashlib
import json
import os
import re
import secrets
import shutil
import socket
import subprocess
import sys
import threading
import time
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import urlsplit

from .discovery import is_challenge_page
from .entry_tls import internal_scheme

X_SOCKET_DIR = '/tmp/.X11-unix'
X_LOCK_DIR = '/tmp'
CONTROL_SOCKET = '/tmp/javsp-xdesktop.sock'


LOGIN_PATHS = frozenset(('/login', '/signin', '/sign_in', '/users/sign_in', '/doc/driver-verify', '/pay', '/subscribe'))
_VOID_TAGS = frozenset(('area', 'base', 'br', 'col', 'embed', 'hr', 'img', 'input', 'link', 'meta',
                        'param', 'source', 'track', 'wbr'))
_SKIP_TAGS = frozenset(('script', 'style', 'template', 'noscript'))


def _hidden_by_declaration(attributes):
    """Hiding that the static markup already states; CSS classes need a live DOM."""
    if 'hidden' in attributes or 'inert' in attributes:
        return True
    if attributes.get('aria-hidden', '').strip().lower() == 'true':
        return True
    style = re.sub(r'\s+', '', attributes.get('style', '').lower())
    if any(token in style for token in ('display:none', 'visibility:hidden', 'visibility:collapse')):
        return True
    if re.search(r'(?:^|;)opacity:0(?:;|$)', style):
        return True
    zero = lambda name: re.search(r'(?:^|;)' + name + r':0(?:px|em|rem|%)?(?:;|$)', style)
    return bool(zero('width') and zero('height'))


class _PasswordProbe(HTMLParser):
    """Find password inputs that the markup does not already hide.

    Template/script/noscript contents are not rendered by a browser and hidden
    ancestors or inline hiding make a field unreachable for a human.
    """
    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.found = False
        self._skip_depth = 0
        self._stack = []

    def handle_starttag(self, tag, attrs):
        if tag in _SKIP_TAGS:
            self._skip_depth += 1
            return
        if self._skip_depth:
            return
        attributes = {name.lower(): (value or '') for name, value in attrs}
        hidden = bool(self._stack and self._stack[-1][1]) or _hidden_by_declaration(attributes)
        if tag == 'input' and not hidden and attributes.get('type', '').strip().lower() == 'password':
            self.found = True
        if tag not in _VOID_TAGS:
            self._stack.append((tag, hidden))

    def handle_endtag(self, tag):
        if tag in _SKIP_TAGS:
            self._skip_depth = max(0, self._skip_depth - 1)
            return
        if self._skip_depth:
            return
        for index in range(len(self._stack) - 1, -1, -1):
            if self._stack[index][0] == tag:
                del self._stack[index:]
                break


def _html_password_field(html):
    probe = _PasswordProbe()
    try:
        probe.feed(html)
        probe.close()
    except Exception:
        return False
    return probe.found


_PASSWORD_PROBE_JS = r"""
return (() => {
  const shown = (el, view) => {
    if (!el || el.disabled || el.readOnly) return false;
    if (el.closest('[hidden],[inert],[aria-hidden="true"]')) return false;
    const style = view.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse'
        || parseFloat(style.opacity) === 0) return false;
    if (el.getClientRects().length === 0) return false;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 1 || rect.height <= 1) return false;
    if (rect.bottom <= 0 || rect.right <= 0 || rect.top >= view.innerHeight || rect.left >= view.innerWidth) return false;
    for (let node = el.parentElement; node; node = node.parentElement) {
      const parent = view.getComputedStyle(node);
      if (parseFloat(parent.opacity) === 0 || parent.contentVisibility === 'hidden') return false;
    }
    return true;
  };
  const walk = (doc) => {
    const view = doc.defaultView;
    if (!view) return false;
    for (const el of doc.querySelectorAll('input[type="password" i]')) {
      if (shown(el, view)) return true;
    }
    for (const frame of doc.querySelectorAll('iframe, frame')) {
      if (frame.getClientRects().length === 0) continue;
      const style = view.getComputedStyle(frame);
      if (style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse') continue;
      let inner = null;
      try { inner = frame.contentDocument; } catch (error) { inner = null; }
      if (inner && walk(inner)) return true;
    }
    return false;
  };
  return walk(document);
})()
"""


def has_visible_password(driver):
    """True only when the rendered page shows an editable password field.

    The saved HTML may contain a closed login modal (JavDB keeps its auth form
    in ``.modal`` with ``display:none``), so interaction must be judged from
    layout in the current window, including same-origin iframes, not from the
    markup alone.
    """
    return bool(driver.execute_script(_PASSWORD_PROBE_JS))


# A Cloudflare interstitial can finish on its own ("Performing security
# verification"), but it can also stay on a spinner with no control to click.
# Waiting for a human must not be the default for the second case: keep natural
# loading for a bounded window, then report a stalled page so the caller can
# retry or skip and the desktop is released for another source.
SPINNER_STILL_AFTER = 12.0   # unchanged spinner after ``load`` -> stalled
SPINNER_MAX_WAIT = 30.0      # hard cap even while the challenge keeps moving
EMPTY_STALL_AFTER = 6.0      # no page_source at all for this long -> stalled
READ_FAILURE_GRACE = 4.0     # transient Selenium read during navigation
_CHALLENGE_TEXT = re.compile(
    r'performing security verification|checking your browser|verifying you are human'
    r'|enable javascript and cookies to continue|just a moment'
    r'|请稍候|正在验证|人机验证',
    re.IGNORECASE,
)


_PAGE_STATE_JS = r"""
return (() => {
  const view = document.defaultView;
  if (!view) return null;
  const visible = (el) => {
    if (!el || el.disabled || el.readOnly) return false;
    if (el.closest('[hidden],[inert],[aria-hidden="true"]')) return false;
    const style = view.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse'
        || parseFloat(style.opacity) === 0) return false;
    if (el.getClientRects().length === 0) return false;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 1 || rect.height <= 1) return false;
    return rect.bottom > 0 && rect.right > 0 && rect.top < view.innerHeight && rect.left < view.innerWidth;
  };
  const controls = [];
  // Links and the Cloudflare footer are not a verification control. A real
  // checkbox/button/password/captcha frame is what a human can operate.
  const selector = 'input:not([type="hidden"]),button,select,textarea,[role="button"],[role="checkbox"],.cf-turnstile,iframe';
  for (const el of document.querySelectorAll(selector)) {
    if (el.tagName === 'IFRAME') {
      const src = (el.src || '') + ' ' + (el.title || '');
      if (!/challenge|captcha|turnstile|verify/i.test(src)) continue;
    }
    if (visible(el)) controls.push(el.tagName.toLowerCase());
  }
  let text = '';
  try { text = ((document.body && document.body.innerText) || '').replace(/\s+/g, ' ').trim(); }
  catch (error) { text = ''; }
  let resources = 0;
  try { resources = view.performance.getEntriesByType('resource').length; } catch (error) { resources = 0; }
  return {
    ready: document.readyState,
    url: String(location.href || ''),
    title: String(document.title || ''),
    text: text.slice(0, 2000),
    resources: resources,
    interactive: controls.length > 0,
    controls: controls.slice(0, 8)
  };
})()
"""


def _page_state(driver):
    """Compact rendered-page facts, or ``None`` when no live probe is available.

    Fake drivers used by tests have no ``execute_script``; they keep the
    conservative markup-only path.
    """
    if not callable(getattr(driver, 'execute_script', None)):
        return None
    try:
        state = driver.execute_script(_PAGE_STATE_JS)
    except Exception:
        return None
    return state if isinstance(state, dict) else None


class _PageWatch:
    """Separate natural loading, required interaction and a stalled page.

    A challenge page that keeps changing (resources or text) is still loading
    up to ``SPINNER_MAX_WAIT``. A static spinner with no visible control is
    reported as stalled after ``SPINNER_STILL_AFTER`` seconds.
    """

    def __init__(self):
        self.challenge_since = None
        self.empty_since = None
        self.signature = None
        self.changed_at = None
        self.read_error_since = None

    def read_failed(self, now):
        if self.read_error_since is None:
            self.read_error_since = now
        return now - self.read_error_since >= READ_FAILURE_GRACE

    def read_ok(self):
        self.read_error_since = None

    def observe(self, problem, state, now):
        """Return ``loading``, ``interactive``, ``stalled`` or ``empty-stalled``."""
        if state is not None:
            signature = (state.get('ready'), state.get('title'), state.get('text'),
                         state.get('resources'), bool(state.get('interactive')))
            if signature != self.signature:
                self.signature = signature
                self.changed_at = now
        if problem == 'login':
            self.challenge_since = self.empty_since = None
            return 'interactive'
        if problem == 'challenge':
            if self.challenge_since is None:
                self.challenge_since = now
            if state is None:
                return 'interactive'  # No live probe: do not declare it stalled.
            if state.get('interactive'):
                return 'interactive'
            if now - self.challenge_since > SPINNER_MAX_WAIT:
                return 'stalled'
            if state.get('ready') not in ('complete', 'interactive'):
                return 'loading'
            if self.changed_at is not None and now - self.changed_at < SPINNER_STILL_AFTER:
                return 'loading'
            if now - self.challenge_since < SPINNER_STILL_AFTER:
                return 'loading'
            return 'stalled'
        self.challenge_since = None
        if problem == 'empty':
            if state is not None and state.get('ready') not in ('complete', 'interactive'):
                return 'loading'
            if self.empty_since is None:
                self.empty_since = now
            return 'empty-stalled' if now - self.empty_since >= EMPTY_STALL_AFTER else 'loading'
        self.empty_since = None
        return 'interactive'  # An unknown problem keeps the conservative wait.


def _stalled_message(host, state):
    text = f"{state.get('title', '')} {state.get('text', '')}" if state else ''
    if _CHALLENGE_TEXT.search(text):
        return (f'{host} 的安全验证一直停在“Performing security verification”，页面没有可操作控件。'
                '已停止等待；可重试或跳过该来源。')
    return f'{host} 的页面长时间没有进展，也没有可操作控件。已停止等待；可重试或跳过该来源。'


def page_problem(url, html, login_visible=None):
    parts = urlsplit(url)
    path = parts.path.lower().rstrip('/')
    sample = html[:256_000].lower()
    if path in LOGIN_PATHS:
        return 'login'
    # One challenge definition for HTTP and browser paths: Cloudflare serves
    # localized titles ("请稍候…"), so title text alone cannot decide. The
    # Cloudflare block page carries no challenge markers, only this title.
    if is_challenge_page(html) or re.search(r'<title[^>]*>\s*attention required', sample):
        return 'challenge'
    if not html.strip() or parts.scheme not in ('http', 'https') or '<title>privacy error' in sample:
        return 'empty'
    if login_visible is not None:
        try:
            return 'login' if login_visible() else ''
        except Exception:
            return 'login'  # Unreadable DOM during navigation: keep waiting.
    return 'login' if _html_password_field(html) else ''


def _cookie_key(cookies):
    """Identify an authorization context without keeping the secret values."""
    digest = hashlib.sha256()
    for name in sorted(cookies):
        digest.update(name.encode('utf-8')); digest.update(b'\0')
        digest.update(str(cookies[name]).encode('utf-8')); digest.update(b'\0')
    return digest.digest()


def create_driver(proxy):
    if os.environ.get('JAVSP_GOOGLE_BROWSER_VNC') != '1':
        raise ValueError('人工验证需要容器的 Chromium/noVNC 远程浏览器环境')
    from selenium import webdriver
    from selenium.webdriver.chrome.options import Options
    from selenium.webdriver.chrome.service import Service
    binary = os.environ.get('JAVSP_GOOGLE_CHROMIUM') or shutil.which('chromium') or shutil.which('chromium-browser')
    driver_binary = os.environ.get('JAVSP_GOOGLE_CHROMEDRIVER') or shutil.which('chromedriver') or shutil.which('chromium-driver')
    if not binary or not driver_binary:
        raise ValueError('人工验证浏览器组件不可用，请更新应用容器')
    options = Options(); options.binary_location = binary
    for argument in ('--no-sandbox', '--disable-dev-shm-usage', '--no-first-run', '--no-default-browser-check', '--window-size=1440,900'):
        options.add_argument(argument)
    if proxy: options.add_argument('--proxy-server=' + proxy)
    driver = webdriver.Chrome(service=Service(executable_path=driver_binary), options=options)
    try:
        driver.set_page_load_timeout(15)
        driver.set_window_position(0, 0); driver.set_window_size(1440, 900)
        return driver
    except Exception:
        driver.quit()
        raise


class BrowserManager:
    def __init__(self, driver_factory=create_driver, desktop_lock=None):
        self.driver_factory = driver_factory
        self.desktop_lock = desktop_lock
        self.lock = threading.RLock()
        self.operation = threading.Lock()
        self.scopes = {}
        self.requests = {}
        self.jobs = {}
        self.driver = None
        self.owner = None
        self.lease = None
        self.idle_timer = None
        self.desktop_session = None

    def register_scope(self, scope, manual_timeout=180):
        self.close_scope(scope)
        token = secrets.token_urlsafe(32)
        duration = min(max(30, int(manual_timeout)), 300)
        with self.lock:
            now=time.monotonic()
            self.scopes[token] = {'scope':scope,'deadline':None,'expires':now+24*60*60,
                                  'manual_timeout':duration,'attempts':0,'max_attempts':2}
        port = int(os.environ.get('JAVSP_WEB_PORT', '8090'))
        return {'JAVSP_MANUAL_BROWSER_TOKEN': token,
                'JAVSP_MANUAL_BROWSER_URL': f'{internal_scheme()}://127.0.0.1:{port}/api/manual-browser/internal/fetch'}

    def _scope(self, token):
        with self.lock: value = self.scopes.get(token)
        if not value or value['expires'] < time.monotonic():
            raise ValueError('人工验证任务令牌已失效')
        return value['scope']

    def status(self):
        with self.lock:
            return [{key: item[key] for key in ('id', 'scope', 'host', 'status', 'expires_at')}
                    for item in self.requests.values() if not item['cancel'].is_set()]

    def browser_active(self, session_id):
        with self.lock:
            item = self.requests.get(session_id)
            return bool(item and item['status'] == 'waiting' and not item['cancel'].is_set()
                        and item['expires_at'] > time.time() and item['token'] in self.scopes
                        and item['id'] == self.desktop_session)

    def cancel(self, session_id):
        with self.lock:
            item = self.requests.get(session_id)
            if item: item['cancel'].set()
        if item: self._revoke_desktop(session_id)
        return bool(item)

    def _revoke_desktop(self, session_id=None):
        try:
            from .vnc_proxy import hub
            hub.revoke(session_id)
        except Exception:
            pass

    def _close_driver(self):
        if self.idle_timer: self.idle_timer.cancel(); self.idle_timer = None
        driver, self.driver = self.driver, None
        self.owner = None
        with self.lock: self.desktop_session = None
        try:
            if driver: driver.quit()
        except Exception: pass
        finally:
            if self.lease: self.lease.release(); self.lease = None

    def _expire_idle(self):
        if self.operation.acquire(blocking=False):
            try: self._close_driver()
            finally: self.operation.release()

    def close_scope(self, scope):
        with self.lock:
            self.scopes = {token: value for token, value in self.scopes.items() if value['scope'] != scope}
            affected = []
            for item in self.requests.values():
                if item['scope'] == scope:
                    item['cancel'].set()
                    affected.append(item['id'])
            self.jobs = {key: value for key, value in self.jobs.items() if value['scope'] != scope}
        for session_id in affected:
            self._revoke_desktop(session_id)
        if self.operation.acquire(blocking=False):
            try:
                if self.owner and self.owner[0] == scope: self._close_driver()
            finally: self.operation.release()

    def shutdown(self):
        with self.lock:
            self.scopes.clear()
            for item in self.requests.values(): item['cancel'].set()
        self._revoke_desktop()
        self._expire_idle()

    def start(self, token, url, timeout, cookies, proxy):
        scope = self._scope(token)
        job_id = secrets.token_urlsafe(18)
        with self.lock:
            now = time.monotonic()
            self.jobs = {key: value for key, value in self.jobs.items() if value['expires'] > now and value['token'] in self.scopes}
            if len(self.jobs) >= 32: raise ValueError('人工验证请求过多，请等待当前任务结束')
            record=self.scopes.get(token)
            if not record: raise ValueError('人工验证任务令牌已失效')
            if record['attempts'] >= record['max_attempts']: raise ValueError('本次任务的人工验证次数已用完，请重新开始任务')
            if record['deadline'] is None:
                record['deadline']=now+2*(record['manual_timeout']+5)
            remaining=record['deadline']-now
            if remaining < 2: raise ValueError('本次任务的人工验证总时间已用完')
            record['attempts']+=1
            timeout=min(float(timeout),record['manual_timeout'],remaining-1)
            self.jobs[job_id] = {'scope': scope, 'token': token, 'state': 'pending', 'expires': min(record['expires'],now+timeout+15)}
        def run():
            try: result = {'state': 'done', 'result': self.fetch(token, url, timeout, cookies, proxy)}
            except ValueError as exc: result = {'state': 'error', 'error': str(exc)}
            with self.lock:
                if job_id in self.jobs: self.jobs[job_id].update(result)
        threading.Thread(target=run, daemon=True).start()
        return {'job_id': job_id}

    def result(self, token, job_id):
        self._scope(token)
        with self.lock:
            item = self.jobs.get(job_id)
            if not item or item['token'] != token or item['expires'] <= time.monotonic():
                if item and item['token'] == token: self.jobs.pop(job_id,None)
                raise ValueError('人工验证请求不存在、已过期或任务不匹配')
            return {key: value for key, value in item.items() if key in ('state', 'result', 'error')}

    def fetch(self, token, url, timeout, cookies, proxy):
        scope = self._scope(token)
        parsed = urlsplit(url)
        if parsed.scheme not in ('http', 'https') or not parsed.hostname or parsed.username is not None:
            raise ValueError('人工验证目标网址无效')
        session_id = secrets.token_urlsafe(18)
        deadline = time.monotonic() + min(float(timeout), 300)
        item = {'id': session_id, 'scope': scope, 'token': token, 'host': parsed.hostname, 'status': 'queued',
                'expires_at': time.time() + min(float(timeout), 300), 'cancel': threading.Event()}
        with self.lock: self.requests[session_id] = item
        acquired = False; success = False
        def check():
            self._scope(token)
            if item['cancel'].is_set(): raise ValueError('人工验证已取消')
            if time.monotonic() >= deadline: raise ValueError('人工验证等待超时')
        watch = _PageWatch()
        try:
            while not acquired:
                check(); acquired = self.operation.acquire(timeout=.1)
            check()
            if self.idle_timer: self.idle_timer.cancel(); self.idle_timer = None
            owner = (scope, parsed.hostname, proxy, _cookie_key(cookies))
            fresh = self.owner != owner
            if fresh:
                self._close_driver()
                if self.desktop_lock is None:
                    from .tasks import _google_browser_session_lock
                    desktop = _google_browser_session_lock
                else: desktop = self.desktop_lock
                while not desktop.acquire(timeout=.1): check()
                self.lease = desktop
                item['status'] = 'opening'
                self.driver = self.driver_factory(proxy)
                self.owner = owner
            with self.lock: self.desktop_session = session_id
            driver = self.driver
            from selenium.common.exceptions import TimeoutException
            try: driver.get(url)
            except TimeoutException: pass  # A challenge may still be visible and interactive.
            except Exception as exc:
                raise ValueError(f'无法打开 {parsed.hostname}，浏览器连接异常（{type(exc).__name__}）。'
                                 '可重试或跳过该来源。') from None
            check()
            if fresh and cookies and (urlsplit(driver.current_url).hostname or '').casefold() == parsed.hostname.casefold():
                for name, value in cookies.items():
                    if name.lower() not in ('cf_clearance', '__cf_bm', '_cfuvid') and not name.lower().startswith('__cf_chl'):
                        driver.add_cookie({'name': name, 'value': value, 'domain': parsed.hostname, 'path': '/'})
                try: driver.refresh()
                except TimeoutException: pass
            while True:
                check()
                try:
                    html, final_url = driver.page_source, driver.current_url
                except Exception:
                    # A manual click often navigates the page; one transient
                    # read failure during that navigation must not abort the
                    # session. A persistent failure is a browser/connection
                    # error, not a reason to keep the desktop forever.
                    check()
                    if watch.read_failed(time.monotonic()):
                        raise ValueError(f'无法读取 {parsed.hostname} 的浏览器页面，连接可能已中断。'
                                         '可重试或跳过该来源。') from None
                    if item['status'] != 'waiting':
                        item['status'] = 'opening'
                    item['cancel'].wait(.25)
                    continue
                watch.read_ok()
                check()  # Selenium reads can block while cancellation/deadline changes.
                final = urlsplit(final_url)
                if ((final.hostname or '').casefold() != parsed.hostname.casefold()
                        or final.username is not None or final.password is not None):
                    raise ValueError('验证页面跳转到其他网站，已停止以隔离登录 Cookie')
                probe = (lambda: has_visible_password(driver)) if hasattr(driver, 'execute_script') else None
                problem = page_problem(final_url, html, probe)
                if not problem:
                    if len(html.encode('utf-8')) > 12 * 1024 * 1024: raise ValueError('浏览器页面超过大小限制')
                    success = True
                    return {'status': 200, 'url': final_url, 'response': html}
                state = _page_state(driver)
                verdict = watch.observe(problem, state, time.monotonic())
                if verdict == 'stalled':
                    raise ValueError(_stalled_message(parsed.hostname, state))
                if verdict == 'empty-stalled':
                    raise ValueError(f'{parsed.hostname} 长时间没有返回页面内容，可能连接异常。'
                                     '可重试或跳过该来源。')
                item['status'] = 'waiting' if verdict == 'interactive' else 'opening'
                item['cancel'].wait(.25)
        except ValueError: raise
        except Exception:
            raise ValueError('人工验证浏览器启动或操作失败，请检查容器浏览器环境') from None
        finally:
            with self.lock:
                self.requests.pop(session_id, None)
                if self.desktop_session == session_id: self.desktop_session = None
            self._revoke_desktop(session_id)
            if acquired:
                if not success or token not in self.scopes: self._close_driver()
                else:
                    self.idle_timer = threading.Timer(60, self._expire_idle)
                    self.idle_timer.daemon = True; self.idle_timer.start()
                self.operation.release()


manager = BrowserManager()


def _pid_alive(pid):
    if pid <= 0: return False
    if pid == os.getpid(): return True
    if os.name == 'nt': return Path(f'/proc/{pid}').exists()
    try: os.kill(pid, 0)
    except ProcessLookupError: return False
    except PermissionError: return True
    except OSError: return Path(f'/proc/{pid}').exists()
    return True


class DesktopSupervisor:
    """Single owner of the container desktop: Xvfb resident, x11vnc on demand.

    Chromium runs headed whenever JAVSP_GOOGLE_BROWSER_VNC is set, so the X server
    must exist before any crawler starts and stays up for the container lifetime.
    Only the RFB server is optional: nothing inside the container talks to :5900
    until an administrator opens the remote desktop, so it starts on request and
    stops again once no viewer is connected.
    """
    def __init__(self, display=None, vnc_port=None, spawn=None, socket_dir=None, lock_dir=None,
                 control_path=None, display_ready=None, port_open=None, connections=None,
                 clock=time.monotonic, vnc_idle=600, start_timeout=8):
        self.display = display or os.environ.get('DISPLAY') or ':99'
        self.vnc_port = int(vnc_port or os.environ.get('JAVSP_GOOGLE_VNC_PORT') or 5900)
        self.spawn = spawn or subprocess.Popen
        self.number = self.display.lstrip(':').split('.')[0]
        self.socket_dir = Path(socket_dir or os.environ.get('JAVSP_X11_SOCKET_DIR') or X_SOCKET_DIR)
        self.lock_dir = Path(lock_dir or os.environ.get('JAVSP_X11_LOCK_DIR') or X_LOCK_DIR)
        self.x_socket = self.socket_dir / f'X{self.number}'
        self.x_lock = self.lock_dir / f'.X{self.number}-lock'
        self.control_path = Path(control_path or os.environ.get('JAVSP_XDESKTOP_CONTROL') or CONTROL_SOCKET)
        self.display_ready = display_ready or self._socket_exists
        self.port_open = port_open or self._port_open
        self.connections = connections or self._vnc_clients
        self.clock = clock
        self.vnc_idle = vnc_idle
        self.start_timeout = start_timeout
        self.lock = threading.RLock()
        self.display_proc = None
        self.vnc_proc = None
        self.vnc_used = clock()
        self.stopping = threading.Event()
        self.control = None

    def _socket_exists(self):
        return self.x_socket.exists()

    def _port_open(self):
        try:
            with socket.create_connection(('127.0.0.1', self.vnc_port), .25): return True
        except OSError: return False

    def _vnc_clients(self):
        """True if a viewer is connected, False if none, None when /proc is unreadable."""
        port = '%04X' % self.vnc_port
        readable = False
        for name in ('/proc/net/tcp', '/proc/net/tcp6'):
            try:
                with open(name, encoding='utf-8') as handle: lines = handle.read().splitlines()[1:]
            except OSError: continue
            readable = True
            for line in lines:
                fields = line.split()
                if len(fields) > 3 and fields[3] == '01' and fields[1].rsplit(':', 1)[-1] == port:
                    return True
        return False if readable else None

    def _lock_pid(self):
        try: text = self.x_lock.read_text(errors='replace').strip()
        except OSError: return None
        try: return int(text.split()[0])
        except (IndexError, ValueError): return None

    def clear_stale_display(self):
        """Drop an X lock only when its owner is provably gone: 'clean', 'cleared' or 'live'."""
        if self.x_lock.exists():
            if _pid_alive(self._lock_pid() or 0): return 'live'
            try: self.x_lock.unlink()
            except OSError: pass
            if self.x_socket.exists():
                try: self.x_socket.unlink()
                except OSError: pass
            return 'cleared'
        if self.x_socket.exists():
            try: self.x_socket.unlink()
            except OSError: pass
            return 'cleared'
        return 'clean'

    @staticmethod
    def _wait(predicate, timeout):
        deadline = time.monotonic() + max(0.0, float(timeout))
        while not predicate():
            if time.monotonic() >= deadline: return False
            time.sleep(.05)
        return True

    @staticmethod
    def _stop(proc):
        if proc is None or proc.poll() is not None: return
        try: proc.terminate()
        except OSError: return
        try: proc.wait(timeout=5)
        except Exception:
            try: proc.kill(); proc.wait(timeout=5)
            except Exception: pass

    def ensure_display(self, timeout=10):
        with self.lock:
            if self.display_proc is not None and self.display_proc.poll() is None: return True
            self.display_proc = None
            if self.clear_stale_display() == 'live': return self._wait(self.display_ready, timeout)
            self.display_proc = self.spawn(['Xvfb', self.display, '-screen', '0', '1440x900x24', '-ac',
                                            '+extension', 'GLX', '+render', '-noreset'])
            if self._wait(self.display_ready, timeout): return True
            self._stop(self.display_proc); self.display_proc = None
            return False

    def ensure_vnc(self, timeout=None):
        timeout = self.start_timeout if timeout is None else timeout
        if self.stopping.is_set(): raise RuntimeError('桌面进程正在退出')
        with self.lock:
            if self.port_open():
                self.vnc_used = self.clock(); return False
            if self.vnc_proc is None or self.vnc_proc.poll() is not None:
                self.vnc_proc = None
                if not self.ensure_display(timeout): raise RuntimeError('X 显示不可用，远程桌面无法启动')
                self.vnc_proc = self.spawn(['x11vnc', '-display', self.display, '-localhost', '-forever',
                                            '-shared', '-nopw', '-rfbport', str(self.vnc_port)])
            if self._wait(self.port_open, timeout):
                self.vnc_used = self.clock(); return True
            self._stop(self.vnc_proc); self.vnc_proc = None
            raise RuntimeError('x11vnc 启动失败，远程桌面暂不可用')

    def _stop_idle_vnc(self):
        proc = self.vnc_proc
        if proc is None: return
        if proc.poll() is not None:
            self.vnc_proc = None; return
        busy = self.connections()
        if busy is None or busy:
            self.vnc_used = self.clock(); return
        if self.clock() - self.vnc_used >= self.vnc_idle:
            self._stop(proc); self.vnc_proc = None

    def tick(self, display=True, vnc=True):
        with self.lock:
            available = self.ensure_display() if display else True
            if vnc: self._stop_idle_vnc()
        return available

    def status(self):
        with self.lock:
            return {'display': self.display,
                    'display_running': bool(self.display_proc and self.display_proc.poll() is None),
                    'vnc_port': self.vnc_port,
                    'vnc_started': bool(self.vnc_proc and self.vnc_proc.poll() is None)}

    def serve_control(self):
        self.control_path.parent.mkdir(parents=True, exist_ok=True)
        try: self.control_path.unlink()
        except FileNotFoundError: pass
        server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        server.bind(str(self.control_path)); server.listen(8)
        self.control = server
        try:
            while not self.stopping.is_set():
                try: connection, _ = server.accept()
                except OSError: break
                threading.Thread(target=self._answer, args=(connection,), daemon=True).start()
        finally:
            self.control = None
            try: server.close()
            except OSError: pass

    def _answer(self, connection):
        with connection:
            try:
                connection.settimeout(self.start_timeout + 2)
                command = connection.recv(64).decode().strip()
                if command == 'vnc-start':
                    try: self.ensure_vnc()
                    except RuntimeError as exc: reply = f'error {exc}'
                    else: reply = 'ok'
                elif command == 'status': reply = json.dumps(self.status())
                else: reply = 'error unknown command'
                connection.sendall(reply.encode() + b'\n')
            except OSError: pass

    def stop_control(self):
        server, self.control = self.control, None
        if server is not None:
            try: server.close()
            except OSError: pass
        try: self.control_path.unlink()
        except OSError: pass

    def supervise(self, interval=2):
        while not self.stopping.is_set():
            self.tick()
            self.stopping.wait(interval)

    def shutdown(self):
        self.stopping.set()
        with self.lock:
            self._stop(self.vnc_proc); self.vnc_proc = None
            self._stop(self.display_proc); self.display_proc = None
        self.stop_control()


def run_supervisor():
    import fcntl
    import signal
    supervisor = DesktopSupervisor()
    supervisor.control_path.parent.mkdir(parents=True, exist_ok=True)
    guard = open(str(supervisor.control_path) + '.lock', 'a')
    try: fcntl.flock(guard, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        guard.close(); return 0  # Another owner already supervises this desktop.
    def stop(signum, frame): supervisor.stopping.set()
    signal.signal(signal.SIGTERM, stop); signal.signal(signal.SIGINT, stop)
    try:
        if not supervisor.ensure_display():
            print(f'warning: X display {supervisor.display} 不可用，人工验证浏览器将无法启动', file=sys.stderr)
        threading.Thread(target=supervisor.serve_control, daemon=True).start()
        supervisor.supervise()
    finally:
        supervisor.shutdown(); guard.close()
    return 0


if __name__ == '__main__':
    if '--desktop-supervisor' not in sys.argv[1:]:
        print('usage: python -m javsp_web.browser_manager --desktop-supervisor', file=sys.stderr)
        raise SystemExit(2)
    raise SystemExit(run_supervisor())
