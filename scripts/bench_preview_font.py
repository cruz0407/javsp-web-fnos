#!/usr/bin/env python3
"""Item 209 follow-up — preview font idle-release A/B experiment.

Compares two Go binaries on the same fixture, data copies, media tree and
request sequence:

* ``baseline`` — font kept for the process lifetime (preview commit 1381d74c),
* ``release``  — font leased per collage and dropped after a short idle period
  (``JAVSP_PREVIEW_FONT_IDLE_SECONDS``), see ``go/internal/imaging/collage.go``.

Measured per variant, fresh Go server, image-search scan paused right after
login so only the preview phases allocate:

1. ``P1``  two-way preview (2 films at once) — cold font load included.
2. idle checkpoints (default 10/30/60/120/300 s) — natural drop-back only, no
   forced GC: HeapAlloc/HeapIdle/HeapReleased plus process Working Set.
3. ``R1``  two-way preview after the idle period — reopen cost (the release
   variant reloads + reparses the font here, the baseline does not).
4. ``R2``  two-way preview immediately after R1 — warm reference, so
   ``R1 - R2`` isolates the reload overhead from ffmpeg variance.
5. ``C1``  four-way preview queued together — concurrent leases/pressure and
   four collages rendered in parallel.
6. diagnostics: ``POST /debug/gc`` then ``POST /debug/free`` (diagnostic only).

Collage pixel consistency: every generated ``preview.jpg`` is compared by
sha256 between the two variants (and across phases).

Usage::

    python scripts/bench_preview_font.py \\
        --fixture-manifest <work>/209-fixture.json \\
        --work-dir <out> --variants "baseline=<binA>,release=<binB>" \\
        --font-idle 15 --idle 10,30,60,120,300 \\
        --report <out>/font-ab.md --json <out>/font-ab.json
    python scripts/bench_preview_font.py --self-test
"""
from __future__ import annotations

import argparse
import concurrent.futures
import contextlib
import hashlib
import json
import os
import shutil
import statistics
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(Path(__file__).resolve().parent))
import bench_halfgo_memory as mem  # noqa: E402

PREVIEW_CODES = [f'P12-{i:03d}' for i in range(10)]
POLL_INTERVAL = 0.05
PREVIEW_TIMEOUT = 90.0
IMAGE_PAUSE_ROUTE = '/api/image-search/pause'


# --------------------------------------------------------------------------- helpers

def file_sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with Path(path).open('rb') as handle:
        for chunk in iter(lambda: handle.read(1 << 20), b''):
            digest.update(chunk)
    return digest.hexdigest()


def ensure_preview_videos(fixture: dict, work_dir: Path) -> dict:
    """Give every preview target a real 6 s testsrc mp4; returns video sha."""
    media = Path(fixture['media'])
    source = Path(fixture['fixture_dir']).parent / 'preview-source.mp4'
    if not source.is_file():
        source = work_dir / 'preview-source.mp4'
    if not source.is_file():
        ffmpeg = shutil.which('ffmpeg')
        if not ffmpeg:
            raise SystemExit('ffmpeg is required to create the preview test video')
        subprocess.run([ffmpeg, '-hide_banner', '-loglevel', 'error', '-y',
                        '-f', 'lavfi', '-i', 'testsrc=size=640x360:rate=25',
                        '-t', '6', '-pix_fmt', 'yuv420p', str(source)],
                       check=True, timeout=120)
    digest = file_sha256(source)
    for code in PREVIEW_CODES:
        folder = media / code
        if not folder.is_dir():
            raise SystemExit(f'fixture film folder missing: {folder}')
        target = folder / f'{code}.mp4'
        if not target.is_file() or file_sha256(target) != digest:
            shutil.copyfile(source, target)
    return {'source': str(source), 'sha256': digest}


def reset_preview_outputs(fixture: dict) -> int:
    removed = 0
    media = Path(fixture['media'])
    for code in PREVIEW_CODES:
        target = media / code / 'preview.jpg'
        for _attempt in range(30):
            try:
                if target.exists():
                    target.unlink()
                    removed += 1
                break
            except PermissionError:
                time.sleep(0.2)
            except OSError:
                break
    return removed


