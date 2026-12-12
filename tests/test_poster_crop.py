"""Poster crop uses the project's 378 px poster width and the source height."""
from __future__ import annotations

import unittest

from PIL import Image, ImageDraw

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))

from javsp.poster_crop import POSTER_WIDTH, crop_poster


def source(size, left='red', right='green'):
    image = Image.new('RGB', size, right)
    draw = ImageDraw.Draw(image)
    draw.rectangle((0, 0, size[0] // 2, size[1]), fill=left)
    return image


class PosterCropTests(unittest.TestCase):
    def test_800x538_keeps_full_height_and_378_width(self):
        poster = crop_poster(source((800, 538)))
        self.assertEqual(poster.size, (POSTER_WIDTH, 538))
        self.assertEqual(poster.getpixel((0, 0)), (0, 128, 0))

    def test_800x438_becomes_378x438(self):
        poster = crop_poster(source((800, 438)))
        self.assertEqual(poster.size, (378, 438))
        self.assertEqual(poster.getpixel((0, 0)), (0, 128, 0))

    def test_800x450_becomes_378x450(self):
        self.assertEqual(crop_poster(source((800, 450))).size, (378, 450))

    def test_portrait_source_keeps_actual_height(self):
        image = Image.new('RGB', (438, 800), 'blue')
        draw = ImageDraw.Draw(image)
        draw.rectangle((0, 0, 438, 50), fill='red')
        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 800))

    def test_source_narrower_than_poster_width_is_not_upscaled(self):
        image = source((320, 180))
        poster = crop_poster(image)
        self.assertEqual(poster.size, (320, 180))
