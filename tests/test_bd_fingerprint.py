"""TDD checks for item 183: stealth fingerprint (D) and CookieCloud clearance passthrough (B)."""
import os
import shutil
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

from javsp_web import browser_manager, browser_stealth, cookiecloud


def chrome_binary():
    return (os.environ.get('JAVSP_GOOGLE_CHROMIUM') or shutil.which('chromium')
            or shutil.which('chromium-browser') or shutil.which('google-chrome')
            or (r'C:\Program Files\Google\Chrome\Application\chrome.exe'
                if os.path.exists(r'C:\Program Files\Google\Chrome\Application\chrome.exe') else '')
            or (r'C:\Program Files (x86)\Google\Chrome\Application\chrome.exe'
                if os.path.exists(r'C:\Program Files (x86)\Google\Chrome\Application\chrome.exe') else ''))


def chrome_driver_binary():
    found = (os.environ.get('JAVSP_GOOGLE_CHROMEDRIVER') or shutil.which('chromedriver')
             or shutil.which('chromium-driver') or shutil.which('chromedriver.exe'))
    if found:
        return found
    cache = Path.home() / '.cache' / 'selenium' / 'chromedriver'
    if cache.exists():
        for candidate in sorted(cache.rglob('chromedriver*')):
            if candidate.is_file():
                return str(candidate)
    return ''


@unittest.skipUnless(chrome_binary() and chrome_driver_binary(), 'Chromium/chromedriver 不可用')
class RealChromiumMixin:
    def real_driver(self, stealth=True):
        from selenium import webdriver
        from selenium.webdriver.chrome.options import Options
        from selenium.webdriver.chrome.service import Service
        options = Options()
        options.binary_location = chrome_binary()
        for argument in ('--headless=new', '--no-sandbox', '--disable-dev-shm-usage',
                         '--window-size=1440,900', '--lang=zh-CN'):
            options.add_argument(argument)
        if stealth:
            browser_stealth.configure_options(options, binary='')
        driver = webdriver.Chrome(service=Service(executable_path=chrome_driver_binary()), options=options)
        if stealth:
            browser_stealth.install(driver)
        driver.set_page_load_timeout(15)
        return driver


class CookieCloudMetadataTests(unittest.TestCase):
    def test_cookie_pairs_preserves_cookie_metadata(self):
        data = {'f101w.com': [{
            'domain': '.f101w.com', 'name': 'cf_clearance', 'value': 'clearance-value',
            'path': '/cn', 'expirationDate': 1893456000, 'secure': True, 'httpOnly': True,
            'sameSite': 'no_restriction',
        }, {
            'domain': 'www.f101w.com', 'name': 'session', 'value': 'session-value',
            'path': '/', 'session': True, 'secure': True, 'httpOnly': True, 'sameSite': 'lax',
        }]}
        pairs = cookiecloud._cookie_pairs(data)
        clearance = pairs['f101w.com']['cf_clearance']
        self.assertEqual(clearance['value'], 'clearance-value')
        self.assertEqual(clearance['domain'], '.f101w.com')
        self.assertEqual(clearance['path'], '/cn')
        self.assertEqual(clearance['expires'], 1893456000)
        self.assertIs(clearance['secure'], True)
        self.assertIs(clearance['httpOnly'], True)
        self.assertEqual(clearance['sameSite'], 'no_restriction')
        session = pairs['www.f101w.com']['session']
        self.assertIs(session['secure'], True)
        self.assertIs(session['httpOnly'], True)
        self.assertEqual(session['sameSite'], 'lax')
        self.assertEqual(cookiecloud.cookie_value(session), 'session-value')

    def test_legacy_flat_collection_still_normalizes_to_metadata(self):
        pairs = cookiecloud._cookie_pairs({'example.com': {'session': 'flat-value'}})
        entry = pairs['example.com']['session']
        self.assertEqual(entry['value'], 'flat-value')
        self.assertEqual(entry['domain'], 'example.com')
        self.assertEqual(entry['path'], '/')
        self.assertEqual(cookiecloud.cookie_value(entry), 'flat-value')
        self.assertEqual(cookiecloud.cookie_value('plain'), 'plain')