def snapshot(pid: int, diag_port: int) -> dict:
    ms = mem.query_diag(diag_port, '/debug/memstats') or {}
    tree = mem.sample_tree(pid)
    main = tree.get('main') or {}
    aggregate = tree.get('aggregate') or {}
    return {
        'wall': round(time.time(), 3),
        'heap_alloc': ms.get('heap_alloc'),
        'heap_inuse': ms.get('heap_inuse'),
        'heap_idle': ms.get('heap_idle'),
        'heap_released': ms.get('heap_released'),
        'heap_sys': ms.get('heap_sys'),
        'num_gc': ms.get('num_gc'),
        'total_alloc': ms.get('total_alloc'),
        'goroutines': ms.get('goroutines'),
        'wset': aggregate.get('rss'),
        'private': aggregate.get('private'),
        'proc_count': aggregate.get('process_count'),
        'peak_wset': main.get('peak_rss'),
        'cpu_main_s': main.get('cpu_s'),
        'cpu_tree_s': aggregate.get('cpu_s'),
        'cgroup': mem.sample_cgroup(pid),
    }


def pause_image_search(port: int, cookie: str, timeout: float = 60.0) -> dict:
    pause = mem.request(port, 'POST', IMAGE_PAUSE_ROUTE, cookie=cookie, body={'paused': True}, timeout=20)
    state = None
    deadline = time.perf_counter() + timeout
    while time.perf_counter() < deadline:
        response = mem.request(port, 'GET', mem.IMAGE_STATUS_ROUTE, cookie=cookie, timeout=10)
        payload = {}
        with contextlib.suppress(ValueError, UnicodeDecodeError):
            payload = json.loads(response.body.decode('utf-8')) or {}
        state = payload.get('state') if isinstance(payload, dict) else None
        if state in ('paused', 'ready'):
            break
        time.sleep(0.2)
    return {'status': pause.status, 'state': state}


def preview_status(port: int, cookie: str, film_id: str) -> dict:
    response = mem.request(port, 'GET', f'/api/tasks/{film_id}/preview/status', cookie=cookie, timeout=15)
    payload = {}
    with contextlib.suppress(ValueError, UnicodeDecodeError):
        payload = json.loads(response.body.decode('utf-8')) or {}
    return payload if isinstance(payload, dict) else {}


def run_preview_batch(port: int, cookie: str, films: list, media: Path, pid: int,
                      diag_port: int, tag: str) -> dict:
    before = snapshot(pid, diag_port)
    started = time.perf_counter()
    queued = {}
    for film in films:
        response = mem.request(port, 'POST', f'/api/tasks/{film["id"]}/preview?columns=4',
                               cookie=cookie, body={}, timeout=30)
        queued[film['code']] = response.status
    statuses = {}
    deadline = time.perf_counter() + PREVIEW_TIMEOUT
    while time.perf_counter() < deadline:
        all_done = True
        for film in films:
            payload = preview_status(port, cookie, film['id'])
            statuses[film['code']] = payload
            if payload.get('status') not in ('done', 'failed', 'missing'):
                all_done = False
        if all_done:
            break
        time.sleep(POLL_INTERVAL)
    wall = time.perf_counter() - started
    images = {}
    for film in films:
        response = mem.request(port, 'GET', f'/api/tasks/{film["id"]}/preview', cookie=cookie, timeout=60)
        preview = media / film['code'] / 'preview.jpg'
        entry = {'http_status': response.status, 'bytes': len(response.body),
                 'frames_done': (statuses.get(film['code']) or {}).get('frames_done'),
                 'frames_total': (statuses.get(film['code']) or {}).get('frames_total'),
                 'status': (statuses.get(film['code']) or {}).get('status')}
        if preview.is_file():
            data = preview.read_bytes()
            entry['sha256'] = hashlib.sha256(data).hexdigest()
            entry['file_bytes'] = len(data)
        else:
            entry['sha256'] = None
        images[film['code']] = entry
    after = snapshot(pid, diag_port)
    return {
        'tag': tag,
        'films': [film['code'] for film in films],
        'queued': queued,
        'wall_s': round(wall, 3),
        'cpu_main_s': round((after.get('cpu_main_s') or 0) - (before.get('cpu_main_s') or 0), 3),
        'cpu_tree_s': round((after.get('cpu_tree_s') or 0) - (before.get('cpu_tree_s') or 0), 3),
        'statuses': {code: {key: (payload or {}).get(key) for key in
                            ('status', 'frames_done', 'frames_total', 'error', 'stage')}
                     for code, payload in statuses.items()},
        'images': images,
        'mem_before': before,
        'mem_after': after,
    }


