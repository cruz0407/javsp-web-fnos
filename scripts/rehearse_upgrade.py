"""Rehearse upgrade, restart and rollback on generated media and disposable data."""
import argparse
from contextlib import contextmanager, closing
from hashlib import file_digest
from http.cookiejar import CookieJar
from io import BytesIO
import json
import os
from pathlib import Path
import shutil
import socket
import sqlite3
import statistics
import subprocess
import sys
from tempfile import TemporaryDirectory
import time
from urllib.error import HTTPError, URLError
from urllib.request import HTTPCookieProcessor, ProxyHandler, Request, build_opener
from xml.etree import ElementTree as ET

from PIL import Image

from next_preview import ROOT, artwork, event

LOGIN = {'username': 'admin', 'password': 'admin'}  # Generated instance defaults only.
HISTORY = ('legacy-hd', 'legacy-uhd')
CODE = 'DEMO-701'
ACTOR = '演练演员'
TITLE = '保留的手改标题'
SCAN = 'interrupted-scan'


def write_json(path, value):
    path.write_text(json.dumps(value, ensure_ascii=False), encoding='utf-8')


def seed(data, media, media_path):
    data.mkdir()
    media.mkdir()
    config = 'scanner:\n  minimum_size: 1B\n'
    (data / 'config.yml').write_text(config, encoding='utf-8')
    write_json(data / 'presets.json', [dict(id='default', name='旧式预设', mode='yaml', content=config)])
    write_json(data / 'update-settings.json', {'check_enabled': False, 'auto_update': False})
    write_json(data / 'qbittorrent.json', {'url': 'http://127.0.0.1:1', 'username': 'fixture', 'password': 'fixture'})
    (media / 'missing-files').mkdir()
    records = []
    for number, ident in enumerate(HISTORY):
        folder = media / ident
        gallery = folder / 'extrafanart'
        gallery.mkdir(parents=True)
        video = folder / f'{CODE}.mp4'
        video.write_bytes(b'isolated video fixture')
        movie = ET.Element('movie')
        ET.SubElement(movie, 'title').text = TITLE
        ET.SubElement(movie, 'num').text = CODE
        ET.SubElement(ET.SubElement(movie, 'actor'), 'name').text = ACTOR
        ET.ElementTree(movie).write(video.with_suffix('.nfo'), encoding='utf-8')
        artwork(folder / 'poster.jpg', (252, 360), number, ('#1c3057', '#d28033'))
        artwork(gallery / '0.jpg', (256, 144), number + 3, ('#44204f', '#f6aacc'))
        target = media_path / ident
        remote_video = target / video.name
        records.append(dict(id=ident, status='succeeded', created_at=f'2025-02-0{number + 1}',
                            preset_id='default', preset_name='旧式预设', input_directory=str(remote_video),
                            title=TITLE, metadata_override={'title': TITLE, 'dvdid': CODE, 'actress': [ACTOR]},
                            image_output=dict(save_dir=str(target), poster_file=str(target / 'poster.jpg')),
                            file_organizer=dict(organized_files=[str(remote_video)],
                                                generated_files=[str(remote_video.with_suffix('.nfo'))]),
                            log_tail=[event('metadata', title='原刮削标题', dvdid=CODE, actress=['原演员']),
                                      '旧版任务原始日志']))
    records.append(dict(id=SCAN, task_type='scan', status='running', created_at='2025-02-03',
                        input_directory=str(media_path / 'missing-files'), preset_id='default',
                        skip_scraped=True, scan={}, log_tail=['停止时已进入扫描']))
    write_json(data / 'tasks.json', records)


def inventory(root):
    files = {}
    for path in sorted(root.rglob('*')):
        if path.is_file():
            with path.open('rb') as stream:
                files[path.relative_to(root).as_posix()] = [path.stat().st_size, file_digest(stream, 'sha256').hexdigest()]
    return files


def report_files(name, root):
    files = inventory(root)
    print(json.dumps({'phase': name, 'bytes': sum(size for size, _ in files.values()), 'files': files}, ensure_ascii=False))
    return files


def docker(*args):
    return subprocess.check_output(['docker', *args], text=True).strip()


