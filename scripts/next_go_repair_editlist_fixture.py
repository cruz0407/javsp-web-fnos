"""Generate real synthetic MP4 fixtures for the edit-list / near-CFR repair
classes (item 335).

The two legal classes found in the real library are reproduced at the real
container level with neutral ffmpeg output (testsrc2 + sine, no real media):

* ``skip2-broken-high.mp4``   video ``mdhd`` timescale 11988, ``stts`` single
                              entry delta 400 (= 2997/100), ``elst`` single
                              segment rate 1 with ``media_time`` 800 (= 2
                              frames) and the presentation segment duration,
                              ``ctts`` removed (renamed to ``free``) so the 319
                              detector still reports the direct-play risk.
* ``nearcfr-broken-main.mp4`` video timescale 1200000, ``stts`` deltas only
                              40040/40041 (mean 40040.4 ticks = 33.367 ms =
                              29.96973057 fps), ``elst`` media_time 40039 (~1
                              frame) and presentation segment duration, no
                              ``ctts``.
* reject fixtures (must stay rejected): a real VFR sample table (frame
  drops), a 25 fps table outside the supported rate domain, and video edit
  lists with rate != 1, negative media_time, a segment matching neither the
  full nor the presentation duration, and a media_time past the last frame.

Every file is produced by ffmpeg (H.264 High/Main + AAC-LC, B-frames,
``+faststart``) and then patched at the ISO-BMFF box level only (no byte
replacements of payload). Pass ``--source-data-dir`` to use a real short clip
instead of testsrc2 (optional, never required).

Usage:
  python scripts/next_go_repair_editlist_fixture.py OUT_DIR [--seconds 6]
"""

from __future__ import annotations

import argparse
import json
import os
import struct
import subprocess
import sys
from datetime import datetime
from pathlib import Path

RATE_HIGH = (2997, 100)
RATE_NEAR = (1000000, 33367)  # 33.367 ms per frame = 29.96973057 fps
MEAN_TICKS_NEAR = 400404  # 40040.4 ticks per frame, numerator over 10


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


def child(data: bytes | bytearray, start: int, end: int, typ: bytes):
    for found_typ, off, size, hdr in iter_boxes(data, start, end):
        if found_typ == typ:
            return off, size, hdr
    return None


def parse_video(data: bytes | bytearray) -> dict:
    moov = child(data, 0, len(data), b'moov')
    if moov is None:
        raise FixtureError('moov box not found')
    moov_off, moov_size, moov_hdr = moov
    mvhd = child(data, moov_off + moov_hdr, moov_off + moov_size, b'mvhd')
    if mvhd is None:
        raise FixtureError('mvhd box not found')
    mvhd_off, mvhd_size, mvhd_hdr = mvhd
    version = data[mvhd_off + mvhd_hdr]
    ts_off = mvhd_off + mvhd_hdr + (20 if version == 1 else 12)
    movie_timescale = struct.unpack('>I', data[ts_off:ts_off + 4])[0]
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
        if bytes(data[hdlr_off + hdlr_hdr + 8: hdlr_off + hdlr_hdr + 12]) != b'vide':
            continue
        mdhd = child(data, mdia_off + mdia_hdr, mdia_off + mdia_size, b'mdhd')
        if mdhd is None:
            raise FixtureError('mdhd box not found')
        mdhd_ver = data[mdhd[0] + mdhd[2]]
        media_ts_off = mdhd[0] + mdhd[2] + (20 if mdhd_ver == 1 else 12)
        media_timescale = struct.unpack('>I', data[media_ts_off:media_ts_off + 4])[0]
        minf = child(data, mdia_off + mdia_hdr, mdia_off + mdia_size, b'minf')
        stbl = child(data, minf[0] + minf[2], minf[0] + minf[1], b'stbl') if minf else None
        if stbl is None:
            continue
        stbl_off, stbl_size, stbl_hdr = stbl

        def stbl_child(name, _off=stbl_off, _hdr=stbl_hdr, _size=stbl_size):
            return child(data, _off + _hdr, _off + _size, name)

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
        sample_count = struct.unpack('>I', stsz_payload[8:12])[0]
        ctts = stbl_child(b'ctts')
        edts = child(data, trak_off + trak_hdr, trak_off + trak_size, b'edts')
        elst_info = None
        if edts is not None:
            elst = child(data, edts[0] + edts[2], edts[0] + edts[1], b'elst')
            if elst is not None:
                payload = data[elst[0] + elst[2]:elst[0] + elst[1]]
                elst_ver = payload[0]
                elst_count = struct.unpack('>I', payload[4:8])[0]
                entries = []
                for i in range(elst_count):
                    base = 8 + i * (20 if elst_ver == 1 else 12)
                    if elst_ver == 1:
                        seg_dur, media_time = struct.unpack('>Qq', payload[base:base + 16])
                        rate = struct.unpack('>I', payload[base + 16:base + 20])[0]
                    else:
                        seg_dur, media_time = struct.unpack('>Ii', payload[base:base + 8])
                        rate = struct.unpack('>I', payload[base + 8:base + 12])[0]
                    entries.append((seg_dur, media_time, rate))
                elst_info = {'offset': elst[0], 'size': elst[1], 'header': elst[2],
                             'version': elst_ver, 'entries': entries}
        return {
            'movie_timescale': movie_timescale,
            'media_timescale': media_timescale,
            'stts': {'entries': stts_entries,
                     'total_count': sum(c for c, _ in stts_entries),
                     'total_ticks': sum(c * d for c, d in stts_entries)},
            'sample_count': sample_count,
            'ctts': None if ctts is None else {'offset': ctts[0], 'size': ctts[1], 'header': ctts[2]},
            'elst': elst_info,
        }
    raise FixtureError('video track not found')


