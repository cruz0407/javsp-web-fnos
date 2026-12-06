import json
from contextlib import ExitStack
from pathlib import Path
import sys

import pytest
from PIL import Image

from javsp_web.sakura_host import PluginError, SakuraHost


PLUGIN = '''
from pathlib import Path
import os
import shutil
import time
from src.plugins import (PluginActorMoviePage, PluginExtension, PluginMetadataActor,
                         PluginMetadataSource, PluginMovieMetadata, PluginRankingBoard,
                         PluginRankingSource, PluginRegistration)


def register(context):
    def movie(number):
        if number == 'TEST-002':
            return None
        if number == 'TEST-003':
            raise RuntimeError('secret-cookie')
        if number == 'TEST-004':
            time.sleep(30)
        if number == 'TEST-005':
            return bytearray(1024 * 1024 * 1024)
        if number == 'TEST-006':
            return PluginMovieMetadata(movie_number='OTHER-001', title='Wrong',
                release_date='2025-01-01', duration_minutes=90, cover_image_path='wrong')
        if number == 'TEST-008':
            os.write(1, b'x' * (1024 * 1024 + 1))
        stage = context.data_dir / 'metadata-tmp' / 'request'
        stage.mkdir(parents=True, exist_ok=True)
        cover = stage / 'cover.png'
        still = stage / 'still.jpg'
        if number == 'TEST-007':
            cover.write_text('not an image')
        else:
            shutil.copyfile(Path(__file__).with_name('still.png'), cover)
        shutil.copyfile(Path(__file__).with_name('still.png'), still)
        if number == 'TEST-009':
            still = Path(__file__).with_name('still.png')
        return PluginMovieMetadata(movie_number='test_' + number[5:], title='Example',
            release_date='2025-01-01', duration_minutes=90, cover_image_path=str(cover),
            plot_image_paths=[str(still)], actors=[PluginMetadataActor(name='Actor', alias_names=['Alias'])],
            tags=['Tag'])

    def actor(query):
        if query.actor.name != 'Actor' or query.actor.alias_names != ['Alias']:
            return None
        if query.cursor is None:
            return PluginActorMoviePage(movie_numbers=['TEST-001'], next_cursor='second')
        if (context.data_dir / 'actor-cycle').exists():
            return PluginActorMoviePage(movie_numbers=['TEST-009'], next_cursor='second')
        return PluginActorMoviePage(movie_numbers=['test_001', 'TEST-003'])

    def ranks(period):
        if (context.data_dir / 'fail').exists():
            time.sleep(30)
            raise RuntimeError('secret-cookie')
        return ['TEST-003', 'test_003', 'TEST-001']

    extensions = (
        PluginExtension(key='catalog.metadata_source', data=PluginMetadataSource(fetch_movie=movie, fetch_actor_movies=actor)),
        PluginExtension(key='discovery.ranking_source', data=PluginRankingSource(source_key='example', name='Source',
            boards=[PluginRankingBoard(key='board', name='Board', supported_periods=['all'], fetch_numbers=ranks)])),
    )
    return PluginRegistration(plugin_id='example', display_name='Example', version='1.0', extensions=extensions)
'''


@pytest.fixture
def host(tmp_path, monkeypatch):
    # Exercise the same subprocess, wire protocol and validation on Windows. Kernel
    # isolation itself is exercised by this suite inside the Linux CI container.
    if sys.platform != 'linux':
        from javsp_web import sakura_host
        monkeypatch.setattr(sakura_host, '_worker_command', lambda: [
            sys.executable, '-I', '-B', '-c',
            'import sys; sys.path.insert(0, sys.argv.pop(1)); import sakura_worker as w; '
            'w.isolate = lambda *args: None; w.main()',
            str(Path(sakura_host.__file__).parent),
        ])
    root = tmp_path / 'packages'
    package = root / 'example'
    package.mkdir(parents=True)
    (package / 'manifest.json').write_text(json.dumps({
        'plugin_id': 'example', 'version': '1.0', 'display_name': 'Example', 'host_api_version': 18,
    }), encoding='utf8')
    (package / '__init__.py').write_text(PLUGIN, encoding='utf8')
    Image.new('RGB', (72, 48), 'red').save(package / 'still.png')
    data = tmp_path / 'host'
    data.mkdir()
    (data / 'sakura-plugins.json').write_text(json.dumps({'example': {'actor_movies': True, 'metadata': True, 'ranking': True}}), encoding='utf8')
    return SakuraHost(data, root=root, timeout=2.0)


