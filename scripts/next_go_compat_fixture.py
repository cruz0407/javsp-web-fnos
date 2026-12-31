"""Seed a minimal Go-stack fixture with neutral synthetic MP4/MOV files for
the direct-play compatibility (missing ctts + B frames) browser/handler tests.

Usage: python scripts/next_go_compat_fixture.py <data-dir>
No javsp_web import, no external encoder: the tiny MP4/MOV fixtures are built
from ISO BMFF boxes and H.264/HEVC parameter sets in-process.
"""
from __future__ import annotations

import json
import struct
import sys
import zlib
from datetime import datetime, timedelta
from pathlib import Path


class Bits:
    def __init__(self):
        self.bits = []

    def bit(self, value):
        self.bits.append(value & 1)

    def bits_n(self, value, count):
        for i in range(count - 1, -1, -1):
            self.bit((value >> i) & 1)

    def ue(self, value):
        code = value + 1
        length = code.bit_length()
        for _ in range(length - 1):
            self.bit(0)
        self.bits_n(code, length)

    def finish(self):
        self.bit(1)
        while len(self.bits) % 8:
            self.bit(0)
        out = bytearray(len(self.bits) // 8)
        for i, b in enumerate(self.bits):
            if b:
                out[i // 8] |= 1 << (7 - (i % 8))
        return bytes(out)


def escape_rbsp(data):
    out = bytearray()
    zeros = 0
    for b in data:
        if zeros >= 2 and b <= 3:
            out.append(3)
            zeros = 0
        out.append(b)
        zeros = zeros + 1 if b == 0 else 0
    return bytes(out)


def box(typ, *parts):
    payload = b''.join(parts)
    return struct.pack('>I4s', 8 + len(payload), typ.encode('ascii')) + payload


def u32(value):
    return struct.pack('>I', value)


def full(version=0, flags=0):
    return bytes((version, (flags >> 16) & 0xff, (flags >> 8) & 0xff, flags & 0xff))


def h264_sps(max_reorder, profile=100, constraints=0):
    w = Bits()
    w.bits_n(profile, 8)
    w.bits_n(constraints, 8)
    w.bits_n(40, 8)
    w.ue(0)
    if profile in (100, 110, 122, 244):
        w.ue(1)
        w.ue(0)
        w.ue(0)
        w.bit(0)
        w.bit(0)
    w.ue(0)
    w.ue(0)
    w.ue(0)
    w.ue(1)
    w.bit(0)
    w.ue(19)
    w.ue(14)
    w.bit(1)
    w.bit(1)
    w.bit(0)
    if profile == 66 and constraints == 0x40:
        w.bit(0)
    else:
        w.bit(1)  # vui
        for _ in range(8):
            w.bit(0)
        w.bit(1)  # bitstream_restriction_flag
        w.bit(1)
        for _ in range(4):
            w.ue(0)
        w.ue(max_reorder)
        w.ue(max_reorder + 1)
    return b'\x67' + escape_rbsp(w.finish())


def h264_slice(slice_type, idr=False):
    w = Bits()
    w.ue(0)
    w.ue(slice_type)
    return bytes((0x65 if idr else 0x41,)) + escape_rbsp(w.finish())


def hevc_sps(max_reorder):
    w = Bits()
    w.bits_n(0, 4)
    w.bits_n(0, 3)
    w.bit(1)
    w.bits_n(0, 8)
    w.bits_n(0, 32)
    w.bits_n(0, 48)
    w.bits_n(120, 8)
    w.ue(0)
    w.ue(1)
    w.ue(160)
    w.ue(120)
    w.bit(0)
    w.ue(0)
    w.ue(0)
    w.ue(0)
    w.bit(1)
    w.ue(4)
    w.ue(max_reorder)
    w.ue(0)
    return b'\x42\x01' + escape_rbsp(w.finish())


def hevc_slice(slice_type):
    w = Bits()
    w.bit(1)
    w.ue(0)
    w.ue(slice_type)
    return b'\x02\x01' + escape_rbsp(w.finish())


def synthetic_mp4(codec='h264', max_reorder=2, with_ctts=False, slices=(2, 0, 1, 0)):
    """Build a tiny valid-enough MP4 fixture. slice types: 2=I, 0=P, 1=B."""
    nals = []
    for index, slice_type in enumerate(slices):
        if codec == 'hevc':
            nals.append(hevc_slice(slice_type))
        else:
            nals.append(h264_slice(slice_type, idr=(slice_type == 2 and index == 0)))
    samples = []
    sizes = []
    for nal in nals:
        sample = u32(len(nal)) + nal
        samples.append(sample)
        sizes.append(len(sample))
    mdat_payload = b''.join(samples)
    ftyp = box('ftyp', b'isom', u32(0x200), b'isomiso2mp41')
    mdat = box('mdat', mdat_payload)
    chunk_offset = len(ftyp) + 8
    if codec == 'hevc':
        sps = hevc_sps(max_reorder)
        hvcc = bytearray(23)
        hvcc[0] = 1
        hvcc[21] = 0x03  # 4-byte NAL lengths
        hvcc[22] = 1
        hvcc += bytes((0xa1, 0, 1)) + struct.pack('>H', len(sps)) + sps
        config = box('hvcC', bytes(hvcc))
        fourcc = 'hev1'
    else:
        sps = h264_sps(max_reorder)
        avcc = bytes((1, 100, 0, 40, 0xff, 0xe1)) + struct.pack('>H', len(sps)) + sps
        config = box('avcC', avcc)
        fourcc = 'avc1'
    visual = bytearray(78)
    visual[7] = 1
    struct.pack_into('>HH', visual, 24, 160, 120)
    entry = box(fourcc, bytes(visual) + config)
    stsd = box('stsd', full(), u32(1), entry)
    stts = box('stts', full(), u32(1), u32(len(slices)), u32(1000))
    stsc = box('stsc', full(), u32(1), u32(1), u32(len(slices)), u32(1))
    stsz = box('stsz', full(), u32(0), u32(len(slices)), *[u32(size) for size in sizes])
    stco = box('stco', full(), u32(1), u32(chunk_offset))
    stbl_parts = [stsd, stts]
    if with_ctts:
        stbl_parts.append(box('ctts', full(), u32(1), u32(len(slices)), u32(0)))
    stbl_parts += [stsc, stsz, stco]
    stbl = box('stbl', *stbl_parts)
    minf = box('minf', stbl)
    hdlr = box('hdlr', full(), u32(0), b'vide', bytes(12), b'\x00')
    mdia = box('mdia', hdlr, minf)
    moov = box('moov', box('trak', mdia))
    return ftyp + mdat + moov


def png(width, height, top, bottom):
    """Tiny neutral gradient PNG without third-party imaging libraries."""
    def chunk(kind, payload):
        return struct.pack('>I', len(payload)) + kind + payload + struct.pack('>I', zlib.crc32(kind + payload) & 0xffffffff)

    rows = bytearray()
    for y in range(height):
        ratio = y / max(height - 1, 1)
        color = bytes(round(top[i] * (1 - ratio) + bottom[i] * ratio) for i in range(3))
        rows.append(0)
        rows.extend(color * width)
    header = struct.pack('>IIBBBBB', width, height, 8, 2, 0, 0, 0)
    return b'\x89PNG\r\n\x1a\n' + chunk(b'IHDR', header) + chunk(b'IDAT', zlib.compress(bytes(rows), 6)) + chunk(b'IEND', b'')


def progress_event(stage, **fields):
    return 'JAVSP_PROGRESS ' + json.dumps({'stage': stage, **fields}, ensure_ascii=False)


def main() -> int:
    data = Path(sys.argv[1] if len(sys.argv) > 1 else 'data').resolve()
    media = data / 'media'
    media.mkdir(parents=True, exist_ok=True)

    fixtures = [
        # (id, title, dvdid, filename, bytes, accent)
        ('compat-risky-h264', '海岸风险片', 'DEMO-501', 'DEMO-501.mp4',
         synthetic_mp4('h264', 2, False), (0x19, 0x1b, 0x3f)),
        ('compat-risky-hevc', '远山风险片', 'DEMO-502', 'DEMO-502.mov',
         synthetic_mp4('hevc', 2, False), (0x0b, 0x3a, 0x40)),
        ('compat-missing-only', '晨雾仅缺时间戳', 'DEMO-503', 'DEMO-503.mp4',
         synthetic_mp4('h264', 0, False, (2, 0, 0, 0)), (0x42, 0x2e, 0x4f)),
        ('compat-safe', '星河正常片', 'DEMO-504', 'DEMO-504.mp4',
         synthetic_mp4('h264', 2, True), (0x24, 0x31, 0x59)),
        ('compat-mkv', '秋日其他容器', 'DEMO-505', 'DEMO-505.mkv', b'not an mp4 fixture', (0x38, 0x24, 0x49)),
    ]
    base = datetime.fromisoformat('2026-12-20T09:00:00+08:00')
    records = []
    for index, (film_id, title, dvdid, filename, content, top) in enumerate(fixtures):
        folder = media / dvdid
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / filename
        video.write_bytes(content)
        poster = folder / 'poster.jpg'
        fanart = folder / 'fanart.jpg'
        poster.write_bytes(png(210, 300, top, (0x0b, 0x0f, 0x1a)))
        fanart.write_bytes(png(480, 270, top, (0x0b, 0x0f, 0x1a)))
        metadata = {'dvdid': dvdid, 'title': title, 'actress': ['演示演员'], 'producer': '演示片商',
                    'publish_date': '2026-12-01', 'duration': 90 + index * 10}
        logs = [
            progress_event('metadata', **metadata),
            progress_event('output', save_dir=str(folder), poster_file=str(poster), fanart_file=str(fanart)),
            progress_event('images', kind='cover', status='completed', done=1, total=1),
        ]
        stamp = (base + timedelta(days=index)).isoformat()
        records.append({
            'id': film_id, 'task_type': 'scrape', 'status': 'succeeded', 'source': 'manual',
            'name': title, 'title': title, 'file_name': filename, 'input_directory': str(video),
            'input_files': [str(video)], 'preset_id': 'default', 'preset_name': '默认配置',
            'created_at': stamp, 'finished_at': stamp, 'cover_count': 1, 'fanart_count': 1,
            'file_organizer': {'organized_files': [str(video)], 'generated_files': [str(poster), str(fanart)]},
            'progress': {'metadata': metadata, 'output': {'save_dir': str(folder)},
                         'images': {'cover_status': 'completed'}},
            'log_tail': logs,
        })
    # One catalog entry whose video path no longer exists: it must be counted
    # as skipped/missing and never marked risky.
    missing_video = media / 'DEMO-506' / 'DEMO-506.mp4'
    missing_meta = {'dvdid': 'DEMO-506', 'title': '无人电台（路径缺失）'}
    stamp = (base + timedelta(days=len(fixtures))).isoformat()
    records.append({
        'id': 'compat-missing-path', 'task_type': 'scrape', 'status': 'succeeded', 'source': 'manual',
        'name': missing_meta['title'], 'title': missing_meta['title'], 'file_name': missing_video.name,
        'input_directory': str(missing_video), 'input_files': [str(missing_video)],
        'preset_id': 'default', 'preset_name': '默认配置',
        'created_at': stamp, 'finished_at': stamp, 'cover_count': 0, 'fanart_count': 0,
        'file_organizer': {'organized_files': [str(missing_video)], 'generated_files': []},
        'progress': {'metadata': missing_meta, 'output': {'save_dir': str(missing_video.parent)}},
        'log_tail': [progress_event('metadata', **missing_meta)],
    })
    (data / 'tasks.json').write_text(json.dumps(records, ensure_ascii=False, indent=2), encoding='utf-8')
    print(f'Go compatibility fixture: {data}')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
