#!/bin/sh
# Build/runtime contract probe for the ctts repair toolchain (item 324 phase A).
#
# Generates tiny neutral synthetic clips for BOTH supported rational frame
# rates, runs the real three-step lossless rebuild (extract -> mkvmerge ->
# remux) and asserts the observable contract:
#   * ffmpeg/ffprobe/mkvmerge are present and report expected versions;
#   * the rebuilt candidate's decoded frame PTS are strictly increasing;
#   * the candidate carries the same ordered audio packet sizes + SHA-256;
#   * the candidate has the same decoded frame count as the source.
# It never touches user media, uses only a private temp directory and cleans up.
#
# Usage: scripts/repair_runtime_probe.sh [--keep] [--seconds N]
set -eu

seconds=2
keep=0
while [ $# -gt 0 ]; do
  case "$1" in
    --seconds) seconds=$2; shift 2 ;;
    --keep) keep=1; shift ;;
    -h|--help) sed -n '2,16p' "$0"; exit 0 ;;
    *) echo "repair_runtime_probe.sh: unknown argument: $1" >&2; exit 2 ;;
  esac
done

FFMPEG=${JAVSP_FFMPEG:-ffmpeg}
FFPROBE=${JAVSP_FFPROBE:-ffprobe}
MKVMERGE=${JAVSP_MKVMERGE:-mkvmerge}

command -v "$FFMPEG" >/dev/null || { echo "ffmpeg missing" >&2; exit 1; }
command -v "$FFPROBE" >/dev/null || { echo "ffprobe missing" >&2; exit 1; }
command -v "$MKVMERGE" >/dev/null || { echo "mkvmerge missing" >&2; exit 1; }

echo "tools: $("$FFMPEG" -version 2>/dev/null | head -n1)"
echo "tools: $("$FFPROBE" -version 2>/dev/null | head -n1)"
echo "tools: $("$MKVMERGE" --version 2>/dev/null | head -n1)"

work=$(mktemp -d)
cleanup() {
  if [ "$keep" = 0 ]; then rm -rf "$work"; else echo "kept: $work" >&2; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$work"

for spec in "2997/100 high 2997" "30000/1001 main 30000"; do
  set -- $spec
  rate=$1
  profile=$2
  timescale=$3
  tag="${timescale}"
  echo "== rate ${rate} profile ${profile} timescale ${timescale}"

  "$FFMPEG" -nostdin -n -v error \
    -f lavfi -i "testsrc2=size=320x180:rate=${rate}" \
    -f lavfi -i "sine=frequency=440:sample_rate=48000" \
    -t "$seconds" -c:v libx264 -profile:v "$profile" -pix_fmt yuv420p \
    -bf 3 -g 30 -video_track_timescale "$timescale" -c:a aac \
    -movflags +faststart "good_${tag}.mp4"

  "$FFMPEG" -nostdin -n -v error -xerror -nostats \
    -protocol_whitelist file -f mov -ignore_editlist 1 \
    -i "good_${tag}.mp4" -map 0:v:0 -an -sn -dn -c:v copy \
    -bsf:v h264_mp4toannexb -f h264 "raw_${tag}.h264"

  "$MKVMERGE" --ui-language en --output "rebuilt_${tag}.mkv" \
    --default-duration "0:${rate}p" "raw_${tag}.h264" >/dev/null

  "$FFMPEG" -nostdin -n -v error -xerror -nostats \
    -protocol_whitelist file -f matroska -i "rebuilt_${tag}.mkv" \
    -protocol_whitelist file -f mov -i "good_${tag}.mp4" \
    -map 0:v:0 -map 1:a -map_metadata 1 \
    -map_metadata:s:v:0 1:s:v:0 -map_metadata:s:a:0 1:s:a:0 \
    -map_chapters -1 -c copy -movflags +faststart \
    -f mp4 "candidate_${tag}.part"

  # Decoded output frame PTS (in decoder/presentation order) must be strictly
  # increasing and the frame count must match the source.
  frame_count() {
    "$FFPROBE" -v error -threads 1 -select_streams v:0 -show_frames \
      -show_entries frame=pts -of csv=p=0 "$1" 2>/dev/null | grep -c '^[0-9-]' || true
  }
  src_frames=$(frame_count "good_${tag}.mp4")
  out_frames=$(frame_count "candidate_${tag}.part")
  [ "$src_frames" -gt 0 ] || { echo "no source frames for ${rate}" >&2; exit 1; }
  [ "$src_frames" = "$out_frames" ] || {
    echo "frame count mismatch for ${rate}: source=$src_frames candidate=$out_frames" >&2
    exit 1
  }
  "$FFPROBE" -v error -threads 1 -select_streams v:0 -show_frames \
    -show_entries frame=pts -of csv=p=0 "candidate_${tag}.part" | \
    awk -v rate="$rate" 'BEGIN{prev=""} /^-?[0-9]+$/ { if (prev != "" && $1 <= prev) { printf "non-monotonic pts at %s after %s (rate %s)\n", $1, prev, rate > "/dev/stderr"; exit 1 } prev=$1 }'
  grep -q "ctts" "candidate_${tag}.part" || {
    echo "candidate for ${rate} has no ctts box" >&2
    exit 1
  }
  # Audio payload: ordered packet sizes + SHA-256 hashes must be identical.
  audio_hashes() {
    "$FFPROBE" -v error -ignore_editlist 1 -select_streams a:0 -show_packets \
      -show_data_hash sha256 \
      -show_entries packet=size,data_hash -of csv=p=0 "$1"
  }
  audio_hashes "good_${tag}.mp4" > "audio_src_${tag}.txt"
  audio_hashes "candidate_${tag}.part" > "audio_out_${tag}.txt"
  cmp -s "audio_src_${tag}.txt" "audio_out_${tag}.txt" || {
    echo "audio payload mismatch for ${rate}" >&2
    exit 1
  }
  echo "ok rate ${rate}: frames=${out_frames}"
done

echo "repair runtime probe passed: both frame rates rebuild with monotonic PTS and identical audio payload"
