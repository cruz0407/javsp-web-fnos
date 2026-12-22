#!/usr/bin/env python3
"""Linux evidence run for timely + complete manual-browser Chromium release.

Runs the real production Python browser path (BrowserManager + Selenium +
ReapingChromeService + browser_reaper + Chromium/ChromeDriver under Xvfb)
against a loopback-only fixture page and measures, for each termination path
(timeout, cancel, scope close, idle expiry):

  * wall time from the expiry/cancel/close trigger to zero session processes;
  * the app-emitted release report (process list before/after, fadvise
    released bytes, temp profile cleanup, cgroup file/active_file/anon before,
    right after process exit and after posix_fadvise);
  * an independent cgroup memory.stat snapshot taken by this script;
  * that a temp data-dir "media" sentinel file was never in the release set.

No external network, no real media library, no global drop_caches: the fixture
page is served on 127.0.0.1 and only the session's own temp profile / Chromium
files are released. Requires Linux, Xvfb (DISPLAY), Chromium and ChromeDriver.

Usage (Linux container / CI):
  xvfb-run -a -s "-screen 0 1440x900x24" python3 scripts/bench_browser_release.py \
      --json out/release.json --report out/release.md --log out/report.jsonl
"""
from __future__ import annotations

import argparse
import contextlib
import http.server
import json
import os
import platform
import shutil
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from javsp_web import browser_manager, browser_release  # noqa: E402

NORMAL = '<html><head><title>Film</title></head><body><div class="movie-list">' \
         '<div class="item"><a class="box" href="/v/1" title="Film">' \
         '<div class="video-title"><strong>ABC-001</strong></div></a></div></div></body></html>'
LOGIN = '<html><head><title>Sign in</title></head><body><form method="post" action="/login">' \
        '<input type="text" name="username"><input type="password" name="password">' \
        '<button type="submit">Sign in</button></form></body></html>'


class _FixtureHandler(http.server.BaseHTTPRequestHandler):
    def log_message(self, format, *args):  # noqa: A002
        return

    def do_GET(self):
        body = (LOGIN if self.path.startswith('/login') else NORMAL).encode('utf-8')
        self.send_response(200)
        self.send_header('Content-Type', 'text/html; charset=utf-8')
        self.send_header('Content-Length', str(len(body)))
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()
        self.wfile.write(body)


def start_fixture_server():
    server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), _FixtureHandler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server, thread


def resolve_binaries():
    chrome = (os.environ.get('JAVSP_GOOGLE_CHROMIUM') or '').strip()
    driver = (os.environ.get('JAVSP_GOOGLE_CHROMEDRIVER') or '').strip()
    if not chrome:
        for name in ('google-chrome', 'google-chrome-stable', 'chromium', 'chromium-browser'):
            path = shutil.which(name)
            if path:
                chrome = path
                break
    if not driver:
        path = shutil.which('chromedriver')
        if not path:
            driver_dir = os.environ.get('CHROMEWEBDRIVER', '')
            candidate = Path(driver_dir) / 'chromedriver' if driver_dir else None
            if candidate and candidate.is_file():
                path = str(candidate)
        driver = path or ''
    return chrome, driver


def version_of(binary):
    try:
        done = subprocess.run([binary, '--version'], capture_output=True, text=True, timeout=10)
        return (done.stdout or done.stderr or '').strip().splitlines()[0]
    except Exception:
        return ''


def live_processes(meta):
    rows, _ = browser_release.session_processes(meta)
    return [row for row in rows if row.get('state') not in ('Z', 'X')]


def wait_for(predicate, timeout, interval=0.02):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(interval)
    return predicate()


def read_release_reports(log_path):
    reports = []
    try:
        lines = Path(log_path).read_text(encoding='utf-8', errors='replace').splitlines()
    except OSError:
        return reports
    for line in lines:
        if line.startswith(browser_release.RELEASE_LOG_PREFIX):
            try:
                reports.append(json.loads(line[len(browser_release.RELEASE_LOG_PREFIX):]))
            except ValueError:
                continue
    return reports


