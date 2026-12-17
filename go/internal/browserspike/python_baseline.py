#!/usr/bin/env python3
"""191·P3a Python UC baseline arm (A/B at the same exit as the Go spike).

Runs the production BrowserManager driver stack (Selenium + UC-patched
chromedriver + browser_stealth.py) against the same three §5.2 targets and
writes a JSON summary shaped like the Go spike's RoundResult. It does not
modify any business code; the optional --coherent-windows flag only adapts the
production Linux-hardcoded UA/platform strings in-memory so a Windows-host A/B
is not invalidated by an artificial Linux-UA/Windows-Sec-CH-UA mismatch.
"""
from __future__ import annotations

import argparse
import contextlib
import json
import os
import re
import shutil
import subprocess
import sys
import time
from pathlib import Path
from urllib.parse import urlsplit
from urllib.request import Request, urlopen

ROOT = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT))

import javsp_web.browser_stealth as bs  # noqa: E402
from javsp_web import browser_manager as bm  # noqa: E402

SITES = {
    'f101w': {
        'url': 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1',
        'verify': lambda html: (
            len(re.findall(r'class="[^"]*\bvideo\b[^"]*"', html)) >= 5
            and html.count('class="id"') >= 5,
            {
                'videothumblist': len(re.findall(r'class="[^"]*\bvideothumblist\b[^"]*"', html)),
                'video_cards': len(re.findall(r'class="[^"]*\bvideo\b[^"]*"', html)),
                'class_id': html.count('class="id"'),
            },
        ),
    },
    'javlibrary': {
        'url': 'https://www.javlibrary.com/cn/vl_bestrated.php?&mode=1&page=1',
        'verify': lambda html: (
            len(re.findall(r'class="[^"]*\bvideo\b[^"]*"', html)) >= 5
            and html.count('class="id"') >= 5,
            {
                'videothumblist': len(re.findall(r'class="[^"]*\bvideothumblist\b[^"]*"', html)),
                'video_cards': len(re.findall(r'class="[^"]*\bvideo\b[^"]*"', html)),
                'class_id': html.count('class="id"'),
            },
        ),
    },
    'javdb': {
        'url': 'https://javdb.com/rankings/movies?p=daily&t=censored&locale=en',
        'verify': lambda html: (
            len(re.findall(r'class="[^"]*\bmain-title\b[^"]*"', html)) >= 1
            and len(re.findall(r'class="[^"]*\bvideo-title\b[^"]*"', html)) >= 5,
            {
                'main_title': len(re.findall(r'class="[^"]*\bmain-title\b[^"]*"', html)),
                'movie_list': len(re.findall(r'class="[^"]*\bmovie-list\b[^"]*"', html)),
                'video_title': len(re.findall(r'class="[^"]*\bvideo-title\b[^"]*"', html)),
            },
        ),
    },
}

CHALLENGE_RE = re.compile(
    r'(?i)<title[^>]*>\s*(?:just a moment|checking your browser|verifying you are human)'
    r'|\b_?cf_chl_opt\b|cf-chl-(?:browser|verify|running)|enable javascript and cookies to continue'
)
TITLE_RE = re.compile(r'(?is)<title[^>]*>(.*?)</title>')


def title_of(html):
    m = TITLE_RE.search(html or '')
    return ' '.join(m.group(1).split()) if m else ''


def is_challenge(html):
    return bool(CHALLENGE_RE.search((html or '')[:256000]))


def find_chrome():
    env = os.environ.get('JAVSP_SPIKE_CHROME')
    if env and os.path.isfile(env):
        return env
    for p in (
        r'C:\Program Files\Google\Chrome\Application\chrome.exe',
        r'C:\Program Files (x86)\Google\Chrome\Application\chrome.exe',
        r'C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe',
        '/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome',
    ):
        if os.path.isfile(p):
            return p
    return shutil.which('chromium') or shutil.which('google-chrome') or ''


