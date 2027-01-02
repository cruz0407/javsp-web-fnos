package mediatime

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
)

func platform(f *os.File) (identity, error) {
	var s windows.ByHandleFileInformation
	if e := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &s); e != nil {
		return identity{}, e
	}
	id := identity{Birth: s.CreationTime.Nanoseconds(), Ino: uint64(s.FileIndexHigh)<<32 | uint64(s.FileIndexLow), Links: uint64(s.NumberOfLinks)}
	if s.VolumeSerialNumber != 0 {
		id.Volume = fmt.Sprintf("win:%x", s.VolumeSerialNumber)
	}
	return id, nil
}
