"""Fail-closed, single-service cutover on a local Linux Docker host."""
import hashlib
import json
import os
import re
import shutil
import sqlite3
import subprocess
import time
from contextlib import closing
from pathlib import Path

from fnos_release import sha


def check(ok, message):
    if not ok:
        raise ValueError(message)


def parse_json(raw):
    try:
        return json.loads(raw)
    except (ValueError, TypeError) as error:
        raise ValueError('missing or invalid JSON response') from error


def accessible(path, mode):
    try:
        return os.access(path, mode)
    except OSError:
        return False


def idle(root):
    # Opening in read-only mode still includes committed WAL frames.
    with closing(sqlite3.connect((root / 'tasks.db').as_uri() + '?mode=ro', uri=True)) as db:
        check(db.execute('pragma integrity_check').fetchall() == [('ok',)] and
              not db.execute('pragma foreign_key_check').fetchone(), 'database integrity failure')
        check(not db.execute("""select 1 from tasks where status is null or
              status not in ('succeeded','failed','cancelled') or
              json_extract(payload,'$.image_retry_running')=1 limit 1""").fetchone(), 'unfinished tasks')


def inventory(root):
    result = {}
    for path in root.rglob('*'):
        check(not path.is_symlink() and (path.is_file() or path.is_dir()) and not path.is_mount(),
              'unsupported link, device or nested mount')
        st = path.stat()
        result[str(path.relative_to(root))] = [st.st_mode, st.st_uid, st.st_gid, sha(path) if path.is_file() else None]
    return result


def save(path, value):
    temp = path.with_suffix('.tmp')
    with temp.open('w', encoding='utf-8') as stream:
        json.dump(value, stream, sort_keys=True)
        stream.flush()
        os.fsync(stream.fileno())
    temp.replace(path)
    if os.name == 'posix':
        fd = os.open(path.parent, os.O_RDONLY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)


PROBE = '''import json,os,sys,urllib.request
get=urllib.request.build_opener(urllib.request.ProxyHandler({})).open
for port in ['8090',os.getenv('JAVSP_BROWSER_BRIDGE_PORT','8095')]:
 with get('http://127.0.0.1:'+port+'/health',timeout=3) as r:
  if json.load(r).get('status')!='ok': sys.exit(1)
  if port=='8090' and (r.headers.get('X-Javsp-Maintenance')=='1')!=(sys.argv[1]=='test'): sys.exit(1)
'''


def check_docker_space(docker):
    root = docker('info', '--format', '{{.DockerRootDir}}').decode().strip()
    check(root and shutil.disk_usage(root).free > 512 << 20, 'insufficient Docker space')


def check_space(data, backup):
    size = 0
    for path in data.rglob('*'):
        check(not path.is_symlink() and not path.is_mount(), 'unsupported link or nested mount')
        if path.is_file():
            size += path.stat().st_size
        else:
            check(path.is_dir() and accessible(path, os.R_OK | os.X_OK), 'unsupported or inaccessible data')
    same = data.stat().st_dev == backup.stat().st_dev
    check(shutil.disk_usage(backup).free > size + (512 << 20)
          and shutil.disk_usage(data).free > size * (2 if same else 1) + (512 << 20), 'insufficient space')


