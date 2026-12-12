"""Poster crop policy: landscape sources are cropped, never rotated."""
from __future__ import annotations

import unittest

from PIL import Image, ImageDraw

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))

from javsp.poster_crop import crop_poster


def source(size, left='red', right='green'):
    image = Image.new('RGB', size, right)
    draw = ImageDraw.Draw(image)
    draw.rectangle((0, 0, size[0] // 2, size[1]), fill=left)
    return image


class PosterCropTests(unittest.TestCase):
    def test_dmm_package_landscape_is_right_aligned_and_not_rotated(self):
        image = source((800, 538))
        poster = crop_poster(image, source='https://pics.dmm.co.jp/digital/video/snos00017/snos00017pl.jpg')
        self.assertEqual(poster.size, (359, 538))
        self.assertGreater(poster.width, 0)
        self.assertLess(poster.width, poster.height)
        self.assertEqual(poster.getpixel((0, 0)), (0, 128, 0))

    def test_wide_javdb_cover_is_cropped_to_2_3_not_rotated(self):
        image = source((800, 438))
        poster = crop_poster(image, source='https://c0.jdbstatic.com/covers/yx/yxd6zX.jpg')
        self.assertEqual(poster.size, (292, 438))
        self.assertGreater(poster.width, 0)
        self.assertLess(poster.width, poster.height)

    def test_portrait_source_is_centred_to_2_3(self):
        image = Image.new('RGB', (438, 800), 'blue')
        draw = ImageDraw.Draw(image)
        draw.rectangle((0, 0, 438, 50), fill='red')
        poster = crop_poster(image)
        self.assertEqual(poster.size, (438, 657))
        self.assertAlmostEqual(poster.width / poster.height, 2 / 3, places=2)
        self.assertNotEqual(poster.getpixel((0, 0)), (255, 0, 0))

    def test_generic_landscape_is_centre_cropped(self):
        image = source((800, 450))
        poster = crop_poster(image, source='https://example.test/cover.jpg')
        self.assertEqual(poster.size, (300, 450))
        self.assertLess(poster.width, poster.height)
