import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0,str(Path(__file__).resolve().parents[1]/'vendor/JavSP'))


class RecoveryTests(unittest.TestCase):
    def setUp(self):
        self.root=Path(self.enterContext(tempfile.TemporaryDirectory()));self.out=self.root/'out';self.out.mkdir()

    def abandon(self,state):
        from javsp.organization import OrganizationTransaction
        src=self.root/'source.mp4';src.write_bytes(b'new')
        target=self.out/'video.mp4';target.write_bytes(b'old')
        tx=OrganizationTransaction(self.out,'always').__enter__();tx.add_video(src,target,conflicts=[target])
        tx._prepare(tx.operations[0],0);tx._backup(tx.operations[0]['conflicts'][0])
        from javsp.organization import signature
        entry={'path':str(target),'staged':tx.operations[0]['staged'],'signature':signature(tx.operations[0]['staged'])};tx.published.append(entry)
        import os
        os.link(entry['staged'],target);tx.state=state;tx._journal()
        return tx,src,target

    def test_uncommitted_crash_restores_old_target_and_preserves_source(self):
        from javsp.transaction_recovery import recover
        tx,src,target=self.abandon('publishing')
        result=recover(self.out,confirmed_stopped=True)
        self.assertEqual(target.read_bytes(),b'old');self.assertEqual(src.read_bytes(),b'new')
        self.assertEqual(result['recovered'],1);self.assertFalse(tx.stage.exists());self.assertFalse(tx.lock.exists())

    def test_committed_crash_keeps_output_and_finishes_source_cleanup(self):
        from javsp.transaction_recovery import recover
        tx,src,target=self.abandon('committed')
        recover(self.out,confirmed_stopped=True)
        self.assertEqual(target.read_bytes(),b'new');self.assertFalse(src.exists())

    def test_external_changes_block_recovery_and_preserve_evidence(self):
        from javsp.transaction_recovery import recover
        from javsp.organization import RecoveryRequired
        tx,src,target=self.abandon('publishing')
        target.unlink();target.write_bytes(b'other writer')
        with self.assertRaises(RecoveryRequired):recover(self.out,confirmed_stopped=True)
        self.assertEqual(target.read_bytes(),b'other writer');self.assertTrue(tx.stage.exists());self.assertTrue(tx.lock.exists())

    def test_explicit_stopped_confirmation_is_required(self):
        from javsp.transaction_recovery import recover
        tx,src,target=self.abandon('publishing')
        with self.assertRaises(ValueError):recover(self.out)
        self.assertTrue(tx.stage.exists());self.assertTrue(src.exists())

    def test_malformed_journal_paths_are_rejected_before_writes(self):
        from javsp.transaction_recovery import recover
        from javsp.organization import RecoveryRequired
        tx,src,target=self.abandon('publishing')
        data=json.loads((tx.stage/'journal.json').read_text());data['published'][0]['path']=str(self.root/'outside')
        (tx.stage/'journal.json').write_text(json.dumps(data))
        with self.assertRaises(RecoveryRequired):recover(self.out,confirmed_stopped=True)
        self.assertEqual(target.read_bytes(),b'new');self.assertTrue(src.exists())

    def test_committed_in_place_corruption_never_deletes_original_source(self):
        from javsp.transaction_recovery import recover
        from javsp.organization import RecoveryRequired
        tx,src,target=self.abandon('committed')
        # Make the retained source independent, as for a cross-device staged copy.
        source_bytes=src.read_bytes();src.unlink();src.write_bytes(source_bytes)
        data=json.loads((tx.stage/'journal.json').read_text())
        from javsp.organization import signature
        data['operations'][0]['signature']=signature(src)
        (tx.stage/'journal.json').write_text(json.dumps(data))
        target.write_bytes(b'corrupt')
        with self.assertRaises(RecoveryRequired):recover(self.out,confirmed_stopped=True)
        self.assertEqual(src.read_bytes(),b'new');self.assertTrue(tx.stage.exists())

    def test_partially_restored_recovery_can_be_retried(self):
        from javsp.transaction_recovery import recover
        from javsp.organization import RecoveryRequired
        from unittest.mock import patch
        import os
        tx,src,target=self.abandon('publishing')
        real_link=os.link
        with patch('javsp.transaction_recovery.os.link',side_effect=OSError('temporary failure')),self.assertRaises(RecoveryRequired):
            recover(self.out,confirmed_stopped=True)
        # Restoration may have succeeded before a different step failed in a prior run.
        real_link(tx.backups[0]['backup'],target)
        result=recover(self.out,confirmed_stopped=True)
        self.assertEqual(result['recovered'],1);self.assertEqual(target.read_bytes(),b'old');self.assertTrue(src.exists())

    def test_stopped_worker_rolls_back_direct_images_and_only_its_one_active_partial(self):
        from javsp.organization import OrganizationTransaction, RecoveryRequired
        from javsp.transaction_recovery import recover

        target = self.out / 'cover.png'
        target.write_bytes(b'old')
        unrelated = self.out / '.javsp-image-0123456789abcdef0123456789abcdef.part'
        unrelated.write_bytes(b'other task')
        tx = OrganizationTransaction(self.out, 'always').__enter__()
        with tx.image_partial(target) as partial:
            partial.write_bytes(b'new')
            tx.publish_image(partial, target)
        with tx.image_partial(self.out / 'still.png') as active:
            active.write_bytes(b'incomplete')
            with self.assertRaises(RecoveryRequired):
                with OrganizationTransaction(self.out, 'always'):
                    self.fail('second task acquired the active output lock')
            self.assertEqual(recover(self.out, confirmed_stopped=True, expected_pid=os.getpid() + 1)['recovered'], 0)
            self.assertEqual(active.read_bytes(), b'incomplete')
            self.assertEqual(recover(self.out, confirmed_stopped=True, expected_pid=os.getpid())['recovered'], 1)
            self.assertFalse(active.exists())
        self.assertEqual(target.read_bytes(), b'old')
        self.assertEqual(unrelated.read_bytes(), b'other task')
        self.assertFalse((self.out / 'still.png').exists())

if __name__=='__main__':unittest.main()
