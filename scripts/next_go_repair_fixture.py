"""Generate real synthetic MP4 fixtures for the ctts repair center (item 324).

Two profiles/rational frame rates are generated with ffmpeg, then processed at
the ISO-BMFF box level (never a global byte replace):

* ``good-*``           clean no-edit source with a valid ctts (not at risk);
* ``broken-*``         same samples with the video ``stbl/ctts`` type rewritten
                       to ``free`` (same length): 319 risk + decoded PTS regressions;
* ``reject-edit-*``    broken source keeping a non-zero video edit list whose
                       media_time is NOT on a whole frame boundary (2.5
                       frames), which the repair preflight rejects as
                       EDIT_UNSAFE. A whole-frame edit start is legal for the
                       item 335 edit-skip class and no longer rejected;
* ``nob-*``            no B-frames, missing ctts (risk=false, not repairable).

The muxer's own video edit list (ffmpeg shifts B-frame reorder delay through
elst.media_time) is folded into the ctts offsets for the clean group and a
separate reject group keeps a non-zero edit. The resulting clean/broken clips
are verified for exact stts timing, frame count and decoded PTS behaviour.

Usage:
  python scripts/next_go_repair_fixture.py OUT_DIR [--seconds 40]
  python scripts/next_go_repair_fixture.py OUT_DIR --seed-data-dir DATA_DIR \\
      --media-root MEDIA_ROOT [--seconds 4]

No third-party Python modules are used; ffmpeg/ffprobe must be installed
(override with --ffmpeg/--ffprobe or JAVSP_FFMPEG/JAVSP_FFPROBE).
"""
from __future__ import annotations

import argparse
import json
import os
import shutil
import struct
import subprocess
import sys
import zlib
from datetime import datetime, timedelta
from pathlib import Path

RATES = [
    # (tag, profile, x264_profile, rate num/den, video track timescale)
    ('high-2997', 'High', 'high', 2997, 100, 2997),
    ('main-30000', 'Main', 'main', 30000, 1001, 30000),
]

CONTAINER_BOXES = {b'moov', b'trak', b'mdia', b'minf', b'stbl', b'edts', b'dinf', b'udta'}


class FixtureError(RuntimeError):
    pass


def iter_boxes(data: bytes | bytearray, start: int, end: int):
    off = start
    steps = 0
    while off + 8 <= end:
        steps += 1
        if steps > 100000:
            raise FixtureError('box count limit exceeded')
        size = struct.unpack('>I', data[off:off + 4])[0]
        typ = bytes(data[off + 4:off + 8])
        hdr = 8
        if size == 1:
            if off + 16 > end:
                break
            size = struct.unpack('>Q', data[off + 8:off + 16])[0]
            hdr = 16
        elif size == 0:
            size = end - off
        if size < hdr or off + size > end:
            raise FixtureError(f'invalid box {typ!r} at {off} size {size}')
        yield typ, off, size, hdr
        off += size


def child(data, start, end, typ):
    for found_typ, off, size, hdr in iter_boxes(data, start, end):
        if found_typ == typ:
            return off, size, hdr
    return None


def walk_path(data, start, end, path: tuple[bytes, ...]):
    """Return the (off, size, hdr) box following nested container names."""
    if not path:
        return start
    for typ, off, size, hdr in iter_boxes(data, start, end):
        if typ == path[0]:
            return walk_path(data, off + hdr, off + size, path[1:])
    return None


