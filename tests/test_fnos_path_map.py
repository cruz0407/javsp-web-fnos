import unittest
from javsp_web.fnos_bridge.trimdb import TrimDB


class PathMapTests(unittest.TestCase):
    def test_longest_mapping_wins(self):
        db=TrimDB('', '', path_map={'/video':'/nas/all','/video/selected':'/nas/special'})
        self.assertEqual(db.to_host_path('/video/selected/a.mp4'), '/nas/special/a.mp4')

    def test_prefix_boundary_and_unmatched_path(self):
        db=TrimDB('', '', path_map={'/video':'/nas/all'})
        self.assertEqual(db.to_host_path('/videos/a.mp4'), '/videos/a.mp4')
        self.assertEqual(db.to_host_path('/video/a.mp4'), '/nas/all/a.mp4')

    def test_local_windows_paths_map_to_nas_posix_paths(self):
        db=TrimDB('', '', path_map={r'C:\media':'/nas/all'})
        self.assertEqual(db.to_host_path(r'C:\media\ABC\a.mp4'), '/nas/all/ABC/a.mp4')
