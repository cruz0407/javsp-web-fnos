//go:build linux

package imagesearch

import "golang.org/x/sys/unix"

// processCPUSeconds mirrors Python time.thread_time() accounting: CPU seconds
// consumed by the process (user + kernel), excluding blocking I/O waits.
// CLOCK_PROCESS_CPUTIME_ID is monotonic and stays correct even if the Go
// runtime moves the scan goroutine to another OS thread.
func processCPUSeconds() float64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID, &ts); err != nil {
		return cpuSinceEpoch()
	}
	return float64(ts.Sec) + float64(ts.Nsec)/1e9
}