def check_stts_near_cfr(info: dict, rate_num: int, rate_den: int, want_rate_derived: bool) -> dict:
    """Validate Σcount=N, delta>0 and cumulative prefix within 1 tick of k*mean."""
    stts = info['stts']
    entries = stts['entries']
    if not entries or stts['total_count'] <= 0:
        raise FixtureError('empty stts table')
    frames = stts['total_count']
    ticks = stts['total_ticks']
    deltas = sorted({d for c, d in entries if c > 0})
    if deltas[0] <= 0:
        raise FixtureError('non-positive stts delta')
    if deltas[-1] - deltas[0] > 1:
        raise FixtureError(f'stts deltas not adjacent: {deltas}')
    prefix = 0
    k = 0
    worst = 0.0
    # |prefix - k*ticks/frames| <= 1 tick
    for count, delta in entries:
        for _ in range(count):
            prefix += delta
            k += 1
            drift = abs(prefix * frames - k * ticks) / frames
            worst = max(worst, drift)
            if drift > 1.0:
                raise FixtureError(f'cumulative stts drift {drift} ticks at frame {k}')
    if k != frames:
        raise FixtureError('stts count mismatch')
    exact = info['media_timescale'] * frames / ticks
    want = rate_num / rate_den
    relative = abs(exact - want) / want
    if want_rate_derived and relative > 1e-4:
        raise FixtureError(f'derived rate not close to expected: {exact} vs {want}')
    return {'frames': frames, 'ticks': ticks, 'deltas': deltas,
            'worst_tick_drift': worst, 'exact_rate': exact, 'relative_to_rate': relative}


def probe_frames(ffprobe: str, path: Path, ignore_editlist: bool) -> list[str]:
    cmd = [ffprobe, '-v', 'error', '-threads', '1']
    if ignore_editlist:
        cmd += ['-ignore_editlist', '1']
    cmd += ['-select_streams', 'v:0', '-show_frames', '-show_entries', 'frame=pts',
            '-of', 'compact=p=0:nk=0', str(path)]
    proc = subprocess.run(cmd, capture_output=True, text=True)
    if proc.returncode != 0:
        raise FixtureError(f'ffprobe failed for {path.name}: {proc.stderr[-500:]}')
    return [line for line in proc.stdout.splitlines() if line.startswith('pts=')]


def run_ffmpeg(ffmpeg: str, dest: Path, *, src_rate: str, x264_profile: str,
               timescale: int, seconds: float, extra_filter: list[str] | None = None,
               bframes: int = 3) -> None:
    cmd = [ffmpeg, '-nostdin', '-n', '-v', 'error',
           '-f', 'lavfi', '-i', f'testsrc2=size=640x360:rate={src_rate}',
           '-f', 'lavfi', '-i', 'sine=frequency=440:sample_rate=48000',
           '-t', str(seconds)]
    if extra_filter:
        cmd += extra_filter
    cmd += ['-c:v', 'libx264', '-profile:v', x264_profile, '-pix_fmt', 'yuv420p',
            '-bf', str(bframes), '-g', '60', '-video_track_timescale', str(timescale),
            '-c:a', 'aac', '-movflags', '+faststart', '-f', 'mp4', str(dest)]
    if dest.exists():
        dest.unlink()
    proc = subprocess.run(cmd, capture_output=True, text=True)
    if proc.returncode != 0:
        raise FixtureError(f'ffmpeg failed ({proc.returncode}): {proc.stderr[-800:]}')