def parse_video(data: bytes | bytearray) -> dict:
    """Parse the video track's timing boxes from an MP4/MOV byte buffer."""
    moov = child(data, 0, len(data), b'moov')
    if moov is None:
        raise FixtureError('moov box not found')
    moov_off, moov_size, moov_hdr = moov
    mvhd = child(data, moov_off + moov_hdr, moov_off + moov_size, b'mvhd')
    if mvhd is None:
        raise FixtureError('mvhd box not found')
    mvhd_off, mvhd_size, mvhd_hdr = mvhd
    version = data[mvhd_off + mvhd_hdr]
    movie_timescale = struct.unpack('>I', data[mvhd_off + mvhd_hdr + (20 if version == 1 else 12):
                                               mvhd_off + mvhd_hdr + (20 if version == 1 else 12) + 4])[0]

    for box_typ, trak_off, trak_size, trak_hdr in iter_boxes(data, moov_off + moov_hdr, moov_off + moov_size):
        if box_typ != b'trak':
            continue
        mdia = child(data, trak_off + trak_hdr, trak_off + trak_size, b'mdia')
        if mdia is None:
            continue
        mdia_off, mdia_size, mdia_hdr = mdia
        hdlr = child(data, mdia_off + mdia_hdr, mdia_off + mdia_size, b'hdlr')
        if hdlr is None:
            continue
        hdlr_off, hdlr_size, hdlr_hdr = hdlr
        # FullBox: version/flags(4) + pre_defined(4) + handler_type(4)
        handler = bytes(data[hdlr_off + hdlr_hdr + 8: hdlr_off + hdlr_hdr + 12])
        if handler != b'vide':
            continue

        minf = child(data, mdia_off + mdia_hdr, mdia_off + mdia_size, b'minf')
        stbl = child(data, minf[0] + minf[2], minf[0] + minf[1], b'stbl') if minf else None
        if stbl is None:
            continue
        stbl_off, stbl_size, stbl_hdr = stbl

        def stbl_child(name, _off=stbl_off, _hdr=stbl_hdr, _size=stbl_size):
            return child(data, _off + _hdr, _off + _size, name)

        mdhd = child(data, mdia_off + mdia_hdr, mdia_off + mdia_size, b'mdhd')
        if mdhd is None:
            raise FixtureError('mdhd box not found')
        mdhd_ver = data[mdhd[0] + mdhd[2]]
        ts_off = mdhd[0] + mdhd[2] + (20 if mdhd_ver == 1 else 12)
        media_timescale = struct.unpack('>I', data[ts_off:ts_off + 4])[0]
        dur_off = mdhd[0] + mdhd[2] + (24 if mdhd_ver == 1 else 16)
        media_duration = struct.unpack('>I', data[dur_off:dur_off + 4])[0]

        stts = stbl_child(b'stts')
        if stts is None:
            raise FixtureError('stts box not found')
        stts_payload = data[stts[0] + stts[2]:stts[0] + stts[1]]
        stts_count = struct.unpack('>I', stts_payload[4:8])[0]
        stts_entries = []
        for i in range(stts_count):
            count, delta = struct.unpack('>II', stts_payload[8 + i * 8: 16 + i * 8])
            stts_entries.append((count, delta))

        stsz = stbl_child(b'stsz')
        if stsz is None:
            raise FixtureError('stsz box not found')
        stsz_payload = data[stsz[0] + stsz[2]:stsz[0] + stsz[1]]
        sample_size, sample_count = struct.unpack('>II', stsz_payload[4:12])

        ctts = stbl_child(b'ctts')
        ctts_info = None
        if ctts is not None:
            payload = data[ctts[0] + ctts[2]:ctts[0] + ctts[1]]
            version = payload[0]
            count = struct.unpack('>I', payload[4:8])[0]
            ctts_entries = []
            total = 0
            for i in range(count):
                entry_count, offset = struct.unpack('>I' + ('i' if version == 1 else 'I'),
                                                    payload[8 + i * 8: 16 + i * 8])
                ctts_entries.append((entry_count, offset))
                total += entry_count
            ctts_info = {
                'offset': ctts[0], 'size': ctts[1], 'header': ctts[2],
                'version': version, 'count': count, 'entries': ctts_entries,
                'total': total, 'min': min(o for _, o in ctts_entries),
                'max': max(o for _, o in ctts_entries),
            }

        edts = child(data, trak_off + trak_hdr, trak_off + trak_size, b'edts')
        elst_info = None
        if edts is not None:
            elst = child(data, edts[0] + edts[2], edts[0] + edts[1], b'elst')
            if elst is not None:
                payload = data[elst[0] + elst[2]:elst[0] + elst[1]]
                version = payload[0]
                count = struct.unpack('>I', payload[4:8])[0]
                elst_entries = []
                for i in range(count):
                    base = 8 + i * (20 if version == 1 else 12)
                    if version == 1:
                        seg_dur, media_time = struct.unpack('>Qq', payload[base:base + 16])
                        rate = struct.unpack('>I', payload[base + 16:base + 20])[0]
                    else:
                        seg_dur, media_time = struct.unpack('>Ii', payload[base:base + 8])
                        rate = struct.unpack('>I', payload[base + 8:base + 12])[0]
                    elst_entries.append((seg_dur, media_time, rate))
                elst_info = {'offset': elst[0], 'size': elst[1], 'header': elst[2],
                             'version': version, 'entries': elst_entries}

        return {
            'track_off': trak_off, 'track_size': trak_size, 'track_header': trak_hdr,
            'movie_timescale': movie_timescale,
            'media_timescale': media_timescale, 'media_duration': media_duration,
            'mdhd_dur_offset': dur_off,
            'stts': {'offset': stts[0], 'size': stts[1], 'header': stts[2], 'entries': stts_entries,
                     'total_count': sum(c for c, _ in stts_entries),
                     'total_ticks': sum(c * d for c, d in stts_entries)},
            'stsz': {'sample_size': sample_size, 'sample_count': sample_count},
            'ctts': ctts_info, 'elst': elst_info,
        }
    raise FixtureError('video track not found')


