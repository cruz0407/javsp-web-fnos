#!/bin/sh
# Item 209 — read-only /proc + cgroup snapshot for ONE process tree.
#
# Runs INSIDE a container or on a Linux host. It only reads /proc and
# /sys/fs/cgroup and writes key=value lines to stdout; it creates no files,
# makes no network calls and changes no state, so it is safe to run against
# live containers (say 8090 Python / 8092 Go) at the same wall-clock instant.
#
# Usage:  sh container_cgroup_snapshot.sh <root-pid> [label]
#
# cgroup v2 (preferred) fields: memory.current, memory.peak, memory.stat
# (anon/file/kernel/slab/sock/shmem/...), memory.events.
# cgroup v1 fallback: memory/memory.usage_in_bytes, memory.stat (raw keys).
# Per-process fields: VmRSS, VmHWM, RssAnon, RssFile, RssShmem, Threads,
# smaps_rollup Pss/Pss_Anon/Pss_File/Private_Dirty/Private_Clean/Shared_Dirty,
# utime+stime ticks. Tree members = root pid + recursive descendants.
set -u

root_pid="${1:-1}"
label="${2:-container}"

timestamp="$(date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u)"
hostname="$(cat /proc/sys/kernel/hostname 2>/dev/null || echo unknown)"
echo "format=halfgo209-container-snapshot-v1"
echo "timestamp_utc=$timestamp"
echo "label=$label"
echo "hostname=$hostname"
echo "root_pid=$root_pid"

if [ -r /sys/fs/cgroup/memory.current ] || [ -r /sys/fs/cgroup/cgroup.controllers ]; then
  echo "cgroup_version=2"
  echo "cgroup_path=/sys/fs/cgroup"
  if [ -r /sys/fs/cgroup/memory.current ]; then
    echo "cgroup_memory_current=$(cat /sys/fs/cgroup/memory.current 2>/dev/null)"
  fi
  if [ -r /sys/fs/cgroup/memory.peak ]; then
    echo "cgroup_memory_peak=$(cat /sys/fs/cgroup/memory.peak 2>/dev/null)"
  fi
  if [ -r /sys/fs/cgroup/memory.stat ]; then
    awk 'NF>=2 {print "cgroup_memory_stat_" $1 "=" $2}' /sys/fs/cgroup/memory.stat
  fi
  if [ -r /sys/fs/cgroup/memory.events ]; then
    awk 'NF>=2 {print "cgroup_memory_events_" $1 "=" $2}' /sys/fs/cgroup/memory.events
  fi
elif [ -r /sys/fs/cgroup/memory/memory.usage_in_bytes ]; then
  echo "cgroup_version=1"
  echo "cgroup_path=/sys/fs/cgroup/memory"
  echo "cgroup_memory_current=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes 2>/dev/null)"
  if [ -r /sys/fs/cgroup/memory/memory.limit_in_bytes ]; then
    echo "cgroup_memory_limit=$(cat /sys/fs/cgroup/memory/memory.limit_in_bytes 2>/dev/null)"
  fi
  if [ -r /sys/fs/cgroup/memory/memory.stat ]; then
    awk 'NF>=2 {print "cgroup_memory_stat_" $1 "=" $2}' /sys/fs/cgroup/memory/memory.stat
  fi
else
  echo "cgroup_version=unknown"
  if [ -r "/proc/$root_pid/cgroup" ]; then
    sed 's/^/proc_cgroup_line=/' "/proc/$root_pid/cgroup" 2>/dev/null
  fi
fi