class StealthConfigurationTests(unittest.TestCase):
    def test_stealth_options_and_linux_user_agent(self):
        from selenium.webdriver.chrome.options import Options
        options = Options()
        browser_stealth.configure_options(options, binary='')
        self.assertEqual(options.experimental_options.get('excludeSwitches'), ['enable-automation'])
        self.assertIs(options.experimental_options.get('useAutomationExtension'), False)
        self.assertIn('--disable-blink-features=AutomationControlled', options.arguments)
        ua = browser_stealth.user_agent_for('158.0.8127.91')
        self.assertIn('X11; Linux x86_64', ua)
        self.assertIn('Chrome/158.0.0.0', ua)
        self.assertNotIn('Headless', ua)

    def test_install_registers_new_document_script_before_any_navigation(self):
        class FakeDriver:
            capabilities = {'browserVersion': '158.0.8127.91'}
            def __init__(self):
                self.commands = []
            def execute_cdp_cmd(self, command, params):
                self.commands.append((command, params))
                return {}

        driver = FakeDriver()
        browser_stealth.install(driver)
        commands = [name for name, _ in driver.commands]
        self.assertIn('Page.addScriptToEvaluateOnNewDocument', commands)
        script = next(params['source'] for name, params in driver.commands
                      if name == 'Page.addScriptToEvaluateOnNewDocument')
        self.assertIn('webdriver', script)
        self.assertIn('zh-CN', script)
        ua_commands = [params.get('userAgent', '') for name, params in driver.commands
                       if name == 'Network.setUserAgentOverride']
        if ua_commands:
            self.assertIn('Chrome/158.0.0.0', ua_commands[0])
            self.assertNotIn('Headless', ua_commands[0])

    def test_create_driver_applies_stealth_and_installs_before_returning(self):
        class FakeDriver:
            capabilities = {'browserVersion': '158.0.8127.91'}
            def __init__(self):
                self.commands = []
            def execute_cdp_cmd(self, command, params):
                self.commands.append((command, params))
                return {}
            def set_page_load_timeout(self, value): pass
            def set_window_position(self, x, y): pass
            def set_window_size(self, width, height): pass
            def quit(self): pass

        fake = FakeDriver()
        captured = {}

        def fake_chrome(**kwargs):
            captured.update(kwargs)
            return fake

        env = {'JAVSP_GOOGLE_BROWSER_VNC': '1', 'JAVSP_GOOGLE_CHROMIUM': '/fake/chromium',
               'JAVSP_GOOGLE_CHROMEDRIVER': '/fake/chromedriver', 'JAVSP_BROWSER_STEALTH': '1',
               'JAVSP_BROWSER_UC': '0'}
        with patch.dict(os.environ, env), \
                patch('selenium.webdriver.Chrome', side_effect=fake_chrome), \
                patch.object(browser_manager, 'ReapingChromeService', lambda **kw: kw):
            created = browser_manager.create_driver('')
        self.assertIs(created, fake)
        options = captured['options']
        self.assertEqual(options.experimental_options.get('excludeSwitches'), ['enable-automation'])
        self.assertIs(options.experimental_options.get('useAutomationExtension'), False)
        self.assertIn('--disable-blink-features=AutomationControlled', options.arguments)
        commands = [name for name, _ in fake.commands]
        self.assertIn('Page.addScriptToEvaluateOnNewDocument', commands)


