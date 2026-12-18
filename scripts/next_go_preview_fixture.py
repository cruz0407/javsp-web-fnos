"""Seed a minimal Go-stack film fixture for the real-browser preview e2e.

The Python preview harness seeds its own fixture in process; the Go binary
serves a real data dir and migrates data/tasks.json on first start. This
script writes that tasks.json plus a real 90s clip (libx264) and poster/fanart
into <data-dir>, so both the local Go harness and the CI go-preview job can
drive /api/tasks/preview-real/preview through the production Go preview path.

Usage: python3 scripts/next_go_preview_fixture.py /app/data
Needs ffmpeg (in both images) and Pillow (in both images). No javsp_web import.
"""
from __future__ import annotations

import json
import subprocess
import sys
from pathlib import Path

from PIL import Image


def main() -> int:
    data = Path(sys.argv[1] if len(sys.argv) > 1 else 'data').resolve()
    media = data / 'media'
    media.mkdir(parents=True, exist_ok=True)
    video = media / 'REAL-001.mp4'
    subprocess.run([
        'ffmpeg', '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi',
        '-i', 'testsrc2=size=640x360:rate=10:duration=90', '-c:v', 'libx264',
        '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(video),
    ], check=True, timeout=240)
    poster = media / 'poster.jpg'
    fanart = media / 'fanart.jpg'
    Image.new('RGB', (420, 600), '#1d3448').save(poster, quality=88)
    Image.new('RGB', (1280, 720), '#1d3448').save(fanart, quality=88)
    title = '真实预览联调'
    metadata = {'dvdid': 'REAL-001', 'title': title, 'actress': ['联调演员'], 'producer': '联调片商',
                'publish_date': '2026-12-10', 'duration': 90}
    logs = [
        'JAVSP_PROGRESS ' + json.dumps({'stage': 'metadata', **metadata}, ensure_ascii=False),
        'JAVSP_PROGRESS ' + json.dumps({'stage': 'output', 'save_dir': str(media),
                                        'poster_file': str(poster), 'fanart_file': str(fanart)},
                                       ensure_ascii=False),
        'JAVSP_PROGRESS ' + json.dumps({'stage': 'images', 'kind': 'cover', 'status': 'completed',
                                        'done': 1, 'total': 1}, ensure_ascii=False),
    ]
    task = {
        'id': 'preview-real', 'task_type': 'scrape', 'status': 'succeeded', 'source': 'manual',
        'name': title, 'title': title, 'file_name': video.name, 'input_directory': str(video),
        'input_files': [str(video)], 'preset_id': 'default', 'preset_name': '默认配置',
        'created_at': '2026-12-10T09:00:00+08:00', 'finished_at': '2026-12-10T09:05:00+08:00',
        'file_organizer': {'organized_files': [str(video)],
                           'generated_files': [str(poster), str(fanart)]},
        'progress': {'metadata': metadata, 'output': {'save_dir': str(media)},
                     'images': {'cover_status': 'completed'}},
        'log_tail': logs,
    }
    (data / 'tasks.json').write_text(json.dumps([task], ensure_ascii=False, indent=2), encoding='utf-8')
    print(f'Go preview fixture: {data}')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
