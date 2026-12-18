package tasks

import "os"

// FileCtimeNs exposes the platform ctime (Unix: inode change time; Windows:
// creation time) for stat-keyed artwork caches that mirror Python's
// (path, size, mtime_ns, ctime_ns) lru_cache keys.
func FileCtimeNs(info os.FileInfo) int64 { return fileCtimeNs(info) }