def compact_cgroup(snapshot):
    if not isinstance(snapshot, dict) or not snapshot.get('available'):
        return {'available': False, 'error': (snapshot or {}).get('error', '')}
    stat = snapshot.get('stat') or {}
    return {
        'available': True,
        'version': snapshot.get('version'),
        'current': snapshot.get('current'),
        'file': stat.get('file'),
        'active_file': stat.get('active_file'),
        'inactive_file': stat.get('inactive_file'),
        'anon': stat.get('anon'),
    }


def _get_path_millis(report, *keys):
    node = report
    for key in keys:
        if not isinstance(node, dict):
            return None
        node = node.get(key)
    return node


class ScenarioRecorder:
    def __init__(self, name):
        self.name = name
        self.started = time.time()
        self.log_offset = 0
        self.result = {'name': name, 'ok': False, 'checks': [], 'errors': []}

    def check(self, name, condition, detail=''):
        entry = {'check': name, 'ok': bool(condition), 'detail': detail}
        self.result['checks'].append(entry)
        if not condition:
            self.result['errors'].append(f'{name}: {detail}')
        return condition

    def finish(self, log_path, trigger_key, meta):
        deadline = time.monotonic() + 4.0
        reports = []
        while time.monotonic() < deadline:
            reports = [item for item in read_release_reports(log_path)
                       if item.get('reason') == trigger_key]
            if reports:
                break
            time.sleep(0.05)
        report = reports[-1] if reports else {}
        self.result['report'] = report
        if not report:
            self.check('release_report_emitted', False, f'no report with reason={trigger_key}')
            return self.result
        processes_after = report.get('processes_after')
        self.check('processes_after_empty', processes_after == [], str(processes_after))
        cleanup = report.get('cleanup') or {}
        self.check('profile_removed', cleanup.get('removed') is True, str(cleanup))
        base_dir = (meta or {}).get('base_dir')
        if base_dir:
            self.check('profile_dir_absent', not os.path.exists(base_dir), base_dir)
        files = report.get('files') or {}
        fadvise = files.get('fadvise') if isinstance(files.get('fadvise'), dict) else {
            'supported': files.get('fadvise_supported'),
            'reason': files.get('fadvise_reason'),
            'released': files.get('released'),
            'bytes': files.get('released_bytes'),
            'released_paths': files.get('released_paths'),
        }
        self.check('fadvise_supported', fadvise.get('supported') is True,
                   str(fadvise.get('reason') or fadvise))
        self.check('fadvise_released_something', (fadvise.get('released') or 0) >= 1,
                   f"released={fadvise.get('released')} bytes={fadvise.get('bytes')}")
        reported_text = json.dumps(report, ensure_ascii=False)
        sentinel = os.environ.get('JAVSP_BENCH_SENTINEL', '')
        if sentinel:
            self.check('sentinel_not_released', sentinel not in reported_text,
                       'sentinel path must never be in the release set')
        before = report.get('cgroup_before') or {}
        after_exit = report.get('cgroup_after_exit') or {}
        after = report.get('cgroup_after') or {}
        if before.get('available') and after_exit.get('available') and after.get('available'):
            ef = (after_exit.get('stat') or {}).get('file')
            af = (after.get('stat') or {}).get('file')
            self.result['cgroup'] = {
                'before': compact_cgroup(before),
                'after_exit': compact_cgroup(after_exit),
                'after': compact_cgroup(after),
                'file_drop_after_exit_bytes': (ef - af) if (ef is not None and af is not None) else None,
            }
            if ef is not None and af is not None:
                self.check('cgroup_file_not_increased_by_fadvise', af <= ef,
                           f'file after_exit={ef} after={af}')
                if (fadvise.get('bytes') or 0) >= (1 << 20):
                    self.check('cgroup_file_dropped', ef - af > 0,
                               f'file after_exit={ef} after={af} released_bytes={fadvise.get("bytes")}')
        else:
            self.result['cgroup'] = {'available': False,
                                     'error': (before or after or {}).get('error', 'unavailable')}
        self.result['released_bytes'] = fadvise.get('bytes')
        self.result['released_count'] = fadvise.get('released')
        self.result['ok'] = not self.result['errors']
        return self.result


