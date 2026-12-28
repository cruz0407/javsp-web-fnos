#!/usr/bin/python3
"""Built-in host hook for the personal fnOS updater.

# ruff: noqa: E402, I001

Implements the same freeze/snapshot/verify/finish phases as the strict site
hook, using real local checks and no operator-supplied command or secrets on
the command line. Credentials for the optional hardware probe are read from a
root-only file and passed on stdin only.
"""
import json
import os
import re
import sqlite3
import subprocess
import sys
from contextlib import closing, suppress
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

from fnos_cutover import (  # noqa: E402
    Project,
    accessible,
    check,
    check_docker_space,
    check_space,
    idle,
    parse_json,
)
from fnos_doctor import ports  # noqa: E402
from fnos_release import sha  # noqa: E402
from update_host import upgrade  # noqa: E402

docker = upgrade['docker']
TAG = re.compile(r'javsp-local:(v[0-9][A-Za-z0-9_.-]{0,63})-([a-f0-9]{40})')
HEX40 = re.compile(r'[a-f0-9]{40}')
PROBE = '''import json,os,urllib.request
get=urllib.request.build_opener(urllib.request.ProxyHandler({})).open
port=os.getenv('JAVSP_WEB_PORT','8090')
bridge=os.getenv('JAVSP_BROWSER_BRIDGE_PORT','8095')
with get('http://127.0.0.1:'+port+'/health',timeout=3) as r:
 a=json.load(r); m=r.headers.get('X-Javsp-Maintenance','')
with get('http://127.0.0.1:'+bridge+'/health',timeout=3) as r:
 b=json.load(r)
print(json.dumps({'status':a.get('status'),'version':a.get('version'),'maintenance':m,'bridge':b.get('status')}))
'''
LOGIN_PROBE = '''import json,sys,urllib.request,http.cookiejar
req=json.load(sys.stdin)
opener=urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
port=req.get('port','8090')
def call(route, body):
 data=json.dumps(body).encode()
 r=urllib.request.Request('http://127.0.0.1:'+port+route, data, {'Content-Type':'application/json'})
 with opener.open(r, timeout=30) as resp: return json.load(resp)
login=call('/api/auth/login', {'username':req['username'],'password':req['password']})
if not isinstance(login, dict) or login.get('role') != 'admin': raise SystemExit(1)
verify=call('/api/ffmpeg/verify', {})
print(json.dumps({'ok':verify.get('ok') is True,'backend':verify.get('backend'),'device':verify.get('device')}))
'''


def _site(state):
    state = Path(state)
    site = state.parent / 'site.json'
    cfg = parse_json(site.read_bytes())
    check(isinstance(cfg, dict) and cfg.get('personal') is True, 'personal site')
    check(Path(cfg['data']).is_absolute() and isinstance(cfg.get('mounts'), dict)
          and isinstance(cfg.get('hook'), str) and Path(cfg['hook']).is_absolute(), 'site')
    return cfg, site


def _container(cid):
    try:
        data = parse_json(docker('container', 'inspect', cid, timeout=20))
        return data[0] if isinstance(data, list) and data else None
    except Exception:
        return None


def _image(ref):
    try:
        data = parse_json(docker('image', 'inspect', ref, timeout=20))
        return data[0] if isinstance(data, list) and data else None
    except Exception:
        return None


def _probe(cid):
    try:
        raw = docker('exec', cid, 'python3', '-c', PROBE, timeout=15)
        data = parse_json(raw)
        return data if isinstance(data, dict) else {}
    except Exception:
        return {}


def _mounts(cfg):
    ok = True
    for source, _ in cfg['mounts'].values():
        try:
            path = Path(source)
            ok = ok and path.exists() and accessible(path, os.R_OK | os.X_OK)
        except OSError:
            ok = False
    return ok


def _runtime(cfg, site, state, cid, mode, expected_id, expect_tag=True):
    result = {'health': False, 'version': False, 'revision': False, 'container': False, 'port': False}
    container = _container(cid)
    if not container or not cid:
        return result
    state_info = container.get('State') or {}
    image_info = _image(expected_id)
    if not image_info or image_info.get('Id') != expected_id:
        return result
    labels = (image_info.get('Config') or {}).get('Labels') or {}
    revision = labels.get('org.opencontainers.image.revision')
    revision_ok = isinstance(revision, str) and HEX40.fullmatch(revision) is not None
    match = TAG.fullmatch(cfg.get('image') or '') if expect_tag else None
    if expect_tag:
        if match is None:
            return result
        if revision != match[2]:
            revision_ok = False
    result['container'] = (state_info.get('Running') is True
                           and (state_info.get('Health') or {}).get('Status') == 'healthy'
                           and container.get('Image') == expected_id
                           and image_info.get('Os') == 'linux' and image_info.get('Architecture') == 'amd64')
    result['revision'] = bool(revision_ok)
    probe = _probe(cid)
    maintenance = probe.get('maintenance') == '1'
    result['health'] = (probe.get('status') == 'ok' and probe.get('bridge') == 'ok'
                        and maintenance == (mode == 'test'))
    reported = probe.get('version')
    if isinstance(reported, str) and reported.strip() and isinstance(probe.get('status'), str):
        if expect_tag and match is not None:
            result['version'] = reported.strip().lstrip('vV') == match[1].lstrip('vV')
        else:
            result['version'] = True
    try:
        project = Project(cfg, Path(state), docker, site)
        rendered = project.rendered(mode)
        service_cfg = rendered['services'][cfg['service']]
        result['port'] = ports(service_cfg, container) is True
    except Exception:
        result['port'] = False
    return result


