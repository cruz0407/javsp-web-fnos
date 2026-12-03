"""Run real APIs against disposable tasks, NFO files and a small SQLite library."""
import argparse
from contextlib import closing
import os
from pathlib import Path
import socket
import sqlite3
import sys

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'scripts'))
from next_preview import seed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('root', type=Path)
    parser.add_argument('--empty', action='store_true')
    args = parser.parse_args()
    root = args.root.resolve()
    if not root.is_dir() or any(root.iterdir()):
        parser.error('fixture root must be an empty directory')
    os.chdir(root)
    os.environ.update(JAVSP_WEB_DATA_DIR=str(root), JAVSP_VENDOR_DIR=str(ROOT / 'vendor' / 'JavSP'),
                      JAVSP_WEB_DOCKER='1', JAVSP_FNOS_BRIDGE_ENABLED='0', JAVSP_FNOS_RUN_ON_START='0',
                      JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE='0', JAVSP_FNOS_MEDIA_DIRS='media',
                      JAVSP_FNOS_PATH_MAP='media=/vol1/演示视频', JAVSP_FNOS_TRIM_DB='trimmedia.db',
                      JAVSP_FNOS_TRIM_IMG_DIR='trim-images', JAVSP_FNOS_DOWNLOAD_ACTOR_IMAGES='0',
                      JAVSP_FNOS_SYNC_ARTWORK='0', JAVSP_FNOS_BACKUP_DB='1', JAVSP_FNOS_OVERWRITE='1',
                      JAVSP_FNOS_CRON='5 2 * * *', JAVSP_FNOS_PROXY='', JAVSP_FNOS_HTTP_TIMEOUT='25')
    from javsp_web import server, storage
    import uvicorn

    storage.save_update_settings({'check_enabled': False, 'auto_update': False})
    storage.upsert_user('preview', 'javsp-local-preview', 'operator')
    storage.upsert_user('preview-admin', 'javsp-local-preview', 'admin')
    server.CONTAINER_BROWSE_ROOT = root
    if not args.empty:
        seed(root)
        preset = storage.get_preset('default')
        preset['form']['scanner']['minimum_size'] = '0 B'
        preset['form']['summarizer']['download_subtitles'] = False
        storage.save_preset(preset)
        (root / 'trim-images').mkdir()
        with closing(sqlite3.connect(root / 'trimmedia.db')) as db, db:
            db.executescript('''
                CREATE TABLE person (guid TEXT PRIMARY KEY, name TEXT, profile_path TEXT);
                CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT, "order" INTEGER, department TEXT);
            ''')
            db.execute('UPDATE item SET path=?, title=?', ('/vol1/演示视频/DEMO-002/DEMO-002.mp4', '同步前的资料'))
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        print(f'Fixture port: {listener.getsockname()[1]}', flush=True)
        uvicorn.Server(uvicorn.Config(server.app, log_level='warning', proxy_headers=False)).run(sockets=[listener])


if __name__ == '__main__':
    main()
