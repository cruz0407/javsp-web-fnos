"""Persistent channel health state, circuit breaker and background probing.

The scrape pipeline only records terminal results it already produced, so the
hot path never waits for a probe.  Probing lives in a separate subprocess (one
per source) to keep crawler imports, proxies and hangs away from the Web
process.  A background scheduler performs a single trial after a cooldown.
"""
from __future__ import annotations

import copy
import json
import logging
import os
import re
import subprocess
import sys
import tempfile
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import yaml

from . import storage

logger = logging.getLogger(__name__)

FAILURE_THRESHOLD = 2
# A cooldown trial is shared by every caller that arrives in this window, so a
# caller scheduled just after the owner commits still reuses that one result.
TRIAL_REUSE_SECONDS = 5.0
BREAKER_CLOSED = 'closed'
BREAKER_OPEN = 'open'
BREAKER_HALF_OPEN = 'half_open'
PROBE_MARKER = 'JAVSP_HEALTH '
_SOURCE_NAME_RE = re.compile(r'^[a-z][a-z0-9_]*$')
_SETTINGS_LIMITS = {
    'probe_interval_seconds': (30, 86_400),
    'probe_timeout_seconds': (3, 120),
    'probe_concurrency': (1, 8),
    'cooldown_seconds': (5, 86_400),
    'cooldown_max_seconds': (5, 604_800),
}
DEFAULT_SETTINGS = {
    'auto_probe_enabled': True,
    'probe_interval_seconds': 300,
    'probe_timeout_seconds': 20,
    'probe_concurrency': 3,
    'cooldown_seconds': 60,
    'cooldown_max_seconds': 900,
}

_lock = threading.RLock()
_state: dict | None = None
_state_path: Path | None = None
_active_cache: tuple[float, set[str]] | None = None
_probing: dict[str, threading.Event] = {}
_trial_done: dict[str, float] = {}
_scheduler: threading.Thread | None = None
_scheduler_stop = threading.Event()


def _health_rules():
    vendor = str(storage.VENDOR_DIR)
    if vendor not in sys.path:
        sys.path.insert(0, vendor)
    from javsp.web import health as rules

    return rules


def _state_file() -> Path:
    return storage.DATA_DIR / 'channel-health.json'


def skip_file() -> Path:
    return storage.DATA_DIR / 'channel-health-skip.json'


def _new_record(source: str) -> dict:
    return {
        'source': source,
        'status': 'unchecked',
        'reason': '',
        'status_code': 0,
        'breaker': BREAKER_CLOSED,
        'consecutive_failures': 0,
        'trips': 0,
        'checked_at': '',
        'checked_ts': 0.0,
        'opened_at': 0.0,
        'last_probe_at': '',
        'last_probe_ts': 0.0,
        'last_scrape_at': '',
        'last_scrape_ts': 0.0,
        'last_skipped_at': '',
        'last_success_at': '',
        'last_error': '',
        'origin': '',
        # This status update's own wall time.  None means the caller did not
        # measure it; it must never keep a previous run's value.
        'elapsed_ms': None,
        'stage': '',
        'request_timeout_ms': 0,
        'service_wait_ms': 0,
        'budget_ms': 0,
        'parent_timeout_ms': 0,
        'sample': '',
        'module_path': '',
        'module_sha256': '',
        'probe_samples': 0,
        'scrape_samples': 0,
        'scrape_success': 0,
        'scrape_failures': 0,
    }


def _normalize_settings(value) -> dict:
    settings = dict(DEFAULT_SETTINGS)
    if isinstance(value, dict):
        if 'auto_probe_enabled' in value:
            settings['auto_probe_enabled'] = bool(value['auto_probe_enabled'])
        for key, (low, high) in _SETTINGS_LIMITS.items():
            try:
                settings[key] = max(low, min(high, int(value.get(key, settings[key]))))
            except (TypeError, ValueError):
                pass
    if settings['cooldown_max_seconds'] < settings['cooldown_seconds']:
        settings['cooldown_max_seconds'] = settings['cooldown_seconds']
    return settings