# --------------------------------------------------------------------------- one variant run

def run_variant(label: str, binary: Path, fixture: dict, cfg, catalog: list) -> dict:
    work = Path(cfg.work_dir) / 'variants' / label
    if work.exists():
        shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True, exist_ok=True)
    data_dir = work / 'data'
    shutil.copytree(Path(fixture['fixture_dir']) / 'data', data_dir)
    reset_preview_outputs(fixture)
    port = mem.free_port()
    diag_port = mem.free_port()
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(('JAVSP_', 'PYTHONPATH'))}
    env.update({
        'JAVSP_WEB_DATA_DIR': str(data_dir), 'JAVSP_WEB_PORT': str(port),
        'JAVSP_WEB_HOST': '127.0.0.1', 'JAVSP_VENDOR_DIR': str(Path(cfg.repo) / 'vendor' / 'JavSP'),
        'JAVSP_FNOS_BRIDGE_ENABLED': '0', 'JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE': '0',
        'JAVSP_FNOS_RUN_ON_START': '0', 'JAVSP_WEB_DOCKER': '0',
        'JAVSP_WEB_HEALTH_AUTO_PROBE': '0', 'PYTHONUTF8': '1',
        'JAVSP_FNOS_MEDIA_DIRS': fixture['media'], 'JAVSP_FNOS_TRIM_DB': fixture['trim_db'],
        'JAVSP_FNOS_TRIM_IMG_DIR': fixture['trim_img_dir'],
        'JAVSP_FNOS_TRIM_CACHE_DIR': fixture['trim_cache_dir'],
        'JAVSP_GO_DIAG_ADDR': f'127.0.0.1:{diag_port}',
        'GODEBUG': 'gctrace=1,scavtrace=1',
    })
    if cfg.font_idle is not None:
        env['JAVSP_PREVIEW_FONT_IDLE_SECONDS'] = str(cfg.font_idle)
    log_path = work / 'server.log'
    log_handle = log_path.open('wb')
    command = [str(binary), '-data-dir', str(data_dir),
               '-web-dir', str(Path(cfg.repo) / 'javsp_web' / 'web'),
               '-vendor-dir', str(Path(cfg.repo) / 'vendor' / 'JavSP'),
               '-novnc-dir', str(work / 'novnc'), '-version', '209-font-ab']
    process = subprocess.Popen(command, cwd=str(cfg.repo), env=env, stdout=log_handle,
                               stderr=subprocess.STDOUT)
    started = time.perf_counter()
    try:
        health_ms = mem.wait_health(port, process, 60.0)
        login_response, cookie = mem.login(port)
        if login_response.status != 200 or not cookie:
            raise RuntimeError(f'login failed: {login_response.status}')
        pause = pause_image_search(port, cookie)
        time.sleep(1.0)
        result = {
            'label': label, 'binary': str(binary), 'binary_sha256': file_sha256(binary),
            'font_idle_env': cfg.font_idle, 'health_ms': round(health_ms, 1),
            'pause': pause, 'startup_wall_s': round(time.perf_counter() - started, 2),
            'baseline': snapshot(process.pid, diag_port),
            'phases': {}, 'idle_points': [],
            'image_search_state_after_load': None,
        }
        films = {film['code']: film for film in catalog if film['code'] in PREVIEW_CODES}
        ordered = [films[code] for code in PREVIEW_CODES]
        media = Path(fixture['media'])
        p1 = run_preview_batch(port, cookie, ordered[0:2], media, process.pid, diag_port, 'P1_two_way_cold')
        p1_end = time.perf_counter()
        result['phases']['P1'] = p1
        for seconds in cfg.idle:
            target = p1_end + seconds
            delay = target - time.perf_counter()
            if delay > 0:
                time.sleep(delay)
            point = snapshot(process.pid, diag_port)
            point.update({'at_s': seconds, 'actual_s': round(time.perf_counter() - p1_end, 2)})
            result['idle_points'].append(point)
        r1 = run_preview_batch(port, cookie, ordered[2:4], media, process.pid, diag_port,
                               'R1_two_way_after_idle')
        r2 = run_preview_batch(port, cookie, ordered[4:6], media, process.pid, diag_port,
                               'R2_two_way_warm')
        c1 = run_preview_batch(port, cookie, ordered[6:10], media, process.pid, diag_port,
                               'C1_four_way_concurrent')
        result['phases'].update({'R1': r1, 'R2': r2, 'C1': c1})
        state = mem.request(port, 'GET', mem.IMAGE_STATUS_ROUTE, cookie=cookie, timeout=10)
        with contextlib.suppress(ValueError, UnicodeDecodeError):
            result['image_search_state_after_load'] = (json.loads(state.body.decode('utf-8')) or {}).get('state')
        result['diagnostics'] = {
            'gc': mem.query_diag(diag_port, '/debug/gc', method='POST'),
            'post_gc': snapshot(process.pid, diag_port),
            'free': mem.query_diag(diag_port, '/debug/free', method='POST'),
            'post_free': snapshot(process.pid, diag_port),
        }
        result['gctrace'] = mem.parse_gctrace(log_path.read_text(encoding='utf-8', errors='replace'))
        return result
    finally:
        with contextlib.suppress(Exception):
            process.terminate()
            process.wait(timeout=8)
        if process.poll() is None:
            with contextlib.suppress(Exception):
                process.kill()
        log_handle.close()
        if not cfg.keep_data:
            shutil.rmtree(work, ignore_errors=True)