def image_info(image):
    info = json.loads(docker('image', 'inspect', image))[0]
    labels = info['Config']['Labels']
    return {key: info[key] for key in ('Id', 'RepoDigests', 'Size', 'Architecture')} | {
        'revision': (labels or {}).get('org.opencontainers.image.revision')}


class Client:
    def __init__(self, port):
        self.port = port
        self.http = build_opener(ProxyHandler({}), HTTPCookieProcessor(CookieJar()))

    def request(self, route, body=None, *, method=None, expected=200):
        headers = {}
        if isinstance(body, bytes):
            headers['Content-Type'] = 'image/jpeg'
        elif body is not None:
            body = json.dumps(body).encode()
            headers['Content-Type'] = 'application/json'
        req = Request(f'http://127.0.0.1:{self.port}{route}', data=body, headers=headers, method=method)
        try:
            response = self.http.open(req, timeout=3)
        except HTTPError as error:
            response = error
        with response:
            payload = response.read()
            assert response.status == expected, (route, response.status, payload[:500])
            if response.headers.get_content_type() == 'application/json':
                return json.loads(payload)
            return payload


def wait_for(fetch, matches):
    deadline = time.monotonic() + 15
    while True:
        try:
            value = fetch()
            if matches(value):
                return value
        except (URLError, ConnectionError) as error:
            value = repr(error)
        if time.monotonic() >= deadline:
            raise AssertionError(f'等待实例或任务超时：{value!r}')
        time.sleep(.1)


@contextmanager
def instance(label, data, media, image, *, crash=False):
    env = {key: value for key, value in os.environ.items() if not key.startswith(('JAVSP_', 'PYTHONPATH'))}
    settings = dict(JAVSP_FNOS_BRIDGE_ENABLED='0', JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE='0',
                    JAVSP_FNOS_MEDIA_DIRS=':', JAVSP_FNOS_PATH_MAP='', JAVSP_FNOS_RUN_ON_START='0',
                    JAVSP_FNOS_TRIM_DB=str((Path('/app/data') if image else data) / 'trim-sample.db'))
    process = None
    name = None
    started = time.monotonic()
    log = data.with_suffix('.log')
    try:
        if image:
            # Match the bind mount owner so the runner can read and remove the resulting snapshot.
            user = ('--user', f'{os.getuid()}:{os.getgid()}') if hasattr(os, 'getuid') else ()
            name = docker('run', '-d', '-p', '127.0.0.1::8090', *user,
                          '--mount', f'type=bind,source={data},target=/app/data',
                          '--mount', f'type=bind,source={media},target=/rehearsal/media,readonly',
                          *(flag for key, val in settings.items() for flag in ('-e', f'{key}={val}')), image)
            port = int(docker('port', name, '8090/tcp').rsplit(':', 1)[1])
        else:
            with socket.socket() as sock:
                sock.bind(('127.0.0.1', 0))
                port = sock.getsockname()[1]
            env.update(settings, JAVSP_WEB_DATA_DIR=str(data), PYTHONUTF8='1')
            with log.open('wb') as output:
                process = subprocess.Popen([sys.executable, '-m', 'uvicorn', 'javsp_web.server:app',
                                            '--host', '127.0.0.1', '--port', str(port)], cwd=ROOT, env=env,
                                           stdout=output, stderr=subprocess.STDOUT)
        client = Client(port)
        wait_for(lambda: client.request('/health'), lambda value: value['status'] == 'ok')
        assert client.request('/api/auth/login', LOGIN)['role'] == 'admin'
        print(json.dumps({'phase': label, 'port': port, 'startup_seconds': round(time.monotonic() - started, 3)}))
        yield client, name, started
    except BaseException:
        if name:
            print(docker('logs', name), file=sys.stderr)
        if log.exists():
            print(log.read_text(encoding='utf-8', errors='replace'), file=sys.stderr)
        raise
    finally:
        if name:
            try:
                docker('kill', name) if crash else docker('stop', '-t', '5', name)
            finally:
                docker('rm', '-f', name)
        if process:
            process.kill() if crash else process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()


