"""Single-site host executor. No request supplies a path, tag, command or hook."""
import hashlib
import json
import os
import re
import runpy
import secrets
import subprocess
import sys
import threading
import time
from contextlib import contextmanager
from pathlib import Path

from fnos_cutover import Project, Transaction, check, save
from fnos_doctor import ports
from fnos_release import authenticate

TOOL = Path(__file__).with_name('fnos-upgrade')
upgrade = runpy.run_path(str(TOOL))
CHECKS = {'docker', 'docker_space', 'compose', 'journal', 'site', 'release', 'project', 'inputs', 'no_pull',
          'launch', 'container', 'hash', 'devices', 'mounts', 'ports', 'old_image', 'candidate', 'data', 'policy', 'space'}
TERMINAL = {'live', 'restored', 'blocked', 'manual'}


def parse(raw):
    def unique(pairs):
        result = dict(pairs)
        check(len(result) == len(pairs), 'duplicate field')
        return result
    try:
        data = json.loads(raw, object_pairs_hook=unique)
    except (ValueError, RecursionError) as exc:
        raise ValueError('invalid JSON') from exc
    check(isinstance(data, dict), 'object required')
    return data


def version(value):
    check(re.fullmatch(r'v(?:0|[1-9][0-9]{0,8})(?:\.(?:0|[1-9][0-9]{0,8})){2}', value), 'stable versions only')
    return tuple(map(int, value[1:].split('.')))


def candidate(root, floor):
    data = (root / 'release.json').read_bytes()
    authenticate(data, None, root / 'release.pem', root / 'release.json.sig')
    meta = upgrade['validate'](parse(data))
    check(meta['repository'] == 'ghcr.io/' + upgrade['REPO'] and meta['data_schema'] == 'candidate-copy'
          and meta['rollback'] == 'before-release-only', 'release contract')
    check(version(meta['version']) > version(floor) and type(meta['minimum_tool']) is int
          and meta['minimum_tool'] == 1, 'version')
    check(all(type(meta[k]) is int and meta[k] > 0 for k in ('unpack', 'size'))
          and re.fullmatch('[0-9a-f]{64}', meta['sha256'])
          and (root / 'image.tar.gz').stat().st_size == meta['size'], 'archive')
    return meta | {'pin': hashlib.sha256(data).hexdigest()}


def accept(report):
    checks = report['checks']
    check(report['schema'] == 1 and report['status'] == 'ok' and checks.keys() >= CHECKS
          and all(item['status'] == 'ok' for item in checks.values()), 'doctor blocked')


@contextmanager
def exclusive(directory):
    if sys.platform != 'linux':
        raise RuntimeError('Linux required')
    import fcntl
    fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield
    finally:
        os.close(fd)


def switch(tx, stage):
    try:
        tx.apply()
        check(tx.journal['stage'] == 'ready', 'not ready')
        stage('promote')
        tx.promote()
        check(tx.journal['stage'] == 'live', 'not live')
    except Exception:
        # Only the existing tool decides whether rollback is still safe.
        if tx.journal.get('stage') != 'restored':
            raise
        return 'restored'
    return 'live'


def invoke(*args):
    return subprocess.run([sys.executable, '-B', str(TOOL), *map(str, args)], check=True,
                          capture_output=True, stdin=subprocess.DEVNULL, timeout=3600).stdout


