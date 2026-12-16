"""The discovery browser-extension return flow is gone; noVNC fallback stays."""

from fastapi.testclient import TestClient

from javsp_web import auth, server


def _authenticated(monkeypatch):
    monkeypatch.setitem(server.app.dependency_overrides, auth.current_user,
                        lambda: {'username': 'test', 'role': 'admin'})


def _paths():
    found = set()
    seen = set()

    def walk(routes):
        for route in routes:
            if id(route) in seen:
                continue
            seen.add(id(route))
            path = getattr(route, 'path', None)
            if path:
                found.add(path)
            for child in (getattr(route, 'routes', None), getattr(getattr(route, 'original_router', None), 'routes', None)):
                if child:
                    walk(child)

    walk(server.app.routes)
    return found


def test_extension_download_and_import_endpoints_are_removed(monkeypatch):
    _authenticated(monkeypatch)
    paths = _paths()
    for removed in (
        '/api/discovery/ranking-extension.zip',
        '/api/discovery/rankings/import-requests',
        '/api/discovery/rankings/import',
        '/api/discovery/rankings/import-cancel',
        '/api/discovery/rankings/import-status/{request_id}',
    ):
        assert removed not in paths
    with TestClient(server.app) as client:
        for method, path, payload in (
            ('get', '/api/discovery/ranking-extension.zip', None),
            ('post', '/api/discovery/rankings/import-requests',
             {'source': 'javlibrary_top', 'period': 'monthly'}),
            ('post', '/api/discovery/rankings/import', {}),
            ('post', '/api/discovery/rankings/import-cancel', {}),
            ('get', '/api/discovery/rankings/import-status/request-id', None),
        ):
            response = getattr(client, method)(path, json=payload) if payload is not None \
                else getattr(client, method)(path)
            assert response.status_code in (404, 405), (method, path, response.status_code)


def test_manual_verification_routes_remain_mounted():
    paths = _paths()
    for kept in (
        '/api/manual-browser',
        '/api/manual-browser/{session_id}',
        '/api/manual-browser/{session_id}/refresh',
        '/api/manual-browser/{session_id}/extend',
        '/api/manual-browser/{session_id}/desktop',
        '/api/discovery/rankings/verification',
        '/api/discovery/rankings/verification/{verification_id}',
    ):
        assert kept in paths