def _normalize_record(value, source: str) -> dict:
    record = _new_record(source)
    if isinstance(value, dict):
        for key in record:
            if key in value:
                record[key] = value[key]
    return record


def _load_state() -> dict:
    path = _state_file()
    try:
        payload = json.loads(path.read_text(encoding='utf-8'))
    except (OSError, ValueError):
        payload = {}
    sources = payload.get('sources') if isinstance(payload, dict) else None
    normalized = {
        'version': 1,
        'settings': _normalize_settings(payload.get('settings') if isinstance(payload, dict) else {}),
        'sources': {
            str(name): _normalize_record(value, str(name))
            for name, value in (sources.items() if isinstance(sources, dict) else ())
            if _SOURCE_NAME_RE.fullmatch(str(name))
        },
    }
    # A process can die while a cooldown trial owns half_open.  On reload the
    # trial no longer exists, so restore the prior open breaker with a bounded
    # retry instead of remaining skipped forever.
    for record in normalized['sources'].values():
        if record.get('breaker') == BREAKER_HALF_OPEN:
            record['breaker'] = BREAKER_OPEN
        if record.get('breaker') == BREAKER_OPEN and not record.get('opened_at'):
            record['opened_at'] = time.time()
    return normalized


def _ensure_state() -> dict:
    global _state, _state_path
    path = _state_file()
    if _state is None or _state_path != path:
        _state = _load_state()
        _state_path = path
    return _state


def _skipped_names_locked() -> list[str]:
    rules = _health_rules()
    assert _state is not None
    return sorted(
        name for name, record in _state['sources'].items()
        if record.get('status') in rules.PERMANENT_UNUSABLE
        or record.get('breaker') in (BREAKER_OPEN, BREAKER_HALF_OPEN)
    )


def _persist_locked() -> None:
    assert _state is not None
    path = _state_file()
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        temp = path.with_suffix(path.suffix + '.tmp')
        temp.write_text(json.dumps(_state, ensure_ascii=False, indent=2), encoding='utf-8')
        temp.replace(path)
        skip = skip_file()
        skip_temp = skip.with_suffix(skip.suffix + '.tmp')
        skip_temp.write_text(json.dumps(_skipped_names_locked(), ensure_ascii=False), encoding='utf-8')
        skip_temp.replace(skip)
    except OSError:
        logger.exception('无法保存渠道健康状态')


def _iso(value: float) -> str:
    if not value:
        return ''
    return time.strftime('%Y-%m-%dT%H:%M:%S', time.localtime(value))


def _now() -> float:
    return time.time()


def _get_locked(source: str) -> dict:
    state = _ensure_state()
    record = state['sources'].get(source)
    if record is None:
        record = _new_record(source)
        state['sources'][source] = record
    return record


def get_settings() -> dict:
    with _lock:
        return dict(_ensure_state()['settings'])


def update_settings(values: dict) -> dict:
    global _active_cache
    with _lock:
        state = _ensure_state()
        state['settings'] = _normalize_settings({**state['settings'], **(values or {})})
        _active_cache = None
        _persist_locked()
        return dict(state['settings'])


def _cooldown_for(record: dict, settings: dict | None = None) -> float:
    settings = settings or _ensure_state()['settings']
    failures = max(1, int(record.get('consecutive_failures') or 1))
    base = float(settings['cooldown_seconds'])
    maximum = float(settings['cooldown_max_seconds'])
    return min(base * (2 ** (failures - 1)), maximum)


def _cooldown_remaining(record: dict, settings: dict) -> float:
    if record.get('breaker') != BREAKER_OPEN:
        return 0.0
    elapsed = _now() - float(record.get('opened_at') or 0)
    return max(0.0, round(_cooldown_for(record, settings) - elapsed, 1))


