import io
import json
import re
import zipfile

from fastapi.testclient import TestClient

from javsp_web import auth, extension_package, server

URL = '/api/discovery/ranking-extension.zip'


def _authenticated(monkeypatch):
    monkeypatch.setitem(server.app.dependency_overrides, auth.current_user,
                        lambda: {'username': 'test', 'role': 'operator'})


def _manifest() -> dict:
    return json.loads((extension_package.EXTENSION_DIR / 'manifest.json').read_text(encoding='utf-8'))


def test_download_requires_login():
    with TestClient(server.app) as client:
        assert client.get(URL).status_code == 401


def test_download_packages_current_extension(monkeypatch):
    _authenticated(monkeypatch)
    monkeypatch.setenv('JAVSP_WEB_RELEASE_COMMIT', '0123456789abcdef')
    version = _manifest()['version']
    with TestClient(server.app) as client:
        response = client.get(URL)
    assert response.status_code == 200
    assert response.headers['Content-Type'] == 'application/zip'
    assert response.headers['Content-Disposition'] == (
        f'attachment; filename="javsp-ranking-extension-{version}-0123456.zip"')
    assert response.headers['Cache-Control'] == 'no-store'
    assert response.headers['X-Content-Type-Options'] == 'nosniff'

    archive = zipfile.ZipFile(io.BytesIO(response.content))
    names = archive.namelist()
    assert names[0] == 'javsp-ranking-extension/'
    expected = {f'javsp-ranking-extension/{name}' for name in extension_package.EXTENSION_FILES}
    assert set(names) == expected | {'javsp-ranking-extension/'}
    for name in extension_package.EXTENSION_FILES:
        assert archive.read(f'javsp-ranking-extension/{name}') == (
            extension_package.EXTENSION_DIR / name).read_bytes()
    packaged = json.loads(archive.read('javsp-ranking-extension/manifest.json'))
    assert packaged == _manifest()
    assert packaged['manifest_version'] == 3


def test_filename_has_short_digest_without_git(monkeypatch):
    _authenticated(monkeypatch)
    monkeypatch.delenv('JAVSP_WEB_RELEASE_COMMIT', raising=False)
    monkeypatch.setattr(extension_package, '_git_revision', lambda: '')
    with TestClient(server.app) as client:
        response = client.get(URL)
    assert response.status_code == 200
    assert re.fullmatch(r'attachment; filename="javsp-ranking-extension-\d+\.\d+\.\d+-[0-9a-f]{7}\.zip"',
                        response.headers['Content-Disposition'])


def test_zip_never_includes_unlisted_or_secret_files(tmp_path, monkeypatch):
    _authenticated(monkeypatch)
    for name in extension_package.EXTENSION_FILES:
        (tmp_path / name).write_bytes((extension_package.EXTENSION_DIR / name).read_bytes())
    (tmp_path / 'secret.env').write_text('TOKEN=leak', encoding='utf-8')
    (tmp_path / 'nested').mkdir()
    (tmp_path / 'nested' / 'leak.txt').write_text('leak', encoding='utf-8')
    monkeypatch.setattr(extension_package, 'EXTENSION_DIR', tmp_path)
    with TestClient(server.app) as client:
        response = client.get(URL)
    assert response.status_code == 200
    names = set(zipfile.ZipFile(io.BytesIO(response.content)).namelist())
    assert names == ({f'javsp-ranking-extension/{name}' for name in extension_package.EXTENSION_FILES}
                     | {'javsp-ranking-extension/'})


def test_missing_manifest_or_file_returns_service_unavailable(tmp_path, monkeypatch):
    _authenticated(monkeypatch)
    real = extension_package.EXTENSION_DIR
    monkeypatch.setattr(extension_package, 'EXTENSION_DIR', tmp_path)
    with TestClient(server.app) as client:
        assert client.get(URL).status_code == 503

    for name in extension_package.EXTENSION_FILES:
        (tmp_path / name).write_bytes((real / name).read_bytes())
    (tmp_path / 'background.js').unlink()
    with TestClient(server.app) as client:
        response = client.get(URL)
    assert response.status_code == 503
    assert 'background.js' in response.json()['detail']