class Project:
    """Read-only Compose queries shared with doctor. No hooks or journal writes."""
    def __init__(self, cfg, state, docker, site=None):
        self.cfg = cfg
        self.state = state
        self.docker = docker
        self.service = cfg['service']
        self.data = Path(cfg['data']) if site or cfg.get('data') else cfg.get('data')
        self.approved = site is not None
        self.files = [Path(f) for f in cfg['files']]
        self.env = [Path(f) for f in cfg.get('env_files', [])]
        self.inputs = [*self.files, *self.env]
        if site:
            self.site = site.resolve(strict=True)
            self.hook_path = Path(cfg['hook'])
            self.inputs[:0] = [self.site, self.hook_path]
        auto_env = self.files[0].parent / '.env'
        if auto_env.exists() and auto_env not in self.inputs:
            self.inputs.append(auto_env)
        check((not self.data or self.data.is_absolute()) and all(p.is_absolute() for p in self.inputs),
              'absolute paths required')
        check(re.fullmatch('[a-z0-9][a-z0-9_-]*', self.cfg['project']) and
              re.fullmatch('[a-zA-Z0-9][a-zA-Z0-9_.-]*', self.service), 'invalid project/service')

    def compose(self, *args, mode=None):
        cmd = ['compose', '-p', self.cfg['project'], '--project-directory', str(self.files[0].parent)]
        for f in self.env:
            cmd += ['--env-file', str(f)]
        for f in self.files:
            cmd += ['-f', str(f)]
        if mode:
            cmd += ['-f', str(self.state / (mode + '.json'))]
        return self.docker(*cmd, *args, timeout=180)

    def current(self):
        ids = self.compose('ps', '-a', '-q', self.service).decode().split()
        check(len(ids) <= 1, 'ambiguous service containers')
        if not ids:
            return None
        return parse_json(self.docker('container', 'inspect', ids[0]))[0]

    def healthy_current(self):
        c = self.current()
        if not c:
            raise ValueError('old service missing')
        check(c['State']['Running'] and c['State']['Health']['Status'] == 'healthy', 'old service must be healthy')
        return c

    def check_compose(self):
        help_text = self.compose('up', '--help')
        check(all(flag in help_text for flag in (b'--pull', b'never', b'--no-build', b'--no-deps')), 'cannot prohibit pull')

    def check_hash(self, c):
        labels = c['Config']['Labels']
        check(self.compose('config', '--hash', self.service).decode().split()[-1] == labels['com.docker.compose.config-hash'],
              'live Compose drift')

    def check_launch(self):
        base = self.rendered()
        service = base['services'][self.service]
        check(not any(k in service for k in ('command', 'entrypoint', 'build', 'pull_policy')) and
              'JAVSP_UPGRADE_MAINTENANCE' not in service.get('environment', {}), 'custom launch policy unsupported')
        return base

    def rendered(self, mode=None):
        return parse_json(self.compose('config', '--format', 'json', mode=mode))

    def check_binds(self, c):
        actual = {m['Destination']: [m['Source'], m['RW']] for m in c['Mounts'] if m['Type'] == 'bind'}
        check(len(actual) == len(c['Mounts']) and (not self.approved or actual == self.cfg['mounts']) and
              actual.get('/app/data') == [str(self.data), True], 'unapproved mounts')
        for target, (path, _) in actual.items():
            root = Path(path).resolve(strict=True)
            if self.state:
                check(not self.state.is_relative_to(root) and not root.is_relative_to(self.state), 'backup overlaps mount')
            if target != '/app/data':
                check(not root.is_relative_to(self.data) and not self.data.is_relative_to(root), 'overlapping data')
        check('JAVSP_WEB_DATA_DIR=/app/data' in c['Config']['Env'], 'unexpected data root')

    def check_devices(self, c):
        host = c['HostConfig']
        devices = sorted([d['PathOnHost'], d['PathInContainer'], d['CgroupPermissions']] for d in host.get('Devices') or [])
        check(not host['Privileged'] and (not self.approved or devices == sorted(self.cfg['devices'])) and
              all(Path(d[0]).is_char_device() for d in devices), 'device or privilege mismatch')

    @staticmethod
    def check_candidate(cfg, docker, old):
        new, tag = cfg['id'], cfg['image']
        check(re.fullmatch('sha256:[a-f0-9]{64}', new) and re.fullmatch(r'javsp-local:v[0-9][\w.-]*-[a-f0-9]{40}', tag)
              and old != new, 'invalid or unchanged candidate')
        candidate = parse_json(docker('image', 'inspect', tag))[0]
        meta = candidate['Config']['Labels']
        check(candidate['Id'] == new and candidate['Os'] == 'linux' and candidate['Architecture'] == 'amd64'
              and meta.get('io.javsp.upgrade-maintenance') == '1'
              and meta['org.opencontainers.image.revision'] == tag[-40:], 'unsupported candidate')

    def check_old(self, old):
        check(re.fullmatch('sha256:[a-f0-9]{64}', old), 'invalid old image')
        oldtag = 'javsp-rollback:' + old.split(':')[1]
        info = parse_json(self.docker('image', 'inspect', old))[0]
        check(info['Id'] == old, 'old image unavailable')
        previous = self.docker('image', 'inspect', oldtag, missing=True)
        if previous:
            check(parse_json(previous)[0]['Id'] == old, 'rollback tag conflict')
        return info, oldtag, bool(previous)