def _apply_status(record: dict, status: str, reason: str, status_code: int,
                  origin: str, elapsed_ms: int | None = None, stage: str = '') -> None:
    rules = _health_rules()
    now = _now()
    previous_breaker = record.get('breaker')
    record['status'] = status
    record['reason'] = rules.sanitize_reason(reason)
    record['last_error'] = record['reason']
    record['status_code'] = int(status_code or 0)
    record['checked_at'] = _iso(now)
    record['checked_ts'] = now
    record['origin'] = origin
    # Always write this update's own timing.  A real zero is data; a missing
    # measurement is unknown and must not retain an older run's value.
    record['elapsed_ms'] = int(elapsed_ms) if elapsed_ms is not None else None
    record['stage'] = str(stage or '')

    if status in rules.NEUTRAL_STATUSES:
        # Budget exhaustion or an unreadable probe result is not evidence about
        # the channel. Keep failures/trips, keep (or restore) an open breaker,
        # and defer the next trial so a scheduler loop cannot hammer the source.
        if record.get('breaker') in (BREAKER_OPEN, BREAKER_HALF_OPEN):
            record['breaker'] = BREAKER_OPEN
            record['opened_at'] = now
        return

    if status in rules.HEALTHY_STATUSES:
        record['consecutive_failures'] = 0
        record['breaker'] = BREAKER_CLOSED
        record['opened_at'] = 0.0
        if status == 'ok':
            record['last_success_at'] = _iso(now)
        return

    if status in rules.CHANNEL_FAILURES:
        failures = int(record.get('consecutive_failures') or 0) + 1
        record['consecutive_failures'] = failures
        if failures >= FAILURE_THRESHOLD:
            record['breaker'] = BREAKER_OPEN
            record['opened_at'] = now
            if previous_breaker != BREAKER_OPEN:
                record['trips'] = int(record.get('trips') or 0) + 1
    else:
        record['consecutive_failures'] = 0
        record['breaker'] = BREAKER_CLOSED
        record['opened_at'] = 0.0


def _normalize_source(name) -> str:
    value = str(name or '').strip()
    if value.startswith('javsp.web.'):
        value = value[len('javsp.web.'):]
    elif value.startswith('web.'):
        value = value[len('web.'):]
    return value if _SOURCE_NAME_RE.fullmatch(value) else ''


def note_crawler_event(event: dict) -> None:
    """Record a terminal crawler event emitted by the scrape worker."""
    if not isinstance(event, dict):
        return
    source = _normalize_source(event.get('name'))
    if not source:
        return
    rules = _health_rules()
    status = rules.event_status(
        event.get('status'), event.get('reason'), event.get('health_status'),
    )
    if not status:
        return
    with _lock:
        state = _ensure_state()
        record = _get_locked(source)
        now = _now()
        if status == 'skipped':
            record['last_skipped_at'] = _iso(now)
            _persist_locked()
            return
        record['scrape_samples'] = int(record.get('scrape_samples') or 0) + 1
        record['last_scrape_at'] = _iso(now)
        record['last_scrape_ts'] = now
        if status == 'ok':
            record['scrape_success'] = int(record.get('scrape_success') or 0) + 1
        elif status in rules.CHANNEL_FAILURES:
            record['scrape_failures'] = int(record.get('scrape_failures') or 0) + 1
        status_code = event.get('status_code') or event.get('code') or 0
        _apply_status(record, status, event.get('reason') or '', status_code,
                      origin='scrape', elapsed_ms=event.get('elapsed_ms'),
                      stage=str(event.get('stage') or ''))
        _persist_locked()


def _active_sources() -> set[str]:
    global _active_cache
    now = time.monotonic()
    if _active_cache and now - _active_cache[0] < 5:
        return set(_active_cache[1])
    names: set[str] = set()
    configs: list[dict] = []
    try:
        from .storage import list_presets, read_config
        from .crawler_sources import RETIRED_CRAWLERS

        try:
            base = yaml.safe_load(read_config()) or {}
            if isinstance(base, dict):
                configs.append(base)
        except (OSError, yaml.YAMLError):
            pass
        for preset in list_presets():
            try:
                if preset.get('mode') == 'yaml':
                    value = yaml.safe_load(preset.get('content') or '') or {}
                else:
                    value = preset.get('form') or {}
            except (yaml.YAMLError, TypeError):
                value = {}
            if isinstance(value, dict):
                configs.append(value)
        if not configs:
            from .config_validation import load_base_config

            configs.append(load_base_config())
        for config in configs:
            crawler = config.get('crawler') if isinstance(config, dict) else None
            selection = crawler.get('selection') if isinstance(crawler, dict) else None
            if not isinstance(selection, dict):
                continue
            for values in selection.values():
                if not isinstance(values, list):
                    continue
                for name in values:
                    name = str(name).strip()
                    if name:
                        names.add(RETIRED_CRAWLERS.get(name, name))
    except Exception:  # noqa: BLE001 - health display must survive broken YAML
        logger.exception('无法读取渠道启用配置')
    _active_cache = (now, set(names))
    return names


