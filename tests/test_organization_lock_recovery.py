"""Residual organization lock / transaction recovery on the next organize attempt."""
# pyright: reportMissingImports=false
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'vendor/JavSP'))


def dead_pid():
    from javsp.organization import process_alive
    for _ in range(10):
        process = subprocess.Popen([sys.executable, '-c', 'pass'])
        process.wait()
        if not process_alive(process.pid):
            return process.pid
    raise AssertionError('could not obtain a dead pid')


class OrganizationLockRecoveryTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.out = self.root / 'out'
        self.out.mkdir()

    def abandon(self, state):
        """Leave an in-flight transaction on disk the way a killed process would."""
        from javsp.organization import OrganizationTransaction, signature
        src = self.root / 'source.mp4'
        src.write_bytes(b'new')
        target = self.out / 'video.mp4'
        target.write_bytes(b'old')
        tx = OrganizationTransaction(self.out, 'always').__enter__()
        tx.add_video(src, target, conflicts=[target])
        tx._prepare(tx.operations[0], 0)
        tx._backup(tx.operations[0]['conflicts'][0])
        entry = {'path': str(target), 'staged': tx.operations[0]['staged'], 'signature': signature(tx.operations[0]['staged'])}
        tx.published.append(entry)
        os.link(entry['staged'], target)
        tx.state = state
        tx._journal()
        # Simulate a process that died before __exit__: lock and stage stay behind.
        tx.lock_owned = False
        return tx, src, target

    def write_lock(self, payload):
        lock = self.out / '.javsp-organize.lock'
        lock.write_text(json.dumps(payload), encoding='utf-8')
        return lock

    def test_dead_pid_residual_lock_is_recovered_and_organization_continues(self):
        from javsp.organization import OrganizationTransaction
        tx, src, target = self.abandon('publishing')
        self.write_lock({'pid': dead_pid(), 'id': 'stale-owner'})
        final = self.out / 'final.mp4'
        with OrganizationTransaction(self.out, 'always') as transaction:
            transaction.add_video(src, final)
            transaction.commit()
        self.assertEqual(final.read_bytes(), b'new')
        self.assertFalse(src.exists())
        # Abandoned publication was rolled back before the new one ran.
        self.assertEqual(target.read_bytes(), b'old')
        self.assertFalse(tx.stage.exists())
        self.assertFalse((self.out / '.javsp-organize.lock').exists())

    def test_live_pid_lock_still_refuses_and_preserves_evidence(self):
        from javsp.organization import OrganizationTransaction, RecoveryRequired
        tx, src, target = self.abandon('publishing')
        lock = self.write_lock({'pid': os.getpid(), 'id': 'live-owner'})
        with self.assertRaisesRegex(RecoveryRequired, '正在整理'), OrganizationTransaction(self.out, 'always'):
            self.fail('a live owner lock must not be taken over')
        self.assertTrue(lock.exists())
        self.assertTrue(tx.stage.exists())
        self.assertEqual(target.read_bytes(), b'new')
        self.assertEqual(src.read_bytes(), b'new')

    def test_live_pid_lock_written_by_an_active_transaction_is_not_taken_over(self):
        from javsp.organization import OrganizationTransaction, RecoveryRequired
        outer = OrganizationTransaction(self.out, 'always')
        outer.__enter__()
        try:
            with self.assertRaisesRegex(RecoveryRequired, '正在整理'), OrganizationTransaction(self.out, 'always'):
                pass
        finally:
            outer.__exit__(None, None, None)
        with OrganizationTransaction(self.out, 'always'):
            pass

    def test_residual_transaction_without_lock_is_recovered_before_organizing(self):
        from javsp.organization import OrganizationTransaction
        tx, src, target = self.abandon('publishing')
        tx.lock.unlink()
        final = self.out / 'final.mp4'
        with OrganizationTransaction(self.out, 'always') as transaction:
            transaction.add_video(src, final)
            transaction.commit()
        self.assertEqual(final.read_bytes(), b'new')
        self.assertEqual(target.read_bytes(), b'old')
        self.assertFalse(tx.stage.exists())
        self.assertFalse(src.exists())

    def test_committed_residual_transaction_without_lock_finishes_source_cleanup(self):
        from javsp.organization import OrganizationTransaction
        tx, src, target = self.abandon('committed')
        tx.lock.unlink()
        with OrganizationTransaction(self.out, 'always') as transaction:
            transaction.commit()
        self.assertEqual(target.read_bytes(), b'new')
        self.assertFalse(src.exists())
        self.assertFalse(tx.stage.exists())

    def test_recovery_refuses_when_lock_owner_id_changed(self):
        from javsp.transaction_recovery import recover
        tx, src, target = self.abandon('publishing')
        owner = json.loads(tx.lock.read_text(encoding='utf-8'))
        self.assertEqual(recover(self.out, confirmed_stopped=True, expected_pid=owner['pid'], expected_id='other')['recovered'], 0)
        self.assertTrue(tx.lock.exists())
        self.assertTrue(tx.stage.exists())
        self.assertEqual(recover(self.out, confirmed_stopped=True, expected_pid=owner['pid'], expected_id=owner['id'])['recovered'], 1)
        self.assertFalse(tx.lock.exists())
        self.assertEqual(target.read_bytes(), b'old')

    def test_recovery_with_expected_lock_absent_keeps_a_new_owner_lock(self):
        from javsp.transaction_recovery import recover
        tx, src, target = self.abandon('publishing')
        self.write_lock({'pid': os.getpid(), 'id': 'new-owner'})
        self.assertEqual(recover(self.out, confirmed_stopped=True, expected_lock_absent=True)['recovered'], 0)
        self.assertTrue(tx.stage.exists())
        self.assertEqual(target.read_bytes(), b'new')
        self.assertIn('new-owner', (self.out / '.javsp-organize.lock').read_text(encoding='utf-8'))

    def test_failed_rollback_journal_still_requires_manual_recovery_with_hint(self):
        from javsp.organization import OrganizationTransaction, RecoveryRequired
        tx, src, target = self.abandon('recovery_required')
        tx.lock.unlink()
        with self.assertRaises(RecoveryRequired) as caught, OrganizationTransaction(self.out, 'always'):
            self.fail('manual review journal must not be auto-recovered')
        self.assertIn('transaction_recovery', str(caught.exception))
        self.assertTrue(tx.stage.exists())
        self.assertEqual(src.read_bytes(), b'new')


if __name__ == '__main__':
    unittest.main()
