"""Self-contained Chromium fingerprint hardening for the manual browser.

The container ships Debian Chromium; undetected-chromedriver is not used because
it patches Selenium's driver startup and conflicts with ReapingChromeService.
Options and a CDP new-document script cover the same browser-level signals while
leaving subreaper/proxy/window-size/noVNC behaviour untouched.
"""
from __future__ import annotations

import os
import re
import subprocess

_CFG_ENV = 'JAVSP_BROWSER_STEALTH'
_PLATFORM = 'Linux x86_64'
_FALLBACK_MAJOR = '131'


def enabled():
    """Stealth is on unless explicitly disabled with 0/false/off/no."""
    return os.environ.get(_CFG_ENV, '1').strip().lower() not in ('0', 'false', 'off', 'no')


def chrome_major(version):
    match = re.search(r'\b(\d+)(?:\.\d+)*', str(version or ''))
    return match[1] if match else ''


def detect_version(binary):
    """Best-effort Chromium version from --version; empty when unavailable."""
    if not binary:
        return ''
    try:
        completed = subprocess.run([str(binary), '--version'], capture_output=True,
                                   timeout=3, check=False)
        text = (completed.stdout or b'').decode('utf-8', 'replace') + ' ' + \
               (completed.stderr or b'').decode('utf-8', 'replace')
    except (OSError, ValueError, subprocess.SubprocessError):
        return ''
    match = re.search(r'\b(\d+)\.\d+\.\d+(?:\.\d+)?\b', text)
    return match[0] if match else ''


def user_agent_for(version):
    major = chrome_major(version) or _FALLBACK_MAJOR
    return (f'Mozilla/5.0 (X11; {_PLATFORM}) AppleWebKit/537.36 '
            f'(KHTML, like Gecko) Chrome/{major}.0.0.0 Safari/537.36')


def configure_options(options, binary=''):
    """Apply launch flags that remove the obvious automation fingerprint."""
    options.add_experimental_option('excludeSwitches', ['enable-automation'])
    options.add_experimental_option('useAutomationExtension', False)
    options.add_argument('--disable-blink-features=AutomationControlled')
    options.add_argument('--lang=zh-CN')
    options.add_experimental_option('prefs', {'intl.accept_languages': 'zh-CN,zh'})
    version = detect_version(binary)
    if version:
        options.add_argument('--user-agent=' + user_agent_for(version))
    return options


STEALTH_JS = r"""
(() => {
  const defineGetter = (obj, prop, getter) => {
    try { Object.defineProperty(obj, prop, {get: getter, configurable: true}); } catch (error) {}
  };
  defineGetter(Navigator.prototype, 'webdriver', () => undefined);
  defineGetter(navigator, 'webdriver', () => undefined);
  defineGetter(Navigator.prototype, 'languages', () => ['zh-CN', 'zh']);
  defineGetter(navigator, 'languages', () => ['zh-CN', 'zh']);
  defineGetter(Navigator.prototype, 'language', () => 'zh-CN');
  defineGetter(Navigator.prototype, 'platform', () => 'Linux x86_64');
  defineGetter(Navigator.prototype, 'hardwareConcurrency', () => 8);
  defineGetter(Navigator.prototype, 'deviceMemory', () => 8);

  const makeMime = (type, suffixes, description, plugin) => ({
    type, suffixes, description, enabledPlugin: plugin,
  });
  const makeList = (items) => {
    const list = {};
    items.forEach((item, index) => {
      list[index] = item;
      if (item.name) list[item.name] = item;
      if (item.type) list[item.type] = item;
    });
    Object.defineProperty(list, 'length', {value: items.length, enumerable: false});
    list.item = (index) => items[index] || null;
    list.namedItem = (name) => items.find((item) => item.name === name || item.type === name) || null;
    list.refresh = () => {};
    try { Object.defineProperty(list, Symbol.iterator, {value: function* () { yield* items; }}); } catch (error) {}
    return list;
  };
  const pluginNames = [
    ['PDF Viewer', 'internal-pdf-viewer', 'Portable Document Format'],
    ['Chrome PDF Viewer', 'internal-pdf-viewer', 'Portable Document Format'],
    ['Chromium PDF Viewer', 'internal-pdf-viewer', 'Portable Document Format'],
    ['Microsoft Edge PDF Viewer', 'internal-pdf-viewer', 'Portable Document Format'],
    ['WebKit built-in PDF', 'internal-pdf-viewer', 'Portable Document Format'],
  ];
  const plugins = pluginNames.map(([name, filename, description]) => ({
    name, filename, description, length: 2,
  }));
  const pdfPlugin = plugins[0];
  const mimeTypes = [
    makeMime('application/pdf', 'pdf', 'Portable Document Format', pdfPlugin),
    makeMime('text/pdf', 'pdf', 'Portable Document Format', pdfPlugin),
  ];
  pdfPlugin[0] = mimeTypes[0];
  pdfPlugin[1] = mimeTypes[1];
  pdfPlugin.item = (index) => mimeTypes[index] || null;
  pdfPlugin.namedItem = (name) => mimeTypes.find((item) => item.type === name) || null;
  const pluginList = makeList(plugins);
  const mimeList = makeList(mimeTypes);
  defineGetter(Navigator.prototype, 'plugins', () => pluginList);
  defineGetter(navigator, 'plugins', () => pluginList);
  defineGetter(Navigator.prototype, 'mimeTypes', () => mimeList);
  defineGetter(navigator, 'mimeTypes', () => mimeList);

  if (window.Permissions && Permissions.prototype) {
    const originalQuery = Permissions.prototype.query;
    Permissions.prototype.query = function (parameters) {
      if (parameters && parameters.name === 'notifications' && window.Notification) {
        return Promise.resolve({state: Notification.permission, onchange: null});
      }
      return originalQuery.apply(this, arguments);
    };
  }

  window.chrome = window.chrome || {};
  if (!window.chrome.runtime) {
    window.chrome.runtime = {
      connect: function () {},
      sendMessage: function () {},
      onConnect: {addListener: function () {}, removeListener: function () {}},
      onMessage: {addListener: function () {}, removeListener: function () {}},
    };
  }

  const patchWebGL = (proto) => {
    if (!proto || !proto.getParameter) return;
    const original = proto.getParameter;
    proto.getParameter = function (parameter) {
      if (parameter === 0x9245) return 'Google Inc. (Intel)';
      if (parameter === 0x9246) {
        return 'ANGLE (Intel, Mesa Intel(R) UHD Graphics 630 (CFL GT2), OpenGL 4.6 (Core Profile) Mesa 23.2.1)';
      }
      return original.apply(this, arguments);
    };
  };
  if (window.WebGLRenderingContext) patchWebGL(WebGLRenderingContext.prototype);
  if (window.WebGL2RenderingContext) patchWebGL(WebGL2RenderingContext.prototype);
})();
"""


def install(driver, binary=''):
    """Register the stealth script on the CDP page agent before navigation."""
    version = ''
    try:
        capabilities = getattr(driver, 'capabilities', None) or {}
        version = str(capabilities.get('browserVersion') or capabilities.get('version') or '')
    except Exception:
        version = ''
    if not version and binary:
        version = detect_version(binary)
    if version:
        try:
            driver.execute_cdp_cmd('Network.setUserAgentOverride', {
                'userAgent': user_agent_for(version),
                'acceptLanguage': 'zh-CN,zh',
                'platform': _PLATFORM,
            })
        except Exception:
            pass
    driver.execute_cdp_cmd('Page.addScriptToEvaluateOnNewDocument', {'source': STEALTH_JS})