def _freeze(cfg, state, cid):
    data = Path(cfg['data'])
    idle_ok = False
    try:
        idle(data)
        idle_ok = True
    except Exception:
        idle_ok = False
    space_ok = False
    try:
        check_space(data, Path(state))
        check_docker_space(docker)
        space_ok = True
    except Exception:
        space_ok = False
    mounts_ok = _mounts(cfg) and data.is_dir()
    container = _container(cid) if cid else None
    alive = bool(container and (container.get('State') or {}).get('Running') is True)
    return {'ingress_closed': idle_ok and alive, 'writers_idle': idle_ok,
            'mounts_approved': mounts_ok, 'space_ok': space_ok}


def _snapshot(cfg, state):
    data = Path(cfg['data'])
    database = False
    consistent = False
    restorable = False
    temp = Path(state) / '.verify-snapshot.db'
    try:
        db = data / 'tasks.db'
        check(db.is_file() and not db.is_symlink(), 'database')
        with db.open('rb') as stream:
            check(stream.read(16) == b'SQLite format 3\0', 'database header')
        with suppress(FileNotFoundError):
            temp.unlink()
        try:
            with closing(sqlite3.connect(db.as_uri() + '?mode=ro', uri=True)) as source:
                check(source.execute('pragma integrity_check').fetchall() == [('ok',)], 'database')
                check(not source.execute('pragma foreign_key_check').fetchone(), 'foreign key')
                with closing(sqlite3.connect(temp)) as target:
                    source.backup(target)
                    target.commit()
            with closing(sqlite3.connect(temp)) as copy:
                check(copy.execute('pragma integrity_check').fetchall() == [('ok',)], 'copy')
                check(not copy.execute('pragma foreign_key_check').fetchone(), 'copy fk')
            idle(data)
            database = True
            restorable = True
            consistent = True
        finally:
            with suppress(OSError):
                temp.unlink()
    except Exception:
        database = False
    media = _mounts(cfg)
    pictures = True
    for target, (source, _) in cfg['mounts'].items():
        if target in ('/trim/img', '/pictures', '/app/pictures'):
            try:
                pictures = pictures and Path(source).exists()
            except OSError:
                pictures = False
    return {'media': bool(media), 'database': bool(database), 'pictures': bool(pictures),
            'consistent': bool(consistent), 'restorable': bool(restorable)}


def _hardware_probe(cid, cfg):
    path = cfg.get('login_file')
    if not isinstance(path, str) or not Path(path).is_file():
        return None
    try:
        payload = parse_json(Path(path).read_bytes())
        check(isinstance(payload, dict) and isinstance(payload.get('username'), str)
              and isinstance(payload.get('password'), str)
              and len(payload['username']) <= 256 and len(payload['password']) <= 1024, 'login')
        request = json.dumps({'username': payload['username'], 'password': payload['password'],
                              'port': os.getenv('JAVSP_WEB_PORT', '8090')})
        result = subprocess.run(['docker', 'exec', '-i', cid, 'python3', '-c', LOGIN_PROBE],
                                input=request.encode(), check=True, capture_output=True, timeout=90)
        data = parse_json(result.stdout)
        check(isinstance(data, dict), 'verify')
        return data
    except Exception:
        return None


def _verify(cfg, state, cid):
    result = _runtime(cfg, Path(state).parent / 'site.json', state, cid, 'test', cfg.get('id'), True)
    report: dict[str, object] = {k: bool(result[k]) for k in ('health', 'version', 'revision', 'container', 'port')}
    if cfg.get('require_hardware') is True:
        hardware = _hardware_probe(cid, cfg)
        if hardware:
            report.update({'login': True, 'hardware': hardware.get('ok') is True,
                           'backend': hardware.get('backend'), 'device': hardware.get('device')})
        else:
            report.update({'login': False, 'hardware': False, 'backend': None, 'device': None})
    return report


def _finish(cfg, state, cid, phase):
    live = phase == 'finish-live'
    journal = parse_json((Path(state) / 'journal.json').read_bytes())
    check(journal.get('stage') == ('live' if live else 'restored'), 'journal stage')
    expected = journal.get('new' if live else 'old')
    check(isinstance(expected, str) and re.fullmatch('sha256:[0-9a-f]{64}', expected) is not None, 'journal image')
    runtime = _runtime(cfg, Path(state).parent / 'site.json', state, cid, 'live' if live else 'old',
                       expected, live)
    accepted = all(runtime[k] is True for k in ('health', 'version', 'revision', 'container', 'port'))
    override = Path(state) / (('live' if live else 'old') + '.json')
    persisted = False
    try:
        overrides = journal.get('overrides') or []
        index = 1 if live else 2
        check(len(overrides) == 4 and override.is_file() and sha(override) == overrides[index], 'override')
        data = parse_json(override.read_bytes())
        service = ((data.get('services') or {}).get(cfg['service']) or {})
        check(isinstance(service.get('image'), str) and service['image'], 'override image')
        persisted = True
    except Exception:
        persisted = False
    external = _mounts(cfg) and Path(cfg['data']).is_dir()
    return {'accepted': bool(accepted), 'override_persisted': bool(persisted),
            'external_resumed': bool(external)}


def main(argv):
    if len(argv) < 3:
        return 2
    phase, state, cid = argv[0], Path(argv[1]), argv[2]
    try:
        cfg, _ = _site(state)
        if phase == 'freeze':
            result = _freeze(cfg, state, cid)
        elif phase == 'snapshot':
            result = _snapshot(cfg, state)
        elif phase == 'verify':
            result = _verify(cfg, state, cid)
        elif phase in ('finish-live', 'finish-old'):
            result = _finish(cfg, state, cid, phase)
        else:
            return 2
        print(json.dumps(result, separators=(',', ':')), flush=True)
        return 0
    except Exception:
        return 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
