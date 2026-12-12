"""Poster size: project standard 378 width with the actual main-image height."""
from __future__ import annotations

import unittest

from PIL import Image

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))

from javsp.poster_crop import POSTER_WIDTH, crop_poster, poster_policy, poster_size


class PosterCropTests(unittest.TestCase):
    def test_project_width_is_378_and_height_follows_the_main_image(self):
        self.assertEqual(POSTER_WIDTH, 378)
        self.assertEqual(poster_policy()['kind'], 'fixed_width')
        self.assertEqual(poster_size(800, 438), (378, 438))
        self.assertEqual(poster_size(800, 538), (378, 538))
        self.assertEqual(poster_size(1280, 720), (378, 720))
        self.assertEqual(poster_size(438, 800), (378, 800))
        self.assertEqual(poster_size(320, 180), (320, 180))

    def test_crop_is_right_aligned_and_never_resized(self):
        image = Image.new('RGB', (800, 438), 'green')
        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 438))
        self.assertEqual(crop_poster(Image.new('RGB', (320, 180))).size, (320, 180))
