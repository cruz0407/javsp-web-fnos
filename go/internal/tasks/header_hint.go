package tasks

import (
	"os"
	"sync/atomic"
)

// Only the gap inspector's image header opens participate. One counter per
// plan, shared by its workers. Errors consume budget and never trigger retries.
func gapHeaderHint(plan bool, advise func(*os.File) error, limit int64) func(*os.File) {
	if !plan || advise == nil || os.Getenv("JAVSP_GAP_RANDOM_READ") != "1" {
		return nil
	}
	var used atomic.Int64
	return func(f *os.File) {
		if used.Add(1) <= limit {
			_ = advise(f)
		}
	}
}