@unittest.skipUnless(chrome_binary() and chrome_driver_binary(), 'Chromium/chromedriver 不可用')
class RealStealthTests(RealChromiumMixin, unittest.TestCase):
    def test_real_browser_hides_webdriver_and_has_consistent_fingerprint(self):
        driver = self.real_driver(stealth=True)
        self.addCleanup(driver.quit)
        driver.get('data:text/html,<html><title>stealth</title><body>ok</body></html>')
        result = driver.execute_script(r'''
            return (() => {
              const plugins = navigator.plugins;
              const mimeTypes = navigator.mimeTypes;
              let renderer = null;
              const proto = window.WebGLRenderingContext && WebGLRenderingContext.prototype;
              if (proto) renderer = proto.getParameter.call({}, 0x9246);
              return {
                webdriver: navigator.webdriver,
                languages: Array.from(navigator.languages || []),
                plugins: plugins ? plugins.length : 0,
                mimeTypes: mimeTypes ? mimeTypes.length : 0,
                platform: navigator.platform,
                hardwareConcurrency: navigator.hardwareConcurrency,
                deviceMemory: navigator.deviceMemory,
                chromeRuntime: !!(window.chrome && window.chrome.runtime),
                renderer: renderer,
                userAgent: navigator.userAgent,
              };
            })()
        ''')
        self.assertNotEqual(result['webdriver'], True)
        self.assertIn('zh-CN', result['languages'])
        self.assertGreater(result['plugins'], 0)
        self.assertGreater(result['mimeTypes'], 0)
        self.assertEqual(result['platform'], 'Linux x86_64')
        self.assertEqual(result['hardwareConcurrency'], 8)
        self.assertEqual(result['deviceMemory'], 8)
        self.assertTrue(result['chromeRuntime'])
        self.assertIn('ANGLE (Intel', result['renderer'])
        self.assertIn('X11; Linux x86_64', result['userAgent'])
        major = str(driver.capabilities.get('browserVersion') or '').split('.')[0]
        self.assertTrue(major)
        self.assertIn(f'Chrome/{major}.0.0.0', result['userAgent'])
        self.assertNotIn('Headless', result['userAgent'])
        permission = driver.execute_script(
            "return navigator.permissions.query({name:'notifications'}).then(r => r.state);")
        self.assertEqual(permission, driver.execute_script('return Notification.permission;'))


