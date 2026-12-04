"""Isolated API for the AI access settings browser fixture."""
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
from javsp_web import ai, server, storage

storage.save_update_settings({'check_enabled': False, 'auto_update': False})
storage.upsert_user('preview-admin', 'isolated-preview-password', 'admin')
storage.upsert_user('preview-operator', 'isolated-preview-password', 'operator')
ai.save_settings(ai.AISettings(
    enabled=True,
    provider='compatible',
    model='preview-chat',
    base_url='https://model.example.test/v1',
    api_key='fixture-secret-key',
    timeout=60,
))
uvicorn.run(server.app, host='127.0.0.1', port=0, proxy_headers=False, use_colors=False)