class Transaction(Project):
    def __init__(self, site, state, docker):
        try:
            cfg = json.loads(site.read_bytes())
        except (OSError, ValueError) as error:
            raise ValueError('cannot read site configuration') from error
        super().__init__(cfg, state.resolve(), docker, site)
        suffix = hashlib.sha256(str(self.state).encode()).hexdigest()[:12]
        self.original = self.data.with_name(self.data.name + '.old-' + suffix)
        self.failed = self.data.with_name(self.data.name + '.candidate-' + suffix)
        self.record = self.state / 'journal.json'
        self.journal = parse_json(self.record.read_bytes()) if self.record.exists() else {}

    def stage(self, name):
        self.journal['stage'] = name
        self.journal.setdefault('events', []).append([name, int(time.time())])
        save(self.record, self.journal)
        print('stage:', name, flush=True)

    def hook(self, phase, cid=''):
        # Only the operator can attest external writers, snapshots and authenticated summaries.
        out = subprocess.run([str(self.hook_path), phase, str(self.state), cid], check=True,
                             stdin=subprocess.DEVNULL, capture_output=True, timeout=1800)
        report = parse_json(out.stdout)
        keys = {'freeze': ['ingress_closed', 'writers_idle', 'mounts_approved', 'space_ok'],
                'snapshot': ['media', 'database', 'pictures', 'consistent', 'restorable'],
                'verify': ['login', 'library', 'presets', 'tasks', 'cold_policy']}[phase]
        if phase == 'verify' and self.cfg.get('personal') is True:
            # Personal single-site mode uses built-in host checks instead of an
            # operator-authored business hook. Strict mode above is unchanged.
            keys = ['health', 'version', 'revision', 'container', 'port']
            check(all(report.get(k) is True for k in keys), 'host attestation failed: verify')
            if self.cfg.get('verify_login') is True:
                check(all(report.get(k) is True for k in ('login', 'library', 'presets', 'tasks', 'cold_policy')),
                      'host attestation failed: login')
            if self.cfg.get('require_hardware') is True:
                check(report.get('hardware') is True and report.get('backend') == self.cfg['backend']
                      and report.get('device') == self.cfg['device'], 'hardware regression')
            return
        check(all(report.get(k) is True for k in keys), 'host attestation failed: ' + phase)
        if phase == 'verify' and self.cfg.get('require_hardware', True):
            check(report.get('hardware') is True and report.get('backend') == self.cfg['backend']
                  and report.get('device') == self.cfg['device'], 'hardware regression')

    def unchanged(self):
        check([sha(self.state / (name + '.json')) for name in ('test', 'live', 'old', 'rendered')] == self.journal['overrides'] and
              [sha(p) for p in self.inputs] == self.journal['inputs'] and
              self.rendered() == parse_json((self.state / 'rendered.json').read_bytes()),
              'project inputs changed; keep frozen and reconcile')

    def check_mounts(self, c):
        self.check_binds(c)
        self.check_devices(c)

    def prepare(self):
        check(self.data.resolve(strict=True) == self.data and not self.data.is_mount() and
              not self.original.exists() and not self.failed.exists(), 'need ordinary dedicated data directory')
        check(all(not p.resolve().is_relative_to(self.data) for p in self.inputs), 'inputs inside data')
        check(accessible(self.hook_path, os.X_OK), 'need executable host hook')
        self.check_compose()
        c = self.healthy_current()
        self.check_mounts(c)
        self.check_hash(c)
        old, new, tag = c['Image'], self.cfg['id'], self.cfg['image']
        self.check_candidate(self.cfg, self.docker, old)
        _, oldtag, previous = self.check_old(old)
        if not previous:
            self.docker('tag', old, oldtag)
        base = self.check_launch()
        service = base['services'][self.service]
        save(self.state / 'rendered.json', base)
        for mode, image in [('old', oldtag), ('test', tag), ('live', tag)]:
            override = {'image': image}
            if mode == 'test':
                override['environment'] = {'JAVSP_UPGRADE_MAINTENANCE': '1'}
            save(self.state / (mode + '.json'), {'services': {self.service: override}})
            rendered = self.rendered(mode)
            target = rendered['services'][self.service]
            check(target['image'] == image, 'wrong override')
            target['image'] = service['image']
            if mode == 'test':
                check(target['environment'].pop('JAVSP_UPGRADE_MAINTENANCE') == '1', 'maintenance missing')
                if 'environment' not in service:
                    target.pop('environment')
            check(rendered == base, 'unexpected Compose differences')
        for i, path in enumerate(self.inputs):
            copy = self.state / f'input-{i}'
            shutil.copy2(path, copy)
            check(sha(copy) == sha(path), 'input backup mismatch')
        overrides = [sha(self.state / (name + '.json')) for name in ('test', 'live', 'old', 'rendered')]
        self.journal.update(old=old, new=new, oldtag=oldtag, overrides=overrides, inputs=[sha(p) for p in self.inputs])
        check_docker_space(self.docker)
        check_space(self.data, self.state)
        self.hook('freeze', c['Id'])
        idle(self.data)
        self.unchanged()

    def stop(self):
        c = self.current()
        if c:
            check(c['Image'] in (self.journal['old'], self.journal['new']), 'unexpected running image')
            if c['Image'] == self.journal['new']:
                check('JAVSP_UPGRADE_MAINTENANCE=1' in c['Config']['Env'], 'possible writes; reconcile manually')
            if c['State']['Running']:
                self.docker('stop', '-t', '60', c['Id'], timeout=90)
            self.docker('rm', c['Id'])
        check(not self.current(), 'service still exists')

    def snapshot(self):
        self.hook('snapshot')
        idle(self.data)
        backup = self.state / 'backup'
        inv = inventory(self.data)
        save(self.state / 'inventory.json', inv)
        for source, target in [(self.data, backup), (backup, self.failed)]:
            subprocess.run(['cp', '-a', '--reflink=auto', '--', str(source), str(target)], check=True, capture_output=True)
            check(inventory(target) == inv, 'backup verification failed')
        idle(self.failed)
        subprocess.run(['sync'], check=True, capture_output=True)
        self.stage('swapping')
        self.data.rename(self.original)
        self.failed.rename(self.data)

    def up(self, mode):
        self.unchanged()
        image = self.journal['oldtag'] if mode == 'old' else self.cfg['image']
        expected = self.journal['old' if mode == 'old' else 'new']
        check(parse_json(self.docker('image', 'inspect', image))[0]['Id'] == expected, 'image tag drift')
        self.compose('up', '-d', '--no-deps', '--pull', 'never', '--no-build', self.service, mode=mode)

    def health(self, mode):
        end = time.monotonic() + 180
        expected = self.journal['old' if mode == 'old' else 'new']
        passed = 0
        while time.monotonic() < end:
            c = self.current()
            if not c or c['Image'] != expected:
                raise ValueError('wrong service image')
            self.check_mounts(c)
            if c['State'].get('Health', {}).get('Status') == 'healthy':
                try:
                    self.docker('exec', c['Id'], 'python3', '-c', PROBE, mode, timeout=10)
                    passed += 1
                except RuntimeError:
                    passed = 0
                if passed == 3:
                    if mode == 'test':
                        self.hook('verify', c['Id'])
                    return
            else:
                passed = 0
            time.sleep(2)
        raise ValueError('health timeout')

    def apply(self):
        self.prepare()
        self.stage('stopping')
        try:
            self.stop()
            self.snapshot()
            self.stage('starting')
            self.up('test')
            self.health('test')
            self.stage('ready')
        except BaseException:
            self.rollback()
            raise

    def promote(self):
        check(self.journal.get('stage') == 'ready' and self.original.is_dir(), 'not ready for release')
        try:
            self.unchanged()
            self.health('test')
        except BaseException:
            self.rollback()
            raise
        # A crash after this fence may mean writes: never restore automatically.
        self.stage('released')
        self.up('live')
        self.health('live')
        self.stage('live')

    def rollback(self):
        stage = self.journal.get('stage')
        if stage == 'restored':
            return
        check(stage not in ('released', 'live'), 'possible writes: freeze, snapshot and reconcile manually')
        check(stage in ('stopping', 'swapping', 'starting', 'ready', 'restoring', 'checking-old'), 'unknown stage')
        self.unchanged()
        if stage in ('starting', 'ready'):
            check(self.original.is_dir(), 'original missing; keep frozen')
        if stage != 'checking-old':
            self.stage('restoring')
            self.stop()
            if self.original.exists():
                if self.data.exists():
                    check(not self.failed.exists(), 'ambiguous candidate data')
                    self.data.rename(self.failed)
                self.original.rename(self.data)
            check(self.data.is_dir(), 'missing original data; keep frozen')
            self.stage('checking-old')
        self.up('old')
        self.health('old')
        self.stage('restored')


def run(args, docker):
    if os.name != 'posix':
        raise ValueError('Linux host required')
    import fcntl
    check(args.site and args.state, 'need --site and --state')
    tx = Transaction(args.site, args.state, docker)
    # Lock the project directory itself, not an arbitrary per-run state file.
    fd = os.open(tx.files[0].parent, os.O_RDONLY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)  # Linux host only
        tx = Transaction(args.site, args.state, docker)
        if args.action == 'apply':
            tx.state.mkdir(mode=0o700, exist_ok=False)
        else:
            check(tx.record.is_file(), 'missing journal')
        getattr(tx, args.action)()
    finally:
        os.close(fd)