class BrowserCookieInjectionTests(unittest.TestCase):
    def manager_with(self, factory):
        manager = browser_manager.BrowserManager(driver_factory=factory, desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token = manager.register_scope('cookie-test')['JAVSP_MANUAL_BROWSER_TOKEN']
        return manager, token

    def test_cookiecloud_clearance_is_injected_before_first_navigation_with_metadata(self):
        class CdpDriver:
            def __init__(self):
                self.current_url = 'about:blank'
                self.page_source = '<html><title>Film</title><body>ok</body></html>'
                self.events = []
            def execute_cdp_cmd(self, command, params):
                self.events.append((command, dict(params)))
                return True
            def get(self, url):
                self.events.append(('get', url))
                self.current_url = url
            def add_cookie(self, cookie):
                self.events.append(('add_cookie', cookie))
            def refresh(self): pass
            def quit(self): self.quit_called = True

        driver = CdpDriver()
        manager, token = self.manager_with(lambda proxy: driver)
        clearance = {
            'value': 'clearance-value', 'domain': '.site.test', 'path': '/cn',
            'expires': 1893456000, 'secure': True, 'httpOnly': True, 'sameSite': 'no_restriction',
        }
        session = {
            'value': 'session-value', 'domain': 'site.test', 'path': '/',
            'expires': None, 'secure': True, 'httpOnly': True, 'sameSite': 'lax',
        }
        result = manager.fetch(token, 'https://site.test/', 2,
                               {'cf_clearance': clearance, 'session': session}, '')
        self.assertIn('Film', result['response'])
        commands = [(name, params) for name, params in driver.events if name == 'Network.setCookie']
        self.assertTrue(commands)
        get_index = next(i for i, event in enumerate(driver.events) if event[0] == 'get')
        cookie_indexes = [i for i, event in enumerate(driver.events) if event[0] == 'Network.setCookie']
        self.assertLess(max(cookie_indexes), get_index)
        by_name = {params['name']: params for _, params in commands}
        self.assertIn('cf_clearance', by_name)
        self.assertIn('session', by_name)
        cf = by_name['cf_clearance']
        self.assertEqual(cf['value'], 'clearance-value')
        self.assertEqual(cf['domain'], '.site.test')
        self.assertEqual(cf['path'], '/cn')
        self.assertEqual(cf['expires'], 1893456000)
        self.assertIs(cf['secure'], True)
        self.assertIs(cf['httpOnly'], True)
        self.assertEqual(cf['sameSite'], 'None')
        self.assertEqual(by_name['session']['sameSite'], 'Lax')

    def test_cookie_switch_off_and_non_cookiecloud_sources_keep_filtering_clearance(self):
        class CdpDriver:
            def __init__(self):
                self.current_url = 'about:blank'
                self.page_source = '<html><title>Film</title><body>ok</body></html>'
                self.set_cookies = []
                self.gets = []
            def execute_cdp_cmd(self, command, params):
                if command == 'Network.setCookie':
                    self.set_cookies.append(dict(params))
                return True
            def get(self, url):
                self.gets.append(url)
                self.current_url = url
            def quit(self): pass

        clearance = {'value': 'cloud-value', 'domain': 'site.test', 'path': '/',
                     'expires': None, 'secure': True, 'httpOnly': True, 'sameSite': None}
        driver = CdpDriver()
        manager, token = self.manager_with(lambda proxy: driver)
        with patch.dict(os.environ, {'JAVSP_CF_COOKIE_PASSTHROUGH': '0'}):
            manager.fetch(token, 'https://site.test/', 2,
                          {'cf_clearance': clearance, 'session': 'login'}, '')
        self.assertEqual([c['name'] for c in driver.set_cookies], ['session'])

        driver2 = CdpDriver()
        manager2, token2 = self.manager_with(lambda proxy: driver2)
        with patch.dict(os.environ, {'JAVSP_CF_COOKIE_PASSTHROUGH': '1'}):
            manager2.fetch(token2, 'https://site.test/', 2,
                           {'cf_clearance': 'plain-non-cookiecloud', 'session': 'login'}, '')
        self.assertEqual([c['name'] for c in driver2.set_cookies], ['session'])


@unittest.skipUnless(chrome_binary() and chrome_driver_binary(), 'Chromium/chromedriver 不可用')
class RealFirstRequestCookieTests(RealChromiumMixin, unittest.TestCase):
    def test_first_navigation_already_carries_clearance_and_keeps_metadata(self):
        seen = {}

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_): pass
            def do_GET(self):
                seen.setdefault('requests', []).append((self.path, self.headers.get('Cookie', '')))
                body = b'<html><title>Film</title><body>ok</body></html>'
                self.send_response(200)
                self.send_header('Content-Type', 'text/html; charset=utf-8')
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        url = f'http://127.0.0.1:{server.server_port}/cn/vl_bestrated.php?mode=1&page=1'

        created = []
        test = self

        def factory(proxy):
            driver = test.real_driver(stealth=True)
            created.append(driver)
            return driver

        manager = browser_manager.BrowserManager(driver_factory=factory, desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token = manager.register_scope('first-request')['JAVSP_MANUAL_BROWSER_TOKEN']
        expires = int(time.time()) + 30 * 86400
        clearance = {
            'value': 'clearance-value', 'domain': '127.0.0.1', 'path': '/',
            'expires': expires, 'secure': False, 'httpOnly': True, 'sameSite': 'lax',
        }
        session = {
            'value': 'session-value', 'domain': '127.0.0.1', 'path': '/',
            'expires': None, 'secure': False, 'httpOnly': True, 'sameSite': None,
        }
        result = manager.fetch(token, url, 5, {'cf_clearance': clearance, 'session': session}, '')
        self.assertIn('Film', result['response'])
        ranking = [cookie for path, cookie in seen.get('requests', []) if path.startswith('/cn/vl_bestrated.php')]
        self.assertEqual(len(ranking), 1)
        self.assertIn('cf_clearance=clearance-value', ranking[0])
        self.assertIn('session=session-value', ranking[0])
        cookies = created[0].execute_cdp_cmd('Network.getCookies', {'urls': [url]})['cookies']
        by_name = {item['name']: item for item in cookies}
        self.assertEqual(by_name['cf_clearance']['path'], '/')
        self.assertIs(by_name['cf_clearance']['httpOnly'], True)
        self.assertEqual(by_name['cf_clearance']['sameSite'], 'Lax')
        self.assertAlmostEqual(by_name['cf_clearance']['expires'], expires, delta=5)


if __name__ == '__main__':
    unittest.main()