def check_stts_rate(stts: dict, timescale: int, num: int, den: int) -> dict:
    """Validate Σcount=N, delta>0 and cumulative prefix within 1 tick of k*T*den/num."""
    entries = stts['entries']
    if not entries:
        raise FixtureError('empty stts table')
    if stts['total_count'] <= 0:
        raise FixtureError('stts sample count is zero')
    q_num = timescale * den
    if q_num % num == 0:
        lo = hi = q_num // num
    else:
        lo = q_num // num
        hi = lo + 1
    prefix = 0
    k = 0
    worst = 0
    for count, delta in entries:
        if delta <= 0:
            raise FixtureError(f'non-positive stts delta {delta}')
        if delta not in (lo, hi):
            raise FixtureError(f'stts delta {delta} is neither {lo} nor {hi} for {num}/{den} at ts={timescale}')
        for _ in range(count):
            prefix += delta
            k += 1
            # |prefix - k*timescale*den/num| <= 1 tick  <=>  |prefix*num - k*T*den| <= num
            diff = abs(prefix * num - k * timescale * den)
            if diff > num:
                raise FixtureError(f'cumulative tick drift {diff/num:.3f} ticks at frame {k}')
            worst = max(worst, diff)
    return {'frames': k, 'ticks': prefix, 'worst_tick_drift_num': worst,
            'delta_lo': lo, 'delta_hi': hi}


