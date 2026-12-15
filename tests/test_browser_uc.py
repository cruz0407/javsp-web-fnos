"""Real Chromium checks that the optional undetected-chromedriver mode removes cdc_ and webdriver."""
import os
import shutil
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from javsp_web import browser_manager, browser_uc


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


class BrowserUcConfigTests(unittest.TestCase):
    def test_uc_switch_defaults_on_and_configures_automation_flags(self):
        from selenium.webdriver.chrome.options import Options
        with patch.dict(os.environ, {}, clear=False):
            os.environ.pop('JAVSP_BROWSER_UC', None)
            self.assertTrue(browser_uc.enabled())
        for value in ('0', 'false', 'off', 'no', 'FALSE'):
            with patch.dict(os.environ, {'JAVSP_BROWSER_UC': value}):
                self.assertFalse(browser_uc.enabled(), value)
        for value in ('1', 'true', 'on', 'yes'):
            with patch.dict(os.environ, {'JAVSP_BROWSER_UC': value}):
                self.assertTrue(browser_uc.enabled(), value)
        options = Options()
        browser_uc.configure_options(options)
        self.assertEqual(options.experimental_options.get('excludeSwitches'), ['enable-automation'])
        self.assertIs(options.experimental_options.get('useAutomationExtension'), False)
        self.assertIn('--disable-blink-features=AutomationControlled', options.arguments)

    def test_patched_driver_copy_is_cached_and_not_the_packaged_binary(self):
        if not chrome_driver_binary():
            self.skipTest('chromedriver 不可用')
        with tempfile.TemporaryDirectory() as cache:
            with patch.dict(os.environ, {'JAVSP_UC_CHROMEDRIVER_DIR': cache}):
                first = browser_uc.patched_driver(chrome_driver_binary())
                second = browser_uc.patched_driver(chrome_driver_binary())
            self.assertEqual(first, second)
            self.assertNotEqual(os.path.realpath(first), os.path.realpath(chrome_driver_binary()))
            self.assertTrue(browser_uc.is_patched(first))

    def test_create_driver_uses_patched_driver_only_when_uc_enabled(self):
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

        captured = []
        def fake_chrome(**kwargs):
            captured.append(kwargs)
            return FakeDriver()

        base_env = {'JAVSP_GOOGLE_BROWSER_VNC': '1', 'JAVSP_GOOGLE_CHROMIUM': '/fake/chromium',
                    'JAVSP_GOOGLE_CHROMEDRIVER': '/fake/chromedriver', 'JAVSP_BROWSER_STEALTH': '0'}
        with patch.dict(os.environ, base_env | {'JAVSP_BROWSER_UC': '0'}), \
                patch('selenium.webdriver.Chrome', side_effect=fake_chrome), \
                patch.object(browser_manager, 'ReapingChromeService', lambda **kw: kw), \
                patch.object(browser_uc, 'patched_driver') as patched:
            browser_manager.create_driver('')
        patched.assert_not_called()
        self.assertEqual(captured[0]['service']['executable_path'], '/fake/chromedriver')

        captured.clear()
        with patch.dict(os.environ, base_env), \
                patch('selenium.webdriver.Chrome', side_effect=fake_chrome), \
                patch.object(browser_manager, 'ReapingChromeService', lambda **kw: kw), \
                patch.object(browser_uc, 'patched_driver', return_value='/cache/patched-chromedriver') as patched:
            os.environ.pop('JAVSP_BROWSER_UC', None)
            browser_manager.create_driver('')
        patched.assert_called_once_with('/fake/chromedriver')
        self.assertEqual(captured[0]['service']['executable_path'], '/cache/patched-chromedriver')


@unittest.skipUnless(chrome_binary() and chrome_driver_binary(), 'Chromium/chromedriver 不可用')
class RealChromiumUcTests(unittest.TestCase):
    def test_uc_mode_hides_webdriver_and_removes_cdc_vars_without_stealth_js(self):
        from selenium import webdriver
        from selenium.webdriver.chrome.options import Options
        from selenium.webdriver.chrome.service import Service
        with tempfile.TemporaryDirectory() as cache:
            with patch.dict(os.environ, {'JAVSP_UC_CHROMEDRIVER_DIR': cache}):
                patched = browser_uc.patched_driver(chrome_driver_binary())
            options = Options()
            options.binary_location = chrome_binary()
            for argument in ('--headless=new', '--no-sandbox', '--disable-dev-shm-usage',
                             '--window-size=1440,900', '--lang=zh-CN'):
                options.add_argument(argument)
            browser_uc.configure_options(options)
            driver = webdriver.Chrome(service=Service(executable_path=patched), options=options)
            try:
                driver.get('data:text/html,<html><body>ok</body></html>')
                result = driver.execute_script(r'''
                    return {
                      webdriver: navigator.webdriver,
                      webdriverNotTrue: navigator.webdriver !== true,
                      cdc: Object.keys(window).filter((key) => key.toLowerCase().includes('cdc')),
                    };
                ''')
            finally:
                driver.quit()
        self.assertTrue(result['webdriverNotTrue'], result)
        self.assertEqual(result['cdc'], [], result)


if __name__ == '__main__':
    unittest.main()
