"""One visible, task-scoped browser; shares the desktop lease with Google search."""
import contextlib
import hashlib
import json
import os
import re
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import urlsplit

from . import browser_release, browser_stealth, browser_uc
from .discovery import is_challenge_page
from .entry_tls import internal_scheme

X_SOCKET_DIR = '/tmp/.X11-unix'
X_LOCK_DIR = '/tmp'
CONTROL_SOCKET = '/tmp/javsp-xdesktop.sock'

# A finished session keeps a bounded, redacted terminal record so the UI never
# has to guess why a row disappeared. A successful driver is reusable for the
# same owner only inside this idle window (and never past the scope budget).
TERMINAL_TTL = 60.0
TERMINAL_LIMIT = 64
IDLE_REUSE_SECONDS = 60.0
# Termination confirmation windows (seconds). ReapingChromeService.stop already
# waits for its subreaper wrapper; the manager then confirms that every
# process attributed to this session (profile marker / wrapper tree /
# Chromedriver group) has exited, escalating SIGTERM -> SIGKILL.
PROCESS_EXIT_GRACE = 0.2
PROCESS_TERM_TIMEOUT = 2.5
PROCESS_KILL_TIMEOUT = 2.5
DEADLINE_TIMER_SLACK = 0.01
# When the automatic budget is spent while a challenge is still auto-solving,
# the fetch loop grants one bounded operator window; the watchdog waits this
# long for that hand-over before treating the session as expired.
FALLBACK_WATCH_GRACE = 1.0
_PUBLIC_FIELDS = (
    'id', 'scope', 'host', 'status', 'expires_at', 'phase', 'viewable',
    'needs_interaction', 'stage_started_at', 'phase_deadline', 'total_deadline',
    'terminal_reason', 'terminal_at',
)
_ENDED_REASONS = frozenset(('completed', 'cancelled', 'scope_closed', 'shutdown'))


class _SessionStop(ValueError):
    """A session-ending error carrying a stable, redaction-safe reason code."""

    def __init__(self, reason, message):
        super().__init__(message)
        self.reason = reason
        self.phase = 'ended' if reason in _ENDED_REASONS else 'failed'


def _value_error_code(exc):
    """Map setup/validation ValueErrors that are not _SessionStop to safe codes."""
    message = str(exc)
    for code, words in (
        ('browser_start', ('人工验证需要容器的 Chromium', '浏览器组件不可用', '人工验证需要更新后的 Web 面板', 'X 显示不可用')),
        ('browser_error', ('人工验证浏览器启动或操作失败',)),
    ):
        if any(word in message for word in words):
            return code
    return ''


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
# verification"), and undetected-chromedriver can keep solving it for a while
# even when the rendered page looks unchanged. Wait patiently while the
# challenge keeps progressing and never prompt during automatic solving.
# Only a challenge with no progress for CHALLENGE_NO_PROGRESS_WINDOW, or an
# exhausted budget, becomes an explicit manual verification state so the
# operator can refresh, extend or skip it. The caller's deadline still caps
# automatic waiting; the manual fallback adds one bounded window for the
# operator before the session times out.
CHALLENGE_NO_PROGRESS_WINDOW = 150.0  # unchanged signature for ~2min UC auto-solving -> manual state
EMPTY_STALL_AFTER = 6.0      # no page_source at all for this long -> stalled
READ_FAILURE_GRACE = 4.0     # transient Selenium read during navigation
SESSION_EXTENSION_SECONDS = 120.0        # explicit "continue waiting" step
SESSION_EXTENSION_LIMIT_SECONDS = 240.0  # total extension cap per session
MANUAL_FALLBACK_SECONDS = 120.0  # one bounded operator window after budget exhaustion
MANUAL_FALLBACK_MIN_BUDGET = 30.0  # only real waits hand over; tiny deadlines still time out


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
    """Separate natural loading, required interaction and a stuck challenge.

    A challenge page that keeps changing (resources, title or text) stays
    loading with no fixed cap, bounded only by the caller's deadline, so
    automatic solving never prompts the operator. A challenge with no progress
    for ``CHALLENGE_NO_PROGRESS_WINDOW`` is reported as stalled and an
    exhausted budget as manual; the caller turns both into the explicit manual
    verification state without killing the session.
    """

    def __init__(self, deadline=None):
        self.deadline = deadline
        self.challenge_since = None
        self.empty_since = None
        self.signature = None
        self.changed_at = None
        self.read_error_since = None

    def reset(self, keep_challenge=False):
        """Restart progress detection after the operator refreshes or extends."""
        if not keep_challenge:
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
        """Return ``loading``, ``interactive``, ``manual``, ``stalled`` or ``empty-stalled``."""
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
            if state.get('ready') not in ('complete', 'interactive'):
                return 'loading'
            if self.deadline is not None and now >= self.deadline:
                return 'manual'  # Automatic budget spent -> operator fallback.
            progressing = (
                (self.changed_at is not None and now - self.changed_at < CHALLENGE_NO_PROGRESS_WINDOW)
                or now - self.challenge_since < CHALLENGE_NO_PROGRESS_WINDOW
                # A budget shorter than the no-progress window ends through the
                # caller's deadline/fallback instead of being classified stalled.
                or (self.deadline is not None and self.deadline - now < CHALLENGE_NO_PROGRESS_WINDOW)
            )
            if not progressing:
                return 'stalled'
            return 'loading'
        self.challenge_since = None
        if problem == 'empty':
            if state is not None and state.get('ready') not in ('complete', 'interactive'):
                return 'loading'
            if self.empty_since is None:
                self.empty_since = now
            return 'empty-stalled' if now - self.empty_since >= EMPTY_STALL_AFTER else 'loading'
        self.empty_since = None
        return 'interactive'  # An unknown problem keeps the conservative wait.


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


def _cookie_value(entry):
    if isinstance(entry, dict):
        value = entry.get('value')
        return '' if value is None else str(value)
    return '' if entry is None else str(entry)


def _cookie_key(cookies):
    """Identify an authorization context without keeping the secret values."""
    digest = hashlib.sha256()
    for name in sorted(cookies):
        digest.update(str(name).encode('utf-8')); digest.update(b'\0')
        entry = cookies[name]
        digest.update(_cookie_value(entry).encode('utf-8')); digest.update(b'\0')
        if isinstance(entry, dict):
            metadata = json.dumps({key: value for key, value in entry.items() if key != 'value'},
                                  ensure_ascii=False, sort_keys=True, default=str)
            digest.update(metadata.encode('utf-8')); digest.update(b'\0')
    return digest.digest()


_CF_COOKIE_NAMES = frozenset(('cf_clearance', '__cf_bm'))


def _cf_cookie_passthrough_enabled():
    return os.environ.get('JAVSP_CF_COOKIE_PASSTHROUGH', '1').strip().lower() not in ('0', 'false', 'off', 'no')


def _browser_cookie_allowed(name, entry):
    lowered = str(name).lower()
    if lowered == '_cfuvid' or lowered.startswith('__cf_chl'):
        return False
    if lowered in _CF_COOKIE_NAMES:
        # Only CookieCloud metadata entries are trusted clearance carriers;
        # plain caller cookies keep the old conservative filtering.
        return _cf_cookie_passthrough_enabled() and isinstance(entry, dict)
    return True


