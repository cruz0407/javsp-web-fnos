import io
import os
import threading
import time
from pathlib import Path

import pytest
from anyio import CapacityLimiter
from fastapi import FastAPI
from fastapi.testclient import TestClient
from PIL import Image, ImageDraw

from javsp_web import storage, task_store
from javsp_web.auth import SESSION_COOKIE, create_session


def picture(variant=0):
    image = Image.new('RGB', (256, 384), '#15234c' if variant == 0 else '#f4c834')
    draw = ImageDraw.Draw(image)
    if variant == 0:
        draw.ellipse((13, 21, 153, 177), fill='#ea9c34')
        draw.polygon([(32, 345), (180, 90), (246, 280)], fill='#209d69')
    else:
        draw.rectangle((125, 170, 244, 354), fill='#6c144c')
        draw.line((5, 20, 208, 112), fill='#ed2424', width=23)
    return image


def encoded(image, format='PNG', **options):
    stream = io.BytesIO()
    image.save(stream, format, **options)
    return stream.getvalue()


@pytest.fixture
def index(tmp_path, monkeypatch):
    from javsp_web.image_search import ImageIndex

    base = storage.DATA_DIR
    for name, value in vars(storage).copy().items():
        if isinstance(value, Path) and value.is_relative_to(base):
            monkeypatch.setattr(storage, name, tmp_path / 'data' / value.relative_to(base))
    storage.ensure_seed_data()
    return ImageIndex(storage.DATA_DIR / 'image-search.sqlite3', scan_delay=0)


def catalog(video, film='film-1', *, code='', title='午夜信号', artwork=None):
    task_store.catalog_discovery({'id': film, 'status': 'succeeded', 'title': title,
                                 'input_directory': str(video), 'input_files': [str(video)],
                                 'progress': {'metadata': {'dvdid': code}}, 'artwork_override': artwork or {}})


@pytest.fixture
def media(tmp_path):
    folder = tmp_path / 'media' / 'A'
    folder.mkdir(parents=True)
    video = folder / 'A.mp4'
    video.write_bytes(b'original video')
    poster = folder / 'poster.png'
    poster.write_bytes(encoded(picture()))
    return video, poster


def test_exact_resized_recompressed_and_unrelated(index, media):
    video, poster = media
    catalog(video)
    index.scan()
    exact, = index.search(poster.read_bytes(), 'image/png')
    assert (exact['film_id'], exact['score'], exact['kind']) == ('film-1', 1, 'cover')
    match, = index.search(encoded(picture().resize((128, 192)), 'JPEG', quality=38), 'image/jpeg')
    assert match['film_id'] == 'film-1' and 0.8 < match['score'] < 1
    assert index.search(encoded(picture(1)), 'image/png') == []


def test_same_file_task_alias_keeps_strongest_match_and_task_detail(index, media):
    video, poster = media
    original = encoded(picture(), 'JPEG', quality=90)
    still = poster.with_name('fanart.jpg')
    still.write_bytes(original)
    # Only the scan record can match the exact still. The task has a near match.
    catalog(video, 'task-film', code=' ATID_710 ', title='任务标题', artwork={'fanart': []})
    catalog(video, 'indexed-film', code='atid710')
    index.scan()

    row, = index.search(original, 'image/jpeg')
    assert (row['film_id'], row['title'], row['detail_url']) == ('task-film', '任务标题', '/next#/film/task-film')
    assert (row['score'], row['kind'], row['versions']) == (1, 'fanart', [])
    still.unlink()
    row, = index.search(original, 'image/jpeg')
    assert row['film_id'] == 'task-film' and row['kind'] == 'cover' and row['score'] < 1


def test_different_codes_remain_separate_even_with_shared_artwork(index, media):
    video, poster = media
    catalog(video, 'task-film', code='ATID-710-A')
    catalog(video, 'indexed-film', code='ATID-710-B')
    index.scan()

    rows = index.search(poster.read_bytes(), 'image/png')
    assert {(row['code'], row['film_id']) for row in rows} == {('ATID-710-A', 'task-film'), ('ATID-710-B', 'indexed-film')}


