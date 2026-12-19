#!/bin/sh
# Item 209 — simultaneous READ-ONLY snapshots of the Python (8090) and Go
# (8092) containers, for reconciling the 36.36 MB working-set delta.
#
# Nothing is written into the containers and nothing is published: the
# snapshot sampler is streamed over stdin (`docker exec -i ... sh -s`), reads
# only /proc + /sys/fs/cgroup inside each container and prints to stdout,
# which is saved in the host-side output directory. Both `docker exec` calls
# are started back-to-back and run concurrently so the two samples refer to
# the same wall-clock instant.
#
# Usage (from the repository root, on the Linux Docker host):
#   sh scripts/snapshot_two_containers.sh <python_container> <go_container> \
#       [out_dir] [samples] [interval_seconds]
#
# Example:
#   sh scripts/snapshot_two_containers.sh javsp-web javsp-go /tmp/halfgo209-snap 3 10
#
# Overridable env:
#   PY_PROC_PATTERN  cmdline substring used to find the Python server (default javsp_web.server)
#   GO_PROC_PATTERN  cmdline substring used to find the Go server     (default javsp-go)
#   PY_PID / GO_PID  skip discovery when the server pid is already known
set -eu

py_container="${1:?usage: snapshot_two_containers.sh <python_container> <go_container> [out_dir] [samples] [interval_seconds]}"
go_container="${2:?usage: snapshot_two_containers.sh <python_container> <go_container> [out_dir] [samples] [interval_seconds]}"
out_dir="${3:-./halfgo209-snapshots-$(date -u +%Y%m%dT%H%M%SZ)}"
samples="${4:-1}"
interval="${5:-10}"
here="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
sampler="$here/container_cgroup_snapshot.sh"
[ -r "$sampler" ] || { echo "missing sampler: $sampler" >&2; exit 1; }

py_pattern="${PY_PROC_PATTERN:-javsp_web.server}"
go_pattern="${GO_PROC_PATTERN:-javsp-go}"

find_pid() {
  container="$1"
  pattern="$2"
  # Prefer pgrep when present; otherwise scan /proc cmdlines with sh. The
  # scanner never matches itself ($$ / $PPID excluded) and returns 1 when the
  # pattern cannot be found so the sampler reports error=root_pid_not_found.
  docker exec "$container" sh -c '
    pattern="$1"
    if command -v pgrep >/dev/null 2>&1; then
      pid="$(pgrep -f -- "$pattern" 2>/dev/null | grep -v -x -e "$$" -e "$PPID" | head -n 1 || true)"
      if [ -n "$pid" ]; then echo "$pid"; exit 0; fi
    fi
    for p in /proc/[0-9]*; do
      pid="${p#/proc/}"
      [ "$pid" = "$$" ] && continue
      [ "$pid" = "$PPID" ] && continue
      [ -r "$p/cmdline" ] || continue
      cmd="$(tr "\000" " " < "$p/cmdline" 2>/dev/null || true)"
      case "$cmd" in
        *"$pattern"*) echo "$pid"; exit 0 ;;
      esac
    done
    for p in /proc/[0-9]*; do
      pid="${p#/proc/}"
      [ "$pid" = "$$" ] && continue
      [ "$pid" = "$PPID" ] && continue
      [ -r "$p/comm" ] || continue
      case "$(cat "$p/comm" 2>/dev/null || true)" in
        *"$pattern"*) echo "$pid"; exit 0 ;;
      esac
    done
    echo 1
  ' sh "$pattern" 2>/dev/null | head -n 1
}

mkdir -p "$out_dir"
echo "[209-snapshot] python=$py_container go=$go_container samples=$samples interval=${interval}s out=$out_dir"

index=0
while [ "$index" -lt "$samples" ]; do
  py_pid="${PY_PID:-$(find_pid "$py_container" "$py_pattern")}"
  go_pid="${GO_PID:-$(find_pid "$go_container" "$go_pattern")}"
  py_out="$out_dir/sample-$index-python.txt"
  go_out="$out_dir/sample-$index-go.txt"
  echo "[209-snapshot] sample $index: python pid=$py_pid go pid=$go_pid"
  # Stream the same sampler to both containers and let both run concurrently.
  docker exec -i "$py_container" env ROOT_PID="$py_pid" sh -s -- "$py_pid" "python:$py_container" < "$sampler" > "$py_out" &
  py_job=$!
  docker exec -i "$go_container" env ROOT_PID="$go_pid" sh -s -- "$go_pid" "go:$go_container" < "$sampler" > "$go_out" &
  go_job=$!
  wait "$py_job" || echo "[209-snapshot] warning: python snapshot exec failed" >&2
  wait "$go_job" || echo "[209-snapshot] warning: go snapshot exec failed" >&2
  if command -v python3 >/dev/null 2>&1; then
    python3 "$here/reconcile_container_snapshots.py" "$py_out" "$go_out" \
      --json "$out_dir/sample-$index-reconcile.json" || true
  else
    echo "[209-snapshot] python3 not found on host; raw snapshots saved:"
    echo "  $py_out"
    echo "  $go_out"
    echo "  reconciles with: python3 scripts/reconcile_container_snapshots.py $py_out $go_out"
  fi
  index=$((index + 1))
  if [ "$index" -lt "$samples" ]; then
    sleep "$interval"
  fi
done
echo "[209-snapshot] done: $out_dir"