# One awk pass: parse /proc/<pid>/stat for every process, walk the descendant
# tree from root_pid, read /proc/<pid>/status + smaps_rollup, print rows/sums.
ROOT_PID="$root_pid" awk '
function trim(v) { gsub(/^[ \t]+|[ \t]+$/, "", v); return v }
function kb_to_bytes(v,   n) {
  v = trim(v)
  sub(/[ \t]*kB$/, "", v)
  n = v + 0
  return n * 1024
}
function read_status(pid, st,   line, key, val) {
  delete st
  while ((getline line < ("/proc/" pid "/status")) > 0) {
    key = line; sub(/:.*$/, "", key)
    val = line; sub(/^[^:]*:[ \t]*/, "", val)
    st[key] = trim(val)
  }
  close("/proc/" pid "/status")
}
function read_rollup(pid, sm,   line, key, val) {
  delete sm
  while ((getline line < ("/proc/" pid "/smaps_rollup")) > 0) {
    key = line; sub(/:.*$/, "", key)
    val = line; sub(/^[^:]*:[ \t]*/, "", val)
    if (val ~ /kB[ \t]*$/) { sm[key] = kb_to_bytes(val) } else { sm[key] = trim(val) }
  }
  close("/proc/" pid "/smaps_rollup")
}
FNR == 1 {
  line = $0
  pid = FILENAME
  sub(/^.*\//, "", pid); sub(/\/stat$/, "", pid); pid += 0
  comm = line; sub(/^[^(]*\(/, "", comm); sub(/\).*$/, "", comm); gsub(/ /, "_", comm)
  rest = line; sub(/^.*\) /, "", rest)
  split(rest, f, " ")
  parent[pid] = f[2] + 0
  tick[pid] = (f[12] + f[13]) + 0
  procname[pid] = comm
  kids[parent[pid]] = kids[parent[pid]] " " pid
  pids[++npid] = pid
}
END {
  root = ENVIRON["ROOT_PID"] + 0
  if (!(root in parent)) { print "error=root_pid_not_found"; exit 0 }
  qhead = 1; qtail = 1; queue[1] = root
  count = 0; rss_sum = 0; pss_sum = 0; dirty_sum = 0
  anon_sum = 0; file_sum = 0; hwm_sum = 0; ticks_sum = 0; ppid_display = 0
  while (qhead <= qtail) {
    p = queue[qhead++]
    if (p in seen) { continue }
    seen[p] = 1
    count++
    read_status(p, st); read_rollup(p, sm)
    ppid = parent[p]
    rss = (st["VmRSS"] != "") ? kb_to_bytes(st["VmRSS"]) : 0
    hwm = (st["VmHWM"] != "") ? kb_to_bytes(st["VmHWM"]) : 0
    rss_anon = (st["RssAnon"] != "") ? kb_to_bytes(st["RssAnon"]) : 0
    rss_file = (st["RssFile"] != "") ? kb_to_bytes(st["RssFile"]) : 0
    rss_shmem = (st["RssShmem"] != "") ? kb_to_bytes(st["RssShmem"]) : 0
    threads = (st["Threads"] != "") ? st["Threads"] + 0 : 0
    pss = (sm["Pss"] != "") ? sm["Pss"] + 0 : 0
    pss_anon = (sm["Pss_Anon"] != "") ? sm["Pss_Anon"] + 0 : 0
    pss_file = (sm["Pss_File"] != "") ? sm["Pss_File"] + 0 : 0
    dirty = (sm["Private_Dirty"] != "") ? sm["Private_Dirty"] + 0 : 0
    clean = (sm["Private_Clean"] != "") ? sm["Private_Clean"] + 0 : 0
    shared_dirty = (sm["Shared_Dirty"] != "") ? sm["Shared_Dirty"] + 0 : 0
    anon_smaps = (sm["Anonymous"] != "") ? sm["Anonymous"] + 0 : 0
    ticks = tick[p]
    role = (p == root) ? "main" : "child"
    printf "proc pid=%d ppid=%d role=%s name=%s rss=%d vmhwm=%d rss_anon=%d rss_file=%d rss_shmem=%d pss=%d pss_anon=%d pss_file=%d private_dirty=%d private_clean=%d shared_dirty=%d anonymous=%d threads=%d cpu_ticks=%d\n", \
      p, ppid, role, procname[p], rss, hwm, rss_anon, rss_file, rss_shmem, pss, pss_anon, pss_file, dirty, clean, shared_dirty, anon_smaps, threads, ticks
    rss_sum += rss; pss_sum += pss; dirty_sum += dirty
    anon_sum += rss_anon; file_sum += rss_file; hwm_sum += hwm; ticks_sum += ticks
    nk = split(kids[p], childarr, " ")
    for (i = 1; i <= nk; i++) {
      if (childarr[i] != "") { qtail++; queue[qtail] = childarr[i] + 0 }
    }
  }
  printf "tree procs=%d rss_sum=%d pss_sum=%d private_dirty_sum=%d rss_anon_sum=%d rss_file_sum=%d vmhwm_sum=%d cpu_ticks_sum=%d\n", \
    count, rss_sum, pss_sum, dirty_sum, anon_sum, file_sum, hwm_sum, ticks_sum
}
' /proc/[0-9]*/stat 2>/dev/null