def clean_group(data: bytes | bytearray) -> tuple[bytearray, dict]:
    """Fold the muxer's video edit list into ctts offsets; elst becomes identity."""
    out = bytearray(data)
    info = parse_video(out)
    elst = info['elst']
    ctts = info['ctts']
    if ctts is None:
        raise FixtureError('video track has no ctts (B-frame fixture expected)')
    if ctts['total'] != info['stts']['total_count'] or ctts['total'] != info['stsz']['sample_count']:
        raise FixtureError('ctts/stts/stsz sample counts disagree')
    delay = 0
    if elst is not None:
        if elst['version'] != 0 or len(elst['entries']) != 1:
            raise FixtureError('unexpected muxer edit list shape')
        seg_dur, media_time, rate = elst['entries'][0]
        if rate != 0x00010000:
            raise FixtureError('unexpected muxer edit rate')
        delay = media_time
        # Identity edit spanning the full video sample duration in movie ticks.
        video_ticks = info['stts']['total_ticks']
        full_ms = (video_ticks * info['movie_timescale'] + info['media_timescale'] // 2) // info['media_timescale']
        base = elst['offset'] + elst['header']
        struct.pack_into('>I', out, base + 8, full_ms)
        struct.pack_into('>i', out, base + 12, 0)
        struct.pack_into('>I', out, base + 16, 0x00010000)
    elif delay != 0:
        raise FixtureError('unexpected non-zero delay without elst')
    if delay:
        # ctts version 1 carries signed offsets; subtract the reorder delay.
        base = ctts['offset'] + ctts['header']
        out[base] = 1
        for i, (_count, offset) in enumerate(ctts['entries']):
            struct.pack_into('>i', out, base + 12 + i * 8, offset - delay)
    # Full sample duration in mdhd (ffmpeg writes duration including the delay).
    struct.pack_into('>I', out, info['mdhd_dur_offset'], info['stts']['total_ticks'])
    info_after = parse_video(out)
    if info_after['ctts']['total'] != info_after['stts']['total_count']:
        raise FixtureError('ctts count changed after clean transform')
    if info_after['elst'] is not None:
        seg_dur, media_time, rate = info_after['elst']['entries'][0]
        if media_time != 0 or rate != 0x00010000:
            raise FixtureError('edit list was not normalized to identity')
    return out, {'folded_reorder_delay_ticks': delay,
                 'ctts_version': info_after['ctts']['version'],
                 'ctts_min': info_after['ctts']['min'], 'ctts_max': info_after['ctts']['max'],
                 'ctts_has_nonzero': any(o != 0 for _, o in info_after['ctts']['entries']),
                 'video_timescale': info_after['media_timescale'],
                 'video_ticks': info_after['stts']['total_ticks']}


def make_broken(good: bytearray) -> bytearray:
    out = bytearray(good)
    info = parse_video(out)
    ctts = info['ctts']
    if ctts is None:
        raise FixtureError('no ctts to rewrite')
    base = ctts['offset']
    if out[base + 4:base + 8] != b'ctts':
        raise FixtureError('ctts type mismatch')
    out[base + 4:base + 8] = b'free'
    return out


def make_edit_reject(broken: bytearray) -> bytearray:
    """Set the video edit start to 2.5 frames (off the frame boundary).

    A whole-frame edit start (2 frames) is a legal single-segment rate-1 edit
    that the item 335 repair supports; an off-boundary offset such as 2.5
    frames stays EDIT_UNSAFE.
    """
    out = bytearray(broken)
    info = parse_video(out)
    elst = info['elst']
    if elst is None or not elst['entries']:
        raise FixtureError('cannot build reject-edit fixture without a video edit list')
    delta = info['stts']['entries'][0][1]
    base = elst['offset'] + elst['header']
    struct.pack_into('>i', out, base + 12, 2 * delta + delta // 2)
    return out


def run_ffmpeg(ffmpeg: str, rate_num: int, rate_den: int, x264_profile: str,
               timescale: int, seconds: float, dest: Path, extra: list[str] | None = None,
               with_audio: bool = True, bframes: int = 3) -> None:
    cmd = [ffmpeg, '-nostdin', '-n', '-v', 'error',
           '-f', 'lavfi', '-i', f'testsrc2=size=640x360:rate={rate_num}/{rate_den}']
    if with_audio:
        cmd += ['-f', 'lavfi', '-i', 'sine=frequency=440:sample_rate=48000']
    cmd += ['-t', str(seconds), '-c:v', 'libx264', '-profile:v', x264_profile,
            '-pix_fmt', 'yuv420p', '-bf', str(bframes), '-g', '60',
            '-video_track_timescale', str(timescale)]
    if with_audio:
        cmd += ['-c:a', 'aac']
    cmd += ['-movflags', '+faststart']
    if extra:
        cmd += extra
    tmp = dest.with_suffix(dest.suffix + '.tmp')
    cmd += ['-f', 'mp4', str(tmp)]
    # ffmpeg refuses existing outputs with -n; temp file is removed first.
    if tmp.exists():
        tmp.unlink()
    proc = subprocess.run(cmd, capture_output=True, text=True)
    if proc.returncode != 0:
        raise FixtureError(f'ffmpeg failed ({proc.returncode}): {proc.stderr[-800:]}')
    os.replace(tmp, dest)


def probe_frames(ffprobe: str, path: Path) -> list[tuple[str, str]]:
    cmd = [ffprobe, '-v', 'error', '-threads', '1', '-select_streams', 'v:0',
           '-show_frames', '-show_entries', 'frame=pts,pict_type',
           '-of', 'compact=p=0:nk=0', str(path)]
    proc = subprocess.run(cmd, capture_output=True, text=True)
    if proc.returncode != 0:
        raise FixtureError(f'ffprobe failed for {path.name}: {proc.stderr[-500:]}')
    frames = []
    for line in proc.stdout.splitlines():
        fields = dict(part.split('=', 1) for part in line.split('|') if '=' in part)
        if 'pts' in fields:
            frames.append((fields['pts'], fields.get('pict_type', '')))
    return frames


def regressions(frames: list[tuple[str, str]]) -> int:
    prev = None
    count = 0
    for pts, _ in frames:
        try:
            value = int(pts)
        except ValueError:
            continue
        if prev is not None and value <= prev:
            count += 1
        prev = value
    return count


def build_clips(ffmpeg: str, ffprobe: str, out_dir: Path, seconds: float) -> dict:
    out_dir.mkdir(parents=True, exist_ok=True)
    manifest: dict = {'generated_at': datetime.now().astimezone().isoformat(timespec='seconds'),
                      'seconds': seconds, 'rates': {}, 'files': {}}
    for tag, profile, x264_profile, num, den, timescale in RATES:
        good_path = out_dir / f'good-{tag}.mp4'
        broken_path = out_dir / f'broken-{tag}.mp4'
        reject_path = out_dir / f'reject-edit-{tag}.mp4'
        nob_path = out_dir / f'nob-{tag}.mp4'
        run_ffmpeg(ffmpeg, num, den, x264_profile, timescale, seconds, good_path)
        raw = good_path.read_bytes()
        info = parse_video(raw)
        timing = check_stts_rate(info['stts'], info['media_timescale'], num, den)
        if info['stts']['total_count'] != info['stsz']['sample_count']:
            raise FixtureError(f'{tag}: stts/stsz sample count mismatch')
        clean, clean_info = clean_group(raw)
        clean_path = good_path.with_suffix('.tmp.mp4')
        clean_path.write_bytes(clean)
        os.replace(clean_path, good_path)
        broken = make_broken(clean)
        broken_path.write_bytes(broken)
        reject_path.write_bytes(make_edit_reject(broken))
        run_ffmpeg(ffmpeg, num, den, x264_profile, timescale, seconds, nob_path, bframes=0)

        good_frames = probe_frames(ffprobe, good_path)
        broken_frames = probe_frames(ffprobe, broken_path)
        nob_frames = probe_frames(ffprobe, nob_path)
        if len(good_frames) != timing['frames'] or len(broken_frames) != timing['frames']:
            raise FixtureError(f'{tag}: decoded frame count differs from stts count {timing["frames"]}')
        good_reg = regressions(good_frames)
        broken_reg = regressions(broken_frames)
        if good_reg != 0:
            raise FixtureError(f'{tag}: clean good fixture has {good_reg} PTS regressions')
        if broken_reg == 0:
            raise FixtureError(f'{tag}: broken fixture shows no decoded PTS regression')
        if any(pict == 'B' for _, pict in good_frames) is False:
            raise FixtureError(f'{tag}: fixture has no B frames')
        manifest['rates'][tag] = {
            'profile': profile, 'rate': f'{num}/{den}', 'num': num, 'den': den,
            'timescale': timescale, 'frames': timing['frames'],
            'ticks': timing['ticks'], 'delta_lo': timing['delta_lo'], 'delta_hi': timing['delta_hi'],
            'good_pts_regressions': good_reg, 'broken_pts_regressions': broken_reg,
            'broken_has_b_frames': any(pict == 'B' for _, pict in broken_frames),
            'nob_frames': len(nob_frames),
            **clean_info,
        }
        manifest['files'][tag] = {
            'good': good_path.name, 'broken': broken_path.name,
            'reject_edit': reject_path.name, 'nob': nob_path.name,
        }
        print(f'fixture {tag}: rate={num}/{den} ts={timescale} frames={timing["frames"]} '
              f'broken_regressions={broken_reg} ctts_delay_folded={clean_info["folded_reorder_delay_ticks"]}')
    (out_dir / 'manifest.json').write_text(json.dumps(manifest, ensure_ascii=False, indent=2), encoding='utf-8')
    return manifest


# ---------------------------------------------------------------------------
# Browser / integration data-dir seeding (neutral synthetic films under a
# temporary media root; the repair root is exactly that directory).
# ---------------------------------------------------------------------------

def png(width: int, height: int, top: tuple[int, int, int]) -> bytes:
    def chunk(kind: bytes, payload: bytes) -> bytes:
        return struct.pack('>I', len(payload)) + kind + payload + struct.pack('>I', zlib.crc32(kind + payload) & 0xffffffff)

    rows = bytearray()
    for y in range(height):
        ratio = y / max(height - 1, 1)
        color = bytes(round(top[i] * (1 - ratio) + 0x10 * ratio) for i in range(3))
        rows.append(0)
        rows.extend(color * width)
    header = struct.pack('>IIBBBBB', width, height, 8, 2, 0, 0, 0)
    return b'\x89PNG\r\n\x1a\n' + chunk(b'IHDR', header) + chunk(b'IDAT', zlib.compress(bytes(rows), 6)) + chunk(b'IEND', b'')


def progress_event(stage: str, **fields) -> str:
    return 'JAVSP_PROGRESS ' + json.dumps({'stage': stage, **fields}, ensure_ascii=False)


def seed_data_dir(ffmpeg: str, ffprobe: str, data_dir: Path, media_root: Path, seconds: float) -> None:
    data_dir.mkdir(parents=True, exist_ok=True)
    media_root.mkdir(parents=True, exist_ok=True)
    clips = build_clips(ffmpeg, ffprobe, media_root.parent / 'repair-fixture-clips', seconds)
    clips_dir = media_root.parent / 'repair-fixture-clips'
    specs = [
        # (film_id, title, dvdid, source clip key/variant, color)
        ('repair-risky-high', '海岸待修片', 'DEMO-701', 'broken-high-2997', (0x19, 0x1b, 0x3f)),
        ('repair-risky-main', '远山待修片', 'DEMO-702', 'broken-main-30000', (0x0b, 0x3a, 0x40)),
        ('repair-safe', '星河正常片', 'DEMO-703', 'good-high-2997', (0x24, 0x31, 0x59)),
        ('repair-nob', '晨雾仅缺时间戳', 'DEMO-704', 'nob-high-2997', (0x42, 0x2e, 0x4f)),
        ('repair-failure', '林间待修片', 'DEMO-707', 'broken-main-30000', (0x1d, 0x3a, 0x2b)),
    ]
    base = datetime.fromisoformat('2026-12-20T09:00:00+08:00')
    records = []
    for index, (film_id, title, dvdid, clip, top) in enumerate(specs):
        folder = media_root / dvdid
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / f'{dvdid}.mp4'
        shutil.copyfile(clips_dir / f'{clip}.mp4', video)
        poster = folder / 'poster.jpg'
        fanart = folder / 'fanart.jpg'
        poster.write_bytes(png(210, 300, top))
        fanart.write_bytes(png(480, 270, top))
        metadata = {'dvdid': dvdid, 'title': title, 'actress': ['演示演员'],
                    'producer': '演示片商', 'publish_date': '2026-12-01', 'duration': 90 + index * 10}
        logs = [
            progress_event('metadata', **metadata),
            progress_event('output', save_dir=str(folder), poster_file=str(poster), fanart_file=str(fanart)),
            progress_event('images', kind='cover', status='completed', done=1, total=1),
        ]
        stamp = (base + timedelta(days=index)).isoformat()
        records.append({
            'id': film_id, 'task_type': 'scrape', 'status': 'succeeded', 'source': 'manual',
            'name': title, 'title': title, 'file_name': video.name,
            'input_directory': str(video), 'input_files': [str(video)],
            'preset_id': 'default', 'preset_name': '默认配置',
            'created_at': stamp, 'finished_at': stamp, 'cover_count': 1, 'fanart_count': 1,
            'file_organizer': {'organized_files': [str(video)], 'generated_files': [str(poster), str(fanart)]},
            'progress': {'metadata': metadata, 'output': {'save_dir': str(folder)},
                         'images': {'cover_status': 'completed'}},
            'log_tail': logs,
        })

    # Unsupported container and missing path entries (skipped / missing).
    mkv = media_root / 'DEMO-705' / 'DEMO-705.mkv'
    mkv.parent.mkdir(parents=True, exist_ok=True)
    mkv.write_bytes(b'not an mp4 fixture')
    missing = media_root / 'DEMO-706' / 'DEMO-706.mp4'
    for film_id, title, dvdid, video, metadata_extra in [
        ('repair-mkv', '秋日其他容器', 'DEMO-705', mkv, {}),
        ('repair-missing', '无人电台（路径缺失）', 'DEMO-706', missing, {'missing': True}),
    ]:
        metadata = {'dvdid': dvdid, 'title': title, **metadata_extra}
        stamp = (base + timedelta(days=len(records))).isoformat()
        records.append({
            'id': film_id, 'task_type': 'scrape', 'status': 'succeeded', 'source': 'manual',
            'name': title, 'title': title, 'file_name': video.name,
            'input_directory': str(video), 'input_files': [str(video)],
            'preset_id': 'default', 'preset_name': '默认配置',
            'created_at': stamp, 'finished_at': stamp, 'cover_count': 0, 'fanart_count': 0,
            'file_organizer': {'organized_files': [str(video)], 'generated_files': []},
            'progress': {'metadata': metadata, 'output': {'save_dir': str(video.parent)}},
            'log_tail': [progress_event('metadata', **metadata)],
        })
    (data_dir / 'tasks.json').write_text(json.dumps(records, ensure_ascii=False, indent=2), encoding='utf-8')
    (media_root.parent / 'repair-fixture-manifest.json').write_text(
        json.dumps(clips, ensure_ascii=False, indent=2), encoding='utf-8')
    print(f'repair browser fixture: data={data_dir} media_root={media_root}')


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('out_dir', nargs='?', default='repair-fixtures')
    parser.add_argument('--seconds', type=float, default=40.0)
    parser.add_argument('--ffmpeg', default=os.environ.get('JAVSP_FFMPEG') or shutil.which('ffmpeg') or 'ffmpeg')
    parser.add_argument('--ffprobe', default=os.environ.get('JAVSP_FFPROBE') or shutil.which('ffprobe') or 'ffprobe')
    parser.add_argument('--seed-data-dir', default='')
    parser.add_argument('--media-root', default='')
    parser.add_argument('--browser-seconds', type=float, default=3.0)
    args = parser.parse_args()

    if not args.seed_data_dir or not args.media_root:
        manifest = build_clips(args.ffmpeg, args.ffprobe, Path(args.out_dir).resolve(), args.seconds)
        print(f'repair fixtures written: {Path(args.out_dir).resolve()} ({len(manifest["rates"])} rate groups)')
        return 0
    seed_data_dir(args.ffmpeg, args.ffprobe, Path(args.seed_data_dir).resolve(),
                  Path(args.media_root).resolve(), args.browser_seconds)
    return 0


if __name__ == '__main__':
    try:
        raise SystemExit(main())
    except FixtureError as error:
        print(f'next_go_repair_fixture.py: {error}', file=sys.stderr)
        raise SystemExit(1) from None
