"""One visible, task-scoped browser; shares the desktop lease with Google search."""
import hashlib
import os
import re
import secrets
import shutil
import threading
import time
from urllib.parse import urlsplit

from .entry_tls import internal_scheme


def page_problem(url, html):
    path = urlsplit(url).path.lower().rstrip('/')
    sample = html[:256_000].lower()
    if path in ('/login', '/signin', '/sign_in', '/users/sign_in', '/doc/driver-verify', '/pay', '/subscribe') or re.search(r'<input[^>]+type\s*=\s*[\"\']password', sample):
        return 'login'
    if re.search(r'<title[^>]*>\s*(just a moment|attention required)', sample):
        return 'challenge'
    if not html.strip() or urlsplit(url).scheme not in ('http', 'https') or '<title>privacy error' in sample:
        return 'empty'
    return ''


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
                    # session. check() still enforces cancel and the deadline.
                    item['status'] = 'waiting'
                    item['cancel'].wait(.25)
                    continue
                check()  # Selenium reads can block while cancellation/deadline changes.
                final = urlsplit(final_url)
                if ((final.hostname or '').casefold() != parsed.hostname.casefold()
                        or final.username is not None or final.password is not None):
                    raise ValueError('验证页面跳转到其他网站，已停止以隔离登录 Cookie')
                problem = page_problem(final_url, html)
                if not problem:
                    if len(html.encode('utf-8')) > 12 * 1024 * 1024: raise ValueError('浏览器页面超过大小限制')
                    success = True
                    return {'status': 200, 'url': final_url, 'response': html}
                item['status'] = 'waiting'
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
