import http.client
import importlib
import json
import secrets
import sys
import threading
from http.server import HTTPServer
from pathlib import Path
from unittest.mock import Mock

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'scripts'))
api = importlib.import_module('update_api')
ORIGIN = 'https://admin.example.invalid'


@pytest.fixture
def client():
    manager = Mock()
    manager.status.return_value = {'reason': 'drift'}
    manager.submit.return_value = 'task'
    secret = secrets.token_hex(32)
    app = api.Application(manager, ORIGIN, api.verifier(secret), 15)
    with HTTPServer(('127.0.0.1', 0), api.handler(app)) as server:
        worker = threading.Thread(target=server.serve_forever, kwargs={'poll_interval': 0.02})
        worker.start()

        def call(path, data=None, **extra):
            headers = {'Host': 'admin.example.invalid', 'Origin': ORIGIN, 'Content-Type': 'application/json'}
            conn = http.client.HTTPConnection('127.0.0.1', server.server_port, timeout=3)
            conn.request('GET' if data is None else 'POST', path, None if data is None else json.dumps(data), headers | extra)
            response = conn.getresponse()
            body = response.read()
            conn.close()
            return response.status, response.headers, body
        try:
            yield call, secret, manager
        finally:
            server.shutdown()
            worker.join()


def test_login_is_independent_and_same_origin(client):
    call, secret, manager = client
    assert call('/status', Cookie='session=business')[0] == 401
    assert call('/update', {'ticket': 'a' * 64})[0] == 401
    assert call('/login', {'secret': secret}, Origin='null')[0] == 403
    assert call('/login', {'secret': secret}, Host='other.invalid')[0] == 403
    assert call('/login', {'secret': secret}, **{'Content-Type': 'text/plain'})[0] == 400
    assert call('/login', {'secret': 'wrong'})[0] == 401
    manager.submit.assert_not_called()
    assert call('/')[0] == 200
    assert call('/../site.json')[0] == 404


def test_session_csrf_logout_and_allowlist(client):
    call, secret, manager = client
    code, headers, body = call('/login', {'secret': secret})
    assert code == 200 and secret.encode() not in body
    cookie = headers['Set-Cookie']
    assert all(flag in cookie for flag in ['__Host-', 'Secure', 'HttpOnly', 'SameSite=Strict'])
    session = {'Cookie': cookie.split(';')[0]}
    code, headers, body = call('/status', **session)
    assert code == 200 and headers['Cache-Control'] == 'no-store'
    assert json.loads(body)['reason'] == 'drift'
    request = {'ticket': secrets.token_hex(32)}
    assert call('/update', request, **session)[0] == 403
    session['X-CSRF'] = json.loads(body)['csrf']
    assert call('/update', request, Origin='https://other.invalid', **session)[0] == 403
    for key in ['image', 'url', 'path', 'args', 'hook', 'command', 'action']:
        assert call('/update', request | {key: 'value'}, **session)[0] == 400
    assert call('/rollback', request, **session)[0] == 404
    manager.submit.assert_not_called()
    assert call('/update', request, **session)[0] == 202
    manager.submit.assert_called_once()
    assert call('/logout', {}, **session)[0] == 200
    assert call('/status', **session)[0] == 401


def test_secret_is_not_stored_and_login_is_throttled(client):
    call, secret, _ = client
    assert secret not in str(api.verifier(secret))
    for _ in range(5):
        assert call('/login', {'secret': 'bad'})[0] == 401
    assert call('/login', {'secret': secret})[0] == 429