def test_metadata_owns_staged_images_until_consumer_exits(host):
    with host.movie('example', 'TEST-001') as result:
        cover = Path(result['cover_image_path'])
        still = Path(result['plot_image_paths'][0])
        assert cover.suffix == still.suffix == '.png'
        assert Image.open(cover).size == (72, 48)
        assert result['release_date'] == '2025-01-01'
        assert result['actors'][0]['alias_names'] == ['Alias']
        assert not (host.data / 'example' / 'metadata-tmp').exists()
    assert not cover.exists() and not still.exists()


@pytest.mark.parametrize(('code', 'error'), [('002', 'empty'), ('003', 'plugin_error'),
    ('004', 'timeout'), ('006', 'invalid_result'), ('007', 'invalid_artwork'), ('008', 'output_limit'), ('009', 'invalid_artwork')])
def test_callback_failure_is_categorized_without_plugin_text(host, code, error):
    with pytest.raises(PluginError) as exc, host.movie('example', f'TEST-{code}'):
        pass
    assert exc.value.code == error
    assert 'secret-cookie' not in str(exc.value)


@pytest.mark.skipif(sys.platform != 'linux', reason='Linux address-space and filesystem limits')
def test_linux_limits_and_filesystem_isolation(host):
    with pytest.raises(PluginError) as exc, host.movie('example', 'TEST-005'):
        pass
    assert exc.value.code == 'memory_limit'
    secret = host.data.parent / 'secret.txt'
    secret.write_text('private', encoding='utf8')
    package = host.root / 'example' / '__init__.py'
    original = package.read_text(encoding='utf8')
    package.write_text(f'open({str(secret)!r}).read()\n' + original, encoding='utf8')
    with pytest.raises(PluginError) as exc:
        host.describe('example')
    assert exc.value.code == 'permission_denied'


@pytest.mark.skipif(sys.platform != 'linux', reason='Linux seccomp socket restrictions')
def test_network_opt_in_allows_http_socket_timeouts(host):
    from http.server import BaseHTTPRequestHandler, HTTPServer
    from threading import Thread

    class Board(BaseHTTPRequestHandler):
        def do_GET(self):
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b'TEST-412')

    with HTTPServer(('127.0.0.1', 0), Board) as server:
        server.timeout = 3
        url = f'http://127.0.0.1:{server.server_port}/chart'
        source = PLUGIN.replace("return ['TEST-003', 'test_003', 'TEST-001']", f'''
        from urllib.request import urlopen
        with urlopen({url!r}, timeout=1) as page:
            return [page.read().decode('ascii')]
        ''')
        (host.root / 'example' / '__init__.py').write_text(source, encoding='utf8')
        with pytest.raises(PluginError):
            host.ranking('example', 'example', 'board', 'all')
        host.config.write_text('{"example":{"ranking":true,"network":true}}', encoding='utf8')
        listener = Thread(target=server.handle_request)
        listener.start()
        try:
            result = host.ranking('example', 'example', 'board', 'all')
            assert result['numbers'] == ['TEST-412']
        finally:
            listener.join()


@pytest.mark.skipif(sys.platform != 'linux', reason='Linux seccomp file descriptor restrictions')
@pytest.mark.parametrize('network', [False, True], ids=['offline', 'online'])
def test_plugin_can_load_system_cas_and_write_temporary_files(host, network):
    package = host.root / 'example'
    source = PLUGIN.replace("return ['TEST-003', 'test_003', 'TEST-001']", '''
        import ssl
        import tempfile

        assert ssl.create_default_context().cert_store_stats()['x509_ca'] > 0
        with tempfile.NamedTemporaryFile() as scratch:
            path = Path(scratch.name)
            assert path.parent == context.data_dir
            scratch.write(b'TEST-412')
            scratch.flush()
            result = path.read_text(encoding='ascii')
        assert not path.exists()
        return [result]
        ''')
    (package / '__init__.py').write_text(source, encoding='utf8')
    host.config.write_text(json.dumps({'example': {'ranking': True, 'network': network}}), encoding='utf8')
    assert host.ranking('example', 'example', 'board', 'all')['numbers'] == ['TEST-412']


def test_manifest_rejects_api_and_missing_dependency_before_registration(host):
    manifest = host.root / 'example' / 'manifest.json'
    values = json.loads(manifest.read_text(encoding='utf8'))
    for change, expected in [({'host_api_version': 17}, 'api_version'),
                             ({'dependencies': ['absent-javsp-test-dep==123']}, 'dependency_missing')]:
        manifest.write_text(json.dumps({**values, **change}), encoding='utf8')
        with pytest.raises(PluginError) as exc:
            host.describe('example')
        assert exc.value.code == expected


