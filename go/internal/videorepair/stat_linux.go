//go:build linux

package videorepair

import (
	"os"
	"syscall"
)

func statFromInfo(info os.FileInfo) SourceStat {
	out := SourceStat{Size: info.Size(), MTimeNS: info.ModTime().UnixNano(), Mode: uint32(info.Mode().Perm())}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		out.Dev = uint64(st.Dev)
		out.Ino = st.Ino
		out.CTimeNS = st.Ctim.Nano()
		out.UID = st.Uid
		out.GID = st.Gid
		out.Nlink = uint32(st.Nlink)
		out.Mode = uint32(st.Mode)
	}
	return out
}