class Site:
    def __init__(self, config, state):
        self.config = config
        self.state = state
        self.cfg = parse((config / 'site.json').read_bytes())
        self.docker = upgrade['docker']
        self.project = Project(self.cfg, state, self.docker, config / 'site.json')
        self.approved = self.input_hashes()

    def input_hashes(self):
        from fnos_release import sha
        return [sha(path) for path in self.project.inputs]

    def isolation(self):
        for source, _ in self.cfg['mounts'].values():
            root = Path(source).resolve(strict=True)
            for path in [self.config, self.state, TOOL.parent, *self.project.inputs]:
                check(not path.resolve().is_relative_to(root), 'unsafe mount')

    def project_for(self, current):
        cfg = self.cfg.copy()
        if current.get('override'):
            cfg['files'] = [*cfg['files'], current['override']]
        return Project(cfg, self.state, self.docker, self.config / 'site.json')

    def observe(self, current):
        self.isolation()
        check(self.input_hashes() == self.approved, 'site approval changed')
        upgrade['local_socket']()
        project = self.project_for(current)
        container = project.healthy_current()
        check(container['Image'] == current['id'], 'unexpected current image')
        project.check_hash(container)
        project.check_binds(container)
        project.check_devices(container)
        check(ports(project.check_launch()['services'][project.service], container), 'ports')
        return {'version': current['version'], 'id': current['id'], 'healthy': True}

    def candidate(self, current):
        return candidate(self.config, current['version'])

    def run_update(self, job, current, stage):
        with exclusive(self.project.files[0].parent):
            self.observe(current)
            meta = self.candidate(current)
            check(meta == job['meta'], 'candidate changed')
            work = self.state / job['id']
            work.mkdir(mode=0o700)
            site = work / 'site.json'
            state = work / 'cutover'
            cfg = self.project_for(current).cfg
            save(site, cfg | {'image': upgrade['tag'](meta), 'id': meta['config']})
            trust = ['--release', self.config / 'release.json', '--key', self.config / 'release.pem', '--pin', meta['pin']]
            invoke('prepare', *trust, '--file', self.config / 'image.tar.gz')
            stage('doctor')
            accept(parse(invoke('doctor', '--json', *trust, '--site', site, '--state', state)))
            self.observe(current)
            check(self.candidate(current) == meta, 'approval changed')
            tx = Transaction(site, state, self.docker)
            stage('apply')
            state.mkdir(mode=0o700)
            result = switch(tx, stage)
            stage('verify_' + result)
            self.finish(tx, result)
            return result

    def reconcile(self, job, current):
        # Local administrator only, after checking freeze and journal out of band.
        with exclusive(self.project.files[0].parent):
            self.isolation()
            upgrade['local_socket']()
            work = self.state / job['id']
            tx = Transaction(work / 'site.json', work / 'cutover', self.docker)
            result = tx.journal.get('stage')
            check(result in ('live', 'restored') and tx.journal['old'] == current['id']
                  and tx.journal['new'] == job['meta']['config']
                  and tx.cfg == self.project_for(current).cfg | {'image': upgrade['tag'](job['meta']),
                                                               'id': job['meta']['config']}, 'unresolved')
            tx.unchanged()
            tx.health('live' if result == 'live' else 'old')
            self.finish(tx, result)
            return result

    def finish(self, tx, result):
        mode = 'live' if result == 'live' else 'old'
        tx.unchanged()
        check(parse(tx.record.read_bytes()) == tx.journal and tx.journal['stage'] == result, 'journal')
        current = tx.healthy_current()
        check(current['Image'] == tx.journal['new' if mode == 'live' else 'old'], 'identity')
        tx.check_mounts(current)
        check(tx.compose('config', '--hash', tx.service, mode=mode).decode().split()[-1]
              == current['Config']['Labels']['com.docker.compose.config-hash'], 'config drift')
        check(ports(tx.rendered(mode)['services'][tx.service], current), 'ports')
        report = subprocess.run([str(tx.hook_path), 'finish-' + mode, str(tx.state), current['Id']],
                                check=True, stdin=subprocess.DEVNULL, capture_output=True, timeout=1800)
        evidence = parse(report.stdout)
        check(all(evidence[k] is True for k in ('accepted', 'override_persisted', 'external_resumed')), 'finish')
        tx.unchanged()
        check(tx.healthy_current()['Id'] == current['Id'], 'container changed')


def initialize(state, baseline, digest):
    version(baseline)
    check(re.fullmatch('sha256:[0-9a-f]{64}', digest) and not any(state.iterdir()), 'invalid baseline or nonempty state')
    save(state / 'ledger.json', {'current': {'version': baseline, 'id': digest}, 'jobs': []})


class Conflict(Exception):
    pass


class Blocked(ValueError):
    """A pre-switch refusal that should be reported as blocked, not manual."""

    def __init__(self, reason='blocked'):
        super().__init__(reason)
        self.reason = reason


def fingerprint(ticket):
    return hashlib.sha256(ticket.encode()).hexdigest()