def _cdp_same_site(value):
    lowered = str(value or '').strip().lower()
    return {'strict': 'Strict', 'lax': 'Lax', 'none': 'None', 'no_restriction': 'None'}.get(lowered)


def _cdp_cookie_params(name, entry, host):
    target = host.casefold()
    if isinstance(entry, dict):
        value = _cookie_value(entry)
        domain = str(entry.get('domain') or host).strip().lower() or host
        bare = domain.lstrip('.')
        if not (target == bare or target.endswith('.' + bare)):
            domain = host
        path = str(entry.get('path') or '/').strip() or '/'
        if not path.startswith('/'):
            path = '/'
        params = {
            'name': str(name), 'value': value, 'domain': domain, 'path': path,
            'secure': bool(entry.get('secure')), 'httpOnly': bool(entry.get('httpOnly')),
        }
        raw_expires = entry.get('expires')
        if raw_expires is None:
            raw_expires = entry.get('expirationDate')
        if raw_expires is not None and not isinstance(raw_expires, bool):
            try:
                expires = float(raw_expires)
            except (TypeError, ValueError):
                expires = 0.0
            if expires > 0:
                params['expires'] = int(expires) if expires.is_integer() else expires
        same_site = _cdp_same_site(entry.get('sameSite'))
        if same_site:
            params['sameSite'] = same_site
        return params
    return {'name': str(name), 'value': _cookie_value(entry), 'domain': host, 'path': '/'}


def _inject_browser_cookies(driver, host, cookies):
    """Install allowed cookies before the first navigation (CDP when available)."""
    allowed = [(str(name), entry) for name, entry in (cookies or {}).items()
               if _browser_cookie_allowed(name, entry)]
    if not allowed:
        return
    cdp = getattr(driver, 'execute_cdp_cmd', None)
    for name, entry in allowed:
        params = _cdp_cookie_params(name, entry, host)
        if callable(cdp):
            try:
                cdp('Network.setCookie', params)
                continue
            except Exception:
                pass
        simple = {'name': name, 'value': params['value'], 'domain': host, 'path': params.get('path', '/')}
        driver.add_cookie(simple)


def _use_reaper_service():
    return os.name == 'posix'


class ReapingChromeService:
    """Selenium Chrome service that runs chromedriver inside browser_reaper.

    On POSIX the wrapper is a child subreaper, so Chromium helpers that outlive
    the browser are reaped by the wrapper instead of accumulating as zombies
    under PID 1. On other platforms Selenium's default service is used.
    """

    def __new__(cls, executable_path=None, **kwargs):
        from selenium.webdriver.chrome.service import Service

        class _Service(Service):
            def _start_process(self, path):
                if not _use_reaper_service():
                    return super()._start_process(path)
                root = str(Path(__file__).resolve().parent.parent)
                env = os.environ.copy() if self.env is os.environ else dict(self.env)
                existing = env.get('PYTHONPATH')
                env['PYTHONPATH'] = root + ((os.pathsep + existing) if existing else '')
                cmd = [sys.executable, '-m', 'javsp_web.browser_reaper', '--', path,
                       *self.command_line_args()]
                popen_kw = dict(getattr(self, 'popen_kw', {}) or {})
                close_fds = popen_kw.pop('close_fds', sys.platform != 'win32')
                # Own session/process group: a SIGKILL aimed at the parent
                # (bridge/server) process group must not kill the wrapper
                # before it reaps its Chromedriver/Chromium tree. The wrapper
                # watches its parent PID and cleans up on parent death.
                popen_kw.setdefault('start_new_session', os.name == 'posix')
                self.process = subprocess.Popen(
                    cmd, env=env, close_fds=close_fds,
                    stdout=self.log_output, stderr=self.log_output,
                    stdin=subprocess.PIPE,
                    creationflags=getattr(self, 'creation_flags', 0),
                    **popen_kw,
                )

            def stop(self):
                if not _use_reaper_service():
                    return super().stop()
                if self.log_output not in {subprocess.PIPE, subprocess.DEVNULL}:
                    if isinstance(self.log_output, int):
                        try: os.close(self.log_output)
                        except OSError: pass
                    elif self.log_output is not None and getattr(self, '_owns_log_output', False):
                        try: self.log_output.close()
                        except OSError: pass
                process = getattr(self, 'process', None)
                if process is None:
                    return
                if process.poll() is None:
                    try: process.terminate()
                    except OSError: pass
                    try:
                        process.wait(timeout=8)
                    except subprocess.TimeoutExpired:
                        try: process.kill()
                        except OSError: pass
                        try: process.wait(timeout=5)
                        except subprocess.TimeoutExpired:
                            try: process.poll()
                            except Exception: pass
        return _Service(**dict({'executable_path': executable_path}, **kwargs))


def _attach_session_meta(driver, base_dir, profile_dir, cache_dir, crash_dir,
                         binary, driver_binary, wrapper_pid=None):
    """Record the exact paths/processes this launch owns for complete release."""
    meta = {
        'base_dir': str(base_dir),
        'profile_dir': str(profile_dir),
        'cache_dir': str(cache_dir),
        'crash_dir': str(crash_dir),
        'binary': str(binary) if binary else '',
        'driver_binary': str(driver_binary) if driver_binary else '',
        'wrapper_pid': int(wrapper_pid) if isinstance(wrapper_pid, int) and wrapper_pid > 0 else None,
    }
    try:
        driver._javsp_session = meta
    except Exception:
        pass
    return meta


def _service_wrapper_pid(service):
    process = getattr(service, 'process', None)
    pid = getattr(process, 'pid', None)
    return pid if isinstance(pid, int) and pid > 0 else None


def create_driver(proxy):
    if os.environ.get('JAVSP_GOOGLE_BROWSER_VNC') != '1':
        raise ValueError('人工验证需要容器的 Chromium/noVNC 远程浏览器环境')
    from selenium import webdriver
    from selenium.webdriver.chrome.options import Options
    binary = os.environ.get('JAVSP_GOOGLE_CHROMIUM') or shutil.which('chromium') or shutil.which('chromium-browser')
    driver_binary = os.environ.get('JAVSP_GOOGLE_CHROMEDRIVER') or shutil.which('chromedriver') or shutil.which('chromium-driver')
    if not binary or not driver_binary:
        raise ValueError('人工验证浏览器组件不可用，请更新应用容器')
    uc_enabled = browser_uc.enabled()
    if uc_enabled:
        driver_binary = browser_uc.patched_driver(driver_binary)
    # One private temporary directory per launch: explicit profile, disk cache
    # and crash dumps. Chromium normally puts its cache inside the profile; a
    # dedicated root lets the release step attribute mmapped/written files to
    # this exact session and delete them after every process exited.
    base_dir = Path(tempfile.mkdtemp(prefix=browser_release.SESSION_PREFIX))
    profile_dir = base_dir / 'profile'
    cache_dir = base_dir / 'cache'
    crash_dir = base_dir / 'crash'
    try:
        for directory in (profile_dir, cache_dir, crash_dir):
            directory.mkdir(parents=True, exist_ok=True)
    except OSError:
        shutil.rmtree(base_dir, True)
        raise ValueError('人工验证浏览器临时目录不可用，请检查容器 /tmp 权限') from None
    options = Options(); options.binary_location = binary
    for argument in ('--no-sandbox', '--disable-dev-shm-usage', '--no-first-run', '--no-default-browser-check', '--window-size=1440,900'):
        options.add_argument(argument)
    options.add_argument('--user-data-dir=' + str(profile_dir))
    options.add_argument('--disk-cache-dir=' + str(cache_dir))
    options.add_argument('--crash-dumps-dir=' + str(crash_dir))
    if proxy: options.add_argument('--proxy-server=' + proxy)
    stealth = browser_stealth.enabled()
    if uc_enabled:
        browser_uc.configure_options(options)
    if stealth:
        browser_stealth.configure_options(options, binary)
    service = ReapingChromeService(executable_path=driver_binary)
    try:
        driver = webdriver.Chrome(service=service, options=options)
    except Exception:
        shutil.rmtree(base_dir, True)
        raise
    try:
        if stealth:
            browser_stealth.install(driver, binary)
        driver.set_page_load_timeout(15)
        driver.set_window_position(0, 0); driver.set_window_size(1440, 900)
        _attach_session_meta(driver, base_dir, profile_dir, cache_dir, crash_dir,
                             binary, driver_binary, _service_wrapper_pid(service))
        return driver
    except Exception:
        try:
            driver.quit()
        except Exception:
            pass
        shutil.rmtree(base_dir, True)
        raise


