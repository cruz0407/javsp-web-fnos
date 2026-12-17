#!/usr/bin/env python3
"""191·P3b-linux CI A/B: Go browser.Manager (rod) vs Python UC BrowserManager.

Study §5.2 protocol, CI short form: same runner, same egress, same Xvfb
desktop, alternating arm order, fresh profile per round, structural
verification (never driver self-report), per-round preflight cf-ray/egress,
process-tree RSS/count/zombie sampling and post-round residue checks.

Arm A runs the production Python stack in-process (Selenium + UC-patched
chromedriver + browser_stealth, BrowserManager budgets/manual fallback).
Arm B runs the production Go stack via the abrun helper (browser.Manager +
rod + cross-process xdesktop lease). Pass/fail is DATA: the script exits 0
when the protocol completed, so a datacenter egress that cannot pass a
challenge is recorded honestly instead of failing CI (study §6 risk row).

Linux-only (needs /proc, Xvfb DISPLAY, system Chrome/Chromium + chromedriver).
"""
from __future__ import annotations

import argparse
import http.client
import json
import os
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path
from urllib.error import URLError
from urllib.parse import urlsplit
from urllib.request import urlopen

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

SITES = {
    'f101w': 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1',
    'javlibrary': 'https://www.javlibrary.com/cn/vl_bestrated.php?&mode=1&page=1',
    'javdb': 'https://javdb.com/rankings/movies?p=daily&t=censored&locale=en',
}
VIDEO_RE = re.compile(r'class="[^"]*\bvideo\b[^"]*"')
MAIN_TITLE_RE = re.compile(r'class="[^"]*\bmain-title\b[^"]*"')
VIDEO_TITLE_RE = re.compile(r'class="[^"]*\bvideo-title\b[^"]*"')
TITLE_RE = re.compile(r'(?is)<title[^>]*>(.*?)</title>')
CHALLENGE_RE = re.compile(
    r'(?i)<title[^>]*>\s*(?:just a moment|checking your browser|verifying you are human)'
    r'|\b_?cf_chl_opt\b|cf-chl-(?:browser|verify|running)|enable javascript and cookies to continue'
)
UA = ('Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) '
      'Chrome/131.0.0.0 Safari/537.36')


def title_of(html):
    m = TITLE_RE.search(html or '')
    return ' '.join(m.group(1).split()) if m else ''


def verify(site, html):
    counts = {
        'video_cards': len(VIDEO_RE.findall(html)),
        'class_id': html.count('class="id"'),
        'main_title': len(MAIN_TITLE_RE.findall(html)),
        'video_title': len(VIDEO_TITLE_RE.findall(html)),
    }
    if site == 'javdb':
        ok = counts['main_title'] >= 1 and counts['video_title'] >= 5
    else:
        ok = counts['video_cards'] >= 5 and counts['class_id'] >= 5
    return ok, counts


def preflight(url):
    """Read-only GET: status/cf-ray/cf-mitigated/title/bytes/ms (study §5.1).

    http.client.HTTPSConnection is https-only and does not follow redirects,
    which is exactly the read-only probe shape the study requires.
    """
    parts = urlsplit(url)
    if parts.scheme != 'https' or not parts.hostname:
        raise ValueError('preflight only allows https targets')
    out = {'url': url}
    start = time.monotonic()
    conn = http.client.HTTPSConnection(parts.hostname, timeout=20)
    try:
        target = parts.path or '/'
        if parts.query:
            target += '?' + parts.query
        conn.request('GET', target, headers={'User-Agent': UA, 'Accept-Language': 'zh-CN,zh;q=0.9'})
        resp = conn.getresponse()
        body = resp.read()
        out.update(status=resp.status, bytes=len(body), title=title_of(body.decode(errors='replace')),
                   cf_ray=resp.getheader('CF-RAY', ''), cf_mitigated=resp.getheader('Cf-Mitigated', ''),
                   server=resp.getheader('Server', ''))
    except (OSError, http.client.HTTPException) as exc:
        out.update(status=0, error=str(exc))
    finally:
        conn.close()
    out['ms'] = int((time.monotonic() - start) * 1000)
    return out


