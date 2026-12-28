"""Personal-mode site orchestration on top of the shared fnos-upgrade core.

Only the candidate source and the host hook differ from strict mode; prepare,
doctor, apply, promote, rollback and finish remain the shared implementation.
"""
from pathlib import Path

from fnos_cutover import Transaction, check, check_docker_space, check_space, idle, save
from personal_release import CandidateError, active_info, load_active
from update_host import Blocked, Site, accept, exclusive, invoke, parse, switch, upgrade


class PersonalSite(Site):
    def __init__(self, config, state, candidate_dir, key_path=None):
        super().__init__(config, state)
        self.candidate_dir = Path(candidate_dir)
        self.key_path = Path(key_path) if key_path else None

    def candidate(self, current):
        try:
            return load_active(self.candidate_dir, current['version'], self.key_path)
        except CandidateError:
            raise
        except Exception as exc:
            raise CandidateError('candidate-invalid') from exc

    def candidate_info(self):
        return active_info(self.candidate_dir)

    def reason(self, exc):
        if isinstance(exc, CandidateError):
            return exc.code
        if isinstance(exc, Blocked):
            return exc.reason
        message = str(exc)
        if 'unfinished tasks' in message or 'unfinished task' in message:
            return 'tasks'
        if 'insufficient' in message:
            return 'space'
        if 'database' in message:
            return 'data'
        if 'drift' in message or 'unapproved' in message or 'changed' in message:
            return 'drift'
        return 'untrusted'

    def check_ready(self, current):
        try:
            idle(self.project.data)
        except Exception as exc:
            return 'tasks' if 'unfinished' in str(exc) else 'data'
        try:
            check_space(self.project.data, self.state)
        except Exception as exc:
            return 'space' if 'insufficient' in str(exc) else 'data'
        try:
            check_docker_space(self.docker)
        except Exception:
            return 'space'
        return None

    def run_update(self, job, current, stage):
        with exclusive(self.project.files[0].parent):
            self.observe(current)
            meta = self.candidate(current)
            check(meta == job['meta'], 'candidate changed')
            work = self.state / job['id']
            work.mkdir(mode=0o700)
            site = work / 'site.json'
            cutover = work / 'cutover'
            cfg = self.project_for(current).cfg
            save(site, cfg | {'image': upgrade['tag'](meta), 'id': meta['config']})
            trust = ['--release', self.candidate_dir / 'release.json', '--pin', meta['pin']]
            if self.key_path and self.key_path.is_file():
                trust += ['--key', self.key_path]
            invoke('prepare', *trust, '--file', self.candidate_dir / 'image.tar.gz')
            stage('doctor')
            accept(parse(invoke('doctor', '--json', *trust, '--site', site, '--state', cutover)))
            self.observe(current)
            check(self.candidate(current) == meta, 'approval changed')
            reason = self.check_ready(current)
            if reason:
                raise Blocked(reason)
            tx = Transaction(site, cutover, self.docker)
            stage('apply')
            cutover.mkdir(mode=0o700)
            try:
                result = switch(tx, stage)
            except Exception as exc:
                # prepare/freeze refused before any stop/swap: nothing changed.
                if not tx.journal.get('stage'):
                    raise Blocked('blocked') from exc
                raise
            stage('verify_' + result)
            self.finish(tx, result)
            return result