def find_chromedriver():
    env = os.environ.get('JAVSP_SPIKE_CHROMEDRIVER')
    if env and os.path.isfile(env):
        return env
    w = shutil.which('chromedriver')
    if w:
        return w
    cache = Path.home() / '.cache' / 'selenium' / 'chromedriver'
    if cache.exists():
        hits = sorted(cache.rglob('chromedriver*.exe')) + sorted(cache.rglob('chromedriver'))
        if hits:
            return str(hits[-1])
    return ''


def exit_snapshot():
    url = 'https://www.cloudflare.com/cdn-cgi/trace'
    if urlsplit(url).scheme != 'https':
        return {'error': 'unsupported scheme'}
    try:
        req = Request(url, headers={'User-Agent': 'Mozilla/5.0'})
        with urlopen(req, timeout=12) as resp:
            return {'raw': resp.read().decode('utf-8', 'replace')[:1200]}
    except Exception as exc:
        return {'error': str(exc)}


def ps_lines(script):
    try:
        out = subprocess.run(
            ['powershell', '-NoProfile', '-NonInteractive', '-Command', script],
            capture_output=True, timeout=20, check=False,
        ).stdout.decode('utf-8', 'replace')
        return [ln.strip() for ln in out.splitlines() if ln.strip()]
    except Exception:
        return []


def process_tree(root_pid):
    """Return chrome/msedge descendants of root_pid (Windows CIM; /proc on POSIX)."""
    if os.name == 'nt':
        script = (
            "$ErrorActionPreference='SilentlyContinue'; "
            "Get-CimInstance Win32_Process | ForEach-Object { "
            "\"$($_.ProcessId)`t$($_.ParentProcessId)`t$($_.Name)`t$($_.WorkingSetSize)\" }"
        )
        rows = []
        for line in ps_lines(script):
            parts = line.split('\t')
            if len(parts) < 4:
                continue
            with contextlib.suppress(ValueError):
                rows.append((int(parts[0]), int(parts[1]), parts[2].lower(), float(parts[3])))
        kids = {}
        by_pid = {}
        for pid, ppid, name, ws in rows:
            by_pid[pid] = (name, ws)
            kids.setdefault(ppid, []).append(pid)
        keep = set()
        queue = list(kids.get(root_pid, []))
        while queue:
            pid = queue.pop(0)
            name, _ = by_pid.get(pid, ('', 0))
            if name in ('chrome.exe', 'msedge.exe', 'chromium.exe'):
                keep.add(pid)
                queue.extend(kids.get(pid, []))
        return [(pid, by_pid[pid][1] / (1024 * 1024)) for pid in keep]
    procs = {}
    for name in os.listdir('/proc'):
        if not name.isdigit():
            continue
        pid = int(name)
        try:
            exe = os.readlink(f'/proc/{pid}/exe').lower()
            with open(f'/proc/{pid}/stat', encoding='utf-8', errors='replace') as fh:
                stat = fh.read()
            ppid = int(stat.rsplit(')', 1)[1].split()[1])
            rss = 0.0
            with open(f'/proc/{pid}/status', encoding='utf-8', errors='replace') as fh:
                for line in fh:
                    if line.startswith('VmRSS:'):
                        rss = float(line.split()[1]) / 1024
            if 'chrom' in exe or 'msedge' in exe:
                procs[pid] = (ppid, rss)
        except OSError:
            continue
    kids = {}
    for pid, (ppid, _) in procs.items():
        kids.setdefault(ppid, []).append(pid)
    keep, queue = set(), list(kids.get(root_pid, []))
    while queue:
        pid = queue.pop(0)
        if pid in procs:
            keep.add(pid)
            queue.extend(kids.get(pid, []))
    return [(pid, procs[pid][1]) for pid in keep]