def known_sources() -> list[str]:
    from .crawler_sources import built_in_paths, custom_paths

    with _lock:
        names = set(_ensure_state()['sources'])
    try:
        names.update(built_in_paths(storage.VENDOR_DIR / 'javsp' / 'web'))
    except OSError:
        pass
    try:
        names.update(custom_paths(storage.CUSTOM_CRAWLERS_DIR))
    except OSError:
        pass
    return sorted(names)


def _breaker_text(breaker: str) -> str:
    return {
        BREAKER_CLOSED: '正常参与刮削',
        BREAKER_OPEN: '已熔断，等待冷却',
        BREAKER_HALF_OPEN: '试探中',
    }.get(breaker, breaker)


def _decorate(record: dict, settings: dict, active: set[str]) -> dict:
    rules = _health_rules()
    source = record['source']
    row = dict(record)
    row['active'] = source in active
    row['status_text'] = rules.STATUS_TEXT.get(row['status'], row['status'])
    row['breaker_text'] = _breaker_text(row.get('breaker'))
    row['severity'] = rules.STATUS_SEVERITY.get(row['status'], 50)
    row['cooldown_remaining'] = _cooldown_remaining(record, settings)
    row['cooldown_seconds'] = round(_cooldown_for(record, settings), 1)
    row['usable'] = row['status'] not in rules.UNUSABLE_STATUSES
    row['permanent_unusable'] = row['status'] in rules.PERMANENT_UNUSABLE
    row['skipped'] = is_skipped(source)
    samples = int(row.get('scrape_samples') or 0)
    row['hit_rate'] = (round(int(row.get('scrape_success') or 0) / samples * 100)
                       if samples else None)
    row['threshold'] = FAILURE_THRESHOLD
    return row


def is_skipped(source: str) -> bool:
    rules = _health_rules()
    with _lock:
        record = _ensure_state()['sources'].get(source)
        if record is None:
            return False
        if record.get('status') in rules.PERMANENT_UNUSABLE:
            return True
        return record.get('breaker') in (BREAKER_OPEN, BREAKER_HALF_OPEN)


def skipped_sources() -> list[str]:
    with _lock:
        _ensure_state()
        return _skipped_names_locked()


def skip_details() -> dict[str, str]:
    """Why each source is skipped, for the task log and the health page."""
    rules = _health_rules()
    with _lock:
        state = _ensure_state()
        details = {}
        for source in _skipped_names_locked():
            record = state['sources'].get(source)
            if not record:
                continue
            reason = str(record.get('reason') or '').strip()
            if record.get('breaker') in (BREAKER_OPEN, BREAKER_HALF_OPEN):
                label = _breaker_text(record['breaker'])
            else:
                label = rules.STATUS_TEXT.get(record.get('status'), str(record.get('status') or ''))
            details[source] = f'{label}：{reason}' if reason else label
        return details


def overview(include_inactive: bool = True) -> list[dict]:
    settings = get_settings()
    active = _active_sources()
    with _lock:
        state = _ensure_state()
        sources = known_sources() if include_inactive else sorted(active)
        rows = [_decorate(_get_locked(source), settings, active) for source in sources]
    if not include_inactive:
        rows = [row for row in rows if row['active']]
    rows.sort(key=lambda row: (row['severity'], row['source']))
    return rows