# --------------------------------------------------------------------------- comparison / render

def choose_metric(phase: dict, key: str):
    return phase.get(key)


def build_comparison(variants: dict) -> dict:
    labels = list(variants)
    base_label = 'baseline' if 'baseline' in variants else labels[0]
    rel_label = 'release' if 'release' in variants else labels[-1]
    base, rel = variants[base_label], variants[rel_label]
    comparison = {'labels': [base_label, rel_label], 'pixel_mismatches': [],
                  'phases': {}, 'idle': []}
    # Pixel consistency: every film's preview.jpg hash must match everywhere.
    hashes = {}
    for label, result in variants.items():
        for phase_name, phase in result['phases'].items():
            for code, image in phase.get('images', {}).items():
                hashes.setdefault(code, {}).setdefault(image.get('sha256'), []).append(f'{label}:{phase_name}')
    for code, by_hash in hashes.items():
        if len(by_hash) > 1 or None in by_hash:
            comparison['pixel_mismatches'].append({'film': code, 'hashes': {str(k): v for k, v in by_hash.items()}})
    codes = sorted(hashes)
    comparison['pixel_checked'] = len(codes)
    for phase_name in ('P1', 'R1', 'R2', 'C1'):
        row = {}
        for label, result in variants.items():
            phase = result['phases'].get(phase_name) or {}
            row[label] = {
                'wall_s': phase.get('wall_s'),
                'cpu_main_s': phase.get('cpu_main_s'),
                'cpu_tree_s': phase.get('cpu_tree_s'),
                'errors': sum(1 for s in (phase.get('statuses') or {}).values()
                              if s.get('status') not in ('done',)),
                'frames': {code: s.get('frames_done') for code, s in (phase.get('statuses') or {}).items()},
            }
        comparison['phases'][phase_name] = row
    max_idle = max(len(v['idle_points']) for v in variants.values())
    for index in range(max_idle):
        row: dict = {'index': index}
        for label, result in variants.items():
            points = result['idle_points']
            point = points[index] if index < len(points) else {}
            row[label] = {
                'at_s': point.get('at_s'), 'actual_s': point.get('actual_s'),
                'heap_alloc': point.get('heap_alloc'), 'heap_idle': point.get('heap_idle'),
                'heap_released': point.get('heap_released'), 'heap_sys': point.get('heap_sys'),
                'wset': point.get('wset'), 'wset_private': point.get('private'),
                'num_gc': point.get('num_gc'),
            }
        comparison['idle'].append(row)
    # reopen overhead: R1 (cold font after idle) minus R2 (warm) per variant.
    comparison['reopen_overhead'] = {}
    for label, result in variants.items():
        r1 = result['phases'].get('R1') or {}
        r2 = result['phases'].get('R2') or {}
        comparison['reopen_overhead'][label] = {
            'wall_r1_minus_r2_s': round((r1.get('wall_s') or 0) - (r2.get('wall_s') or 0), 3),
            'cpu_r1_minus_r2_s': round((r1.get('cpu_main_s') or 0) - (r2.get('cpu_main_s') or 0), 3),
        }
    return comparison