def inspect_pids(pids):
    if not pids:
        return []
    if os.name == 'nt':
        ids = ','.join(str(p) for p in pids)
        raw = ps_lines(
            "$ErrorActionPreference='SilentlyContinue'; "
            f"Get-Process -Id @({ids}) | ForEach-Object {{ \"$($_.Id)`t$($_.WorkingSet64)\" }}"
        )
        alive = {}
        for line in raw:
            parts = line.split()
            if len(parts) == 2:
                with contextlib.suppress(ValueError):
                    alive[int(parts[0])] = float(parts[1]) / (1024 * 1024)
        return [{'pid': p, 'alive': p in alive, 'zombie': False, 'mem_mb': alive.get(p)} for p in pids]
    out = []
    for p in pids:
        try:
            with open(f'/proc/{p}/stat', encoding='utf-8', errors='replace') as fh:
                stat = fh.read()
            state = stat.rsplit(')', 1)[1].split()[0]
            out.append({'pid': p, 'alive': True, 'zombie': state == 'Z', 'mem_mb': None})
        except OSError:
            out.append({'pid': p, 'alive': False, 'zombie': False, 'mem_mb': None})
    return out


FINGERPRINT_JS = r"""
const done = arguments[arguments.length - 1];
(async () => {
  let uad = null;
  try {
    if (navigator.userAgentData) {
      uad = await navigator.userAgentData.getHighEntropyValues([
        'brands','fullVersionList','platform','platformVersion',
        'architecture','model','mobile','bitness','wow64','uaFullVersion']);
    }
  } catch (e) {}
  let gl = null;
  try {
    const c = document.createElement('canvas');
    const ctx = c.getContext('webgl') || c.getContext('experimental-webgl');
    if (ctx) {
      const dbg = ctx.getExtension('WEBGL_debug_renderer_info');
      gl = {
        vendor: ctx.getParameter(0x9245),
        renderer: ctx.getParameter(0x9246),
        debugVendor: dbg ? ctx.getParameter(dbg.UNMASKED_VENDOR_WEBGL) : null,
        debugRenderer: dbg ? ctx.getParameter(dbg.UNMASKED_RENDERER_WEBGL) : null,
      };
    }
  } catch (e) {}
  done(JSON.stringify({
    userAgent: navigator.userAgent,
    platform: navigator.platform,
    languages: navigator.languages,
    language: navigator.language,
    webdriver: navigator.webdriver === undefined ? 'undefined' : String(navigator.webdriver),
    webdriverIn: 'webdriver' in navigator,
    plugins: navigator.plugins ? navigator.plugins.length : -1,
    mimeTypes: navigator.mimeTypes ? navigator.mimeTypes.length : -1,
    hardwareConcurrency: navigator.hardwareConcurrency,
    deviceMemory: navigator.deviceMemory === undefined ? 'undefined' : navigator.deviceMemory,
    chromeRuntime: !!(window.chrome && window.chrome.runtime),
    userAgentData: uad,
    screen: {width: screen.width, height: screen.height},
    inner: {width: innerWidth, height: innerHeight},
    webgl: gl,
  }));
})();
"""

NAV_FETCH_JS = r"""
const done = arguments[arguments.length - 1];
(async () => {
  try {
    const r = await fetch(location.href, {credentials: 'include', cache: 'no-store'});
    const text = await r.text();
    done(JSON.stringify({
      status: r.status,
      cfRay: r.headers.get('cf-ray') || '',
      cfMitigated: r.headers.get('cf-mitigated') || '',
      server: r.headers.get('server') || '',
      length: text.length,
      challenge: !!(text.match(/<title[^>]*>\s*(?:just a moment|checking your browser|verifying you are human)/i) || text.includes('_cf_chl_opt') || text.includes('cf-chl-')),
    }));
  } catch (e) {
    done(JSON.stringify({error: String(e)}));
  }
})();
"""


def sanitize_cookies(cookies):
    out = []
    for c in cookies:
        if c.get('name', '').lower() in ('cf_clearance', '__cf_bm', 'cf_chl_2', '__cfuvid'):
            out.append({
                'name': c.get('name'),
                'domain': c.get('domain'),
                'path': c.get('path'),
                'secure': bool(c.get('secure')),
                'http_only': bool(c.get('httpOnly')),
                'expires': c.get('expiry', 0),
                'value_len': len(c.get('value') or ''),
            })
    return out