def _x11_display_socket():
    """Path of the X11 unix socket for DISPLAY, or None for non-local displays."""
    display = (os.environ.get('DISPLAY') or '').strip()
    if not display.startswith(':'):
        return None
    number = display[1:].split('.')[0]
    if not number.isdigit():
        return None
    directory = os.environ.get('JAVSP_X11_SOCKET_DIR') or X_SOCKET_DIR
    return Path(directory) / f'X{number}'


DISPLAY_WAIT_SECONDS = 15.0


def wait_for_display_socket(timeout=None, check=None):
    """Wait (bounded) for the local X11 display socket before headed Chromium.

    The Go image starts the desktop supervisor asynchronously so the HTTP
    service binds immediately; a browser started before Xvfb exists would fail
    inside Selenium. Returns True when the display is ready or not needed,
    False when it is still absent after the bounded wait.
    """
    if os.environ.get('JAVSP_GOOGLE_BROWSER_VNC') != '1':
        return True
    path = _x11_display_socket()
    if path is None or path.exists():
        return True
    if timeout is None:
        timeout = DISPLAY_WAIT_SECONDS
    end = time.monotonic() + max(0.0, float(timeout))
    while not path.exists():
        if check is not None:
            check()
        if time.monotonic() >= end:
            return False
        time.sleep(0.1)
    return True


def wait_for_display_ready(check, timeout=None):
    """BrowserManager variant: waits while honouring cancel/deadline checks."""
    return wait_for_display_socket(timeout=timeout, check=check)


def wait_for_x11_display(timeout=None):
    """Blocking display wait for headed Chromium outside BrowserManager."""
    return wait_for_display_socket(timeout=timeout)