def test_same_code_different_files_remain_navigable_as_versions(index, media, tmp_path):
    video, poster = media
    folder = tmp_path / 'alternate'
    folder.mkdir()
    alternate = folder / video.name
    alternate.write_bytes(video.read_bytes())
    upload = poster.read_bytes()
    (folder / poster.name).write_bytes(upload)
    catalog(video, 'task-film', code='ATID-710', title='影片')
    catalog(alternate, 'indexed-alternate', code='atid–710', title='影片')
    index.scan()

    row, = index.search(upload, 'image/png')
    assert row['film_id'] == 'task-film'
    version, = row['versions']
    assert (version['film_id'], version['detail_url'], version['file_label']) == (
        'indexed-alternate', '/next#/film/indexed-alternate', 'alternate/A.mp4')


def test_indexed_result_without_task_binding_keeps_its_detail(index, media):
    video, poster = media
    catalog(video, 'indexed-film', code='FC2-PPV-1234567')
    catalog(video, 'indexed-film-alias', code='FC2_1234567')
    index.scan()

    row, = index.search(poster.read_bytes(), 'image/png')
    assert row['film_id'] in {'indexed-film', 'indexed-film-alias'}
    assert row['detail_url'] == '/next#/film/' + row['film_id']
    assert row['score'] == 1 and row['versions'] == []


def test_incremental_validates_changed_artwork_by_content_and_indexes_new_stills(index, media):
    video, poster = media
    catalog(video)
    index.scan()
    first = encoded(picture(), compress_level=0)
    second = encoded(picture(1), compress_level=0)
    assert len(first) == len(second)
    poster.write_bytes(first)
    index.scan()
    before = poster.stat()
    poster.write_bytes(second)
    os.utime(poster, ns=(before.st_atime_ns, before.st_mtime_ns))
    assert index.search(first, 'image/png') == []
    still = poster.parent / 'extrafanart' / '01.png'
    still.parent.mkdir()
    still.write_bytes(first)
    index.scan()
    result, = index.search(first, 'image/png')
    assert result['kind'] == 'fanart'
    result, = index.search(second, 'image/png')
    assert result['kind'] == 'cover'


def test_move_and_delete_and_reused_path(index, media):
    video, poster = media
    catalog(video)
    index.scan()
    upload = poster.read_bytes()
    destination = video.parent.with_name('B')
    video.parent.rename(destination)
    assert index.search(upload, 'image/png') == []
    catalog(destination / video.name)
    index.scan()
    hit, = index.search(upload, 'image/png')
    assert hit['film_id'] == 'film-1'
    moved = destination / video.name
    stamp = moved.stat()
    moved.write_bytes(b'replaced video')
    os.utime(moved, ns=(stamp.st_atime_ns, stamp.st_mtime_ns))
    assert index.search(upload, 'image/png') == []
    index.scan(rebuild=True)
    assert index.status()['images'] == 0
    assert index.search(upload, 'image/png') == []
    catalog(moved, 'film-2')
    index.scan()
    assert [item['film_id'] for item in index.search(upload, 'image/png')] == ['film-2']
    moved.unlink()
    assert index.search(upload, 'image/png') == []
    index.scan()
    assert index.status()['images'] == 0


def test_generic_artwork_in_shared_directory_is_not_attributed(index, media):
    video, poster = media
    catalog(video)
    other = video.with_name('B.mp4')
    other.write_bytes(b'another video')
    catalog(other, 'film-2')
    index.scan()
    assert index.search(poster.read_bytes(), 'image/png') == []
    poster.rename(video.with_name('A-poster.png'))
    index.scan()
    assert [row['film_id'] for row in index.search(encoded(picture()), 'image/png')] == ['film-1']


