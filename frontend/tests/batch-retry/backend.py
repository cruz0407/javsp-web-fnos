"""Isolated API and seeded task list for the batch-retry browser test."""
import json
import os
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

def task(task_id, status, file_name, source='manual', **extra):
    return {
        'id': task_id, 'status': status, 'task_type': extra.pop('task_type', 'scrape'),
        'file_name': file_name, 'input_directory': f'/fixture/{file_name}',
        'input_files': [f'/fixture/{file_name}'], 'preset_id': 'default',
        'preset_name': '默认预设', 'source': source, 'size_bytes': 0,
        'created_at': extra.pop('created_at'), **extra,
    }

def seed_main():
    extras = [
        task(f'succeeded-extra-{index}', 'succeeded', f'额外已完成 {index}.mp4', created_at=f'2026-12-03T{20 - index:02d}:00:00')
        for index in range(1, 9)
    ]
    task_store.upsert_many([
        task('failed-ready', 'failed', '失败影片 A.mp4', created_at='2026-12-04T10:00:00'),
        task('cancelled-ready', 'cancelled', '已停止影片 B.mp4', source='schedule', created_at='2026-12-04T09:00:00'),
        task('failed-busy', 'failed', '补图中 C.mp4', image_retry_running=True, created_at='2026-12-04T08:00:00'),
        task('failed-cover-busy', 'failed', '搜索封面 D.mp4', google_cover_search_running=True, created_at='2026-12-04T07:00:00'),
        task('succeeded-task', 'succeeded', '已完成影片 E.mp4', created_at='2026-12-04T06:00:00'),
        task('media-failed', 'failed', '媒体记录 F', task_type='media', created_at='2026-12-04T05:00:00'),
        task('fanart-only', 'succeeded', '剧照进度 G.mp4', created_at='2026-12-04T04:00:00',
             log_tail=['JAVSP_PROGRESS ' + json.dumps({'stage': 'images', 'kind': 'fanart', 'status': 'running',
                                                       'done': 4, 'total': 6, 'current': 4})]),
        *extras,
    ])
    # Some upstream records only persist fanart counters, without a cover status.
    with task_store.connection() as db:
        db.execute("UPDATE tasks SET summary=json_remove(summary,'$.progress.images.cover_status') WHERE id='fanart-only'")

def seed_pagination():
    succeeded = [
        task(f'page-succeeded-{index}', 'succeeded', f'分页影片 {index:02d}.mp4',
             created_at=f'2026-12-04T{23 - index:02d}:00:00')
        for index in range(12)
    ]
    task_store.upsert_many([*succeeded, task('page-failed', 'failed', '分页影片 13.mp4',
                                             created_at='2026-12-04T00:00:00')])

@server.app.post('/api/__fixture/reset')
def reset_tasks(dataset: str = 'main') -> dict:
    with task_store.connection() as db:
        db.execute('DELETE FROM tasks')
    seed_pagination() if dataset == 'pagination' else seed_main()
    return {'ok': True}

@server.app.post('/api/__fixture/add')
def add_task(task_id: str = 'new-after-delete') -> dict:
    task_store.upsert_many([task(task_id, 'succeeded', '删除后新建.mp4', created_at='2026-12-05T00:00:00')])
    return {'ok': True, 'id': task_id}

seed_main()
uvicorn.run(server.app, host='127.0.0.1', port=0, proxy_headers=False, use_colors=False)