def make_broken_with_edit(good: bytes, media_time: int, segment_duration: int | None,
                          rate: int = 0x00010000) -> bytes:
    """Remove ctts (same-length rename) and rewrite the video edit entry."""
    out = bytearray(good)
    info = parse_video(out)
    ctts = info['ctts']
    if ctts is None:
        raise FixtureError('expected a ctts box to remove')
    base = ctts['offset']
    if out[base + 4:base + 8] != b'ctts':
        raise FixtureError('ctts type mismatch')
    out[base + 4:base + 8] = b'free'
    elst = info['elst']
    if elst is None or elst['version'] != 0 or len(elst['entries']) != 1:
        raise FixtureError('unexpected muxer edit list shape')
    if segment_duration is None:
        # Presentation duration in movie ticks (truncated), like the 1.2 MHz files.
        remain = info['stts']['total_ticks'] - media_time
        segment_duration = remain * info['movie_timescale'] // info['media_timescale']
    base = elst['offset'] + elst['header']
    struct.pack_into('>I', out, base + 8, segment_duration)
    struct.pack_into('>i', out, base + 12, media_time)
    struct.pack_into('>I', out, base + 16, rate)
    patched = parse_video(out)
    if patched['ctts'] is not None:
        raise FixtureError('ctts still present after rewrite')
    return bytes(out)


def skip_boundary_ticks(info: dict, media_time: int) -> int:
    """First sample start time >= media_time (the frame boundary the edit selects)."""
    at = 0
    for count, delta in info['stts']['entries']:
        for _ in range(count):
            if at >= media_time:
                return at
            at += delta
    raise FixtureError(f'media_time {media_time} is not inside the sample table')