def summary() -> dict:
    rows = overview(include_inactive=False)
    return {
        'total': len(known_sources()),
        'active': len(rows),
        'ok': sum(1 for row in rows if row['status'] == 'ok'),
        'tripped': sum(1 for row in rows if row['breaker'] == BREAKER_OPEN),
        'half_open': sum(1 for row in rows if row['breaker'] == BREAKER_HALF_OPEN),
        'unusable': sum(1 for row in rows if not row['usable']),
        'unchecked': sum(1 for row in rows if row['status'] == 'unchecked'),
        'skipped_names': [row['source'] for row in rows if row['skipped']],
    }


def snapshot(include_inactive: bool = True) -> dict:
    settings = get_settings()
    return {
        'sources': overview(include_inactive=include_inactive),
        'summary': summary(),
        'settings': settings,
        'threshold': FAILURE_THRESHOLD,
        'generated_at': _iso(_now()),
    }


def reset_source(source: str) -> dict | None:
    source = _normalize_source(source)
    if not source:
        return None
    with _lock:
        state = _ensure_state()
        state['sources'][source] = _new_record(source)
        _trial_done.pop(source, None)
        _persist_locked()
        return _decorate(state['sources'][source], state['settings'], _active_sources())


def reset_all() -> None:
    global _state, _state_path, _active_cache
    with _lock:
        _state = None
        _state_path = None
        _active_cache = None
        _trial_done.clear()
        for path in (_state_file(), skip_file()):
            try:
                path.unlink(missing_ok=True)
            except OSError:
                logger.exception('无法删除渠道健康状态')


def _probe_config_data(preset_id: str | None = None, timeout: float | None = None) -> dict:
    data = None
    try:
        from .tasks import _preset_config_data

        data, _preset = _preset_config_data(preset_id or 'default')
    except Exception:  # noqa: BLE001 - a preset failure should not block manual probing
        logger.exception('无法读取探活预设，改用基础配置')
    if not isinstance(data, dict):
        from .config_validation import load_base_config

        data = load_base_config()
    data = copy.deepcopy(data)
    network = data.setdefault('network', {})
    if timeout:
        network['timeout'] = f'PT{int(timeout)}S'
        network['retry'] = 1
    crawler = data.setdefault('crawler', {})
    crawler['sleep_after_scraping'] = 'PT0S'
    # A background probe has no task browser session, so an automatic-challenge
    # fallback to manual verification would fail immediately and be reported as
    # a channel error.  Real scrapes keep the preset's manual entry untouched.
    network['manual_browser_enabled'] = False
    return data


def _probe_deadline(config_data: dict | None, timeout: float) -> float:
    """Wall clock a probe may spend before its result counts as a timeout.

    A real scrape budget includes the configured browser wait; the probe must
    use the same limit instead of killing the subprocess at the network timeout
    (20 s by default) while FlareSolverr is still solving a 60 s challenge.
    """
    deadline = float(timeout)
    network = (config_data or {}).get('network') if isinstance(config_data, dict) else None
    if not isinstance(network, dict) or network.get('flaresolverr_enabled') is not True:
        return deadline
    vendor = str(storage.VENDOR_DIR)
    if vendor not in sys.path:
        sys.path.insert(0, vendor)
    from javsp.flaresolverr import MAX_WAIT_SECONDS, SERVICE_OVERHEAD_SECONDS

    try:
        wait = int(network.get('flaresolverr_timeout') or MAX_WAIT_SECONDS)
    except (TypeError, ValueError):
        wait = MAX_WAIT_SECONDS
    wait = max(5, min(MAX_WAIT_SECONDS, wait))
    return deadline + 2 * (wait + SERVICE_OVERHEAD_SECONDS)


def _write_probe_config(config_data: dict, timeout: float) -> tuple[Path, tempfile.TemporaryDirectory]:
    storage.DATA_DIR.mkdir(parents=True, exist_ok=True)
    directory = tempfile.TemporaryDirectory(prefix='channel-health-', dir=str(storage.DATA_DIR))
    path = Path(directory.name) / 'probe.yml'
    path.write_text(yaml.safe_dump(config_data, allow_unicode=True, sort_keys=False), encoding='utf-8')
    return path, directory


