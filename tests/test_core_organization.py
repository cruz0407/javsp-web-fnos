"""Small, offline failure-injection checks for the real filesystem transaction."""
import errno
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

sys.path.insert(0,str(Path(__file__).resolve().parents[1]/'vendor/JavSP'))


class CoreOrganizationTests(unittest.TestCase):
    def setUp(self):
        self.root=Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.output=self.root/'out';self.output.mkdir()
        self.source=self.root/'source.mp4';self.source.write_bytes(b'new video')

    def test_late_destination_is_never_overwritten(self):
        from javsp.organization import OrganizationTransaction
        target=self.output/'video.mp4'
        with OrganizationTransaction(self.output) as transaction:
            transaction.add_video(self.source,target)
            target.write_bytes(b'competing writer')
            with self.assertRaises(FileExistsError):transaction.commit()
        self.assertEqual(target.read_bytes(),b'competing writer')
        self.assertEqual(self.source.read_bytes(),b'new video')

    def test_cross_device_copy_failure_never_publishes_partial_video(self):
        from javsp.organization import OrganizationTransaction
        real_link=os.link
        def link(src,dst):
            if Path(src)==self.source:raise OSError(errno.EXDEV,'cross-device')
            return real_link(src,dst)
        def bad_copy(src,dst):Path(dst).write_bytes(b'partial');raise OSError('disk full')
        with OrganizationTransaction(self.output) as transaction:
            transaction.add_video(self.source,self.output/'video.mp4')
            with patch('javsp.organization.os.link',side_effect=link),patch('javsp.organization.shutil.copy2',side_effect=bad_copy),self.assertRaisesRegex(OSError,'disk full'):
                transaction.commit()
        self.assertFalse((self.output/'video.mp4').exists())
        self.assertTrue(self.source.exists())

    def test_cross_device_success_publishes_complete_copy_and_retires_source(self):
        from javsp.organization import OrganizationTransaction
        real_link=os.link
        def link(src,dst):
            if Path(src)==self.source:raise OSError(errno.EXDEV,'cross-device')
            return real_link(src,dst)
        with OrganizationTransaction(self.output) as transaction:
            transaction.add_video(self.source,self.output/'video.mp4')
            with patch('javsp.organization.os.link',side_effect=link):transaction.commit()
        self.assertEqual((self.output/'video.mp4').read_bytes(),b'new video');self.assertFalse(self.source.exists())

    def test_second_publication_failure_restores_old_videos_and_assets(self):
        from javsp.organization import OrganizationTransaction
        a=self.output/'a.mp4';b=self.output/'b.mp4';nfo=self.output/'movie.nfo'
        for p in (a,b,nfo):p.write_bytes(b'old')
        second=self.root/'second.mp4';second.write_bytes(b'second')
        real_link=os.link
        def link(src,dst):
            if Path(dst)==b and 'publish' in str(src):raise OSError('second publish failed')
            return real_link(src,dst)
        with OrganizationTransaction(self.output,policy='always') as transaction:
            transaction.add_video(self.source,a,conflicts=[a]);transaction.add_video(second,b,conflicts=[b])
            asset=transaction.stage/'movie.nfo';asset.write_bytes(b'new nfo');transaction.add_asset(asset,nfo)
            with patch('javsp.organization.os.link',side_effect=link),self.assertRaisesRegex(OSError,'second publish failed'):transaction.commit()
        self.assertTrue(self.source.exists());self.assertTrue(second.exists())
        for p in (a,b,nfo):self.assertEqual(p.read_bytes(),b'old')

    def test_rollback_failure_keeps_journal_and_attempts_other_recovery(self):
        from javsp.organization import OrganizationTransaction,RecoveryRequired
        a=self.output/'a.mp4';b=self.output/'b.mp4'
        a.write_bytes(b'old a');b.write_bytes(b'old b')
        second=self.root/'second.mp4';second.write_bytes(b'second')
        real_link=os.link
        def link(src,dst):
            if Path(dst)==b and 'publish' in str(src):raise OSError('original failure')
            if Path(dst)==a and 'backup' in str(src):raise OSError('restore failure')
            return real_link(src,dst)
        with self.assertRaisesRegex(RecoveryRequired,'original failure'):
            with OrganizationTransaction(self.output,policy='always') as transaction:
                transaction.add_video(self.source,a,conflicts=[a]);transaction.add_video(second,b,conflicts=[b])
                with patch('javsp.organization.os.link',side_effect=link):transaction.commit()
        self.assertEqual(b.read_bytes(),b'old b')
        self.assertTrue(self.source.exists());self.assertTrue(second.exists())
        self.assertTrue(list(self.output.glob('.javsp-txn-*/journal.json')))
        with self.assertRaises(RecoveryRequired):
            with OrganizationTransaction(self.output):pass

    def test_output_lock_is_exclusive_and_released_after_normal_failure(self):
        from javsp.organization import OrganizationTransaction
        with OrganizationTransaction(self.output):
            with self.assertRaisesRegex(OSError,'整理|占用'):
                with OrganizationTransaction(self.output):pass
        with OrganizationTransaction(self.output):pass

    def test_video_source_removed_only_after_all_files_published(self):
        from javsp.organization import OrganizationTransaction
        nfo=self.output/'movie.nfo'
        with OrganizationTransaction(self.output) as transaction:
            transaction.add_video(self.source,self.output/'video.mp4')
            asset=transaction.stage/'movie.nfo';asset.write_text('metadata');transaction.add_asset(asset,nfo)
            transaction.commit()
        self.assertFalse(self.source.exists());self.assertEqual(nfo.read_text(),'metadata')
        self.assertEqual((self.output/'video.mp4').read_bytes(),b'new video')
        self.assertFalse(list(self.output.glob('.javsp-txn-*')))

    def test_hardlink_keeps_source(self):
        from javsp.organization import OrganizationTransaction
        target=self.output/'video.mp4'
        with OrganizationTransaction(self.output) as transaction:
            transaction.add_video(self.source,target,hardlink=True);transaction.commit()
        self.assertTrue(os.path.samefile(self.source,target))

    def test_duplicate_target_fails_before_mutation(self):
        from javsp.organization import OrganizationTransaction
        target=self.output/'video.mp4'
        with OrganizationTransaction(self.output) as transaction:
            transaction.add_video(self.source,target)
            with self.assertRaises(ValueError):transaction.add_asset(self.source,target)
        self.assertTrue(self.source.exists());self.assertFalse(target.exists())

    def test_atomic_nfo_write_failure_preserves_old_bytes(self):
        from javsp.organization import atomic_text
        target=self.output/'movie.nfo';target.write_bytes(b'old metadata')
        with patch('javsp.organization.os.fsync',side_effect=OSError('disk full')),self.assertRaises(OSError):
            atomic_text(target,'new metadata')
        self.assertEqual(target.read_bytes(),b'old metadata')
        self.assertFalse(list(self.output.glob('.javsp-write-*')))

    def test_movie_transaction_restores_assets_when_video_publication_fails(self):
        from javsp.datatype import Movie
        from javsp.organization import MovieTransaction
        movie=Movie.__new__(Movie);movie.files=[str(self.source)];movie.basename='ABC-123';movie.part_numbers=[]
        movie.save_dir=str(self.output)
        for field,name in [('nfo_file','movie.nfo'),('fanart_file','fanart.jpg'),('poster_file','poster.jpg')]:
            setattr(movie,field,str(self.output/name));(self.output/name).write_bytes(b'old '+name.encode())
        original={p.name:p.read_bytes() for p in self.output.iterdir()}
        real_link=os.link
        def link(src,dst):
            if Path(dst)==self.output/'ABC-123.mp4':raise OSError('publish failed')
            return real_link(src,dst)
        with self.assertRaises(OSError):
            with MovieTransaction(movie,'always') as transaction:
                transaction.stage_assets()
                Path(movie.nfo_file).write_bytes(b'new')
                for target in (movie.fanart_file, movie.poster_file):
                    with transaction.tx.image_partial(target) as partial:
                        partial.write_bytes(b'new')
                        transaction.tx.publish_image(partial, target)
                    self.assertEqual(Path(target).read_bytes(), b'new')
                with patch('javsp.organization.os.link',side_effect=link):movie.rename_files(policy='always')
        for name,data in original.items():self.assertEqual((self.output/name).read_bytes(),data)
        self.assertTrue(self.source.exists());self.assertEqual(movie.save_dir,str(self.output))

    def test_changed_existing_version_is_rechecked_before_publication(self):
        from javsp.organization import OrganizationTransaction
        target=self.output/'video.mp4';target.write_bytes(b'o'*100)
        with OrganizationTransaction(self.output,'larger') as transaction,self.assertRaises(FileExistsError):
            transaction.add_video(self.source,target,conflicts=[target])
        self.assertEqual(target.read_bytes(),b'o'*100)

    def test_ignored_folder_with_nfo_is_only_removed_once(self):
        from javsp.file import scan_movies
        ignored=self.root/'ignored';ignored.mkdir();(ignored/'movie.nfo').write_text('<movie/>')
        config=SimpleNamespace(scanner=SimpleNamespace(ignored_folder_name_pattern=['^ignored$'],input_files=None,skip_nfo_dir=True,filename_extensions=['.mp4'],minimum_size=0,strm_ignore_minimum_size=False,only_match_media_types=False))
        self.source.unlink()
        with patch('javsp.file.Cfg',return_value=config):self.assertEqual(scan_movies(str(self.root)),[])

    def test_uncommitted_artifacts_are_excluded_from_scan_and_sync(self):
        from javsp.file import scan_movies
        from javsp_web.scrape_status import inspect
        from javsp_web.fnos_bridge.runner import collect_nfo_files
        self.source.unlink()
        staged=self.root/'.javsp-txn-abandoned'/'assets';staged.mkdir(parents=True)
        (staged/'TEST-001.mp4').write_bytes(b'partial video');(staged/'movie.nfo').write_text('<movie><title>T</title></movie>')
        config=SimpleNamespace(scanner=SimpleNamespace(ignored_folder_name_pattern=['^unrelated$'],input_files=None,skip_nfo_dir=False,filename_extensions=['.mp4'],minimum_size=0,strm_ignore_minimum_size=False,only_match_media_types=False))
        with patch('javsp.file.Cfg',return_value=config):self.assertEqual(scan_movies(str(self.root)),[])
        self.assertEqual(inspect(self.root)['total'],0)
        self.assertEqual(collect_nfo_files([str(self.root)],['.mp4']),[])


if __name__=='__main__':unittest.main()