def egress_trace():
    try:
        text = urlopen('https://www.cloudflare.com/cdn-cgi/trace', timeout=10).read().decode()
        return dict(line.split('=', 1) for line in text.splitlines() if '=' in line)
    except (URLError, OSError) as exc:
        return {'error': str(exc)}


def browser_procs():
    """Live chrome/chromedriver processes: (pid, rss_mb, state)."""
    out = []
    for entry in os.listdir('/proc'):
        if not entry.isdigit():
            continue
        base = f'/proc/{entry}'
        try:
            with open(f'{base}/cmdline', 'rb') as handle:
                cmd = handle.read().replace(b'\0', b' ').decode(errors='replace').lower()
            if 'chrom' not in cmd and 'msedge' not in cmd:
                continue
            with open(f'{base}/stat') as handle:
                stat = handle.read()
            state = stat[stat.rfind(')') + 2:].split()[0]
            rss = 0.0
            with open(f'{base}/status') as handle:
                for line in handle:
                    if line.startswith('VmRSS:'):
                        rss = int(line.split()[1]) / 1024.0
                        break
            out.append((int(entry), rss, state))
        except (OSError, IndexError, ValueError):
            continue
    return out


def zombie_count():
    n = 0
    for entry in os.listdir('/proc'):
        if not entry.isdigit():
            continue
        try:
            with open(f'/proc/{entry}/stat') as handle:
                stat = handle.read()
            if stat[stat.rfind(')') + 2:].split()[0] == 'Z':
                n += 1
        except (OSError, IndexError):
            continue
    return n


class Sampler(threading.Thread):
    """Peak RSS/process/zombie sampling while one round runs."""

    def __init__(self):
        super().__init__(daemon=True)
        self.stop_event = threading.Event()
        self.peak_rss = 0.0
        self.peak_procs = 0
        self.peak_zombies = 0

    def run(self):
        while not self.stop_event.is_set():
            procs = browser_procs()
            rss = sum(p[1] for p in procs)
            self.peak_rss = max(self.peak_rss, rss)
            self.peak_procs = max(self.peak_procs, len(procs))
            self.peak_zombies = max(self.peak_zombies, zombie_count())
            self.stop_event.wait(.5)

    def finish(self):
        self.stop_event.set()
        self.join(timeout=3)
        return {'peak_rss_mb': round(self.peak_rss, 1), 'peak_procs': self.peak_procs,
                'peak_zombies': self.peak_zombies}


def residue_check(kill=True):
    """Post-round: leftover browser processes/zombies; optionally kill leftovers."""
    time.sleep(2)
    procs = browser_procs()
    killed = 0
    if kill:
        sigkill = getattr(signal, 'SIGKILL', 9)
        for pid, _, _ in procs:
            try:
                os.kill(pid, sigkill)
                killed += 1
            except OSError:
                pass
        if killed:
            time.sleep(1)
    return {'leftover_procs': len(procs), 'leftover_zombies': zombie_count(),
            'leftover_killed': killed}