def adapt_variant_before_driver(coherent_windows, python_metadata):
    """Apply in-memory-only A/B variants *before* create_driver() installs stealth.

    Default (both flags false) runs the production browser_stealth path
    unmodified. --coherent-windows replaces the Linux-hardcoded UA/platform
    strings with Windows-host values; --python-metadata adds the
    Network.setUserAgentOverride userAgentMetadata that production currently
    omits (diagnostic isolation of the empty-navigator.userAgentData failure).
    """
    if coherent_windows and os.name == 'nt' and not getattr(bs, '_spike_coherent', False):
        def ua_for(version):
            major = bs.chrome_major(version) or bs._FALLBACK_MAJOR
            return (f'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 '
                    f'(KHTML, like Gecko) Chrome/{major}.0.0.0 Safari/537.36')
        bs.user_agent_for = ua_for
        bs._PLATFORM = 'Win32'
        js = bs.STEALTH_JS.replace("'Linux x86_64'", "'Win32'")
        js = js.replace(
            "'ANGLE (Intel, Mesa Intel(R) UHD Graphics 630 (CFL GT2), OpenGL 4.6 (Core Profile) Mesa 23.2.1)'",
            "'ANGLE (Intel, Intel(R) UHD Graphics 630 Direct3D11 vs_5_0 ps_5_0, D3D11)'")
        bs.STEALTH_JS = js
        bs._spike_coherent = True
    if python_metadata and not getattr(bs, '_spike_metadata', False):
        def install_with_metadata(driver, binary=''):
            version = ''
            try:
                caps = getattr(driver, 'capabilities', None) or {}
                version = str(caps.get('browserVersion') or caps.get('version') or '')
            except Exception:
                version = ''
            if not version and binary:
                version = bs.detect_version(binary)
            meta = None
            try:
                meta_json = driver.execute_async_script(r"""
                    const done = arguments[arguments.length - 1];
                    (async () => {
                      if (!navigator.userAgentData) { done('null'); return; }
                      try {
                        const h = await navigator.userAgentData.getHighEntropyValues([
                          'brands','fullVersionList','platform','platformVersion',
                          'architecture','model','mobile','bitness','wow64']);
                        h.platform = String(h.platform || '').trim().toLowerCase();
                        done(JSON.stringify(h));
                      } catch (e) { done('null'); }
                    })();
                """)
                meta = json.loads(meta_json) if meta_json and meta_json != 'null' else None
            except Exception:
                meta = None
            if version:
                params = {
                    'userAgent': bs.user_agent_for(version),
                    'acceptLanguage': 'zh-CN,zh',
                    'platform': bs._PLATFORM,
                }
                if not meta or not (meta.get('brands') or []):
                    # The initial Selenium page is data:, (not a secure context),
                    # so navigator.userAgentData may be unavailable there. Build
                    # the same metadata Go derives from the installed Chrome
                    # version instead.
                    major = bs.chrome_major(version) or bs._FALLBACK_MAJOR
                    win = str(bs._PLATFORM).lower().startswith('win')
                    meta = {
                        'brands': [
                            {'brand': 'Not.A/Brand', 'version': '24'},
                            {'brand': 'Chromium', 'version': major},
                            {'brand': 'Google Chrome', 'version': major},
                        ],
                        'fullVersionList': [
                            {'brand': 'Not.A/Brand', 'version': '24.0.0.0'},
                            {'brand': 'Chromium', 'version': version},
                            {'brand': 'Google Chrome', 'version': version},
                        ],
                        'platform': 'Windows' if win else 'Linux',
                        'platformVersion': '10.0.0' if win else '6.5.0',
                        'architecture': 'x86',
                        'model': '',
                        'mobile': False,
                        'bitness': '64',
                        'wow64': False,
                    }
                params['userAgentMetadata'] = {
                    'brands': meta.get('brands') or [],
                    'fullVersionList': meta.get('fullVersionList') or [],
                    'platform': meta.get('platform') or ('Windows' if str(bs._PLATFORM).lower().startswith('win') else 'Linux'),
                    'platformVersion': meta.get('platformVersion') or '',
                    'architecture': meta.get('architecture') or '',
                    'model': meta.get('model') or '',
                    'mobile': bool(meta.get('mobile')),
                    'bitness': meta.get('bitness') or '',
                    'wow64': bool(meta.get('wow64')),
                }
                with contextlib.suppress(Exception):
                    driver.execute_cdp_cmd('Network.setUserAgentOverride', params)
            driver.execute_cdp_cmd('Page.addScriptToEvaluateOnNewDocument', {'source': bs.STEALTH_JS})
        bs.install = install_with_metadata
        bs._spike_metadata = True