def _scenario_result(rec, meta, trigger_name, elapsed_ms, fetch_error=''):
    rec.result['trigger'] = trigger_name
    rec.result['trigger_to_zero_ms'] = round(elapsed_ms, 1)
    rec.result['fetch_error'] = fetch_error
    rec.result['profile_dir'] = (meta or {}).get('base_dir', '')
    rec.result['chromium_binary'] = (meta or {}).get('binary', '')
    rec.result['released_bytes'] = rec.result.get('released_bytes') or (
        ((rec.result.get('report') or {}).get('files') or {}).get('released_bytes'))
    rec.result['released_count'] = rec.result.get('released_count') or (
        ((rec.result.get('report') or {}).get('files') or {}).get('released'))
    return rec.result


def _wait_job_result(manager, token, job_id, timeout=6.0):
    deadline = time.monotonic() + timeout
    last = {}
    while time.monotonic() < deadline:
        try:
            last = manager.result(token, job_id)
        except ValueError as exc:
            return {'state': 'error', 'error': str(exc)}
        if last.get('state') in ('done', 'error'):
            return last
        time.sleep(0.05)
    return last


def _start_waiting_session(manager, token, url, timeout):
    reply = manager.start(token, url, timeout, {}, '')
    job_id = reply['job_id']
    session = wait_for(
        lambda: next((item for item in manager.status()
                      if item.get('phase') == 'waiting' and item.get('status') == 'waiting'), None),
        20.0)
    if not session:
        raise RuntimeError('manual browser session did not reach waiting phase')
    meta = dict(getattr(manager.driver, '_javsp_session', {}) or {})
    total_deadline = float(session.get('total_deadline') or 0.0)
    deadline = time.monotonic() + max(0.0, total_deadline - time.time()) if total_deadline else time.monotonic() + timeout
    return job_id, session, meta, deadline


def run_timeout_scenario(manager, base_url, log_path, timeout_seconds):
    rec = ScenarioRecorder('timeout')
    token = manager.register_scope('bench-timeout', 60)['JAVSP_MANUAL_BROWSER_TOKEN']
    try:
        job_id, session, meta, deadline = _start_waiting_session(
            manager, token, base_url + '/login', timeout_seconds)
        rec.result['procs_while_waiting'] = len(live_processes(meta))
        rec.result['cgroup_outer_before'] = compact_cgroup(browser_release.cgroup_snapshot())
        zero_at = wait_for(lambda: not live_processes(meta), timeout_seconds + 12.0)
        now = time.monotonic()
        elapsed = max(0.0, (now - deadline) * 1000.0)
        rec.check('zero_procs_after_timeout', zero_at, f'{len(live_processes(meta))} still live')
        rec.check('timeout_release_within_8s', elapsed <= 8000.0, f'{elapsed:.1f}ms after deadline')
        result = _wait_job_result(manager, token, job_id)
        rec.result['job_state'] = result.get('state')
        rec.result['job_error_code'] = result.get('error_code')
        rec.check('job_reports_timeout', result.get('error_code') == 'timeout', str(result))
        _scenario_result(rec, meta, 'timeout', elapsed, str(result.get('error', '')))
        return rec.finish(log_path, 'timeout', meta)
    except Exception as exc:  # noqa: BLE001
        rec.check('scenario_exception', False, repr(exc))
        rec.result['ok'] = False
        return rec.result


def run_cancel_scenario(manager, base_url, log_path, timeout_seconds=60):
    rec = ScenarioRecorder('cancel')
    token = manager.register_scope('bench-cancel', timeout_seconds)['JAVSP_MANUAL_BROWSER_TOKEN']
    try:
        job_id, session, meta, _deadline = _start_waiting_session(
            manager, token, base_url + '/login', timeout_seconds)
        rec.result['procs_while_waiting'] = len(live_processes(meta))
        rec.result['cgroup_outer_before'] = compact_cgroup(browser_release.cgroup_snapshot())
        started = time.monotonic()
        cancelled = manager.cancel(session['id'])
        zero = wait_for(lambda: not live_processes(meta), 12.0)
        elapsed = (time.monotonic() - started) * 1000.0
        rec.check('cancel_accepted', bool(cancelled), 'cancel returned False')
        rec.check('zero_procs_after_cancel', zero, f'{len(live_processes(meta))} still live')
        rec.check('cancel_release_within_5s', elapsed <= 5000.0, f'{elapsed:.1f}ms')
        result = _wait_job_result(manager, token, job_id)
        rec.result['job_state'] = result.get('state')
        rec.result['job_error_code'] = result.get('error_code')
        rec.check('job_reports_cancelled', result.get('error_code') == 'cancelled', str(result))
        rec.result['cgroup_outer_after'] = compact_cgroup(browser_release.cgroup_snapshot())
        _scenario_result(rec, meta, 'cancel', elapsed, str(result.get('error', '')))
        return rec.finish(log_path, 'cancelled', meta)
    except Exception as exc:  # noqa: BLE001
        rec.check('scenario_exception', False, repr(exc))
        rec.result['ok'] = False
        return rec.result


