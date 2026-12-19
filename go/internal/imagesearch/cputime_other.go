//go:build !linux && !windows

package imagesearch

// processCPUSeconds falls back to wall time on platforms without the
// process CPU clock wired up; dev-only, the production/CI targets are Linux.
func processCPUSeconds() float64 { return cpuSinceEpoch() }