def mib(value):
    return None if value is None else round(value / 1048576, 2)


def render_markdown(document: dict) -> str:
    lines = []
    add = lines.append
    add('# 209 后续：预览字体短空闲释放 A/B 实验')
    add('')
    add(f"- 生成（UTC）：`{document['meta']['generated_utc']}` · 平台 `{document['meta']['platform']}`")
    add(f"- 变体：`{document['meta']['variants']}`；字体空闲 TTL env=`{document['meta']['font_idle']}` s；"
        f"空闲检查点 `{document['meta']['idle_points']}` s")
    add(f"- 夹具：{document['meta']['films']} 部影片（{document['meta']['preview_targets']} 部带真实 6s mp4 作为预览目标）")
    add('')
    add('## 1. 分阶段对照（同一夹具/请求序列，各自全新进程与 data 副本）')
    add('')
    add('| 阶段 | 变体 | 请求(片) | 轮询 wall s | 主进程 CPU s | 树 CPU s | 失败 |')
    add('| --- | --- | ---: | ---: | ---: | ---: | ---: |')
    for phase in ('P1', 'R1', 'R2', 'C1'):
        for label in document['comparison']['labels']:
            row = document['comparison']['phases'][phase][label]
            add(f"| {phase} | {label} | {len(row.get('frames') or {})} | {row['wall_s']} | {row['cpu_main_s']} | "
                f"{row['cpu_tree_s']} | {row['errors']} |")
    add('')
    add('## 2. 空闲回落（无强制 GC；HeapAlloc/HeapReleased 为 /debug/memstats 原值，Working Set 为进程树）')
    add('')
    add('| 检查点 s | 变体 | 实际 s | HeapAlloc MiB | HeapIdle MiB | HeapReleased MiB | WorkingSet MiB | Private MiB | NumGC |')
    add('| ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |')
    for row in document['comparison']['idle']:
        for label in document['comparison']['labels']:
            point = row[label]
            add(f"| {point.get('at_s')} | {label} | {point.get('actual_s')} | {mib(point.get('heap_alloc'))} | "
                f"{mib(point.get('heap_idle'))} | {mib(point.get('heap_released'))} | {mib(point.get('wset'))} | "
                f"{mib(point.get('wset_private'))} | {point.get('num_gc')} |")
    add('')
    add('## 3. 重开代价与并发压力')
    add('')
    add('| 变体 | R1-R2 wall s | R1-R2 主进程 CPU s | 四路并发全部 done | 像素/字节一致性 |')
    add('| --- | ---: | ---: | --- | --- |')
    for label in document['comparison']['labels']:
        overhead = document['comparison']['reopen_overhead'][label]
        c1 = document['comparison']['phases']['C1'][label]
        add(f"| {label} | {overhead['wall_r1_minus_r2_s']} | {overhead['cpu_r1_minus_r2_s']} | "
            f"{c1['errors'] == 0} | 跨变体/阶段同片 sha256 一致: "
            f"{'是' if not document['comparison']['pixel_mismatches'] else '否'} |")
    add('')
    add(f"- 比对预览图张数/哈希：{document['comparison']['pixel_checked']} 部影片；不一致项 "
        f"{len(document['comparison']['pixel_mismatches'])}。")
    for item in document['comparison']['pixel_mismatches']:
        add(f"  - {item['film']}: {item['hashes']}")
    add('')
    add('## 4. 结论与取舍')
    add('')
    for line in document.get('verdict') or []:
        add(f'- {line}')
    add('')
    return '\n'.join(lines) + '\n'


