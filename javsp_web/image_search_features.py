"""Bounded Pillow decoding and offline near-duplicate features."""
from contextlib import contextmanager
from dataclasses import dataclass
import hashlib
from io import BytesIO
import math

from PIL import Image, ImageOps

MAX_UPLOAD = 8 * 1024 * 1024
MAX_PIXELS = 16_000_000
MIME_FORMAT = {'image/jpeg': 'JPEG', 'image/png': 'PNG', 'image/webp': 'WEBP'}
MODEL = {'id': 'pixel-hash-v1', 'weights_required': False, 'semantic': False}


class InvalidImage(ValueError):
    pass


class UnsupportedImage(InvalidImage):
    pass


@contextmanager
def open_image(content, mime=None):
    try:
        with Image.open(BytesIO(content), formats=list(MIME_FORMAT.values())) as image:
            if mime is not None and image.format != MIME_FORMAT.get(mime):
                raise UnsupportedImage('图片内容与声明的格式不一致')
            if min(image.size) < 8 or image.width * image.height > MAX_PIXELS or getattr(image, 'n_frames', 1) != 1:
                raise InvalidImage('请使用单帧图片，边长至少 8 像素且总像素不超过 1600 万')
            image.draft('RGB', (640, 640))
            ImageOps.exif_transpose(image, in_place=True)
            image.thumbnail((640, 640), Image.Resampling.LANCZOS)
            if image.mode in ('RGBA', 'LA') or 'transparency' in image.info:
                rgba = image.convert('RGBA')
                background = Image.new('RGB', image.size, 'white')
                background.paste(rgba, mask=rgba.getchannel('A'))
                yield background
            else:
                yield image if image.mode == 'RGB' else image.convert('RGB')
    except (OSError, SyntaxError, Image.DecompressionBombError, OverflowError) as exc:
        raise InvalidImage('图片无法解码，请使用有效的 JPEG、PNG 或 WebP 图片') from exc


def difference_hash(values, vertical=False):
    bits = 0
    step = 9 if vertical else 1
    for row in range(8):
        for column in range(8):
            offset = row * 9 + column
            bits = (bits << 1) | (values[offset] > values[offset + step])
    return bits.to_bytes(8, 'big')


@dataclass(frozen=True, slots=True)
class Features:
    digest: bytes
    ratio: float
    gradient: bytes
    colors: bytes

    @classmethod
    def extract(cls, content, mime=None):
        with open_image(content, mime) as image:
            gray = image.resize((9, 9), Image.Resampling.LANCZOS).convert('L').tobytes()
            colors = image.resize((6, 6), Image.Resampling.LANCZOS).convert('YCbCr').tobytes()
            return cls(hashlib.sha256(content).digest(), math.log(image.width / image.height),
                       difference_hash(gray) + difference_hash(gray, vertical=True), colors)

    def score(self, digest, ratio, gradient, colors):
        if self.digest == digest:
            return 1.0
        if abs(self.ratio - ratio) > .14:
            return 0.0
        distance = (int.from_bytes(self.gradient) ^ int.from_bytes(gradient)).bit_count()
        if distance > 32:
            return 0.0
        color_error = sum(abs(left - right) for left, right in zip(self.colors, colors)) / len(self.colors)
        # A nearly flat image has no reliable structure for near-duplicate matching.
        luminance = self.colors[::3]
        if color_error > 14 or max(luminance) - min(luminance) < 24:
            return 0.0
        return round(min(.999, 1 - .40 * distance / 128 - .60 * color_error / 85), 4)