def build_group(out_dir: Path, ffmpeg: str, ffprobe: str, seconds: float) -> dict:
    manifest: dict = {'generated_at': datetime.now().astimezone().isoformat(timespec='seconds'),
                      'seconds': seconds, 'groups': {}, 'rejects': {}}

    # ---- High group: timescale 11988, delta 400, edit skip 2 frames --------
    high_good = out_dir / 'tmp-high-good.mp4'
    run_ffmpeg(ffmpeg, high_good, src_rate='2997/100', x264_profile='high', timescale=11988, seconds=seconds)
    high_raw = high_good.read_bytes()
    high_info = parse_video(high_raw)
    if high_info['media_timescale'] != 11988:
        raise FixtureError(f'unexpected high timescale {high_info["media_timescale"]}')
    timing = check_stts_near_cfr(high_info, RATE_HIGH[0], RATE_HIGH[1], want_rate_derived=False)
    frames = high_info['stts']['total_count']
    skip_ticks = 2 * 400
    skip_file = out_dir / 'skip2-broken-high.mp4'
    skip_bytes = make_broken_with_edit(high_raw, skip_ticks, None)
    skip_file.write_bytes(skip_bytes)
    skip_info = parse_video(skip_bytes)
    default_frames = probe_frames(ffprobe, skip_file, False)
    physical_frames = probe_frames(ffprobe, skip_file, True)
    if len(physical_frames) != frames:
        raise FixtureError(f'high physical frame count {len(physical_frames)} != {frames}')
    if len(default_frames) != frames - 2:
        raise FixtureError(f'high presentation frame count {len(default_frames)} != {frames - 2}')
    manifest['groups']['high-skip2'] = {
        'file': skip_file.name, 'profile': 'High', 'timescale': 11988,
        'frames': frames, 'skip_frames': 2, 'skip_ticks': skip_ticks,
        'presentation_frames': frames - 2,
        'rate_num': RATE_HIGH[0], 'rate_den': RATE_HIGH[1], 'rate_derived': False,
        'stts_deltas': timing['deltas'], 'stts_worst_tick_drift': timing['worst_tick_drift'],
        'skip_boundary_ticks': skip_boundary_ticks(skip_info, skip_ticks),
        'segment_duration_movie_ticks': skip_info['elst']['entries'][0][0],
    }

    # ---- Main group: timescale 1200000, deltas 40040/40041, skip 1 frame ---
    main_good = out_dir / 'tmp-main-good.mp4'
    run_ffmpeg(ffmpeg, main_good, src_rate='1000000/33367', x264_profile='main', timescale=1200000, seconds=seconds)
    main_raw = main_good.read_bytes()
    main_info = parse_video(main_raw)
    if main_info['media_timescale'] != 1200000:
        raise FixtureError(f'unexpected main timescale {main_info["media_timescale"]}')
    timing = check_stts_near_cfr(main_info, RATE_NEAR[0], RATE_NEAR[1], want_rate_derived=True)
    if timing['deltas'] != [40040, 40041]:
        raise FixtureError(f'main stts deltas are {timing["deltas"]}')
    frames = main_info['stts']['total_count']
    near_skip = 40039  # ~1 frame of the 40040.4-tick mean, like the real files
    near_file = out_dir / 'nearcfr-broken-main.mp4'
    near_bytes = make_broken_with_edit(main_raw, near_skip, None)
    near_file.write_bytes(near_bytes)
    near_info = parse_video(near_bytes)
    default_frames = probe_frames(ffprobe, near_file, False)
    physical_frames = probe_frames(ffprobe, near_file, True)
    if len(physical_frames) != frames:
        raise FixtureError(f'main physical frame count {len(physical_frames)} != {frames}')
    if len(default_frames) != frames - 1:
        raise FixtureError(f'main presentation frame count {len(default_frames)} != {frames - 1}')
    # Exact reduced rational rate for this fixture (frames*timescale/ticks).
    from math import gcd
    num = frames * main_info['media_timescale']
    den = main_info['stts']['total_ticks']
    g = gcd(num, den)
    manifest['groups']['main-nearcfr'] = {
        'file': near_file.name, 'profile': 'Main', 'timescale': 1200000,
        'frames': frames, 'skip_frames': 1, 'skip_ticks': near_skip,
        'presentation_frames': frames - 1,
        'rate_num': num // g, 'rate_den': den // g, 'rate_derived': True,
        'stts_deltas': timing['deltas'], 'stts_worst_tick_drift': timing['worst_tick_drift'],
        'skip_boundary_ticks': skip_boundary_ticks(near_info, near_skip),
        'segment_duration_movie_ticks': near_info['elst']['entries'][0][0],
    }

    # ---- Reject fixtures ---------------------------------------------------
    vfr_good = out_dir / 'reject-vfr.mp4'
    run_ffmpeg(ffmpeg, vfr_good, src_rate='2997/100', x264_profile='high', timescale=11988,
               seconds=seconds, extra_filter=['-vf', "select='not(eq(mod(n,8),5))'", '-fps_mode', 'vfr'])
    vfr_info = parse_video(vfr_good.read_bytes())
    vfr_deltas = sorted({d for c, d in vfr_info['stts']['entries'] if c > 0})
    if len(vfr_deltas) < 2 or vfr_deltas[-1] - vfr_deltas[0] <= 1:
        raise FixtureError(f'VFR fixture deltas unexpected: {vfr_deltas}')
    vfr_file = out_dir / 'reject-vfr.mp4'
    vfr_file.write_bytes(make_broken_with_edit(vfr_good.read_bytes(), 800, None))

    r25_good = out_dir / 'tmp-25fps.mp4'
    run_ffmpeg(ffmpeg, r25_good, src_rate='25', x264_profile='high', timescale=25000, seconds=seconds)
    r25_file = out_dir / 'reject-rate25.mp4'
    r25_file.write_bytes(make_broken_with_edit(r25_good.read_bytes(), 2000, None))

    manifest['rejects'] = {
        'reject-vfr': {'file': 'reject-vfr.mp4', 'code': 'RATE_UNCERTAIN'},
        'reject-rate25': {'file': 'reject-rate25.mp4', 'code': 'RATE_UNCERTAIN'},
    }
    # Edit-list rejects derived from the legal High source.
    edit_rejects = {
        'reject-edit-rate': {'code': 'EDIT_UNSAFE', 'media_time': 800, 'rate': 0x8000},
        'reject-edit-negative': {'code': 'EDIT_UNSAFE', 'media_time': -400, 'rate': 0x00010000},
        'reject-edit-segment': {'code': 'EDIT_UNSAFE', 'media_time': 800, 'rate': 0x00010000,
                                'segment_duration': 1500},
        'reject-edit-overrun': {'code': 'EDIT_UNSAFE', 'media_time': high_info['stts']['total_ticks'],
                                'rate': 0x00010000},
    }
    for tag, spec in edit_rejects.items():
        seg = spec.get('segment_duration')
        if seg is None:
            # A segment matching the presentation duration so only the edit
            # field under test makes the file invalid.
            remain = high_info['stts']['total_ticks'] - abs(spec['media_time'])
            seg = max(remain, 1) * 1000 // 11988
        data = make_broken_with_edit(high_raw, spec['media_time'], seg, spec['rate'])
        (out_dir / f'{tag}.mp4').write_bytes(data)
        manifest['rejects'][tag] = {'file': f'{tag}.mp4', 'code': spec['code']}

    for tmp in (high_good, main_good, r25_good):
        if tmp.exists():
            tmp.unlink()
    return manifest


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('out_dir')
    parser.add_argument('--seconds', type=float, default=6.0)
    parser.add_argument('--ffmpeg', default=os.environ.get('JAVSP_FFMPEG', 'ffmpeg'))
    parser.add_argument('--ffprobe', default=os.environ.get('JAVSP_FFPROBE', 'ffprobe'))
    args = parser.parse_args()
    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    try:
        manifest = build_group(out_dir, args.ffmpeg, args.ffprobe, args.seconds)
    except FixtureError as exc:
        print(f'fixture error: {exc}', file=sys.stderr)
        return 1
    (out_dir / 'manifest.json').write_text(json.dumps(manifest, indent=2), encoding='utf-8')
    print(json.dumps(manifest, indent=2))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