class Manager:
    """One daemon per locked state directory. Tickets are short-lived and session-bound."""
    def __init__(self, state, site):
        self.path = state / 'ledger.json'
        self.site = site
        self.lock = threading.Lock()
        self.tickets = {}
        self.ledger = parse(self.path.read_bytes())
        self.jobs = self.ledger['jobs']
        known = {job['id'] for job in self.jobs}
        check(all(p.name in known or p == self.path for p in state.iterdir()), 'unexpected state entry')
        check(all(job['stage'] in TERMINAL - {'manual'} for job in self.jobs[:-1]), 'unresolved prior job')
        if self.jobs and self.jobs[-1]['stage'] not in TERMINAL:
            self.record('manual')

    def record(self, stage):
        job = self.jobs[-1]
        job['stage'] = stage
        job['events'].append([stage, int(time.time())])
        try:
            save(self.path, self.ledger)
        except Exception:
            job['stage'] = 'manual'
            raise

    def eligible(self):
        current = self.ledger['current']
        meta = self.site.candidate(current)
        check(version(meta['version']) > version(current['version']) and meta['config'] != current['id'], 'replay')
        return meta

    def status(self, session=''):
        with self.lock:
            view = {'current': {k: self.ledger['current'][k] for k in ('id', 'version')}}
            if self.jobs:
                job = self.jobs[-1]
                view['job'] = {'id': job['id'], 'stage': job['stage'], 'events': job['events'][:],
                               'target': job['meta']['version']}
                if job['stage'] not in TERMINAL or job['stage'] == 'manual':
                    return view
            try:
                view['current'] = self.site.observe(self.ledger['current'])
            except Exception:
                return view | {'reason': 'drift'}
            ready = getattr(self.site, 'check_ready', None)
            if callable(ready):
                try:
                    reason = ready(self.ledger['current'])
                except Exception:
                    return view | {'reason': 'drift'}
                if reason:
                    return view | {'reason': reason}
            try:
                meta = self.eligible()
            except Exception as exc:
                mapper = getattr(self.site, 'reason', None)
                return view | {'reason': mapper(exc) if callable(mapper) else 'untrusted'}
            ticket = secrets.token_hex(32)
            if len(self.tickets) >= 128:
                self.tickets.pop(next(iter(self.tickets)))
            self.tickets[ticket] = (session, meta.copy(), time.monotonic() + 300)
            return view | {'ticket': ticket, 'candidate': {'version': meta['version'], 'id': meta['config']}}

    def submit(self, ticket, session=''):
        with self.lock:
            key = fingerprint(ticket)
            for job in reversed(self.jobs):
                if job['request'] == key:
                    return job['id']
            owner, meta, expiry = self.tickets.pop(ticket, (None, None, 0))
            if owner != session or time.monotonic() >= expiry:
                raise Conflict
            try:
                check(self.eligible() == meta, 'candidate changed')
            except Exception as exc:
                raise Conflict from exc
            self.tickets.clear()
            task = secrets.token_hex(16)
            self.jobs.append({'id': task, 'request': key, 'meta': meta, 'events': []})
            self.record('prepare')
            self.worker = threading.Thread(target=self.run, daemon=False)
            self.worker.start()
            return task

    def run(self):
        def stage(name):
            with self.lock:
                self.record(name)
        job = self.jobs[-1]
        current = self.ledger['current']
        try:
            outcome = self.site.run_update(job, current, stage)
            check(outcome in ('live', 'restored'), 'unknown result')
        except Exception as exc:
            stage('blocked' if job['stage'] in ('prepare', 'doctor') or isinstance(exc, Blocked) else 'manual')
            return
        with self.lock:
            self.complete(job, current, outcome)

    def current(self):
        with self.lock:
            return self.ledger['current'].copy()

    def modify_candidate(self, action):
        # Candidate files are shared configuration; never swap them mid-transaction.
        with self.lock:
            if self.jobs and self.jobs[-1]['stage'] not in TERMINAL - {'manual'}:
                raise Conflict
            return action()

    def reconcile(self, task):
        with self.lock:
            job = self.jobs[-1]
            check(job['stage'] == 'manual' and job['id'] == task, 'wrong task')
            current = self.ledger['current']
            self.complete(job, current, self.site.reconcile(job, current))

    def complete(self, job, current, outcome):
        check(outcome in ('live', 'restored'), 'unresolved')
        if outcome == 'live':
            current.update(version=job['meta']['version'], id=job['meta']['config'])
        mode = 'live' if outcome == 'live' else 'old'
        current['override'] = str(self.path.parent / job['id'] / 'cutover' / (mode + '.json'))
        self.record(outcome)
