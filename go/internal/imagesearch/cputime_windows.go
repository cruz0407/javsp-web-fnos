//go:build windows

package imagesearch

import (
	"syscall"
	"unsafe"
)

type filetime struct {
	LowDateTime  uint32
	HighDateTime uint32
}

func (f filetime) seconds() float64 {
	return float64(uint64(f.HighDateTime)<<32|uint64(f.LowDateTime)) / 1e7
}

var getProcessTimes = syscall.NewLazyDLL("kernel32.dll").NewProc("GetProcessTimes")

// processCPUSeconds mirrors Python time.thread_time() accounting: CPU seconds
// consumed by the process (user + kernel), excluding blocking I/O waits.
func processCPUSeconds() float64 {
	var creation, exit, kernel, user filetime
	handle, err := syscall.GetCurrentProcess()
	if err != nil {
		return cpuSinceEpoch()
	}
	ok, _, _ := getProcessTimes.Call(uintptr(handle),
		uintptr(unsafe.Pointer(&creation)), uintptr(unsafe.Pointer(&exit)),
		uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	if ok == 0 {
		return cpuSinceEpoch()
	}
	return kernel.seconds() + user.seconds()
}
