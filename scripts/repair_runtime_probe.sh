#!/bin/sh
# Build/runtime contract probe for the ctts repair toolchain (item 324 phase A).
#
# IMPORTANT (Debian trixie ffmpeg 7.1.6): Debian's ffmpeg package is built with
# libx265/libvpx/etc. but WITHOUT libx264 (no H.264 software encoder at all), so
# generating an H.264 fixture with `-c:v libx264` fails in the container even
# though the same command works on hosts with a libx264-enabled ffmpeg. This
# probe therefore uses two tiny neutral Annex B H.264 fixtures (synthetic
# testsrc2 pattern, 160x90, ~1 s (~29 frames), B-frames, High profile @ 2997/100 and
# Main profile @ 30000/1001, encoded once with x264) stored next to this script
# as base64. It muxes them with the target ffmpeg's native AAC encoder
# (`sine` lavfi) through the real mkvmerge -> ffmpeg path, then runs the actual
# three-step lossless rebuild (extract -> mkvmerge -> remux) and asserts:
#   * ffmpeg has H.264 decode + native AAC encode; mkvmerge/ffprobe work
#     (mkvmerge runs with default English output; the CLI-only build installs
#     no translation catalogues, so --ui-language is never passed);
#   * both supported rational frame rates/profiles produce a source MP4 and a
#     rebuilt candidate with the same decoded frame count;
#   * the candidate's decoded frame PTS are strictly increasing and it contains
#     B-frames and a ctts box;
#   * candidate and source carry identical ordered audio packet sizes+SHA-256;
#   * the candidate video profile/rate match the requested group.
# It never touches user media, uses only a private temp directory and cleans up.
# Every external command is logged; on failure the command, exit code and
# captured stdout/stderr are printed (ffmpeg -v error can otherwise fail with no
# visible message).
#
# Usage: scripts/repair_runtime_probe.sh [--keep] [--seconds N]
#   --seconds is accepted for CLI compatibility; the embedded H.264 fixtures
#   are ~1 s (~29 frames) and the audio bed is 1 s.
set -eu

seconds=1
keep=0
while [ $# -gt 0 ]; do
  case "$1" in
    --seconds) seconds=$2; shift 2 ;;
    --keep) keep=1; shift ;;
    -h|--help) sed -n '2,32p' "$0"; exit 0 ;;
    *) echo "repair_runtime_probe.sh: unknown argument: $1" >&2; exit 2 ;;
  esac
done

script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
FFMPEG=${JAVSP_FFMPEG:-ffmpeg}
FFPROBE=${JAVSP_FFPROBE:-ffprobe}
MKVMERGE=${JAVSP_MKVMERGE:-mkvmerge}

log() { echo "repair_runtime_probe: $*" >&2; }
fail() { echo "repair_runtime_probe: FAILED: $*" >&2; exit 1; }

command -v "$FFMPEG" >/dev/null || fail "ffmpeg missing"
command -v "$FFPROBE" >/dev/null || fail "ffprobe missing"
command -v "$MKVMERGE" >/dev/null || fail "mkvmerge missing"
command -v base64 >/dev/null || fail "base64 missing"