def _default_runner(source: str, config_path: Path, timeout: float,
                    deadline: float | None = None) -> dict:
    budget = float(deadline if deadline is not None else timeout)
    env = os.environ.copy()
    root = Path(__file__).resolve().parent.parent
    env['PYTHONPATH'] = os.pathsep.join((
        str(storage.CUSTOM_CRAWLERS_DIR), str(storage.VENDOR_DIR), str(root),
        env.get('PYTHONPATH', ''),
    ))
    env['JAVSP_WEB_DATA_DIR'] = str(storage.DATA_DIR.resolve())
    env['JAVSP_WEB_DISABLED_BUILT_INS'] = json.dumps(sorted(storage.get_disabled_built_in_crawlers()))
    env['JAVSP_WEB_CUSTOM_CRAWLERS_DIR'] = str(storage.CUSTOM_CRAWLERS_DIR.resolve())
    env['JAVSP_PROGRESS'] = '1'
    if storage.IS_FROZEN:
        command = [sys.executable, '--run-health-probe', '-c', str(config_path),
                   '--source', source, '--timeout', str(timeout), '--deadline', str(budget)]
    else:
        command = [sys.executable, '-m', 'javsp_web.health_probe', '-c', str(config_path),
                   '--source', source, '--timeout', str(timeout), '--deadline', str(budget)]
    started = time.monotonic()
    try:
        completed = subprocess.run(
            command, cwd=str(storage.VENDOR_DIR), env=env,
            capture_output=True, text=True, encoding='utf-8', errors='replace',
            timeout=budget + 15,
        )
    except subprocess.TimeoutExpired:
        return {
            'status': 'inconclusive',
            'stage': 'parent_timeout',
            'reason': f'探活进程超过 {int(budget)} 秒未返回，预算不足，未判定渠道状态',
            'elapsed_ms': int((time.monotonic() - started) * 1000),
            'request_timeout_ms': int(timeout * 1000),
            'budget_ms': int(budget * 1000),
            'parent_timeout_ms': int((budget + 15) * 1000),
        }
    except OSError as exc:
        # Failure to start a diagnostic process says nothing about the channel.
        return {
            'status': 'inconclusive',
            'stage': 'spawn',
            'reason': f'无法启动探活进程，未判定渠道状态: {exc}',
            'elapsed_ms': int((time.monotonic() - started) * 1000),
            'budget_ms': int(budget * 1000),
            'parent_timeout_ms': int((budget + 15) * 1000),
        }
    for line in reversed((completed.stdout or '').splitlines()):
        marker = line.find(PROBE_MARKER)
        if marker < 0:
            continue
        try:
            result = json.loads(line[marker + len(PROBE_MARKER):])
        except ValueError:
            continue
        if isinstance(result, dict):
            result.setdefault('budget_ms', int(budget * 1000))
            result.setdefault('parent_timeout_ms', int((budget + 15) * 1000))
            result.setdefault('request_timeout_ms', int(timeout * 1000))
            if result.get('elapsed_ms') is None:
                result['elapsed_ms'] = int((time.monotonic() - started) * 1000)
            return result
    reason = (completed.stderr or completed.stdout or '').strip().splitlines()
    # No child result means the probe itself could not report, not that the
    # site failed.  Keep it out of the breaker.
    return {
        'status': 'inconclusive',
        'stage': 'child_exit',
        'reason': f'探活进程异常退出（{completed.returncode}），未判定渠道状态: '
                  f'{reason[-1] if reason else "无输出"}',
        'elapsed_ms': int((time.monotonic() - started) * 1000),
        'request_timeout_ms': int(timeout * 1000),
        'budget_ms': int(budget * 1000),
        'parent_timeout_ms': int((budget + 15) * 1000),
    }