# --------------------------------------------------------------------------- self-test

def self_test() -> int:
    failures = []
    variants = {
        'baseline': {'phases': {'P1': {'wall_s': 2.0, 'cpu_main_s': 1.0, 'statuses': {'A': {'status': 'done', 'frames_done': 1}},
                                          'images': {'A': {'sha256': 'x'}}},
                                'R1': {'wall_s': 2.1, 'cpu_main_s': 1.0, 'statuses': {'B': {'status': 'done'}}, 'images': {'B': {'sha256': 'y'}}},
                                'R2': {'wall_s': 2.0, 'cpu_main_s': 1.0, 'statuses': {'C': {'status': 'done'}}, 'images': {'C': {'sha256': 'z'}}},
                                'C1': {'wall_s': 3.0, 'cpu_main_s': 2.0, 'statuses': {'D': {'status': 'done'}}, 'images': {'D': {'sha256': 'w'}}}},
                      'idle_points': [{'at_s': 10, 'actual_s': 10.0, 'heap_alloc': 30 * 1048576, 'heap_idle': 0, 'heap_released': 0, 'wset': 60 * 1048576, 'private': 50 * 1048576, 'num_gc': 5}]},
        'release': {'phases': {'P1': {'wall_s': 2.0, 'cpu_main_s': 1.0, 'statuses': {'A': {'status': 'done', 'frames_done': 1}},
                                       'images': {'A': {'sha256': 'x'}}},
                               'R1': {'wall_s': 2.15, 'cpu_main_s': 1.05, 'statuses': {'B': {'status': 'done'}}, 'images': {'B': {'sha256': 'y'}}},
                               'R2': {'wall_s': 2.0, 'cpu_main_s': 1.0, 'statuses': {'C': {'status': 'done'}}, 'images': {'C': {'sha256': 'z'}}},
                               'C1': {'wall_s': 3.0, 'cpu_main_s': 2.0, 'statuses': {'D': {'status': 'done'}}, 'images': {'D': {'sha256': 'w'}}}},
                     'idle_points': [{'at_s': 10, 'actual_s': 10.0, 'heap_alloc': 11 * 1048576, 'heap_idle': 0, 'heap_released': 0, 'wset': 40 * 1048576, 'private': 30 * 1048576, 'num_gc': 5}]},
    }
    comparison = build_comparison(variants)
    if comparison['pixel_mismatches'] or comparison['pixel_checked'] != 4:
        failures.append(f'comparison pixel check {comparison}')
    if comparison['reopen_overhead']['release']['cpu_r1_minus_r2_s'] != 0.05:
        failures.append(f"reopen overhead {comparison['reopen_overhead']}")
    if comparison['idle'][0]['release']['heap_alloc'] >= comparison['idle'][0]['baseline']['heap_alloc']:
        failures.append('idle heap ordering')
    document = {
        'meta': {'generated_utc': 'test', 'platform': 'test', 'variants': 'baseline,release',
                 'font_idle': 15, 'idle_points': [10], 'films': 24, 'preview_targets': 10},
        'comparison': comparison, 'verdict': ['self-test'],
    }
    text = render_markdown(document)
    if '## 2. 空闲回落' not in text or '| 10 | release |' not in text:
        failures.append('render')
    if failures:
        print('SELF-TEST FAILED')
        for item in failures:
            print(' -', item)
        return 1
    print('SELF-TEST OK')
    return 0


# --------------------------------------------------------------------------- main