def run_scope_scenario(manager, base_url, log_path, timeout_seconds=60):
    rec = ScenarioRecorder('scope_close')
    scope = 'bench-scope'
    token = manager.register_scope(scope, timeout_seconds)['JAVSP_MANUAL_BROWSER_TOKEN']
    try:
        job_id, session, meta, _deadline = _start_waiting_session(
            manager, token, base_url + '/login', timeout_seconds)
        rec.result['procs_while_waiting'] = len(live_processes(meta))
        rec.result['cgroup_outer_before'] = compact_cgroup(browser_release.cgroup_snapshot())
        started = time.monotonic()
        manager.close_scope(scope)
        zero = wait_for(lambda: not live_processes(meta), 12.0)
        elapsed = (time.monotonic() - started) * 1000.0
        rec.check('zero_procs_after_scope_close', zero, f'{len(live_processes(meta))} still live')
        rec.check('scope_close_release_within_5s', elapsed <= 5000.0, f'{elapsed:.1f}ms')
        try:
            manager.result(token, job_id)
            rec.check('job_rejected_after_scope_close', False, 'result accepted an invalid token')
        except ValueError:
            pass
        rec.result['cgroup_outer_after'] = compact_cgroup(browser_release.cgroup_snapshot())
        _scenario_result(rec, meta, 'scope_closed', elapsed)
        return rec.finish(log_path, 'scope_closed', meta)
    except Exception as exc:  # noqa: BLE001
        rec.check('scenario_exception', False, repr(exc))
        rec.result['ok'] = False
        return rec.result


def run_idle_scenario(manager, base_url, log_path):
    rec = ScenarioRecorder('idle')
    old_idle = browser_manager.IDLE_REUSE_SECONDS
    browser_manager.IDLE_REUSE_SECONDS = 1.5
    try:
        token = manager.register_scope('bench-idle', 60)['JAVSP_MANUAL_BROWSER_TOKEN']
        result = manager.fetch(token, base_url + '/done', 40, {}, '')
        rec.check('normal_page_returned', 'Film' in result.get('response', ''),
                  'normal fixture page missing')
        meta = dict(getattr(manager.driver, '_javsp_session', {}) or {})
        rec.result['procs_while_idle'] = len(live_processes(meta))
        rec.result['cgroup_outer_before'] = compact_cgroup(browser_release.cgroup_snapshot())
        started = time.monotonic()
        zero = wait_for(lambda: not live_processes(meta), 12.0)
        elapsed = (time.monotonic() - started) * 1000.0
        rec.check('zero_procs_after_idle_ttl', zero, f'{len(live_processes(meta))} still live')
        rec.check('idle_release_within_5s', elapsed <= 5000.0, f'{elapsed:.1f}ms')
        rec.result['cgroup_outer_after'] = compact_cgroup(browser_release.cgroup_snapshot())
        _scenario_result(rec, meta, 'idle', elapsed)
        return rec.finish(log_path, 'idle', meta)
    except Exception as exc:  # noqa: BLE001
        rec.check('scenario_exception', False, repr(exc))
        rec.result['ok'] = False
        return rec.result
    finally:
        browser_manager.IDLE_REUSE_SECONDS = old_idle