work=$(mktemp -d)
cleanup() {
  rc=$?
  if [ "$rc" -ne 0 ]; then
    log "probe failed with exit code $rc (work dir: $work)"
  fi
  if [ "$keep" = 0 ]; then rm -rf "$work"; else log "kept: $work"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$work"

log "tools: $("$FFMPEG" -version 2>/dev/null | head -n1)"
log "tools: $("$FFPROBE" -version 2>/dev/null | head -n1)"
log "tools: $("$MKVMERGE" --version 2>/dev/null | head -n1)"

# Run an external command with full diagnostics; any non-zero exit aborts with
# the original exit code after printing command/stdout/stderr.
run_logged() {
  label=$1
  shift
  log "run[$label]: $*"
  set +e
  "$@" > "$work/.${label}.out" 2> "$work/.${label}.err"
  rc=$?
  set -e
  if [ "$rc" -ne 0 ]; then
    log "FAILED[$label] exit=$rc"
    if [ -s "$work/.${label}.out" ]; then
      echo "--- stdout[$label] ---" >&2
      cat "$work/.${label}.out" >&2
    fi
    if [ -s "$work/.${label}.err" ]; then
      echo "--- stderr[$label] ---" >&2
      cat "$work/.${label}.err" >&2
    fi
    exit "$rc"
  fi
  if [ -s "$work/.${label}.err" ]; then
    log "stderr[$label] (exit 0):"
    cat "$work/.${label}.err" >&2
  fi
}

# Run a command whose stdout is required, capturing stderr for diagnostics.
run_capture() {
  out_file=$1
  label=$2
  shift 2
  log "run[$label]: $*"
  set +e
  "$@" > "$out_file" 2> "$work/.${label}.err"
  rc=$?
  set -e
  if [ "$rc" -ne 0 ]; then
    log "FAILED[$label] exit=$rc"
    if [ -s "$work/.${label}.err" ]; then
      echo "--- stderr[$label] ---" >&2
      cat "$work/.${label}.err" >&2
    fi
    exit "$rc"
  fi
  if [ -s "$work/.${label}.err" ]; then
    log "stderr[$label] (exit 0):"
    cat "$work/.${label}.err" >&2
  fi
}

# Capability preflight with actionable diagnostics.
run_capture "$work/encoders.txt" "encoders" "$FFMPEG" -hide_banner -encoders
if ! grep -qw aac "$work/encoders.txt"; then
  fail "ffmpeg has no native AAC encoder (needed for the audio fixture); encoders output kept above"
fi
run_capture "$work/decoders.txt" "decoders" "$FFMPEG" -hide_banner -decoders
if ! grep -qw h264 "$work/decoders.txt"; then
  fail "ffmpeg has no H.264 decoder"
fi
if [ "$seconds" != 1 ]; then
  log "note: embedded H.264 probe fixtures are ~1s (~29 frames); --seconds=$seconds accepted for CLI compatibility"
fi

# (tag, rate, expected ffprobe profile, video timescale, fixture basename)
for spec in \
  "high-2997 2997/100 High 2997 repair_probe_high_2997.h264.b64" \
  "main-30000 30000/1001 Main 30000 repair_probe_main_30000.h264.b64"; do
  # shellcheck disable=SC2086
  set -- $spec
  tag=$1
  rate=$2
  profile=$3
  timescale=$4
  fixture="$script_dir/$5"
  log "== ${tag} rate=${rate} profile=${profile} timescale=${timescale}"

  [ -f "$fixture" ] || fail "embedded H.264 fixture missing: $fixture"
  set +e
  base64 -d "$fixture" > "fixture_${tag}.h264" 2> "$work/.decode_${tag}.err"
  rc=$?
  set -e
  if [ "$rc" -ne 0 ] || [ ! -s "fixture_${tag}.h264" ]; then
    [ -s "$work/.decode_${tag}.err" ] && cat "$work/.decode_${tag}.err" >&2
    fail "could not decode embedded H.264 fixture: $fixture"
  fi

  # Build a source MP4 from the neutral H.264 stream + native AAC sine bed.
  # mkvmerge first rebuilds picture-order timestamps from the raw Annex B stream
  # (the source needs real display times), then ffmpeg muxes video copy + AAC.
  run_logged "source-mkv-${tag}" "$MKVMERGE" \
    --output "pre_${tag}.mkv" --default-duration "0:${rate}p" "fixture_${tag}.h264"
  run_logged "source-mp4-${tag}" "$FFMPEG" -nostdin -n -v error -xerror -nostats \
    -f matroska -i "pre_${tag}.mkv" \
    -f lavfi -i "sine=frequency=440:sample_rate=48000:duration=1" \
    -map 0:v:0 -map 1:a -c:v copy -c:a aac \
    -video_track_timescale "$timescale" -movflags +faststart -f mp4 "good_${tag}.mp4"

  # Verify the generated source profile before running the rebuild pipeline.
  run_capture "source_stream_${tag}.csv" "source-stream-${tag}" "$FFPROBE" -v error \
    -select_streams v:0 -show_entries stream=codec_name,profile -of csv=p=0 "good_${tag}.mp4"
  if ! awk -F, -v want="$profile" 'tolower($1)=="h264" && tolower($2)==tolower(want) {ok=1} END{exit !ok}' "source_stream_${tag}.csv"; then
    log "unexpected source stream: $(cat "source_stream_${tag}.csv")"
    fail "source fixture ${tag}: expected h264/${profile}"
  fi

  # Step 1: extract Annex B raw H.264 from the source MP4.
  run_logged "extract-${tag}" "$FFMPEG" -nostdin -n -v error -xerror -nostats \
    -protocol_whitelist file -f mov -ignore_editlist 1 -i "good_${tag}.mp4" \
    -map 0:v:0 -an -sn -dn -c:v copy -bsf:v h264_mp4toannexb -f h264 "raw_${tag}.h264"

  # Step 2: rebuild picture-order timestamps with the locked mkvmerge.
  run_logged "rebuild-${tag}" "$MKVMERGE" --output "rebuilt_${tag}.mkv" \
    --default-duration "0:${rate}p" "raw_${tag}.h264"

  # Step 3: remux rebuilt video + original AAC audio.
  run_logged "remux-${tag}" "$FFMPEG" -nostdin -n -v error -xerror -nostats \
    -protocol_whitelist file -f matroska -i "rebuilt_${tag}.mkv" \
    -protocol_whitelist file -f mov -i "good_${tag}.mp4" \
    -map 0:v:0 -map 1:a -map_metadata 1 \
    -map_metadata:s:v:0 1:s:v:0 -map_metadata:s:a:0 1:s:a:0 \
    -map_chapters -1 -c copy -movflags +faststart \
    -f mp4 "candidate_${tag}.part"

  # Decoded frame PTS (decoder/presentation order): strictly increasing and the
  # frame count matches the source.
  frame_count() {
    input=$1
    base=$2
    frames_out="frames_${base}.txt"
    run_capture "$frames_out" "frames-${base}" "$FFPROBE" -v error -threads 1 \
      -select_streams v:0 -show_frames -show_entries frame=pts -of csv=p=0 "$input"
    awk 'BEGIN{n=0} /^-?[0-9]+$/ {n++} END{print n}' "$frames_out"
  }
  src_frames=$(frame_count "good_${tag}.mp4" "source-${tag}")
  out_frames=$(frame_count "candidate_${tag}.part" "candidate-${tag}")
  [ "$src_frames" -gt 0 ] || fail "no decoded source frames for ${rate}"
  [ "$src_frames" = "$out_frames" ] || {
    fail "frame count mismatch for ${rate}: source=$src_frames candidate=$out_frames"
  }
  if ! awk -v rate="$rate" 'BEGIN{prev=""} /^-?[0-9]+$/ { if (prev != "" && $1 <= prev) { printf "non-monotonic pts at %s after %s (rate %s)\n", $1, prev, rate > "/dev/stderr"; exit 1 } prev=$1 }' "frames_candidate-${tag}.txt"; then
    fail "candidate ${rate} display PTS is not strictly increasing"
  fi

  # B-frames present in the candidate and ctts box written by the muxer.
  run_capture "candidate_types_${tag}.txt" "types-${tag}" "$FFPROBE" -v error -threads 1 \
    -select_streams v:0 -show_frames -show_entries frame=pict_type -of csv=p=0 "candidate_${tag}.part"
  if ! grep -qx B "candidate_types_${tag}.txt"; then
    fail "candidate ${rate} has no decoded B frames"
  fi
  if ! grep -aq "ctts" "candidate_${tag}.part"; then
    fail "candidate ${rate} has no ctts box"
  fi

  # Candidate profile/rate contract.
  run_capture "cand_stream_${tag}.csv" "candidate-stream-${tag}" "$FFPROBE" -v error \
    -select_streams v:0 -show_entries stream=codec_name,profile -of csv=p=0 "candidate_${tag}.part"
  if ! awk -F, -v want="$profile" 'tolower($1)=="h264" && tolower($2)==tolower(want) {ok=1} END{exit !ok}' "cand_stream_${tag}.csv"; then
    log "unexpected candidate stream: $(cat "cand_stream_${tag}.csv")"
    fail "candidate ${tag}: expected h264/${profile}"
  fi

  # Audio payload: ordered packet sizes + SHA-256 hashes must be identical.
  run_capture "audio_src_${tag}.txt" "audio-src-${tag}" "$FFPROBE" -v error -ignore_editlist 1 \
    -select_streams a:0 -show_packets -show_data_hash sha256 \
    -show_entries packet=size,data_hash -of csv=p=0 "good_${tag}.mp4"
  run_capture "audio_out_${tag}.txt" "audio-out-${tag}" "$FFPROBE" -v error -ignore_editlist 1 \
    -select_streams a:0 -show_packets -show_data_hash sha256 \
    -show_entries packet=size,data_hash -of csv=p=0 "candidate_${tag}.part"
  [ -s "audio_src_${tag}.txt" ] || fail "source ${rate} has no audio packets"
  if ! cmp -s "audio_src_${tag}.txt" "audio_out_${tag}.txt"; then
    log "source audio head: $(head -n2 "audio_src_${tag}.txt")"
    log "candidate audio head: $(head -n2 "audio_out_${tag}.txt")"
    fail "audio payload mismatch for ${rate}"
  fi
  log "ok rate ${rate} profile ${profile}: frames=${out_frames} audio_packets=$(wc -l < "audio_out_${tag}.txt")"
done

log "repair runtime probe passed: both frame rates rebuild with monotonic PTS, B frames, ctts and identical audio payload"
