"""Synthetic tests for the shared Python targeted page-release helper.

These assert the safety filters, per-file failure degradation and path-free
reports on any platform (Linux syscalls/monkeypatched fadvise for portability).
"""
import json
import logging
import os

from javsp import resource_release


def _fake_supported(monkeypatch, calls):
    monkeypatch.setattr(resource_release, '_SUPPORTED', True)
    monkeypatch.setattr(resource_release, '_busy_paths', lambda: set())
    monkeypatch.setattr(resource_release, '_cgroup_digest', lambda: {
        'available': True, 'version': 2, 'file': 1000, 'anon': 10,
    })
    monkeypatch.setattr(os, 'POSIX_FADV_DONTNEED', 4, raising=False)

    def fake_fadvise(fd, offset, length, advice):
        calls.append((fd, offset, length, advice))

    monkeypatch.setattr(os, 'posix_fadvise', fake_fadvise, raising=False)


def test_release_filters_protected_and_outside_paths(monkeypatch, tmp_path):
    calls = []
    _fake_supported(monkeypatch, calls)
    data_dir = tmp_path / 'data'
    media = tmp_path / 'media' / 'ABC-123'
    preview_cache = data_dir / 'preview-cache'
    outside = tmp_path / 'other'
    for folder in (media, preview_cache, outside):
        folder.mkdir(parents=True, exist_ok=True)
    video = media / 'ABC-123.mp4'
    frame = media / 'frame.jpg'
    cache_file = preview_cache / 'task-1.jpg'
    video.write_bytes(b'video-bytes')
    frame.write_bytes(b'jpg-bytes')
    cache_file.write_bytes(b'cache-bytes')
    db = media / 'tasks.db'
    cfg = media / 'config.yml'
    state = media / 'state.json'
    other = outside / 'secret.jpg'
    data_media = data_dir / 'media' / 'nested.jpg'
    for path in (db, cfg, state, other, data_media):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(b'x')

    report = resource_release.release_files(
        [video, frame, cache_file, db, cfg, state, other, data_media, video,
         'relative.jpg', ''],
        operation='preview_extraction', task_id='task-1',
        roots=[media, preview_cache, data_dir], data_dir=data_dir,
    )
    assert report['supported'] is True
    assert report['attempted'] == 3
    assert report['released'] == 3
    assert report['failed'] == 0
    assert report['deduped'] == 1
    assert report['bytes'] == len(b'video-bytes') + len(b'jpg-bytes') + len(b'cache-bytes')
    assert report['kinds'] == {'video': 1, 'image': 2}
    reasons = {item['reason'] for item in report['skipped_items']}
    assert {'protected_data_file', 'unsupported_extension', 'outside_allowed_roots',
            'protected_data_root', 'relative_path', 'empty_path'} <= reasons
    # No path/title leaks in report or in the structured log line.
    text = json.dumps(report, ensure_ascii=False)
    for secret in (str(tmp_path), 'ABC-123', 'secret.jpg', 'tasks.db'):
        assert secret not in text
    assert len(calls) == 3


def test_release_failure_degrades_per_file(monkeypatch, tmp_path):
    calls = []
    _fake_supported(monkeypatch, calls)
    media = tmp_path / 'media'
    media.mkdir()
    good = media / 'good.jpg'
    bad = media / 'bad.jpg'
    good.write_bytes(b'good')
    bad.write_bytes(b'bad')
    monkeypatch.setattr(os, 'posix_fadvise', lambda *args: (_ for _ in ()).throw(PermissionError(13, 'Permission denied', '/media/bad.jpg')), raising=False)
    report = resource_release.release_files([good, bad], operation='image_processing', roots=[media])
    assert report['supported'] is True
    assert report['attempted'] == 2
    assert report['released'] == 0
    assert report['failed'] == 2
    assert len(report['failures']) == 2
    for failure in report['failures']:
        assert failure['kind'] == 'image'
        assert '/media/' not in failure['reason'] or '<path>' in failure['reason']
        assert 'bad.jpg' not in failure['reason']
    assert good.exists() and bad.exists()


def test_non_linux_platform_degrades_explicitly(monkeypatch, tmp_path):
    monkeypatch.setattr(resource_release, '_SUPPORTED', False)
    file = tmp_path / 'frame.jpg'
    file.write_bytes(b'x')
    report = resource_release.release_files([file], operation='preview_extraction', roots=[tmp_path])
    assert report['supported'] is False
    assert 'posix_fadvise 仅支持 Linux' in report['reason']
    assert report['released'] == 0
    assert report['attempted'] == 1 and report['skipped'] == 1


def test_log_release_emits_structured_line_without_paths(caplog, monkeypatch, tmp_path):
    monkeypatch.setattr(resource_release, '_SUPPORTED', False)
    file = tmp_path / 'secret.jpg'
    file.write_bytes(b'x')
    report = resource_release.release_files([file], operation='stills_processing', roots=[tmp_path])
    with caplog.at_level(logging.INFO, logger='javsp.resource_release'):
        resource_release.log_release(report, emit_event=False)
    line = next(record.getMessage() for record in caplog.records if 'javsp-media-release ' in record.getMessage())
    payload = json.loads(line.split('javsp-media-release ', 1)[1])
    assert payload['operation'] == 'stills_processing'
    assert str(tmp_path) not in line and 'secret.jpg' not in line
