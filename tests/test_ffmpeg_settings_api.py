"""FFmpeg settings API: persistence, admin gate, verification and safe fallback."""
from __future__ import annotations

import io
from pathlib import Path
import subprocess
from unittest.mock import patch

from fastapi.testclient import TestClient
from PIL import Image
import pytest

from javsp_web import ffmpeg_hwaccel as hw
from javsp_web import server, storage


def jpeg(path: Path) -> None:
    buffer = io.BytesIO()
    Image.new('RGB', (8, 8), (80, 80, 80)).save(buffer, 'JPEG')
    path.write_bytes(buffer.getvalue())


@pytest.fixture()
def client(tmp_path):
    saved = tmp_path / 'ffmpeg-settings.json'
    with patch.object(storage, 'FFMPEG_SETTINGS_FILE', saved):
        previous = dict(server.app.dependency_overrides)
        server.app.dependency_overrides[server.current_user] = lambda: {'username': 'admin', 'role': 'admin'}
        hw.set_mode(None)
        hw.reset()
        try:
            yield TestClient(server.app)
        finally:
            server.app.dependency_overrides.clear()
            server.app.dependency_overrides.update(previous)
            hw.set_mode(None)
            hw.reset()


@pytest.fixture()
def detected():
    with patch.object(hw.shutil, 'which', return_value='/usr/bin/ffmpeg'), \
            patch.object(hw, '_hwaccels', return_value={'vaapi', 'cuda'}), \
            patch.object(hw, '_auto_order', return_value=('vaapi', 'cuda')), \
            patch.object(hw, '_device_prereq', return_value=('', '')), \
            patch.object(hw, '_probe_device', return_value=(True, '')), \
            patch.object(hw, '_ffmpeg_version', return_value='ffmpeg version test'):
        yield


def test_admin_can_save_reopen_and_see_the_strategy(client, detected):
    response = client.put('/api/ffmpeg/settings', json={'mode': 'vaapi'})
    assert response.status_code == 200, response.text
    payload = response.json()
    assert payload['mode'] == 'vaapi'
    assert payload['source'] == 'setting'
    assert payload['effective']['name'] == 'vaapi'
    assert {item['name']: item['listed'] for item in payload['backends']} == {
        'vaapi': True, 'qsv': False, 'cuda': True, 'd3d11va': False}
    assert storage.get_ffmpeg_settings()['mode'] == 'vaapi'

    # Simulate reopening the page after a process restart: the setter is gone
    # startup must apply the strategy before GET.
    hw.set_mode(None)
    hw.reset()
    server._apply_saved_ffmpeg_mode()
    assert hw.current_mode() == 'vaapi'
    reopened = client.get('/api/ffmpeg/settings')
    assert reopened.status_code == 200
    assert reopened.json()['mode'] == 'vaapi'
    assert reopened.json()['source'] == 'setting'


def test_reading_settings_requires_admin(client):
    server.app.dependency_overrides[server.current_user] = lambda: {'username': 'viewer', 'role': 'operator'}
    assert client.get('/api/ffmpeg/settings').status_code == 403
    assert client.put('/api/ffmpeg/settings', json={'mode': 'none'}).status_code == 403
    assert client.post('/api/ffmpeg/verify', json={}).status_code == 403


def test_invalid_mode_is_rejected_without_persisting(client, detected):
    response = client.put('/api/ffmpeg/settings', json={'mode': 'nvenc'})
    assert response.status_code == 400
    assert '不支持的硬件解码策略' in response.json()['detail']
    assert storage.get_ffmpeg_settings()['mode'] == ''


def test_saved_none_is_used_by_the_next_frame_extraction(client, detected, tmp_path):
    assert client.put('/api/ffmpeg/settings', json={'mode': 'none'}).status_code == 200
    video = tmp_path / 'clip.mp4'
    video.write_bytes(b'video')
    target = tmp_path / 'frame.jpg'
    commands = []

    def handler(command, *, timeout):
        commands.append(command)
        jpeg(Path(command[-1]))
        return subprocess.CompletedProcess(command, 0, b'', b'')

    with patch.object(hw, '_run', side_effect=handler):
        assert hw.extract_frame('/usr/bin/ffmpeg', video, 1.0, target, 'scale=320:180', timeout=5)
    assert commands and '-hwaccel' not in commands[0]
    assert hw.current_mode() == 'none'