def run_switch_scenario(manager, base_url, log_path):
    """A cancelled session's cleanup must not kill the next live session."""
    rec = ScenarioRecorder('switch')
    try:
        first = manager.register_scope('bench-switch-a', 60)['JAVSP_MANUAL_BROWSER_TOKEN']
        _job, session, meta_a, _deadline = _start_waiting_session(
            manager, first, base_url + '/login', 60)
        manager.cancel(session['id'])
        wait_for(lambda: not live_processes(meta_a), 12.0)
        second = manager.register_scope('bench-switch-b', 60)['JAVSP_MANUAL_BROWSER_TOKEN']
        result = manager.fetch(second, base_url + '/done', 40, {}, '')
        meta_b = dict(getattr(manager.driver, '_javsp_session', {}) or {})
        rec.check('second_session_returns_page', 'Film' in result.get('response', ''),
                  'second session failed after first cleanup')
        rec.check('second_session_new_profile',
                  meta_a.get('base_dir') != meta_b.get('base_dir'),
                  f'a={meta_a.get("base_dir")} b={meta_b.get("base_dir")}')
        rec.check('second_session_still_alive', len(live_processes(meta_b)) >= 1,
                  'first cleanup killed the newer session')
        started = time.monotonic()
        manager.close_scope('bench-switch-b')
        zero = wait_for(lambda: not live_processes(meta_b), 12.0)
        elapsed = (time.monotonic() - started) * 1000.0
        rec.check('second_session_closed', zero, 'second session processes remain')
        _scenario_result(rec, meta_b, 'scope_closed', elapsed)
        rec.result['report'] = {}
        rec.result['ok'] = not rec.result['errors']
        return rec.result
    except Exception as exc:  # noqa: BLE001
        rec.check('scenario_exception', False, repr(exc))
        rec.result['ok'] = False
        return rec.result