class BrowserManager:
    def __init__(self, driver_factory=create_driver, desktop_lock=None):
        self.driver_factory = driver_factory
        self.desktop_lock = desktop_lock
        self.lock = threading.RLock()
        self.operation = threading.Lock()
        self.scopes = {}
        self.requests = {}
        self.jobs = {}
        self.terminals = {}
        self.driver = None
        self.owner = None
        self.lease = None
        self.idle_timer = None
        self.desktop_session = None
        # Idle cleanup generation: a timer callback from an earlier session
        # must never close a newer session's driver.
        self._idle_gen = 0
        self._idle_due = 0.0
        # Serialises a new session behind a still-running full release.
        self._driver_closing = False
        self._closing_cond = threading.Condition(self.lock)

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

    def _session_live_locked(self, item):
        token = item.get('token')
        record = self.scopes.get(token)
        now_mono = time.monotonic()
        if not record or record.get('expires', 0) <= now_mono:
            return False
        deadline = record.get('deadline')
        if deadline is not None and now_mono >= deadline:
            return False
        expires_at = item.get('expires_at')
        if not expires_at or float(expires_at) <= time.time():
            return False
        return True

    def _viewable_locked(self, item):
        # Once this session owns the desktop its browser window can be watched
        # while loading (opening) as well as while waiting for a click. Viewer
        # websocket authorization still rechecks session ownership and expiry.
        return bool(item.get('phase') in ('opening', 'waiting', 'verifying')
                    and self.desktop_session == item.get('id')
                    and self.requests.get(item.get('id')) is item
                    and not item['cancel'].is_set()
                    and self._session_live_locked(item))

    def _control_item_locked(self, session_id):
        """An active, live session that accepts explicit operator controls."""
        item = self.requests.get(session_id)
        if not item or item.get('_terminal_written') or item['cancel'].is_set():
            return None
        if not self._session_live_locked(item):
            return None
        phase = item.get('phase') or {'waiting': 'waiting', 'opening': 'opening'}.get(
            item.get('status') or '', 'queued')
        if phase not in ('opening', 'waiting', 'verifying'):
            return None
        return item

    def _public_locked(self, item):
        status = item.get('status') or 'queued'
        phase = item.get('phase')
        if phase not in ('queued', 'starting', 'opening', 'waiting', 'verifying', 'ready', 'ended', 'failed'):
            phase = {'waiting': 'waiting', 'opening': 'opening', 'queued': 'queued'}.get(status, 'queued')
        total = float(item.get('total_deadline') or item.get('expires_at') or 0.0)
        stage = float(item.get('stage_started_at') or item.get('started_at') or total)
        viewable = self._viewable_locked(item)
        needs = bool(item.get('phase') == 'waiting' and not item['cancel'].is_set()
                     and self._session_live_locked(item))
        values = {
            'id': item.get('id', ''),
            'scope': item.get('scope', ''),
            'host': item.get('host', ''),
            'status': status,
            'expires_at': float(item.get('expires_at') or 0.0),
            'phase': phase,
            'viewable': viewable,
            'needs_interaction': needs,
            'stage_started_at': stage,
            'phase_deadline': float(item.get('phase_deadline') or total),
            'total_deadline': total,
            'terminal_reason': str(item.get('terminal_reason') or ''),
            'terminal_at': float(item.get('terminal_at') or 0.0),
        }
        return {key: values[key] for key in _PUBLIC_FIELDS}

    def _prune_terminals_locked(self):
        now = time.time()
        for session_id in [key for key, value in self.terminals.items()
                           if now - float(value.get('terminal_at') or 0.0) > TERMINAL_TTL]:
            self.terminals.pop(session_id, None)
        if len(self.terminals) > TERMINAL_LIMIT:
            ordered = sorted(self.terminals.items(), key=lambda pair: pair[1].get('terminal_at') or 0.0)
            for session_id, _ in ordered[:len(self.terminals) - TERMINAL_LIMIT]:
                self.terminals.pop(session_id, None)

    def _terminate_locked(self, item, reason):
        timer = item.pop('_deadline_timer', None)
        if timer is not None:
            with contextlib.suppress(Exception):
                timer.cancel()
        if item.get('_terminal_written'):
            return False
        item['_terminal_written'] = True
        phase = 'ended' if reason in _ENDED_REASONS else 'failed'
        if item.get('_suppress_terminal'):
            if self.requests.get(item['id']) is item:
                self.requests.pop(item['id'], None)
            item.update(phase=phase, status=phase, viewable=False, needs_interaction=False,
                        terminal_reason='', terminal_at=0.0)
            return False
        now = time.time()
        total = float(item.get('total_deadline') or item.get('expires_at') or now)
        record = {
            'id': item.get('id', ''),
            'scope': item.get('scope', ''),
            'host': item.get('host', ''),
            'status': phase,
            'expires_at': float(item.get('expires_at') or total),
            'phase': phase,
            'viewable': False,
            'needs_interaction': False,
            'stage_started_at': float(item.get('stage_started_at') or total),
            'phase_deadline': total,
            'total_deadline': total,
            'terminal_reason': reason,
            'terminal_at': now,
        }
        self.terminals[item['id']] = {key: record[key] for key in _PUBLIC_FIELDS}
        self._prune_terminals_locked()
        if self.requests.get(item['id']) is item:
            self.requests.pop(item['id'], None)
        item.update(phase=phase, status=phase, viewable=False, needs_interaction=False,
                    terminal_reason=reason, terminal_at=now)
        return True

    def status(self):
        with self.lock:
            self._prune_terminals_locked()
            rows = [self._public_locked(item) for item in self.requests.values()
                    if not item['cancel'].is_set()]
            rows.extend(dict(record) for record in self.terminals.values())
            return rows

    def browser_active(self, session_id):
        with self.lock:
            item = self.requests.get(session_id)
            return bool(item and self._viewable_locked(item))

    def cancel(self, session_id):
        with self.lock:
            item = self.requests.get(session_id)
            if not item:
                return False
            item['_cancel_reason'] = item.get('_cancel_reason') or 'cancelled'
            item['cancel'].set()
            self._terminate_locked(item, item['_cancel_reason'])
            owner = self.desktop_session == session_id
            reason = item['_cancel_reason']
        # Terminate the browser tree first (memory release), then drop the
        # noVNC viewer authorization; revoking imports the optional web stack
        # and must never delay process termination.
        if owner:
            self._close_driver_if_session(session_id, reason)
        self._revoke_desktop(session_id)
        return True

    def refresh(self, session_id):
        """Ask the active session to reload its page and restart progress timing."""
        with self.lock:
            item = self._control_item_locked(session_id)
            if not item:
                return None
            refresh = item.get('refresh')
            if refresh is None:
                refresh = item['refresh'] = threading.Event()
            refresh.set()
            return self._public_locked(item)

    def extend(self, session_id):
        """Extend an active session by one bounded step and restart its progress window."""
        with self.lock:
            item = self._control_item_locked(session_id)
            if not item:
                return None
            extra = float(item.get('extended_seconds') or 0.0)
            remaining_extra = SESSION_EXTENSION_LIMIT_SECONDS - extra
            if remaining_extra <= 0:
                raise ValueError('本次验证已达到最长延长等待时间')
            grant = min(SESSION_EXTENSION_SECONDS, remaining_extra)
            old_expires = float(item.get('expires_at') or 0.0)
            old_total = float(item.get('total_deadline') or old_expires)
            old_mono = item.get('_deadline_mono')
            if old_mono is None:
                old_mono = time.monotonic() + max(0.0, old_expires - time.time())
            new_expires = old_expires + grant
            item['expires_at'] = new_expires
            item['total_deadline'] = old_total + grant
            item['phase_deadline'] = item['total_deadline']
            item['_deadline_mono'] = float(old_mono) + grant
            item['extended_seconds'] = extra + grant
            item['_watch_epoch'] = int(item.get('_watch_epoch') or 0) + 1
            record = self.scopes.get(item.get('token'))
            if record and record.get('deadline') is not None:
                record['deadline'] = float(record['deadline']) + grant
            job = self.jobs.get(item.get('job_id'))
            if job and job.get('scope') == item.get('scope'):
                job['expires'] = float(job.get('expires') or 0.0) + grant
            self._arm_session_deadline_locked(item)
            return self._public_locked(item)

    def _revoke_desktop(self, session_id=None):
        try:
            from .vnc_proxy import hub
            hub.revoke(session_id)
        except Exception:
            pass

    def _close_driver_if_session(self, session_id, reason=''):
        with self.lock:
            owned = self.desktop_session == session_id
        if owned:
            self._close_driver(reason)

    def _wait_driver_release(self, check):
        """Wait for an in-flight full release before creating the next driver."""
        while True:
            with self.lock:
                if not self._driver_closing:
                    return
                self._closing_cond.wait(timeout=0.05)
            check()

    def _cancel_idle_locked(self):
        if self.idle_timer:
            with contextlib.suppress(Exception):
                self.idle_timer.cancel()
            self.idle_timer = None
        self._idle_gen += 1
        self._idle_due = 0.0

    def _close_driver(self, reason=''):
        """Close the shared driver and fully release its session resources.

        Only one caller performs the termination; concurrent callers wait
        until the process tree is confirmed gone, page cache released and the
        temporary profile removed, so no release of an older session can run
        concurrently with a newer session's driver.
        """
        while True:
            with self.lock:
                self._cancel_idle_locked()
                driver, self.driver = self.driver, None
                self.owner = None
                lease, self.lease = self.lease, None
                self.desktop_session = None
                if driver is not None:
                    self._driver_closing = True
                    break
                if not self._driver_closing:
                    break
                self._closing_cond.wait(timeout=0.05)
        try:
            if driver is not None:
                self._release_driver(driver, reason)
        finally:
            lease_error = None
            if lease:
                try:
                    lease.release()
                except RuntimeError as exc:
                    lease_error = exc
            if driver is not None:
                with self.lock:
                    self._driver_closing = False
                    self._closing_cond.notify_all()
            _ = lease_error

    def _snapshot_session_before_quit(self, meta):
        """Capture processes, mapped files and cgroup counters BEFORE quit.

        Chromium's mapped binary/libraries/resources disappear from /proc as
        soon as the browser exits, so the release set must be attributed while
        the session is still alive; fadvise still runs only after every process
        is confirmed gone.
        """
        snapshot = {
            'seen_pids': set(),
            'candidates': {},
            'skipped': [],
            'limitations': [],
        }

        def discover():
            procs, _error = browser_release.session_processes(meta)
            snapshot['seen_pids'].update(int(proc['pid']) for proc in procs if proc.get('pid'))
            return procs

        snapshot['discover'] = discover
        snapshot['cgroup_before'] = browser_release.cgroup_snapshot()
        snapshot['procs_before'] = discover()
        result = browser_release.collect_candidates(meta, snapshot['procs_before'])
        for entry in result['entries']:
            snapshot['candidates'].setdefault(entry['path'], entry)
        snapshot['skipped'].extend(result['skipped'])
        snapshot['limitations'].extend(result['limitations'])
        return snapshot

    def _release_driver(self, driver, reason=''):
        """Quit the driver, confirm the whole tree exited, fadvise and clean up."""
        meta = getattr(driver, '_javsp_session', None)
        meta = dict(meta) if isinstance(meta, dict) else {}
        report = None
        started = time.monotonic()
        snapshot = None
        try:
            if meta:
                snapshot = self._snapshot_session_before_quit(meta)
            quit_error = ''
            try:
                driver.quit()
            except Exception as exc:  # noqa: BLE001 - always continue to the tree check
                quit_error = type(exc).__name__
            # A fake/partial driver may raise before Selenium reaches
            # service.stop; stopping the service is idempotent.
            service = getattr(driver, 'service', None)
            stop = getattr(service, 'stop', None)
            if callable(stop):
                try:
                    stop()
                except Exception as exc:  # noqa: BLE001
                    quit_error = quit_error or type(exc).__name__
            quit_ms = round((time.monotonic() - started) * 1000.0, 1)
            if meta:
                report = self._release_session_resources(
                    meta, reason, quit_error, quit_ms, started, snapshot)
        except Exception as exc:  # noqa: BLE001 - cleanup failure must not wedge the manager
            if meta:
                report = {'event': 'browser_release', 'reason': reason,
                          'ok': False, 'error': f'release_failed: {type(exc).__name__}'}
        if report is not None:
            browser_release.emit_report(report)

    def _release_session_resources(self, meta, reason, quit_error, quit_ms, started,
                                   snapshot=None):
        if snapshot is not None:
            before = snapshot['cgroup_before']
            procs_before = snapshot['procs_before']
            candidates = snapshot['candidates']
            skipped = list(snapshot['skipped'])
            limitations_init = list(snapshot['limitations'])
            seen_pids = snapshot['seen_pids']
            discover = snapshot['discover']
        else:
            before = browser_release.cgroup_snapshot()
            seen_pids = set()

            def discover():
                procs, _error = browser_release.session_processes(meta)
                seen_pids.update(int(proc['pid']) for proc in procs if proc.get('pid'))
                return procs

            procs_before = discover()
            candidates = {}
            skipped = []
            limitations_init = []

        def collect(procs):
            result = browser_release.collect_candidates(meta, procs)
            for entry in result['entries']:
                candidates.setdefault(entry['path'], entry)
            return result

        collected = collect(procs_before)
        skipped.extend(collected['skipped'])
        after_quit_procs = discover()
        collect(after_quit_procs)
        termination = browser_release.terminate_process_tree(
            discover,
            grace=PROCESS_EXIT_GRACE,
            term_timeout=PROCESS_TERM_TIMEOUT,
            kill_timeout=PROCESS_KILL_TIMEOUT,
        )
        # Files created in the profile/cache during shutdown are collected now
        # (the process tree is confirmed gone).
        post_walk = collect([])
        after_exit = browser_release.cgroup_snapshot()
        blocked, map_notes = browser_release.mapped_by_other_processes(
            list(candidates), seen_pids)
        releasable = [entry for path, entry in sorted(candidates.items()) if path not in blocked]
        for path in sorted(blocked):
            skipped.append({'path': path, 'reason': 'mapped_by_other_process'})
        fadvise = browser_release.release_pages(releasable)
        skipped.extend(fadvise.get('skipped', []))
        cleanup = browser_release.remove_session_dirs(meta)
        after = browser_release.cgroup_snapshot()
        kinds = {}
        for entry in candidates.values():
            kinds[entry['kind']] = kinds.get(entry['kind'], 0) + 1
        limitations = list(limitations_init) + list(collected['limitations']) + list(map_notes)
        for note in post_walk.get('limitations', []):
            if note not in limitations:
                limitations.append(note)
        ok = bool(termination.get('ok') and cleanup.get('removed', False)
                  and not termination.get('errors'))
        report = {
            'event': 'browser_release',
            'reason': reason or '',
            'ok': ok,
            'session': {
                'base_dir': meta.get('base_dir', ''),
                'binary': meta.get('binary', ''),
                'driver_binary': meta.get('driver_binary', ''),
            },
            'duration_ms': {
                'quit': quit_ms,
                'termination': termination.get('elapsed_ms'),
                'total': round((time.monotonic() - started) * 1000.0, 1),
            },
            'quit_error': quit_error,
            'processes_before': procs_before,
            'processes_after': termination.get('remaining', []),
            'zombies_after': termination.get('zombies', []),
            'termination': {
                'ok': termination.get('ok'),
                'escalated': termination.get('escalated'),
                'term_sent': termination.get('term_sent', []),
                'kill_sent': termination.get('kill_sent', []),
                'errors': termination.get('errors', []),
            },
            'files': {
                'candidates': len(candidates),
                'candidate_bytes': sum(int(entry.get('size') or 0) for entry in candidates.values()),
                'kinds': kinds,
                'fadvise_supported': fadvise.get('supported', False),
                'fadvise_reason': fadvise.get('reason', ''),
                'released': fadvise.get('released', 0),
                'released_bytes': fadvise.get('bytes', 0),
                'released_paths': fadvise.get('released_paths', []),
                'skipped': skipped,
                'failed': fadvise.get('failed', []),
                'limitations': limitations,
            },
            'cleanup': cleanup,
            'cgroup_before': before,
            'cgroup_after_exit': after_exit,
            'cgroup_after': after,
        }
        return report

    def _session_deadline_delay_locked(self, item):
        """Seconds until this session's nearest deadline, or None when unknown."""
        now = time.monotonic()
        wall = time.time()
        candidates = []
        item_deadline = item.get('_deadline_mono')
        if item_deadline is not None:
            candidates.append(float(item_deadline) - now)
        record = self.scopes.get(item.get('token'))
        if record is None:
            return 0.0
        if record.get('expires') is not None:
            candidates.append(float(record['expires']) - now)
        if record.get('deadline') is not None:
            candidates.append(float(record['deadline']) - now)
        if item.get('expires_at'):
            candidates.append(float(item['expires_at']) - wall)
        delays = [value for value in candidates if value is not None]
        if not delays:
            return None
        return max(0.0, min(delays)) + DEADLINE_TIMER_SLACK

    def _arm_session_deadline_locked(self, item):
        """(Re)arm the per-session expiry watchdog.

        The fetch loop's own check() handles the normal case; this timer is the
        independent backstop that terminates the browser at the deadline even
        when the fetch thread is blocked inside a Selenium call.
        """
        timer = item.pop('_deadline_timer', None)
        if timer is not None:
            with contextlib.suppress(Exception):
                timer.cancel()
        if item.get('_terminal_written') or item.get('cancel') is None:
            return
        delay = self._session_deadline_delay_locked(item)
        if delay is None:
            return
        timer = threading.Timer(delay, self._session_deadline, args=(item.get('id'),))
        timer.daemon = True
        item['_deadline_timer'] = timer
        timer.start()

    def _session_deadline(self, session_id):
        """Expire a session whose deadline passed (independent of polling)."""
        with self.lock:
            item = self.requests.get(session_id)
            if not item or item.get('_terminal_written'):
                return
            now = time.monotonic()
            record = self.scopes.get(item.get('token'))
            item_deadline = item.get('_deadline_mono')
            expires_at = float(item.get('expires_at') or 0.0)
            if record is None or float(record.get('expires') or 0.0) <= now:
                reason = 'scope_closed'
            elif record.get('deadline') is not None and now >= float(record['deadline']):
                reason = 'timeout'
            elif ((item_deadline is not None and now >= float(item_deadline))
                    or (expires_at and time.time() >= expires_at)):
                if item.get('_fallback_pending'):
                    item_deadline_value = float(item_deadline or 0.0)
                    if now < item_deadline_value + FALLBACK_WATCH_GRACE:
                        delay = max(0.01, min(0.1, item_deadline_value + FALLBACK_WATCH_GRACE - now))
                        timer = threading.Timer(delay, self._session_deadline, args=(session_id,))
                        timer.daemon = True
                        item['_deadline_timer'] = timer
                        timer.start()
                        return
                reason = 'timeout'
            else:
                # Extended or granted a fallback window: re-arm for the new one.
                self._arm_session_deadline_locked(item)
                return
            item['_cancel_reason'] = item.get('_cancel_reason') or reason
            item['cancel'].set()
            self._terminate_locked(item, item['_cancel_reason'])
            owner = self.desktop_session == session_id
        if owner:
            self._close_driver(reason)
        self._revoke_desktop(session_id)

    def _expire_idle(self, generation=None):
        """Idle-reuse timer callback; ignores callbacks from older generations."""
        if generation is None:
            return
        while True:
            with self.lock:
                if generation != self._idle_gen or self.driver is None:
                    return
                now = time.monotonic()
                due = float(self._idle_due or 0.0)
                if now + 1e-9 < due:
                    remaining = max(0.0, due - now)
                    timer = threading.Timer(remaining, self._expire_idle, args=(generation,))
                    timer.daemon = True
                    self.idle_timer = timer
                    timer.start()
                    return
            if self.operation.acquire(timeout=0.05):
                try:
                    with self.lock:
                        if generation != self._idle_gen or self.driver is None:
                            return
                        self._idle_gen += 1
                        self._idle_due = 0.0
                    self._close_driver('idle')
                    return
                finally:
                    self.operation.release()
            with self.lock:
                if generation != self._idle_gen or self.driver is None:
                    return

    def _schedule_idle(self, token):
        with self.lock:
            self._cancel_idle_locked()
            if self.driver is None:
                return False
            delay = IDLE_REUSE_SECONDS
            record = self.scopes.get(token)
            if record and record.get('deadline') is not None:
                delay = min(delay, max(0.0, record['deadline'] - time.monotonic()))
            if delay <= 0:
                return True
            generation = self._idle_gen
            self._idle_due = time.monotonic() + delay
            timer = threading.Timer(delay, self._expire_idle, args=(generation,))
            timer.daemon = True
            self.idle_timer = timer
            timer.start()
            return False

    def close_scope(self, scope):
        with self.lock:
            tokens = {token for token, value in self.scopes.items() if value['scope'] == scope}
            self.scopes = {token: value for token, value in self.scopes.items() if value['scope'] != scope}
            affected = []
            for item in list(self.requests.values()):
                if item['scope'] == scope:
                    item['_cancel_reason'] = item.get('_cancel_reason') or 'scope_closed'
                    item['cancel'].set()
                    self._terminate_locked(item, item['_cancel_reason'])
                    affected.append(item['id'])
            self.jobs = {key: value for key, value in self.jobs.items() if value['scope'] != scope}
            owner_scope = bool(self.owner and (self.owner[0] in tokens or self.owner[1] == scope))
            owns_desktop = self.desktop_session in affected or owner_scope
        if owns_desktop:
            self._close_driver('scope_closed')
        for session_id in affected:
            self._revoke_desktop(session_id)

    def shutdown(self):
        with self.lock:
            self.scopes.clear()
            for item in list(self.requests.values()):
                item['cancel'].set()
                item['_suppress_terminal'] = True
                timer = item.pop('_deadline_timer', None)
                if timer is not None:
                    with contextlib.suppress(Exception):
                        timer.cancel()
            self.requests.clear()
            self.jobs.clear()
            self.terminals.clear()
        self._revoke_desktop()
        self._close_driver('shutdown')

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
            succeeded = False
            try:
                result = {'state': 'done', 'result': self.fetch(token, url, timeout, cookies, proxy, job_id)}
                succeeded = True
            except _SessionStop as exc:
                result = {'state': 'error', 'error': str(exc), 'error_code': exc.reason}
            except ValueError as exc:
                result = {'state': 'error', 'error': str(exc), 'error_code': _value_error_code(exc)}
            except Exception:
                result = {'state': 'error', 'error': '人工验证失败', 'error_code': 'browser_error'}
            with self.lock:
                if succeeded:
                    record = self.scopes.get(token)
                    if record and record['scope'] == scope and record['attempts'] > 0:
                        record['attempts'] -= 1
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
            return {key: value for key, value in item.items() if key in ('state', 'result', 'error', 'error_code')}

    def fetch(self, token, url, timeout, cookies, proxy, job_id=''):
        scope = self._scope(token)
        parsed = urlsplit(url)
        if parsed.scheme not in ('http', 'https') or not parsed.hostname or parsed.username is not None:
            raise ValueError('人工验证目标网址无效')
        host = parsed.hostname
        with self.lock:
            record = self.scopes.get(token)
            if not record:
                raise ValueError('人工验证任务令牌已失效')
            now_mono = time.monotonic()
            effective = min(float(timeout), 300.0)
            if record.get('deadline') is not None:
                effective = min(effective, max(0.0, record['deadline'] - now_mono))
            if effective <= 0:
                raise ValueError('人工验证等待超时')
        session_id = secrets.token_urlsafe(18)
        now_wall = time.time()
        deadline = time.monotonic() + effective
        expires_at = now_wall + effective
        item = {
            'id': session_id, 'scope': scope, 'token': token, 'host': host,
            'status': 'queued', 'phase': 'queued', 'viewable': False, 'needs_interaction': False,
            'stage_started_at': now_wall, 'phase_deadline': expires_at, 'total_deadline': expires_at,
            'terminal_reason': '', 'terminal_at': 0.0,
            'expires_at': expires_at, 'cancel': threading.Event(), 'refresh': threading.Event(),
            'job_id': job_id, '_deadline_mono': deadline, '_watch_epoch': 0, 'extended_seconds': 0.0,
        }
        with self.lock:
            self.requests[session_id] = item
            self._arm_session_deadline_locked(item)
        acquired = False
        touched = False
        success = False
        outcome_reason = 'browser_error'
        watch = _PageWatch(deadline)
        watch_epoch = 0
        manual_fallback_used = False
        manual_fallback_eligible = effective >= MANUAL_FALLBACK_MIN_BUDGET
        operator_prompted = False
        last_problem = ''

        def grant_manual_fallback():
            """Give the operator one bounded window after automatic budget is spent."""
            nonlocal deadline, manual_fallback_used
            manual_fallback_used = True
            grant = float(MANUAL_FALLBACK_SECONDS)
            with self.lock:
                old_expires = float(item.get('expires_at') or 0.0)
                old_total = float(item.get('total_deadline') or old_expires)
                old_mono = float(item.get('_deadline_mono') or deadline)
                item['expires_at'] = old_expires + grant
                item['total_deadline'] = old_total + grant
                item['phase_deadline'] = item['total_deadline']
                item['_deadline_mono'] = old_mono + grant
                record = self.scopes.get(token)
                if record and record.get('deadline') is not None:
                    record['deadline'] = float(record['deadline']) + grant
                job = self.jobs.get(item.get('job_id'))
                if job and job.get('scope') == item.get('scope'):
                    job['expires'] = float(job.get('expires') or 0.0) + grant
                deadline = old_mono + grant
                item['_fallback_pending'] = False
                self._arm_session_deadline_locked(item)
            watch.deadline = deadline

        def check():
            with self.lock:
                record = self.scopes.get(token)
                if not record or record.get('expires', 0) <= time.monotonic():
                    raise _SessionStop('scope_closed', '人工验证任务令牌已失效')
                if record.get('deadline') is not None and time.monotonic() >= record['deadline']:
                    raise _SessionStop('timeout', '人工验证等待超时')
            if item['cancel'].is_set():
                cancel_reason = item.get('_cancel_reason') or 'cancelled'
                message = {'timeout': '人工验证等待超时',
                           'scope_closed': '人工验证任务令牌已失效',
                           'cancelled': '人工验证已取消'}.get(cancel_reason, '人工验证已取消')
                raise _SessionStop(cancel_reason, message)
            if (time.monotonic() >= float(item.get('_deadline_mono') or deadline)
                    or time.time() >= item['expires_at']):
                raise _SessionStop('timeout', '人工验证等待超时')

        def set_phase(phase, status):
            nonlocal operator_prompted
            with self.lock:
                if item.get('_terminal_written'):
                    return
                if item.get('phase') != phase:
                    item['phase'] = phase
                    item['stage_started_at'] = time.time()
                item['status'] = status
                item['viewable'] = False
                item['needs_interaction'] = phase == 'waiting' and not item['cancel'].is_set()
                item['phase_deadline'] = item['total_deadline']
                if phase == 'waiting':
                    operator_prompted = True
                    item['_fallback_pending'] = False

        try:
            while not acquired:
                check(); acquired = self.operation.acquire(timeout=.1)
            check()
            set_phase('starting', 'opening')
            check()
            owner = (token, scope, host.casefold(), proxy, _cookie_key(cookies))
            self._wait_driver_release(check)
            with self.lock:
                reuse = bool(self.driver is not None and self.lease is not None and self.owner == owner)
            if not reuse:
                # A different owner never waits behind another session's idle
                # reuse window: evict it and release the shared desktop first.
                self._close_driver('evict')
                if self.desktop_lock is None:
                    from .tasks import _google_browser_session_lock
                    desktop = _google_browser_session_lock
                else: desktop = self.desktop_lock
                while not desktop.acquire(timeout=.1): check()
                with self.lock: self.lease = desktop
                touched = True
                check()
                set_phase('starting', 'opening')
                if not wait_for_display_ready(check):
                    raise ValueError('X 显示不可用，人工验证浏览器无法启动')
                self.driver = self.driver_factory(proxy)
                with self.lock: self.owner = owner
            else:
                touched = True
                with self.lock:
                    self._cancel_idle_locked()
            with self.lock:
                self.desktop_session = session_id
            set_phase('opening', 'opening')
            check()
            driver = self.driver
            from selenium.common.exceptions import TimeoutException
            if not reuse:
                _inject_browser_cookies(driver, host, cookies)
            check()
            try: driver.get(url)
            except TimeoutException: pass  # A challenge may still be visible and interactive.
            except Exception as exc:
                if item['cancel'].is_set(): check()
                raise _SessionStop('navigation_failed',
                                   f'无法打开 {host}，浏览器连接异常（{type(exc).__name__}）。'
                                   '可重试或跳过该来源。') from None
            check()
            while True:
                if (last_problem == 'challenge' and manual_fallback_eligible
                        and not manual_fallback_used and not operator_prompted
                        and (time.monotonic() >= float(item.get('_deadline_mono') or deadline)
                             or time.time() >= float(item['expires_at']))):
                    # Automatic budget is spent while the challenge is still
                    # auto-solving (never prompted): hand over to the operator
                    # once. A wait already shown to the operator keeps its
                    # configured timeout instead of being silently extended.
                    grant_manual_fallback()
                    set_phase('waiting', 'waiting')
                check()
                with self.lock:
                    refresh_requested = item['refresh'].is_set()
                    if refresh_requested:
                        item['refresh'].clear()
                    epoch = int(item.get('_watch_epoch') or 0)
                    watch_deadline = float(item.get('_deadline_mono') or deadline)
                if epoch != watch_epoch:
                    watch_epoch = epoch
                    watch.reset(keep_challenge=True)
                    watch.deadline = watch_deadline
                if refresh_requested:
                    set_phase('opening', 'opening')
                    check()
                    try:
                        driver.refresh()
                    except TimeoutException:
                        pass
                    except Exception as exc:
                        if item['cancel'].is_set(): check()
                        raise _SessionStop('connection_lost',
                                           f'无法刷新 {host} 的浏览器页面，连接可能已中断（{type(exc).__name__}）。'
                                           '可重试或跳过该来源。') from None
                    watch.reset()
                    watch.deadline = watch_deadline
                    check()
                    continue
                try:
                    html, final_url = driver.page_source, driver.current_url
                except Exception:
                    # A manual click often navigates the page; one transient
                    # read failure during that navigation must not abort the
                    # session. A persistent failure is a browser/connection
                    # error, not a reason to keep the desktop forever.
                    check()
                    if watch.read_failed(time.monotonic()):
                        raise _SessionStop('connection_lost',
                                           f'无法读取 {host} 的浏览器页面，连接可能已中断。'
                                           '可重试或跳过该来源。') from None
                    if item.get('phase') in ('waiting', 'verifying'):
                        set_phase('verifying', 'opening')
                    else:
                        set_phase('opening', 'opening')
                    item['cancel'].wait(.25)
                    continue
                watch.read_ok()
                check()  # Selenium reads can block while cancellation/deadline changes.
                final = urlsplit(final_url)
                if ((final.hostname or '').casefold() != host.casefold()
                        or final.username is not None or final.password is not None):
                    raise _SessionStop('redirect', '验证页面跳转到其他网站，已停止以隔离登录 Cookie')
                probe = (lambda: has_visible_password(driver)) if hasattr(driver, 'execute_script') else None
                problem = page_problem(final_url, html, probe)
                last_problem = problem
                with self.lock:
                    item['_fallback_pending'] = bool(
                        problem == 'challenge' and manual_fallback_eligible
                        and not manual_fallback_used and not operator_prompted)
                if not problem:
                    if len(html.encode('utf-8')) > 12 * 1024 * 1024:
                        raise _SessionStop('page_too_large', '浏览器页面超过大小限制')
                    set_phase('ready', 'opening')
                    check()
                    success = True
                    outcome_reason = 'completed'
                    return {'status': 200, 'url': final_url, 'response': html}
                state = _page_state(driver)
                verdict = watch.observe(problem, state, time.monotonic())
                if verdict == 'manual':
                    if not manual_fallback_eligible or operator_prompted:
                        raise _SessionStop('timeout', '人工验证等待超时')
                    if not manual_fallback_used:
                        grant_manual_fallback()
                if verdict == 'empty-stalled':
                    raise _SessionStop('empty_stalled',
                                       f'{host} 长时间没有返回页面内容，可能连接异常。'
                                       '可重试或跳过该来源。')
                if verdict in ('interactive', 'manual', 'stalled'):
                    # A visible control, a truly stuck challenge or an exhausted
                    # budget is the only time the operator is prompted.
                    set_phase('waiting', 'waiting')
                elif manual_fallback_used and problem == 'challenge':
                    set_phase('waiting', 'waiting')
                elif item.get('phase') in ('waiting', 'verifying'):
                    set_phase('verifying', 'opening')
                else:
                    set_phase('opening', 'opening')
                if item['cancel'].wait(.25):
                    check()
        except _SessionStop as exc:
            outcome_reason = exc.reason
            raise
        except ValueError as exc:
            outcome_reason = _value_error_code(exc) or outcome_reason
            raise
        except Exception:
            outcome_reason = 'browser_error'
            raise _SessionStop('browser_error',
                               '人工验证浏览器启动或操作失败，请检查容器浏览器环境') from None
        finally:
            if success:
                reason = 'completed'
            elif item['cancel'].is_set():
                reason = item.get('_cancel_reason') or 'cancelled'
            else:
                reason = outcome_reason
            with self.lock:
                self._terminate_locked(item, reason)
                if self.desktop_session == session_id:
                    self.desktop_session = None
            if acquired:
                if not success:
                    if touched:
                        self._close_driver(reason)
                else:
                    with self.lock:
                        live = token in self.scopes
                    if not live:
                        self._close_driver('scope_closed')
                    elif self._schedule_idle(token):
                        self._close_driver('idle')
            self._revoke_desktop(session_id)
            if acquired:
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
        # Cross-process desktop lease (study §4.7): (connection, owner) or None.
        # The lease is bound to the holder's control connection: a crashed Go
        # engine releases the desktop on EOF, never keeps :99 hostage.
        self.browser_lease = None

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
        if proc is None: return
        try:
            if proc.poll() is None:
                try: proc.terminate()
                except OSError: pass
                try: proc.wait(timeout=5)
                except Exception:
                    try: proc.kill()
                    except OSError: pass
                    try: proc.wait(timeout=5)
                    except Exception: pass
        finally:
            try: proc.poll()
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
                    'vnc_started': bool(self.vnc_proc and self.vnc_proc.poll() is None),
                    'browser_lease_owner': self.browser_lease[1] if self.browser_lease else None}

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
                line = connection.recv(256).decode(errors='replace').strip()
                parts = line.split(' ', 1)
                command = parts[0] if parts else ''
                if command == 'vnc-start':
                    try: self.ensure_vnc()
                    except RuntimeError as exc: reply = f'error {exc}'
                    else: reply = 'ok'
                elif command == 'status': reply = json.dumps(self.status())
                elif command == 'browser-acquire':
                    owner = parts[1].strip() if len(parts) > 1 else ''
                    if not owner:
                        connection.sendall(b'error missing owner\n')
                        return
                    with self.lock:
                        if self.browser_lease is not None:
                            reply = 'error desktop busy'
                        else:
                            self.browser_lease = (connection, owner)
                            reply = 'ok'
                    connection.sendall(reply.encode() + b'\n')
                    if reply != 'ok':
                        return
                    # Lease held: keep the connection open until the holder
                    # releases or disconnects (EOF releases automatically).
                    connection.settimeout(None)
                    try:
                        while True:
                            data = connection.recv(256)
                            if not data:
                                break
                            msg = data.decode(errors='replace').strip()
                            if msg == 'browser-release':
                                connection.sendall(b'ok\n')
                                break
                            connection.sendall(b'error unknown command\n')
                    except OSError:
                        pass
                    finally:
                        with self.lock:
                            if self.browser_lease is not None and self.browser_lease[0] is connection:
                                self.browser_lease = None
                    return
                elif command == 'browser-release':
                    with self.lock:
                        if self.browser_lease is not None and self.browser_lease[0] is connection:
                            self.browser_lease = None
                    connection.sendall(b'ok\n')
                    return
                else:
                    reply = 'error unknown command'
                connection.sendall(reply.encode() + b'\n')
            except OSError:
                pass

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
            lease, self.browser_lease = self.browser_lease, None
        if lease is not None:
            # Wake the holder thread so a shutting-down supervisor never
            # leaves a blocked lease connection behind.
            with contextlib.suppress(OSError):
                lease[0].shutdown(socket.SHUT_RDWR)
            with contextlib.suppress(OSError):
                lease[0].close()
        self.stop_control()


