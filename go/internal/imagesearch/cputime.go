package imagesearch

import "time"

// processCPUSeconds reports the CPU seconds consumed by the whole process
// (user + kernel), i.e. the platform equivalent of Python's time.thread_time()
// used by image_search.ImageIndex._checkpoint.
//
// The scan throttles itself with scan_delay * <CPU time spent>: blocking I/O
// waits (FUSE stat/readdir/read on a NAS mount) must not be counted as work,
// otherwise the 2x checkpoint sleep triples the wall time of a warm rescan and
// keeps the background scan competing with the first user request. Platform
// files provide the real counter; this fallback uses wall time where the
// platform has no cheap process CPU clock (dev-only platforms).
var cpuEpoch = time.Now()

// cpuSinceEpoch is the fallback implementation.
func cpuSinceEpoch() float64 { return time.Since(cpuEpoch).Seconds() }