def run_arm_a(site, url, timeout, rnd, html_dir=''):
    """Production Python BrowserManager (UC + stealth), in-process."""
    from javsp_web import browser_manager as bm
    manager = bm.BrowserManager(desktop_lock=threading.Lock())
    scope = f'ab-a-{site}-{rnd}'
    env = manager.register_scope(scope, 300)
    token = env['JAVSP_MANUAL_BROWSER_TOKEN']
    res = {'arm': 'python', 'site': site, 'url': url, 'state': 'error'}
    start = time.monotonic()
    try:
        job = manager.start(token, url, timeout, {}, '')
        job_id = job['job_id']
        deadline = time.monotonic() + timeout + 160  # frozen +120s manual fallback
        while time.monotonic() < deadline:
            state = manager.result(token, job_id)
            if state.get('state') != 'pending':
                res['state'] = state.get('state', 'error')
                res['error'] = state.get('error', '')
                res['error_code'] = state.get('error_code', '')
                if res['state'] == 'done':
                    html = (state.get('result') or {}).get('response', '')
                    res['title'] = title_of(html)
                    res['challenge'] = bool(CHALLENGE_RE.search(html))
                    ok, counts = verify(site, html)
                    res['counts'] = counts
                    res['passed'] = ok and not res['challenge']
                    res['html_len'] = len(html)
                    res['html_head'] = html[:400]
                    res['html_tail'] = html[-400:] if len(html) > 400 else ''
                    if not res['passed'] and html_dir:
                        Path(html_dir).mkdir(parents=True, exist_ok=True)
                        Path(html_dir, f'{site}-python.html').write_text(html, encoding='utf-8')
                break
            time.sleep(.25)
        else:
            res['error'] = 'ab poll deadline'
    except Exception as exc:  # noqa: BLE001 - record, never crash the protocol
        res['error'] = f'{exc.__class__.__name__}: {exc}'
    finally:
        try:
            manager.close_scope(scope)
            manager.shutdown()
        except Exception as exc:  # noqa: BLE001
            print(f'[ab] arm-a cleanup: {exc}', file=sys.stderr)
    res['seconds'] = round(time.monotonic() - start, 2)
    res.setdefault('passed', False)
    res.setdefault('challenge', False)
    res.setdefault('title', '')
    res.setdefault('counts', {})
    return res


def run_arm_b(abrun, site, url, timeout, binary, control, profile_root, html_dir=''):
    cmd = [abrun, '-url', url, '-site', site, '-timeout', str(timeout),
           '-binary', binary, '-control', control, '-profile-root', str(profile_root),
           '-html-dir', html_dir]
    res = {'arm': 'go', 'site': site, 'url': url, 'state': 'error', 'passed': False}
    try:
        proc = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout + 220, check=False)
        if proc.stdout.strip():
            res.update(json.loads(proc.stdout))
        else:
            res['error'] = (proc.stderr or 'abrun no output')[-500:]
    except subprocess.TimeoutExpired:
        res['error'] = 'abrun subprocess timeout'
    except (OSError, json.JSONDecodeError) as exc:
        res['error'] = str(exc)
    return res


def summarize(rounds):
    summary = {}
    for r in rounds:
        key = f"{r['site']}/{r['arm']}"
        s = summary.setdefault(key, {'rounds': 0, 'passed': 0, 'seconds': [], 'peak_rss_mb': [],
                                     'leftover_procs': 0, 'leftover_zombies': 0, 'error_codes': {}})
        s['rounds'] += 1
        s['passed'] += 1 if r.get('passed') else 0
        s['seconds'].append(r.get('seconds', 0))
        s['peak_rss_mb'].append(r.get('peak_rss_mb', 0))
        s['leftover_procs'] += r.get('leftover_procs', 0)
        s['leftover_zombies'] += r.get('leftover_zombies', 0)
        code = r.get('error_code') or ''
        if code:
            s['error_codes'][code] = s['error_codes'].get(code, 0) + 1
    for s in summary.values():
        s['avg_seconds'] = round(sum(s['seconds']) / len(s['seconds']), 2)
        s['avg_peak_rss_mb'] = round(sum(s['peak_rss_mb']) / len(s['peak_rss_mb']), 1)
        del s['seconds'], s['peak_rss_mb']
    return summary