def test_verify_success_reports_backend_and_time(client, detected):
    assert client.put('/api/ffmpeg/settings', json={'mode': 'auto'}).status_code == 200
    encoded = []

    def handler(command, *, timeout):
        target = Path(command[-1])
        if 'libx264' in command:
            encoded.append(command)
            target.write_bytes(b'clip')
            return subprocess.CompletedProcess(command, 0, b'', b'')
        jpeg(target)
        stderr = b'[vist#0:0/h264] Selecting decoder because of requested hwaccel method vaapi\n'
        return subprocess.CompletedProcess(command, 0, b'', stderr)

    with patch.object(hw, '_run', side_effect=handler):
        response = client.post('/api/ffmpeg/verify', json={'mode': 'auto'})
    assert response.status_code == 200, response.text
    result = response.json()
    assert result['ok'] is True
    assert result['backend'] == 'vaapi'
    assert 0 <= result['elapsed_ms'] < 60_000
    assert '验证通过' in result['message']
    assert encoded and storage.get_ffmpeg_settings()['mode'] == 'auto'


def test_verify_real_decode_failure_preserves_saved_explicit_mode(client, detected):
    assert client.put('/api/ffmpeg/settings', json={'mode': 'vaapi'}).status_code == 200

    def handler(command, *, timeout):
        target = Path(command[-1])
        if 'libx264' in command:
            target.write_bytes(b'clip')
            return subprocess.CompletedProcess(command, 0, b'', b'')
        return subprocess.CompletedProcess(
            command, 1, b'', b'[h264] Failed setup for format vaapi: hwaccel initialisation returned error')

    with patch.object(hw, '_run', side_effect=handler):
        result = client.post('/api/ffmpeg/verify', json={}).json()
    assert result['ok'] is False
    assert 'vaapi' in result['backend']
    assert '回退软件解码' in result['message']
    assert result['switched_to'] == ''
    assert storage.get_ffmpeg_settings()['mode'] == 'vaapi'
    assert hw.current_mode() == 'vaapi'


def test_verify_does_not_fall_for_a_silent_software_fallback(client, detected):
    assert client.put('/api/ffmpeg/settings', json={'mode': 'vaapi'}).status_code == 200

    def handler(command, *, timeout):
        target = Path(command[-1])
        if 'libx264' in command:
            target.write_bytes(b'clip')
            return subprocess.CompletedProcess(command, 0, b'', b'')
        jpeg(target)
        return subprocess.CompletedProcess(command, 0, b'', b'Stream mapping: h264 (native)')

    with patch.object(hw, '_run', side_effect=handler):
        result = client.post('/api/ffmpeg/verify', json={'mode': 'vaapi'}).json()
    assert result['ok'] is False
    assert '未实际启用' in result['error']
    assert result['switched_to'] == ''


@pytest.mark.parametrize('content', ['{', '{"schema":2,"mode":"none"}', '{"mode":"bad"}'])
def test_bad_file_not_replaced(client, content, monkeypatch):
    monkeypatch.setenv(hw.ENV_NAME, 'qsv')
    storage.FFMPEG_SETTINGS_FILE.write_text(content)
    server._apply_saved_ffmpeg_mode()
    assert hw.current_mode() == 'qsv'
    assert client.put('/api/ffmpeg/settings', json={'mode': 'none'}).status_code >= 400
    assert storage.FFMPEG_SETTINGS_FILE.read_text() == content
    with patch.object(storage, '_write_json', side_effect=OSError):
        storage.FFMPEG_SETTINGS_FILE.unlink()
        assert client.put('/api/ffmpeg/settings', json={'mode': 'none'}).status_code >= 400
        assert hw.current_mode() == 'qsv'


def test_verify_without_a_device_reports_fallback_and_keeps_auto_safe(client, detected):
    with patch.object(hw, '_probe_device', return_value=(False, '未发现 /dev/dri/renderD* 设备')):
        saved = client.put('/api/ffmpeg/settings', json={'mode': 'vaapi'}).json()
        assert saved['effective']['name'] == 'none'
        assert '未发现 /dev/dri' in saved['effective']['reason']
        result = client.post('/api/ffmpeg/verify', json={'mode': 'auto'}).json()
    assert result['ok'] is False
    assert '回退软件解码' in result['message']
    assert result['switched_to'] == ''
    assert storage.get_ffmpeg_settings()['mode'] == 'vaapi'