class DesktopLeaseClient:
    """Cross-process desktop lease over the supervisor control socket.

    The Python Google-image browser (headed on :99) and the Go manual browser
    must never drive the same desktop at once (study §4.7). The lease is bound
    to this connection: closing it (or crashing) releases the desktop. Against
    an old supervisor without browser-acquire the client reports unsupported
    and the caller keeps the legacy in-process-only behaviour.
    """

    def __init__(self, path=None, owner=None):
        self.path = path or os.environ.get('JAVSP_XDESKTOP_CONTROL') or CONTROL_SOCKET
        self.owner = owner or f'python-google-{os.getpid()}'
        self.conn = None

    def _connect(self):
        family = getattr(socket, 'AF_UNIX', None)
        if family is None:
            return None  # no AF_UNIX on this host: legacy behaviour
        try:
            conn = socket.socket(family, socket.SOCK_STREAM)
            conn.settimeout(2.0)
            conn.connect(self.path)
            return conn
        except OSError:
            return None  # supervisor absent: legacy behaviour

    def acquire(self, timeout=30.0):
        """Hold the lease, retrying while another owner has the desktop.

        Returns True when held, False when no lease-capable supervisor is
        reachable. Raises RuntimeError when the desktop stays busy past the
        timeout (same shape as the in-process lock's failure).
        """
        deadline = time.monotonic() + max(0.0, float(timeout))
        while True:
            conn = self._connect()
            if conn is None:
                return False
            try:
                conn.sendall(f'browser-acquire {self.owner}\n'.encode())
                reply = b''
                while not reply.endswith(b'\n'):
                    chunk = conn.recv(256)
                    if not chunk:
                        break
                    reply += chunk
                text = reply.decode(errors='replace').strip()
            except OSError:
                text = ''
            if text == 'ok':
                conn.settimeout(None)
                self.conn = conn
                return True
            with contextlib.suppress(OSError):
                conn.close()
            if 'unknown command' in text:
                return False
            if time.monotonic() >= deadline:
                raise RuntimeError('桌面正被其他浏览器任务占用，请稍后重试')
            time.sleep(.1)

    def release(self):
        conn, self.conn = self.conn, None
        if conn is None:
            return
        with contextlib.suppress(OSError):
            conn.settimeout(2.0)
            conn.sendall(b'browser-release\n')
        with contextlib.suppress(OSError):
            conn.close()

    def __enter__(self):
        self.acquire()
        return self

    def __exit__(self, *exc):
        self.release()
        return False


def acquire_desktop_lease(timeout=30.0):
    """Acquire the shared desktop lease for a headed Python browser session.

    Returns a held DesktopLeaseClient, or None when no lease-capable supervisor
    is reachable (single-process deployments keep the in-process lock only).
    """
    client = DesktopLeaseClient()
    if client.acquire(timeout=timeout):
        return client
    return None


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
