package tasks

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// maxScanWorkers caps concurrent media-filesystem work so a FUSE/NAS mount is
// not flooded with parallel metadata requests.
const maxScanWorkers = 8

// scanWorkerLimit returns the bounded worker count used by the scan pipeline:
// min(maxScanWorkers, GOMAXPROCS*2). JAVSP_SCAN_WORKERS overrides it for
// diagnostics (1 reproduces the serial pre-198 scan order).
func scanWorkerLimit() int {
	n := runtime.GOMAXPROCS(0) * 2
	if n > maxScanWorkers {
		n = maxScanWorkers
	}
	if n < 1 {
		n = 1
	}
	if raw := strings.TrimSpace(os.Getenv("JAVSP_SCAN_WORKERS")); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value > 0 {
			if value > 32 {
				value = 32
			}
			return value
		}
	}
	return n
}

// runIndexed runs fn(i) for i in [0,n) on at most workers goroutines and calls
// deliver(i) in index order as soon as every index <= i has finished (results
// are therefore consumed in exactly the serial order). deliver returning false
// stops further delivery; outstanding workers still finish before runIndexed
// returns, so no goroutine outlives the call.
func runIndexed(n, workers int, fn func(i int), deliver func(i int) bool) {
	if n <= 0 {
		return
	}
	if workers <= 1 || n == 1 {
		for i := 0; i < n; i++ {
			fn(i)
			if deliver != nil && !deliver(i) {
				return
			}
		}
		return
	}
	if workers > n {
		workers = n
	}
	// Buffered so workers can always finish even when delivery stops early.
	done := make(chan int, n)
	var next int64 = -1
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				idx := int(atomic.AddInt64(&next, 1))
				if idx >= n {
					return
				}
				fn(idx)
				done <- idx
			}
		}()
	}
	ready := make([]bool, n)
	delivered := 0
	stopped := false
	for delivered < n && !stopped {
		idx := <-done
		ready[idx] = true
		for delivered < n && ready[delivered] {
			if deliver != nil && !deliver(delivered) {
				stopped = true
				break
			}
			delivered++
		}
	}
	wg.Wait()
}

// runParallel runs fn(i) for i in [0,n) on at most workers goroutines and
// returns once all invocations completed.
func runParallel(n, workers int, fn func(i int)) {
	runIndexed(n, workers, fn, nil)
}