def test_session_limits_status_rebuild_and_thumbnail(index, media):
    from javsp_web.image_search import MAX_UPLOAD
    from javsp_web.image_search_api import router

    video, poster = media
    catalog(video)
    app = FastAPI()
    app.state.image_search = index
    app.state.image_thumbnail_limiter = CapacityLimiter(2)
    app.include_router(router)
    storage.upsert_user('index-admin', 'image-search-local', 'admin')
    storage.upsert_user('index-user', 'image-search-local', 'operator')
    with TestClient(app) as client:
        base = '/api/image-search'
        def submit(data, mime='image/png'):
            return client.post(base + '/query', content=data, headers={'Content-Type': mime})

        assert client.get(base + '/status').status_code == 401
        assert submit(poster.read_bytes()).status_code == 401
        assert client.post(base + '/rebuild').status_code == 401
        client.cookies.set(SESSION_COOKIE, create_session(storage.find_user('index-user')))
        assert client.post(base + '/rebuild').status_code == 403
        assert submit(poster.read_bytes()).status_code == 503
        index.scan()
        assert client.get(base + '/status').json()['model']['weights_required'] is False
        assert submit(b'x' * (MAX_UPLOAD + 1)).status_code == 413
        assert client.post(base + '/query', content=iter([b'x' * (MAX_UPLOAD // 2), b'x' * (MAX_UPLOAD // 2 + 1)]),
                           headers={'Content-Type': 'image/png'}).status_code == 413
        assert submit(poster.read_bytes(), 'image/svg+xml').status_code == 415
        assert submit(poster.read_bytes(), 'image/jpeg').status_code == 415
        assert submit(b'corrupted').status_code == 422
        oversized = encoded(Image.new('1', (5000, 4000)))
        assert submit(oversized).status_code == 422
        hits = submit(poster.read_bytes()).json()['results']
        assert hits[0]['detail_url'] == '/next#/film/film-1'
        url = hits[0]['image_url']
        assert client.get(url).headers['content-type'] == 'image/jpeg'
        assert client.get(base + '/images/' + '0' * 64).status_code == 404
        assert client.get(base + '/images/not-a-real-id').status_code == 422
        poster.unlink()
        assert client.get(url).status_code == 404
        client.cookies.set(SESSION_COOKIE, create_session(storage.find_user('index-admin')))
        assert client.post(base + '/pause', json={'paused': True}).json()['state'] == 'paused'
        assert client.post(base + '/rebuild').status_code == 202
        assert client.post(base + '/pause', json={'paused': False}).status_code == 200
        index.start()
        try:
            deadline = time.monotonic() + 3
            while time.monotonic() < deadline and index.status()['images']:
                time.sleep(.02)
            assert client.get(base + '/status').json()['images'] == 0
        finally:
            index.stop()


def image_id_of(index, content):
    hit, = index.search(content, 'image/png')
    return hit['image_url'].rsplit('/', 1)[1]


def test_concurrent_identical_thumbnails_share_one_generation(index, media, monkeypatch):
    from javsp_web import image_search

    video, poster = media
    catalog(video)
    index.scan()
    image_id = image_id_of(index, poster.read_bytes())
    real = image_search.open_image
    opened = []

    def counting(*args, **kwargs):
        opened.append(1)
        time.sleep(.05)
        return real(*args, **kwargs)

    monkeypatch.setattr(image_search, 'open_image', counting)
    barrier = threading.Barrier(6)
    results = []

    def work():
        barrier.wait()
        results.append(index.thumbnail(image_id))

    threads = [threading.Thread(target=work) for _ in range(6)]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    assert len(results) == 6 and results[0] and all(result == results[0] for result in results)
    assert len(opened) == 1


def test_thumbnail_reuse_follows_source_content(index, media):
    video, poster = media
    catalog(video)
    index.scan()
    original = poster.read_bytes()
    image_id = image_id_of(index, original)
    first = index.thumbnail(image_id)
    assert first and index.thumbnail(image_id) == first
    replacement = encoded(picture(1))
    before = poster.stat()
    poster.write_bytes(replacement)
    os.utime(poster, ns=(before.st_atime_ns, before.st_mtime_ns))
    assert index.thumbnail(image_id) is None
    index.scan()
    second = index.thumbnail(image_id)
    assert second and second != first
    poster.write_bytes(original)
    index.scan()
    assert index.thumbnail(image_id) == first


def test_thumbnail_cache_is_bounded(index, media, tmp_path, monkeypatch):
    from javsp_web import image_search

    video, poster = media
    catalog(video)
    upload = poster.read_bytes()
    for name in ('B', 'C'):
        folder = tmp_path / 'media' / name
        folder.mkdir()
        (folder / 'A.mp4').write_bytes(b'video ' + name.encode())
        (folder / 'poster.png').write_bytes(upload)
        catalog(folder / 'A.mp4', 'film-' + name)
    index.scan()
    monkeypatch.setattr(image_search, '_THUMBNAIL_LIMIT', 2)
    image_search._thumbnail_cache.clear()
    image_search._thumbnail_total = 0
    with index._connect() as db:
        for image_id, in db.execute('SELECT id FROM images ORDER BY id'):
            assert index.thumbnail(image_id)
    assert len(image_search._thumbnail_cache) <= 2


def test_damaged_index_has_readable_diagnostic(index):
    index.path.write_bytes(b'damaged')
    index.scan()
    assert index.status()['state'] == 'error'
    assert 'SQLite' in index.status()['detail']
