package imaging

import (
	"fmt"
	"image"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Shared JPEG decode across the two cold-detail passes (210).
//
// A cold film detail page decodes every still twice within a few hundred
// milliseconds: once inside artwork.computeStill for the placeholder verdict and
// dedup signature (17 stills x ~50ms), and again inside WriteDerivative when the
// page's six fanart/{i}?width=320 slice requests derive their thumbnails. Both
// decodes read the same bytes.
//
// SharedDecode lets the second caller join the first one's decode instead of
// repeating it. The key is the source's stat vector, so a different file
// never shares; a finished value stays available for a short TTL so a slice
// request that arrives just after the signature pass still reuses it, and is
// dropped by a timer afterwards so nothing stays resident between pages.
//
// Callers must treat the returned image as read-only (Thumbnail,
// PillowLanczosRGB32 and placeholderFromImage all do).

// decodeShareTTL bounds how long a finished decode is offered to later callers.
// The detail page's signature pass and its slice requests overlap within tens
// of milliseconds; anything older is a different page.
var decodeShareTTL = 2 * time.Second

// decodeShareMaxEntries bounds the decoded pixels held at once (an entry for a
// 1920x1080 4:2:0 JPEG is ~3MB).
var decodeShareMaxEntries = 4

type decodeFlight struct {
	ready    chan struct{}
	img      image.Image
	err      error
	at       time.Time
	finished bool
}

var decodeShare = struct {
	mu      sync.Mutex
	flights map[string]*decodeFlight
}{flights: map[string]*decodeFlight{}}

// decode counters: decodes = real DecodeBytes calls, joins = callers that
// reused a shared result (in flight or just finished). Tests and the cold
// detail benchmark read them to prove the second pass is not decoding twice.
var sharedDecodeDecodes atomic.Int64
var sharedDecodeJoins atomic.Int64

// SharedDecodeStats returns (decodes, joins) since process start.
func SharedDecodeStats() (int64, int64) {
	return sharedDecodeDecodes.Load(), sharedDecodeJoins.Load()
}

// DecodeShareKey builds the stat-vector key for srcInfo (nil falls back to a
// stat, and an error yields "" = no sharing).
func DecodeShareKey(path string, info os.FileInfo) string {
	if path == "" {
		return ""
	}
	if info == nil {
		var err error
		info, err = os.Stat(path)
		if err != nil {
			return ""
		}
	}
	return fmt.Sprintf("%s|%d|%d", AbsolutePath(path), info.Size(), info.ModTime().UnixNano())
}

// SharedDecode decodes content, sharing the result (and any in-flight decode)
// with other callers holding the same key. An empty key decodes directly.
func SharedDecode(key string, content []byte) (image.Image, error) {
	if key == "" {
		return DecodeBytes(content)
	}
	decodeShare.mu.Lock()
	if flight, ok := decodeShare.flights[key]; ok {
		sharedDecodeJoins.Add(1)
		if flight.finished {
			img, err := flight.img, flight.err
			decodeShare.mu.Unlock()
			return img, err
		}
		ready := flight.ready
		decodeShare.mu.Unlock()
		<-ready
		return flight.img, flight.err
	}
	flight := &decodeFlight{ready: make(chan struct{})}
	decodeShare.flights[key] = flight
	decodeShare.mu.Unlock()

	// The owner always publishes its outcome and wakes waiters, even if the
	// decode panics: a waiter blocked on ready would otherwise never return
	// (a cancelled/aborted request must not leave the next one hanging).
	finished := false
	finish := func(img image.Image, err error) {
		if finished {
			return
		}
		finished = true
		decodeShare.mu.Lock()
		flight.img, flight.err, flight.at, flight.finished = img, err, time.Now(), true
		decodeShareEvictLocked(key)
		decodeShare.mu.Unlock()
		close(flight.ready)
		time.AfterFunc(decodeShareTTL, func() { dropSharedDecode(key, flight) })
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			finish(nil, fmt.Errorf("decode panic: %v", recovered))
			panic(recovered)
		}
	}()

	sharedDecodeDecodes.Add(1)
	img, err := DecodeBytes(content)
	finish(img, err)
	return img, err
}

// dropSharedDecode removes a finished entry once its TTL elapsed, so a shared
// decode never stays resident between pages.
func dropSharedDecode(key string, flight *decodeFlight) {
	decodeShare.mu.Lock()
	if current, ok := decodeShare.flights[key]; ok && current == flight {
		delete(decodeShare.flights, key)
	}
	decodeShare.mu.Unlock()
}

// decodeShareEvictLocked bounds the table: drop expired entries first, then the
// oldest finished ones until the cap holds. The entry just inserted is kept.
func decodeShareEvictLocked(keep string) {
	now := time.Now()
	for key, flight := range decodeShare.flights {
		if key == keep || !flight.finished {
			continue
		}
		if now.Sub(flight.at) > decodeShareTTL {
			delete(decodeShare.flights, key)
		}
	}
	for len(decodeShare.flights) > decodeShareMaxEntries {
		var oldestKey string
		var oldest *decodeFlight
		for key, flight := range decodeShare.flights {
			if key == keep || !flight.finished {
				continue
			}
			if oldest == nil || flight.at.Before(oldest.at) {
				oldest, oldestKey = flight, key
			}
		}
		if oldest == nil {
			break
		}
		delete(decodeShare.flights, oldestKey)
	}
}