def check_history(client, media, media_path):
    root = client.request('/')
    if b'/assets/next/app.js' in root:
        # New images redirect retired bookmarks and have no classic DOM.
        classic = client.request('/classic')
        assert b"location.replace('/#'" in classic
    else:
        # The rollback image still serves the classic root; its /next remains the React shell.
        assert b'data-view="scrape"' in root
    assert b'/assets/next/app.js' in client.request('/next')
    assert client.request('/api/auth/me')['username'] == LOGIN['username']
    assert client.request('/api/config')['parsed']['scanner']['minimum_size'] == '1B'
    assert any(row['name'] == '旧式预设' for row in client.request('/api/presets'))
    films = client.request('/api/tasks?view=overview&group_by=actress&group=%E6%BC%94%E7%BB%83%E6%BC%94%E5%91%98')['items']
    assert {row['id'] for row in films} == set(HISTORY), films
    for ident in HISTORY:
        item = client.request(f'/api/tasks/{ident}')
        assert item['progress']['metadata']['title'] == TITLE
        assert item['progress']['metadata']['actress'] == [ACTOR]
        assert item['file_organizer']['generated_files'] == [str(media_path / ident / f'{CODE}.nfo')]
        assert '旧版任务原始日志' in item['log_tail']
        assert client.request(f'/api/tasks/{ident}/cover/0') == (media / ident / 'poster.jpg').read_bytes()
        assert client.request(f'/api/tasks/{ident}/fanart/0') == (media / ident / 'extrafanart' / '0.jpg').read_bytes()
    assert client.request('/api/extension/owned', {'ids': [CODE, 'DEMO-999']}) == {'owned': [CODE]}
    assert client.request('/api/qbittorrent/settings') == {
        'url': 'http://127.0.0.1:1', 'username': 'fixture', 'password_set': True,
    }
    sync = client.request('/api/fnos-bridge/status')
    assert sync['enabled'] is False and sync['settings']['auto_sync_after_scrape'] is False
    assert sync['preflight']['trim_db']['exists'] is False


def check_index(label, client, name, started, media):
    status = wait_for(lambda: client.request('/api/image-search/status'), lambda value: value['ready'])
    index_s = round(time.monotonic() - started, 3)
    poster = (media / HISTORY[0] / 'poster.jpg').read_bytes()
    samples = []
    for _ in range(9):
        before = time.perf_counter()
        result = client.request('/api/image-search/query', poster)
        samples.append((time.perf_counter() - before) * 1000)
        assert result['results'][0]['film_id'] == HISTORY[0]
    with Image.open(BytesIO(poster)) as image:
        resized = BytesIO()
        image.resize((126, 180)).save(resized, 'JPEG', quality=50)
    assert client.request('/api/image-search/query', resized.getvalue())['results'][0]['film_id'] == HISTORY[0]
    unrelated = BytesIO()
    Image.new('RGB', (126, 180), 'green').save(unrelated, 'JPEG')
    assert client.request('/api/image-search/query', unrelated.getvalue())['results'] == []
    stats = json.loads(docker('stats', '--no-stream', '--format', '{{json .}}', name)) if name else {}
    print(json.dumps({'phase': label, 'index_ready_since_start_seconds': index_s, 'index_images': status['images'],
                      'query_p50_ms': round(statistics.median(samples), 3), 'query_max_ms': round(max(samples), 3),
                      'cpu_sample': stats.get('CPUPerc'), 'memory_sample': stats.get('MemUsage')}))


def task_rows(data):
    with closing(sqlite3.connect(data / 'tasks.db')) as db:
        assert db.execute('PRAGMA integrity_check').fetchone() == ('ok',)
        assert db.execute('PRAGMA foreign_key_check').fetchall() == []
        return db.execute('SELECT id, status, payload FROM tasks ORDER BY id').fetchall()