def probe_source(source: str, *, config_path: Path | None = None, timeout: float | None = None,
                 deadline: float | None = None, runner=None, origin: str = 'manual',
                 force: bool = False) -> dict:
    source = _normalize_source(source)
    if not source:
        raise ValueError('无效的渠道名称')
    settings = get_settings()
    timeout = float(timeout or settings['probe_timeout_seconds'])
    config_data = None
    config_error = ''
    if runner is None and config_path is None:
        try:
            config_data = _probe_config_data(timeout=timeout)
        except BaseException as exc:  # noqa: BLE001 - a probe must never take down its caller
            config_error = f'{type(exc).__name__}: {exc}'
    if deadline is None:
        deadline = _probe_deadline(config_data, timeout)
    with _lock:
        record = _get_locked(source)
        if not force and record.get('breaker') == BREAKER_OPEN:
            if _cooldown_remaining(record, settings) > 0:
                return _decorate(record, settings, _active_sources())
        if not force:
            completed = _trial_done.get(source)
            if completed is not None and time.monotonic() - completed < TRIAL_REUSE_SECONDS:
                return _decorate(record, settings, _active_sources())
        waiter = _probing.get(source)
        owner = waiter is None
        if owner:
            if record.get('breaker') == BREAKER_OPEN:
                record['breaker'] = BREAKER_HALF_OPEN
            waiter = threading.Event()
            _probing[source] = waiter
            _persist_locked()
    if not owner:
        # One real request owns the trial.  Every other caller waits for that
        # result and reuses the committed state instead of probing again.
        waiter.wait(deadline + 20)
        with _lock:
            return _decorate(_get_locked(source), _ensure_state()['settings'], _active_sources())
    temp = None
    started = time.monotonic()
    try:
        if runner is not None:
            result = runner(source, timeout)
        elif config_path is not None:
            result = _default_runner(source, config_path, timeout, deadline)
        elif config_data is None:
            # A configuration failure is a diagnostic failure, not evidence
            # that the channel went down.
            result = {
                'status': 'inconclusive',
                'stage': 'config',
                'reason': f'无法读取探活配置，未判定渠道状态: {config_error or "未知错误"}',
            }
        else:
            config_file, temp = _write_probe_config(config_data, timeout)
            result = _default_runner(source, config_file, timeout, deadline)
    except BaseException as exc:  # noqa: BLE001 - a probe must never take down its caller
        result = {
            'status': 'inconclusive',
            'stage': 'probe_error',
            'reason': f'探活执行异常，未判定渠道状态: {type(exc).__name__}: {exc}',
        }
    finally:
        if temp is not None:
            temp.cleanup()
    if not isinstance(result, dict):
        result = {
            'status': 'inconclusive',
            'stage': 'no_result',
            'reason': '探活未返回结果，未判定渠道状态',
        }
    # The parent owns the wall clock.  Every exit path carries this run's
    # timing, including a genuine zero for an immediate runner result.
    if result.get('elapsed_ms') is None:
        result['elapsed_ms'] = int((time.monotonic() - started) * 1000)
    result.setdefault('budget_ms', int(deadline * 1000) if deadline is not None else 0)
    result.setdefault('parent_timeout_ms', int((deadline + 15) * 1000) if deadline is not None else 0)
    status = str(result.get('status') or 'other')
    with _lock:
        try:
            record = _get_locked(source)
            record['probe_samples'] = int(record.get('probe_samples') or 0) + 1
            record['last_probe_at'] = _iso(_now())
            record['last_probe_ts'] = _now()
            record['budget_ms'] = int(result.get('budget_ms') or 0)
            record['parent_timeout_ms'] = int(result.get('parent_timeout_ms') or 0)
            record['request_timeout_ms'] = int(result.get('request_timeout_ms') or 0)
            record['service_wait_ms'] = int(result.get('service_wait_ms') or 0)
            record['sample'] = str(result.get('sample') or '')
            record['module_path'] = str(result.get('module_path') or '')
            record['module_sha256'] = str(result.get('module_sha256') or '')
            elapsed = result.get('elapsed_ms')
            _apply_status(record, status, result.get('reason') or '',
                          result.get('status_code') or 0, origin=origin,
                          elapsed_ms=(int(elapsed) if elapsed is not None else None),
                          stage=str(result.get('stage') or ''))
            _persist_locked()
            row = _decorate(record, _ensure_state()['settings'], _active_sources())
        finally:
            _probing.pop(source, None)
            _trial_done[source] = time.monotonic()
            waiter.set()
    return row


