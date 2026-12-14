"""Real FastAPI fixture for the 170-C thumbnail audit UI contract."""
import argparse
from contextlib import closing
import os
from pathlib import Path
import socket
import sqlite3
import sys
import threading

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'scripts'))
from next_preview import seed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('root', type=Path)
    args = parser.parse_args()
    root = args.root.resolve()
    if not root.is_dir() or any(root.iterdir()):
        parser.error('fixture root must be an empty directory')
    os.chdir(root)
    os.environ.update(
        JAVSP_WEB_DATA_DIR=str(root), JAVSP_VENDOR_DIR=str(ROOT / 'vendor' / 'JavSP'),
        JAVSP_WEB_DOCKER='1', JAVSP_FNOS_BRIDGE_ENABLED='0', JAVSP_FNOS_RUN_ON_START='0',
        JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE='0', JAVSP_FNOS_MEDIA_DIRS='media',
        JAVSP_FNOS_PATH_MAP='media=/vol1/演示视频', JAVSP_FNOS_TRIM_DB='trimmedia.db',
        JAVSP_FNOS_TRIM_IMG_DIR='trim-images', JAVSP_FNOS_DOWNLOAD_ACTOR_IMAGES='0',
        JAVSP_FNOS_SYNC_ARTWORK='1', JAVSP_FNOS_BACKUP_DB='1', JAVSP_FNOS_OVERWRITE='1',
        JAVSP_FNOS_CRON='5 2 * * *', JAVSP_FNOS_PROXY='', JAVSP_FNOS_HTTP_TIMEOUT='25',
    )
    from fastapi import Body
    from javsp_web import server, storage
    from javsp_web.fnos_bridge.manager import manager
    import uvicorn

    storage.save_update_settings({'check_enabled': False, 'auto_update': False})
    storage.upsert_user('preview', 'javsp-local-preview', 'operator')
    storage.upsert_user('preview-admin', 'javsp-local-preview', 'admin')
    server.CONTAINER_BROWSE_ROOT = root
    seed(root)
    (root / 'trim-images').mkdir()
    with closing(sqlite3.connect(root / 'trimmedia.db')) as db, db:
        db.executescript('''
            CREATE TABLE person (guid TEXT PRIMARY KEY, name TEXT, profile_path TEXT);
            CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT, "order" INTEGER, department TEXT);
        ''')

    lock = threading.Lock()
    fixture = {'overlay': {}, 'on_run': {}, 'runs': []}

    original_status = manager.status

    def scenario_status():
        payload = original_status()
        with lock:
            overlay = dict(fixture['overlay'])
        if 'last_run' in overlay:
            payload['last_run'] = overlay.pop('last_run')
        if 'syncing' in overlay:
            payload['syncing'] = bool(overlay.pop('syncing'))
        if 'current_mode' in overlay:
            payload['current_mode'] = overlay.pop('current_mode')
        if 'logs_tail' in overlay:
            payload['logs_tail'] = overlay.pop('logs_tail')
        if 'thumb_audit_status' in overlay:
            status_value = overlay.pop('thumb_audit_status')
            if status_value is None:
                payload.pop('thumb_audit_status', None)
            else:
                payload['thumb_audit_status'] = status_value
        return payload

    manager.status = scenario_status

    def fake_run_now(dry_run=False, mode='manual'):
        with lock:
            runs = fixture['runs']
            runs.append({'dry_run': bool(dry_run), 'mode': mode})
            if fixture['on_run']:
                fixture['overlay'].update(fixture['on_run'])
            started = len(runs)
        return {'started': True, 'dry_run': bool(dry_run), 'mode': mode,
                'scope': 'full' if mode == 'full' else 'incremental'}

    manager.start = lambda: None
    manager.run_now = fake_run_now

    @server.app.post('/__fixture/scenario')
    def set_scenario(payload: dict = Body(default={})):
        with lock:
            fixture['overlay'] = {key: value for key, value in (payload.get('overlay') or {}).items()}
            fixture['on_run'] = dict(payload.get('on_run') or {})
        return {'ok': True}

    @server.app.post('/__fixture/reset')
    def reset_fixture():
        with lock:
            fixture.update({'overlay': {}, 'on_run': {}, 'runs': []})
        return {'ok': True}

    @server.app.post('/__fixture/state')
    def fixture_state(_payload: dict = Body(default={})):
        with lock:
            return {'runs': list(fixture['runs']), 'overlay': dict(fixture['overlay']), 'on_run': dict(fixture['on_run'])}

    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        print(f'Fixture port: {listener.getsockname()[1]}', flush=True)
        uvicorn.Server(uvicorn.Config(server.app, log_level='warning', proxy_headers=False)).run(sockets=[listener])


if __name__ == '__main__':
    main()