def rehearse(base, old, new):
    source, old_data, backup, upgraded, rollback, legacy_copy, media = (
        base / name for name in ('source', 'old', 'backup', 'upgraded', 'rollback', 'legacy-copy', 'media'))
    media_path = Path('/rehearsal/media') if new else media
    seed(source, media, media_path)
    source_files = report_files('legacy-source', source)
    media_files = report_files('media-source', media)
    shutil.copytree(source, old_data)
    with instance('old', old_data, media, old) as (client, name, started):
        check_history(client, media, media_path)
        old_draft = client.request('/api/extension/drafts', {'dvdid': CODE, 'title': TITLE}, expected=201)['draft']
        check_index('old', client, name, started, media)
        old_recovery = wait_for(lambda: client.request(f'/api/tasks/{SCAN}'), lambda row: row['status'] == 'failed')
        assert old_recovery['recovery_count'] == 1
    old_rows = task_rows(old_data)
    shutil.copytree(old_data, backup)
    snapshot = report_files('stopped-old-backup', backup)
    shutil.copytree(backup, upgraded)
    shutil.copytree(source, legacy_copy)
    with instance('upgraded', upgraded, media, new, crash=True) as (client, name, started):
        check_index('upgraded', client, name, started, media)
        check_history(client, media, media_path)
        client.request(f'/api/extension/drafts/{old_draft}', method='POST', expected=410)
        draft = client.request('/api/extension/drafts', {'dvdid': CODE, 'title': TITLE}, expected=201)['draft']
        assert client.request(f'/api/extension/drafts/{draft}', method='POST')['title'] == TITLE
        client.request(f'/api/extension/drafts/{draft}', method='POST', expected=410)
        draft = client.request('/api/extension/drafts', {'dvdid': CODE}, expected=201)['draft']
        assert task_rows(upgraded) == old_rows
        with instance('same-image-legacy-copy', legacy_copy, media, new) as (sibling, _, _):
            assert sibling.port != client.port
            check_history(sibling, media, media_path)
            recovered = wait_for(lambda: sibling.request(f'/api/tasks/{SCAN}'), lambda row: row['status'] == 'failed')
            assert recovered['recovery_count'] == 1, recovered
            assert any('服务重启，正在重新排队' in line for line in recovered['log_tail'])
            assert recovered['error'], recovered
        migrated = task_rows(legacy_copy)
        assert (legacy_copy / 'tasks.pre-sqlite.json').read_bytes() == (source / 'tasks.json').read_bytes()
        with instance('legacy-copy-restart', legacy_copy, media, new) as (sibling, _, _):
            check_history(sibling, media, media_path)
        assert task_rows(legacy_copy) == migrated
        # Make one post-cutover write. A rollback must return to the backup boundary.
        retries = client.request('/api/tasks/retry-batch', {'ids': [SCAN]}, expected=202)
        assert retries['count'] == 1, retries
        new_task = retries['tasks'][0]['id']
        retried = wait_for(lambda: client.request(f'/api/tasks/{new_task}'), lambda row: row['status'] == 'failed')
        assert retried['retry_of'] == SCAN
        assert client.request(f'/api/tasks/{SCAN}')['retry_task_id'] == new_task
    with instance('upgraded-after-kill', upgraded, media, new) as (client, _, _):
        check_history(client, media, media_path)
        assert client.request(f'/api/tasks/{new_task}')['status'] == 'failed'
        assert client.request(f'/api/tasks/{SCAN}')['recovery_count'] == 1
        client.request(f'/api/extension/drafts/{draft}', method='POST', expected=410)
    upgraded_files = report_files('upgraded-stopped', upgraded)
    assert inventory(backup) == inventory(old_data) == snapshot
    assert inventory(source) == source_files
    shutil.copytree(backup, rollback)
    with instance('rollback-old-image', rollback, media, old) as (client, _, _):
        check_history(client, media, media_path)
        client.request(f'/api/tasks/{new_task}', expected=404)
        assert client.request(f'/api/tasks/{SCAN}')['recovery_count'] == 1
    assert task_rows(rollback) == old_rows
    assert inventory(media) == media_files
    assert not any(root.joinpath('trim-sample.db').exists() for root in (old_data, upgraded, rollback, legacy_copy))
    print(json.dumps({'result': 'upgrade/restart/rollback passed', 'mode': 'Docker' if new else 'local same-code',
                      'upgraded_data_delta_bytes': sum(size for size, _ in upgraded_files.values()) -
                      sum(size for size, _ in snapshot.values())}))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--old-image')
    parser.add_argument('--new-image')
    args = parser.parse_args()
    if bool(args.old_image) != bool(args.new_image):
        parser.error('provide both image references, or neither for a local same-code rehearsal')
    if args.old_image:
        print(json.dumps({'old_image': image_info(args.old_image), 'new_image': image_info(args.new_image)}))
    with TemporaryDirectory(prefix='javsp-rehearsal-') as temp:
        rehearse(Path(temp).resolve(), args.old_image, args.new_image)


if __name__ == '__main__':
    main()