def run_round(driver, site_id, site, rnd, timeout, headless, coherent_windows, root_pid):
    started_wall = time.strftime('%Y-%m-%dT%H:%M:%S')
    res = {
        'driver': 'python-uc', 'site': site_id, 'round': rnd, 'url': site['url'],
        'started_at': started_wall, 'headless': headless, 'stealth': bs.enabled(),
    }
    start = time.time()
    observed_pids = set()
    try:
        driver.set_page_load_timeout(15)
        try:
            driver.get(site['url'])
        except Exception as exc:
            res['navigation_error'] = type(exc).__name__ + ': ' + str(exc)[:200]
        deadline = start + timeout
        html = ''
        error = ''
        while True:
            res['polls'] = res.get('polls', 0) + 1
            try:
                html = driver.page_source or ''
                url_now = driver.current_url or site['url']
                res['final_url'] = url_now
                res['html_bytes'] = len(html)
                res['title'] = title_of(html)
                res['challenge_page'] = is_challenge(html)
                if not res['challenge_page']:
                    ok, counts = site['verify'](html)
                    res['verify_counts'] = counts
                    if ok:
                        res['success'] = True
                        res['verify_ok'] = True
                        break
            except Exception as exc:
                error = type(exc).__name__ + ': ' + str(exc)[:200]
            if time.time() >= deadline:
                res['timed_out'] = True
                res['error'] = error
                break
            time.sleep(0.75)
        res['total_ms'] = int((time.time() - start) * 1000)
        # snapshot memory/process tree
        tree = process_tree(root_pid)
        observed_pids.update(pid for pid, _ in tree)
        res['proc_count_end'] = len(tree)
        res['mem_end_mb'] = round(sum(mem for _, mem in tree), 1)
        if res.get('success'):
            res['proc_count_ready'] = res['proc_count_end']
            res['mem_ready_mb'] = res['mem_end_mb']
        try:
            fp = driver.execute_async_script(FINGERPRINT_JS)
            res['fingerprint'] = json.loads(fp) if fp else {}
        except Exception as exc:
            res['fingerprint_error'] = str(exc)[:200]
        try:
            nf = driver.execute_async_script(NAV_FETCH_JS)
            jf = json.loads(nf) if nf else {}
            res['js_fetch'] = jf
            res['cf_ray'] = jf.get('cfRay', '')
            res['cf_mitigated'] = jf.get('cfMitigated', '')
        except Exception as exc:
            res['js_fetch_error'] = str(exc)[:200]
        try:
            res['cleared_cookies'] = sanitize_cookies(driver.get_cookies())
            caps = getattr(driver, 'capabilities', None) or {}
            res['launch_args'] = list((caps.get('goog:chromeOptions') or {}).get('args', []))
        except Exception as exc:
            res['cookies_error'] = str(exc)[:200]
    finally:
        with contextlib.suppress(Exception):
            driver.quit()
        time.sleep(2.0)
        # leftover check on observed PIDs and any chrome children still under the old root
        tree_after = process_tree(root_pid)
        for pid, _ in tree_after:
            observed_pids.add(pid)
        states = inspect_pids(sorted(observed_pids))
        alive = [s for s in states if s['alive']]
        res['leftover_count'] = len(alive)
        res['leftover_zombies'] = len([s for s in states if s['zombie']])
        res['leftover_pids'] = [s['pid'] for s in alive]
        for s in alive:
            if os.name == 'nt':
                subprocess.run(['taskkill', '/PID', str(s['pid']), '/T', '/F'], capture_output=True, check=False)
            else:
                with contextlib.suppress(OSError):
                    os.kill(s['pid'], 9)
    res['finished_at'] = time.strftime('%Y-%m-%dT%H:%M:%S')
    return res


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--sites', default='f101w,javlibrary,javdb')
    ap.add_argument('--rounds', type=int, default=3)
    ap.add_argument('--timeout', type=float, default=120.0)
    ap.add_argument('--headless', action='store_true')
    ap.add_argument('--coherent-windows', action='store_true')
    ap.add_argument('--python-metadata', action='store_true')
    ap.add_argument('--out', default='')
    args = ap.parse_args()

    chrome = find_chrome()
    chromedriver_path = find_chromedriver()
    if not chrome or not chromedriver_path:
        print('missing Chrome or chromedriver', file=sys.stderr)
        return 2
    os.environ.setdefault('JAVSP_GOOGLE_BROWSER_VNC', '1')
    os.environ['JAVSP_GOOGLE_CHROMIUM'] = chrome
    os.environ['JAVSP_GOOGLE_CHROMEDRIVER'] = chromedriver_path
    os.environ.setdefault('JAVSP_BROWSER_UC', '1')
    os.environ.setdefault('JAVSP_BROWSER_STEALTH', '1')

    site_ids = [s.strip() for s in args.sites.split(',') if s.strip()]
    result = {
        'started_at': time.strftime('%Y-%m-%dT%H:%M:%S'),
        'chrome': chrome,
        'chromedriver': chromedriver_path,
        'coherent_windows': args.coherent_windows,
        'python_metadata': args.python_metadata,
        'timeout_sec': args.timeout,
        'headless': args.headless,
        'sites': site_ids,
        'rounds': args.rounds,
        'exit_before': exit_snapshot(),
        'rounds_data': [],
    }
    for site_id in site_ids:
        site = SITES[site_id]
        for rnd in range(1, args.rounds + 1):
            driver = None
            try:
                adapt_variant_before_driver(args.coherent_windows, args.python_metadata)
                driver = bm.create_driver(None)
                root_pid = driver.service.process.pid if getattr(driver, 'service', None) and getattr(driver.service, 'process', None) else 0
                rr = run_round(driver, site_id, site, rnd, args.timeout, args.headless, args.coherent_windows, root_pid)
            except Exception as exc:
                rr = {'driver': 'python-uc', 'site': site_id, 'round': rnd, 'success': False,
                      'error': type(exc).__name__ + ': ' + str(exc)[:300]}
            result['rounds_data'].append(rr)
            print(f"round {site_id:10s} python-uc #{rnd} success={rr.get('success', False)} "
                  f"total={rr.get('total_ms', 0)/1000:.1f}s challenge={rr.get('challenge_page')} "
                  f"verify={rr.get('verify_ok')} malloc={rr.get('html_bytes', 0)} "
                  f"leave={rr.get('leftover_count', 0)} err={rr.get('error')!r} cf-ray={rr.get('cf_ray', '')}",
                  flush=True)
            time.sleep(1.0)
    result['exit_after'] = exit_snapshot()
    result['finished_at'] = time.strftime('%Y-%m-%dT%H:%M:%S')
    blob = json.dumps(result, ensure_ascii=False, indent=2)
    if args.out:
        Path(args.out).parent.mkdir(parents=True, exist_ok=True)
        Path(args.out).write_text(blob + '\n', encoding='utf-8')
        print('wrote', args.out)
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
