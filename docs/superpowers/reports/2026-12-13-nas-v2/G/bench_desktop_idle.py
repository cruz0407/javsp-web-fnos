#!/usr/bin/env python3
"""Measure the desktop processes (Xvfb / x11vnc) of one isolated container run.

Run inside the application container, never against production:

    python bench_desktop_idle.py --samples 5 --interval 15 --json idle.json
    python bench_desktop_idle.py --open-desktop --json first-open.json

RSS and PSS come from smaps_rollup, CPU from /proc/<pid>/stat. --open-desktop
asks the desktop owner to start x11vnc and times the first usable RFB port, so
only the candidate image answers it (the baseline has no control socket).
"""
import argparse
import datetime
import json
import os
import socket
import sys
import time

WATCHED = ('Xvfb', 'x11vnc')


def pids_by_name():
    found = {name: [] for name in WATCHED}
    for entry in os.listdir('/proc'):
        if not entry.isdigit(): continue
        try: args = open(f'/proc/{entry}/cmdline', 'rb').read().split(b'\0')
        except OSError: continue
        if not args: continue
        name = os.path.basename(args[0].decode(errors='replace'))
        if name in found: found[name].append(int(entry))
    return found


def smaps(pid):
    values = {}
    try: lines = open(f'/proc/{pid}/smaps_rollup', encoding='utf-8').read().splitlines()
    except OSError: return values
    for line in lines:
        key, _, rest = line.partition(':')
        if key in ('Rss', 'Pss', 'Shared_Clean', 'Private_Dirty'):
            values[key.lower()] = int(rest.split()[0]) * 1024
    return values


def cpu_seconds(pid):
    try: fields = open(f'/proc/{pid}/stat', encoding='utf-8').read().rsplit(')', 1)[1].split()
    except OSError: return None
    return (int(fields[11]) + int(fields[12])) / os.sysconf('SC_CLK_TCK')


def first_open_ms(control, port, timeout):
    started = time.monotonic()
    connection = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    connection.settimeout(timeout)
    try:
        connection.connect(control)
        connection.sendall(b'vnc-start\n')
        connection.recv(64)
    finally:
        connection.close()
    while time.monotonic() - started < timeout:
        try:
            with socket.create_connection(('127.0.0.1', port), .5):
                return round((time.monotonic() - started) * 1000)
        except OSError:
            time.sleep(.02)
    return None


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--label', default='candidate', help='baseline or candidate')
    parser.add_argument('--samples', type=int, default=5, help='idle samples (default 5)')
    parser.add_argument('--interval', type=float, default=15.0, help='seconds between samples (default 15)')
    parser.add_argument('--control', default=os.environ.get('JAVSP_XDESKTOP_CONTROL', '/tmp/javsp-xdesktop.sock'))
    parser.add_argument('--vnc-port', type=int, default=int(os.environ.get('JAVSP_GOOGLE_VNC_PORT', '5900')))
    parser.add_argument('--open-desktop', action='store_true', help='time the first desktop start (candidate only)')
    parser.add_argument('--json', help='write the raw result to this path instead of stdout')
    args = parser.parse_args()
    if not os.path.isdir('/proc'): sys.exit('需要 Linux /proc，请在隔离容器内运行')
    pids = pids_by_name()
    result = {'label': args.label, 'captured_at': datetime.datetime.now(datetime.timezone.utc).isoformat(),
              'samples': args.samples, 'interval_seconds': args.interval, 'processes': {},
              'first_desktop_open_ms': None,
              'notes': ['RSS/PSS 采样间隔内取首次值；CPU 为间隔内 /proc/stat 差值',
                        '未开远程桌面时 x11vnc 应为 0 个进程（候选）']}
    first_cpu = {name: cpu_seconds(pid) for name in pids for pid in pids[name]}
    for index in range(args.samples):
        if index: time.sleep(args.interval)
        for name, group in pids.items():
            for pid in group:
                entry = result['processes'].setdefault(f'{name}:{pid}', {'name': name, 'pid': pid})
                entry.update(smaps(pid))
    elapsed = args.interval * max(0, args.samples - 1)
    for key, entry in result['processes'].items():
        last = cpu_seconds(entry['pid'])
        if last is None: continue
        entry['cpu_seconds'] = round(last, 3)
        first = first_cpu.get(entry['name'])
        entry['cpu_percent'] = round((last - first) / elapsed * 100, 3) if elapsed and first is not None else None
    if args.open_desktop:
        result['first_desktop_open_ms'] = first_open_ms(args.control, args.vnc_port, 15)
        after = pids_by_name()
        result['processes_after_open'] = {name: len(group) for name, group in after.items()}
    text = json.dumps(result, ensure_ascii=False, indent=2)
    if args.json:
        with open(args.json, 'w', encoding='utf-8') as handle: handle.write(text + '\n')
    else:
        print(text)


if __name__ == '__main__':
    main()