def markdown_summary(payload):
    lines = ['## 191 P3b-linux A/B (CI Xvfb headed)', '',
             f"Egress: `{payload['meta'].get('egress_start', {})}`", '',
             '| site | arm | pass | avg s | avg RSS MB | leftover | zombies | codes |',
             '|---|---|---|---|---|---|---|---|']
    for key, s in sorted(payload['summary'].items()):
        site, arm = key.split('/')
        lines.append(f"| {site} | {arm} | {s['passed']}/{s['rounds']} | {s['avg_seconds']} | "
                     f"{s['avg_peak_rss_mb']} | {s['leftover_procs']} | {s['leftover_zombies']} | "
                     f"{s['error_codes'] or '-'} |")
    lines += ['', 'Per-round cf-ray/preflight detail in the JSON artifact.', '']
    return '\n'.join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--sites', default='f101w,javlibrary,javdb')
    parser.add_argument('--rounds', type=int, default=3)
    parser.add_argument('--timeout', type=float, default=120)
    parser.add_argument('--gap', type=float, default=5, help='seconds between rounds (NAS protocol uses >=300)')
    parser.add_argument('--abrun', default=os.environ.get('ABRUN_BINARY', 'abrun'))
    parser.add_argument('--binary', default=os.environ.get('JAVSP_GOOGLE_CHROMIUM', ''))
    parser.add_argument('--control', default=os.environ.get(
        'JAVSP_XDESKTOP_CONTROL', os.path.join(tempfile.gettempdir(), 'javsp-xdesktop.sock')))
    parser.add_argument('--out', default='ab-results.json')
    parser.add_argument('--html-dir', default=os.path.join(tempfile.gettempdir(), 'ab-html'),
                        help='dump full HTML of failed-verification rounds here')
    parser.add_argument('--arms', default='python,go')
    args = parser.parse_args()

    if os.name != 'posix':
        print('browser_ab: Linux only', file=sys.stderr)
        return 2
    if not args.binary:
        print('browser_ab: --binary / JAVSP_GOOGLE_CHROMIUM required', file=sys.stderr)
        return 2
    os.environ['JAVSP_GOOGLE_BROWSER_VNC'] = '1'
    os.environ.setdefault('DISPLAY', ':99')

    sites = [s.strip() for s in args.sites.split(',') if s.strip()]
    arms = [a.strip() for a in args.arms.split(',') if a.strip()]
    meta = {
        'started_utc': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'egress_start': egress_trace(),
        'chrome_version': subprocess.run([args.binary, '--version'], capture_output=True, text=True, check=False).stdout.strip(),
        'display': os.environ.get('DISPLAY'),
        'rounds': args.rounds, 'timeout': args.timeout, 'gap': args.gap,
        'zombies_baseline': zombie_count(),
    }
    driver_bin = os.environ.get('JAVSP_GOOGLE_CHROMEDRIVER') or 'chromedriver'
    try:
        meta['chromedriver_version'] = subprocess.run([driver_bin, '--version'], capture_output=True, text=True, check=False).stdout.strip()
    except OSError:
        meta['chromedriver_version'] = 'unavailable'

    rounds = []
    for site in sites:
        url = SITES[site]
        for rnd in range(1, args.rounds + 1):
            order = arms if rnd % 2 == 1 else arms[::-1]
            for arm in order:
                pre = preflight(url)
                sampler = Sampler()
                sampler.start()
                profile_root = Path(tempfile.gettempdir()) / f'javsp-ab-{arm}-{site}-{rnd}-{os.getpid()}'
                profile_root.mkdir(parents=True, exist_ok=True)
                if arm == 'python':
                    res = run_arm_a(site, url, args.timeout, rnd, args.html_dir)
                else:
                    res = run_arm_b(args.abrun, site, url, args.timeout, args.binary,
                                    args.control, profile_root, args.html_dir)
                res.update(sampler.finish())
                res.update(residue_check())
                res['round'] = rnd
                res['preflight'] = pre
                try:
                    res['profile_leftovers'] = len(list(profile_root.iterdir()))
                except OSError:
                    res['profile_leftovers'] = -1
                rounds.append(res)
                print(f"[ab] {site} #{rnd} {arm}: passed={res.get('passed')} "
                      f"state={res.get('state')} {res.get('seconds')}s "
                      f"code={res.get('error_code', '')} ray={pre.get('cf_ray', '')}", flush=True)
                if args.gap > 0:
                    time.sleep(args.gap)
    meta['egress_end'] = egress_trace()
    payload = {'meta': meta, 'rounds': rounds, 'summary': summarize(rounds)}
    Path(args.out).write_text(json.dumps(payload, ensure_ascii=False, indent=2))
    md = markdown_summary(payload)
    print(md)
    step_summary = os.environ.get('GITHUB_STEP_SUMMARY')
    if step_summary:
        with open(step_summary, 'a', encoding='utf-8') as handle:
            handle.write(md + '\n')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
