from fastapi.testclient import TestClient

from javsp_web import auth, library, server


def test_batch_exact_and_authenticated(monkeypatch):
    monkeypatch.setattr(library, '_collection', lambda _: ([{'progress': {'metadata': {'dvdid': 'ABC-123'}}}], {}, []))
    with TestClient(server.app) as client:
        payload = {'ids': ['abc-123', 'ABC-1234']}
        assert client.post('/api/extension/owned', json=payload).status_code == 401
        server.app.dependency_overrides[auth.current_user] = lambda: {'username': 'test'}
        try:
            response = client.post('/api/extension/owned', json=payload)
            assert response.json() == {'owned': ['ABC-123']}
            assert client.post('/api/extension/owned', json={'ids': ['ABC-123'] * 201}).status_code == 422
        finally:
            del server.app.dependency_overrides[auth.current_user]


def test_partial_library_failure_is_unknown(monkeypatch):
    monkeypatch.setattr(library, '_collection', lambda _: ([], {}, ['offline']))
    monkeypatch.setitem(server.app.dependency_overrides, auth.current_user, lambda: {'username': 'test'})
    with TestClient(server.app) as client:
        response = client.post('/api/extension/owned', json={'ids': ['ABC-123']})
        assert response.status_code == 503
        assert 'owned' not in response.json()


def test_draft_requires_session_isolation_and_single_consumption(monkeypatch):
    user = {'user_id': 'test-extension', 'auth_version': '1', 'username': 'test'}
    monkeypatch.setattr(auth, 'find_user_by_id', lambda _: user)
    first, second = auth.create_session(user), auth.create_session(user)
    with TestClient(server.app) as client:
        client.cookies.set(auth.SESSION_COOKIE, first)
        draft = client.post('/api/extension/drafts', json={'dvdid': 'ABC-123', 'title': 'Fixture'}).json()['draft']
        url = f'/api/extension/drafts/{draft}'
        client.cookies.clear()
        assert client.post(url).status_code == 401
        client.cookies.set(auth.SESSION_COOKIE, second)
        assert client.post(url).status_code == 410
        client.cookies.set(auth.SESSION_COOKIE, first)
        assert client.post(url).json()['title'] == 'Fixture'
        assert client.post(url).status_code == 410



def test_draft_expired_tampered_and_invalid(monkeypatch):
    from javsp_web import extension_api

    user = {'user_id': 'test-expiry', 'auth_version': '1', 'username': 'test'}
    monkeypatch.setattr(auth, 'find_user_by_id', lambda _: user)
    cookie = auth.create_session(user)
    with TestClient(server.app) as client:
        client.cookies.set(auth.SESSION_COOKIE, cookie)
        assert client.post('/api/extension/drafts', json={'dvdid': 'invalid'}).status_code == 422
        draft = client.post('/api/extension/drafts', json={'dvdid': 'ABC-123'}).json()['draft']
        assert client.post(f'/api/extension/drafts/{draft}tampered').status_code == 410
        expires, binding, data = extension_api._drafts[draft]
        monkeypatch.setitem(extension_api._drafts, draft, (expires - 601, binding, data))
        assert client.post(f'/api/extension/drafts/{draft}').status_code == 410