def render_markdown(payload):
    lines = ['### Browser release Linux measurement', '']
    lines.append(f"- runner: `{payload['runner'].get('os')}` / `{payload['runner'].get('kernel')}`")
    lines.append(f"- chromium: `{payload['chromium'].get('binary')}` — {payload['chromium'].get('version')}")
    lines.append(f"- chromedriver: `{payload['chromium'].get('driver')}` — {payload['chromium'].get('driver_version')}")
    lines.append(f"- overall: **{'OK' if payload['summary']['ok'] else 'FAILED'}**")
    lines.append('')
    header = ['scenario', 'ok', 'trigger→0 procs ms', 'procs before', 'released files',
              'released MiB', 'cgroup file before (MiB)', 'after exit', 'after fadvise',
              'active_file before→after', 'profile removed']
    lines.append('| ' + ' | '.join(header) + ' |')
    lines.append('| ' + ' | '.join(['---'] * len(header)) + ' |')

    def mib(value):
        return '—' if value is None else f'{value / (1024 * 1024):.1f}'

    for scenario in payload['scenarios']:
        cg = scenario.get('cgroup') or {}
        before = cg.get('before') or {}
        after_exit = cg.get('after_exit') or {}
        after = cg.get('after') or {}
        af_before = before.get('active_file')
        af_after = after.get('active_file')
        lines.append('| ' + ' | '.join([
            scenario['name'],
            'OK' if scenario.get('ok') else 'FAIL',
            f"{scenario.get('trigger_to_zero_ms', '—')}",
            f"{scenario.get('procs_while_waiting', scenario.get('procs_while_idle', '—'))}",
            f"{scenario.get('released_count', '—')}",
            f"{(scenario.get('released_bytes') or 0) / (1024 * 1024):.1f}"
            if scenario.get('released_bytes') is not None else '—',
            mib(before.get('file')),
            mib(after_exit.get('file')),
            mib(after.get('file')),
            f"{mib(af_before)} → {mib(af_after)}",
            str(((scenario.get('report') or {}).get('cleanup') or {}).get('removed', '—')),
        ]) + ' |')
    lines.append('')
    for scenario in payload['scenarios']:
        if scenario.get('errors'):
            lines.append(f"**{scenario['name']} errors**:")
            for error in scenario['errors']:
                lines.append(f'- {error}')
    lines.append('')
    lines.append('Generated by `scripts/bench_browser_release.py`; raw evidence in the uploaded JSON.')
    return '\n'.join(lines) + '\n'


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--json', default='browser-release.json')
    parser.add_argument('--report', default='browser-release.md')
    parser.add_argument('--log', default='browser-release-releases.jsonl')
    parser.add_argument('--timeout-seconds', type=int, default=5)
    parser.add_argument('--scenarios', default='timeout,cancel,scope,idle,switch')
    parser.add_argument('--keep-log', action='store_true')
    args = parser.parse_args(argv)

    chrome, driver = resolve_binaries()
    if not sys.platform.startswith('linux'):
        print('bench_browser_release.py requires Linux (cgroup/proc/posix_fadvise)', file=sys.stderr)
        return 2
    if not chrome or not driver:
        print(f'Chromium/ChromeDriver missing: chrome={chrome!r} driver={driver!r}', file=sys.stderr)
        return 2
    display = os.environ.get('DISPLAY') or ''
    if not display:
        print('DISPLAY is not set; run under xvfb-run -a', file=sys.stderr)
        return 2
    os.environ['JAVSP_GOOGLE_CHROMIUM'] = chrome
    os.environ['JAVSP_GOOGLE_CHROMEDRIVER'] = driver
    os.environ['JAVSP_GOOGLE_BROWSER_VNC'] = '1'

    work = Path(tempfile.mkdtemp(prefix='javsp-release-bench-'))
    log_path = Path(args.log).resolve()
    log_path.parent.mkdir(parents=True, exist_ok=True)
    log_path.write_text('', encoding='utf-8')
    os.environ['JAVSP_BROWSER_RELEASE_LOG'] = str(log_path)
    data_dir = work / 'data'
    data_dir.mkdir(parents=True)
    sentinel = data_dir / 'poster-sentinel.bin'
    sentinel.write_bytes(b'S' * (2 * 1024 * 1024))
    os.environ['JAVSP_WEB_DATA_DIR'] = str(data_dir)
    os.environ['JAVSP_BENCH_SENTINEL'] = str(sentinel)
    # Populate the sentinel's page cache; release must never page-drop it.
    with open(sentinel, 'rb') as handle:
        while handle.read(1024 * 1024):
            pass

    server, server_thread = start_fixture_server()
    port = server.server_address[1]
    base_url = f'http://127.0.0.1:{port}'
    manager = browser_manager.BrowserManager(driver_factory=browser_manager.create_driver,
                                             desktop_lock=threading.Lock())
    scenarios = []
    payload = {
        'runner': {
            'os': sys.platform,
            'kernel': platform.release(),
            'python': sys.version.split()[0],
        },
        'chromium': {
            'binary': chrome,
            'driver': driver,
            'version': version_of(chrome),
            'driver_version': version_of(driver),
        },
        'cgroup_baseline': compact_cgroup(browser_release.cgroup_snapshot()),
        'scenarios': scenarios,
    }
    wanted = {name.strip() for name in args.scenarios.split(',') if name.strip()}
    try:
        runners = {
            'timeout': lambda: run_timeout_scenario(manager, base_url, str(log_path), args.timeout_seconds),
            'cancel': lambda: run_cancel_scenario(manager, base_url, str(log_path)),
            'scope': lambda: run_scope_scenario(manager, base_url, str(log_path)),
            'idle': lambda: run_idle_scenario(manager, base_url, str(log_path)),
            'switch': lambda: run_switch_scenario(manager, base_url, str(log_path)),
        }
        for name in ('timeout', 'cancel', 'scope', 'idle', 'switch'):
            if name in wanted:
                print(f'== scenario {name} ==', flush=True)
                result = runners[name]()
                scenarios.append(result)
                print(json.dumps({'scenario': name, 'ok': result.get('ok'),
                                  'trigger_to_zero_ms': result.get('trigger_to_zero_ms'),
                                  'errors': result.get('errors')}, ensure_ascii=False), flush=True)
    finally:
        with contextlib.suppress(Exception):
            manager.shutdown()
        server.shutdown()
        server.server_close()
        server_thread.join(timeout=3)
        shutil.rmtree(work, True)

    payload['summary'] = {
        'ok': all(item.get('ok') for item in scenarios) and bool(scenarios),
        'scenarios': len(scenarios),
        'failed': [item['name'] for item in scenarios if not item.get('ok')],
    }
    Path(args.json).parent.mkdir(parents=True, exist_ok=True)
    Path(args.json).write_text(json.dumps(payload, ensure_ascii=False, indent=2) + '\n',
                               encoding='utf-8')
    Path(args.report).parent.mkdir(parents=True, exist_ok=True)
    Path(args.report).write_text(render_markdown(payload), encoding='utf-8')
    print(render_markdown(payload))
    if not args.keep_log:
        with contextlib.suppress(OSError):
            log_path.unlink(missing_ok=True)
    return 0 if payload['summary']['ok'] else 1


if __name__ == '__main__':
    raise SystemExit(main())
