"""Isolated API and seeded task lists for the workbench filter/clear browser test."""
import json
import os
from datetime import datetime, timedelta
from pathlib import Path
import sys

import uvicorn

ROOT = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT))
data = Path(sys.argv[1]).resolve(strict=True)
os.environ.update(
    JAVSP_WEB_DATA_DIR=str(data),
    JAVSP_VENDOR_DIR=str(ROOT / 'vendor' / 'JavSP'),
    JAVSP_FNOS_BRIDGE_ENABLED='0',
    JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE='0',
    JAVSP_FNOS_MEDIA_DIRS=':',
    JAVSP_FNOS_PATH_MAP='',
    JAVSP_FNOS_TRIM_DB=str(data / 'trimmedia.db'),
    JAVSP_FNOS_TRIM_IMG_DIR=str(data / 'trim-images'),
)
from javsp_web import server, storage, task_store

storage.save_update_settings({'check_enabled': False, 'auto_update': False})
storage.upsert_user('preview-admin', 'isolated-preview-password', 'admin')
storage.upsert_user('preview-operator', 'isolated-preview-password', 'operator')


def task(task_id, status, file_name, source='manual', created_at='2026-12-04T10:00:00', **extra):
    return {
        'id': task_id, 'status': status, 'task_type': extra.pop('task_type', 'scrape'),
        'file_name': file_name, 'input_directory': f'/fixture/{file_name}',
        'input_files': [f'/fixture/{file_name}'], 'preset_id': 'default',
        'preset_name': '默认预设', 'source': source, 'size_bytes': 0,
        'created_at': created_at, **extra,
    }


def seed_main():
    extras = [
        task(f'succeeded-extra-{index}', 'succeeded', f'额外已完成 {index}.mp4', created_at=f'2026-12-03T{20 - index:02d}:00:00')
        for index in range(1, 7)
    ]
    task_store.upsert_many([
        task('failed-ready', 'failed', '失败影片 A.mp4', created_at='2026-12-04T10:00:00'),
        task('cancelled-ready', 'cancelled', '海岸 已停止 B.mp4', source='schedule', created_at='2026-12-04T09:00:00'),
        task('failed-busy', 'failed', '补图中 C.mp4', image_retry_running=True, created_at='2026-12-04T08:00:00'),
        task('failed-cover-busy', 'failed', '搜索封面 D.mp4', google_cover_search_running=True, created_at='2026-12-04T07:00:00'),
        task('succeeded-task', 'succeeded', '已完成影片 E.mp4', created_at='2026-12-04T06:00:00'),
        task('media-failed', 'failed', '媒体记录 F', task_type='media', created_at='2026-12-04T05:00:00'),
        task('fanart-only', 'succeeded', '剧照进度 G.mp4', created_at='2026-12-04T04:00:00',
             log_tail=['JAVSP_PROGRESS ' + json.dumps({'stage': 'images', 'kind': 'fanart', 'status': 'running',
                                                       'done': 4, 'total': 6, 'current': 4})]),
        task('running-task', 'running', '执行中 H.mp4', created_at='2026-12-04T03:00:00'),
        task('queued-task', 'queued', '排队中 I.mp4', created_at='2026-12-04T02:00:00'),
        task('plan-running', 'running', '智能计划 J', task_type='gap', created_at='2026-12-04T01:30:00',
             gap_plan={'phase': 'scanning', 'checked': 2, 'total': 5}),
        task('plan-done', 'succeeded', '智能计划 K', task_type='gap', created_at='2026-12-04T01:00:00',
             gap_plan={'phase': 'done', 'checked': 5, 'total': 5}),
        *extras,
    ])
    with task_store.connection() as db:
        db.execute("UPDATE tasks SET summary=json_remove(summary,'$.progress.images.cover_status') WHERE id='fanart-only'")


def seed_large():
    start = datetime(2026, 12, 4, 0, 0, 0)
    cancelled = [
        task(f'large-cancelled-{index:02d}', 'cancelled', f'待清除影片 {index:02d}.mp4',
             created_at=(start + timedelta(minutes=index)).isoformat())
        for index in range(39)
    ]
    task_store.upsert_many([
        *cancelled,
        task('large-succeeded', 'succeeded', '待清除 已完成.mp4', created_at='2026-12-04T02:00:00'),
        task('large-failed', 'failed', '待清除 失败.mp4', created_at='2026-12-04T02:01:00'),
        task('large-running', 'running', '待清除 执行中.mp4', created_at='2026-12-04T02:02:00'),
    ])


def seed_bulk():
    start = datetime(2026, 12, 5, 0, 0, 0)
    task_store.upsert_many([
        *[task(f'bulk-cancelled-{index:03d}', 'cancelled', f'批量影片 {index:03d}.mp4',
               created_at=(start + timedelta(minutes=index)).isoformat()) for index in range(61)],
        task('bulk-succeeded', 'succeeded', '批量影片 已完成.mp4', created_at='2026-12-05T03:00:00'),
    ])


@server.app.post('/api/__fixture/reset')
def reset_tasks(dataset: str = 'main') -> dict:
    with task_store.connection() as db:
        db.execute('DELETE FROM tasks')
    {'main': seed_main, 'large': seed_large, 'bulk': seed_bulk}.get(dataset, seed_main)()
    return {'ok': True, 'dataset': dataset}


@server.app.post('/api/__fixture/add')
def add_task(task_id: str = 'new-after-refresh', status: str = 'cancelled',
             name: str = '刷新后新建.mp4') -> dict:
    task_store.upsert_many([task(task_id, status, name, created_at='2026-12-06T00:00:00')])
    return {'ok': True, 'id': task_id}


@server.app.post('/api/__fixture/status')
def change_status(task_id: str, status: str) -> dict:
    record = task_store.record(task_id)
    if not record:
        return {'ok': False}
    record['status'] = status
    task_store.upsert(record)
    return {'ok': True, 'id': task_id, 'status': status}


seed_main()
uvicorn.run(server.app, host='127.0.0.1', port=0, proxy_headers=False, use_colors=False)