def probe_all(sources: list[str] | None = None, *, preset_id: str | None = None,
              timeout: float | None = None, runner=None, force: bool = False,
              origin: str = 'manual') -> list[dict]:
    settings = get_settings()
    timeout = float(timeout or settings['probe_timeout_seconds'])
    targets = []
    seen = set()
    for source in sources or sorted(_active_sources()):
        source = _normalize_source(source)
        if source and source not in seen:
            seen.add(source)
            targets.append(source)
    if not targets:
        return []
    temp = None
    config_path = None
    config_data = None
    config_error = ''
    try:
        if runner is None:
            try:
                config_data = _probe_config_data(preset_id, timeout)
                config_path, temp = _write_probe_config(config_data, timeout)
            except BaseException as exc:  # noqa: BLE001 - report per source below
                config_error = f'{type(exc).__name__}: {exc}'
        deadline = _probe_deadline(config_data, timeout)

        def run(source):
            if config_path is not None:
                return probe_source(
                    source, config_path=config_path, timeout=timeout, deadline=deadline,
                    runner=runner, origin=origin, force=force,
                )
            # The shared config could not be written.  Let each source rebuild
            # its own config so a slow source still gets its real budget.
            return probe_source(
                source, timeout=timeout, deadline=None if runner is None else deadline,
                runner=runner, origin=origin, force=force,
            )

        workers = max(1, min(settings['probe_concurrency'], len(targets)))
        with ThreadPoolExecutor(max_workers=workers, thread_name_prefix='channel-probe') as pool:
            rows = list(pool.map(run, targets))
    finally:
        if temp is not None:
            temp.cleanup()
    if config_error:
        logger.warning('探活配置写入失败，按单源无法判定处理: %s', config_error)
    order = {row['source']: row['severity'] for row in rows}
    rows.sort(key=lambda row: (order.get(row['source'], 50), row['source']))
    return rows


def _scheduler_due(settings: dict) -> list[str]:
    rules = _health_rules()
    now = _now()
    due = []
    with _lock:
        for source, record in _ensure_state()['sources'].items():
            if record.get('breaker') != BREAKER_OPEN:
                continue
            if record.get('status') in rules.PERMANENT_UNUSABLE:
                continue
            if now - float(record.get('opened_at') or 0) >= _cooldown_for(record, settings):
                due.append(source)
    return sorted(due)


def _scheduler_loop(initial_delay: float = 20.0) -> None:
    if _scheduler_stop.wait(initial_delay):
        return
    last_probe = 0.0
    while not _scheduler_stop.is_set():
        try:
            settings = get_settings()
            if settings['auto_probe_enabled']:
                due = _scheduler_due(settings)
                if due:
                    probe_all(due, timeout=settings['probe_timeout_seconds'],
                              force=True, origin='probe')
                if _now() - last_probe >= settings['probe_interval_seconds']:
                    active = sorted(_active_sources())
                    if active:
                        probe_all(active, timeout=settings['probe_timeout_seconds'],
                                  force=False, origin='probe')
                    last_probe = _now()
        except Exception:  # noqa: BLE001 - the scheduler must not die silently
            logger.exception('渠道自动探活异常（本轮跳过）')
        _scheduler_stop.wait(5.0)


def start_scheduler(initial_delay: float = 20.0) -> bool:
    global _scheduler
    if os.environ.get('JAVSP_WEB_HEALTH_AUTO_PROBE', '1').strip().lower() in {'0', 'false', 'no', 'off'}:
        return False
    with _lock:
        if _scheduler is not None and _scheduler.is_alive():
            return False
        _scheduler_stop.clear()
        _scheduler = threading.Thread(
            target=_scheduler_loop, args=(initial_delay,),
            name='channel-health-scheduler', daemon=True,
        )
        _scheduler.start()
        return True


def stop_scheduler() -> None:
    global _scheduler
    _scheduler_stop.set()
    with _lock:
        thread = _scheduler
        _scheduler = None
    if thread is not None:
        thread.join(timeout=2.0)