def test_missing_runtime_module_is_reported_by_name(host):
    package = host.root / 'missing_runtime_dep'
    package.mkdir()
    (package / 'manifest.json').write_text(json.dumps({
        'plugin_id': 'missing_runtime_dep', 'display_name': 'Missing Runtime Dependency',
        'version': '1.0', 'host_api_version': 18,
    }), encoding='utf8')
    (package / '__init__.py').write_text(
        'import definitely_missing_runtime_module\n', encoding='utf8')
    host.config.write_text(json.dumps({'missing_runtime_dep': {'metadata': True}}), encoding='utf8')
    with pytest.raises(PluginError) as exc:
        host.describe('missing_runtime_dep')
    assert exc.value.code == 'dependency_missing'
    assert 'definitely_missing_runtime_module' in str(exc.value)


def test_rank_cache_keeps_plugin_positions_and_old_data_on_failure(host, tmp_path):
    from javsp_web.discovery import RankingCache

    cache = RankingCache(tmp_path / 'ranks.json', plugin_host=host)
    source = 'sakura.example.example.board'
    chart = cache.get(source, 'all')
    assert [(row['code'], row['rank']) for row in chart['items']] == [('TEST-003', 1), ('TEST-001', 3)]
    (host.data / 'example' / 'fail').touch()
    stale = cache.get(source, 'all', refresh=True)
    assert stale['stale'] and 'secret-cookie' not in stale['error']
    assert stale['items'] == chart['items'] and stale['fetched_at'] == chart['fetched_at']
    assert '超时' in stale['error']
    reopened = RankingCache(tmp_path / 'ranks.json', plugin_host=host)
    assert reopened.get(source, 'all')['stale']


def test_actor_sync_persists_results_and_checkpoint_with_stable_identity(host, tmp_path):
    from javsp_web.discovery import SourceError
    from javsp_web.subscriptions import Subscriptions

    class Catalog:
        def actor(self, actor_id):
            raise SourceError('JavDB unavailable')

    aliases = tmp_path / 'aliases.json'
    aliases.write_text(json.dumps({'Actor': ['Alias']}), encoding='utf8')
    catalog = Catalog()
    catalog.alias_file = aliases
    ledger = tmp_path / 'subscriptions.json'
    subscriptions = Subscriptions(ledger, catalog, plugin_host=host)
    row = subscriptions.create('actor', 'A1', 'Actor, Alias')
    subscriptions.enqueue().result(timeout=10)
    current = json.loads(ledger.read_text(encoding='utf8'))[row['id']]
    assert {item['code'] for item in current['items']} == {'TEST-001', 'TEST-003'}
    checkpoint = current['plugin_actor_sync']['example']
    assert checkpoint['cursor'] == 'second' and checkpoint['last_success']
    assert current['last_error'] == 'JavDB unavailable'
    (host.data / 'example' / 'actor-cycle').touch()
    subscriptions.enqueue().result(timeout=10)
    failed = json.loads(ledger.read_text(encoding='utf8'))[row['id']]
    assert failed['items'] == current['items']
    assert failed['plugin_actor_sync'] == current['plugin_actor_sync']
    assert '重复游标' in failed['last_error']
    subscriptions.queue.shutdown()


def test_metadata_adapter_feeds_the_local_image_pipeline_and_falls_back(host, tmp_path, monkeypatch):
    from javsp_web import sakura_scrape

    monkeypatch.syspath_prepend(str(Path(__file__).resolve().parents[1] / 'vendor' / 'JavSP'))
    from javsp.datatype import Movie
    from javsp.web.base import download

    monkeypatch.setattr(sakura_scrape, 'configured_host', lambda: host)
    events = []

    def progress(stage, **fields):
        events.append((stage, fields))

    with ExitStack() as assets:
        found, stage = sakura_scrape.collect(Movie('TEST-001'), assets, progress)
        info = found['sakura.example']
        assert info.actress == ['Actor'] and info.genre == ['Tag'] and info.duration == '90'
        destination = tmp_path / 'fanart.png'
        download(info.cover, destination)
        assert sakura_scrape.public_images(info.preview_pics, stage) == []
        assert sakura_scrape.collect(Movie('TEST-004'), assets, progress) == ({}, None)
        assert events[-1][1]['status'] == 'failed' and '超时' in events[-1][1]['reason']
    assert not stage.exists()
    with Image.open(destination) as image:
        assert image.size == (72, 48)