def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--repo', default=str(ROOT))
    parser.add_argument('--fixture-manifest', required=False)
    parser.add_argument('--work-dir', default='')
    parser.add_argument('--variants', default='', help='label=binary,label=binary')
    parser.add_argument('--font-idle', type=int, default=15,
                        help='JAVSP_PREVIEW_FONT_IDLE_SECONDS for the release variant')
    parser.add_argument('--idle', default='10,30,60,120,300')
    parser.add_argument('--report', default='')
    parser.add_argument('--json', default='')
    parser.add_argument('--keep-data', action='store_true')
    parser.add_argument('--self-test', action='store_true')
    args = parser.parse_args(argv)
    if args.self_test:
        return self_test()
    if not args.fixture_manifest or not args.variants or not args.work_dir:
        parser.error('--fixture-manifest, --variants and --work-dir are required')
    fixture = json.loads(Path(args.fixture_manifest).read_text(encoding='utf-8'))
    catalog = fixture.get('catalog') or []
    if len([film for film in catalog if film['code'] in PREVIEW_CODES]) < len(PREVIEW_CODES):
        raise SystemExit(f'fixture needs films {PREVIEW_CODES[0]}..{PREVIEW_CODES[-1]}')
    cfg = argparse.Namespace(repo=Path(args.repo).resolve(), work_dir=Path(args.work_dir).resolve(),
                             font_idle=args.font_idle, keep_data=args.keep_data,
                             idle=[float(item) for item in args.idle.split(',') if item.strip()])
    cfg.work_dir.mkdir(parents=True, exist_ok=True)
    video = ensure_preview_videos(fixture, cfg.work_dir)
    variants_spec = {}
    for chunk in args.variants.split(','):
        label, _, binary = chunk.partition('=')
        variants_spec[label.strip()] = Path(binary.strip()).resolve()
    started = time.time()
    variants = {}
    for label, binary in variants_spec.items():
        print(f'[209-font] variant={label} binary={binary}', flush=True)
        variants[label] = run_variant(label, binary, fixture, cfg, catalog)
    comparison = build_comparison(variants)
    verdict = []
    base_label, rel_label = comparison['labels']
    base_variants = variants[base_label]
    rel_variants = variants[rel_label]
    # steady-state comparison at the last idle point
    if base_variants['idle_points'] and rel_variants['idle_points']:
        last_base = base_variants['idle_points'][-1]
        last_rel = rel_variants['idle_points'][-1]
        saved = None
        if last_base.get('heap_alloc') is not None and last_rel.get('heap_alloc') is not None:
            saved = last_base['heap_alloc'] - last_rel['heap_alloc']
        verdict.append(
            f"最后一个空闲点（{last_base.get('at_s')}s）：HeapAlloc {base_label} "
            f"{mib(last_base.get('heap_alloc'))} MiB vs {rel_label} {mib(last_rel.get('heap_alloc'))} MiB"
            + (f"（释放方案少 {mib(saved)} MiB）" if saved is not None else '')
            + f"；树 Working Set {mib(last_base.get('wset'))} vs {mib(last_rel.get('wset'))} MiB。")
    overhead = comparison['reopen_overhead']
    verdict.append(
        f"重开代价（R1 重开 − R2 热态）：wall {overhead[rel_label]['wall_r1_minus_r2_s']} s vs "
        f"{base_label} {overhead[base_label]['wall_r1_minus_r2_s']} s；主进程 CPU "
        f"{overhead[rel_label]['cpu_r1_minus_r2_s']} s vs {overhead[base_label]['cpu_r1_minus_r2_s']} s。")
    verdict.append(f"四路并发 + 跨阶段/跨变体拼图 sha256：{comparison['pixel_checked']} 部影片，"
                   f"不一致 {len(comparison['pixel_mismatches'])} 项。")
    document = {
        'meta': {
            'generated_utc': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
            'platform': f'{os.name} / python {sys.version.split()[0]}',
            'variants': ','.join(f'{k}={v}' for k, v in variants_spec.items()),
            'font_idle': args.font_idle, 'idle_points': [int(x) for x in cfg.idle],
            'films': fixture.get('films'), 'preview_targets': len(PREVIEW_CODES),
            'preview_video_sha256': video['sha256'],
            'duration_s': round(time.time() - started, 1),
        },
        'variants': variants, 'comparison': comparison, 'verdict': verdict,
    }
    if args.json:
        Path(args.json).parent.mkdir(parents=True, exist_ok=True)
        Path(args.json).write_text(json.dumps(document, ensure_ascii=False, indent=1), encoding='utf-8')
    if args.report:
        Path(args.report).parent.mkdir(parents=True, exist_ok=True)
        Path(args.report).write_text(render_markdown(document), encoding='utf-8')
    print(f'[209-font] done in {document["meta"]["duration_s"]}s', flush=True)
    return 0


if __name__ == '__main__':
    raise SystemExit(main())