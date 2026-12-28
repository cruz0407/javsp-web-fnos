package discovery

import (
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type queueProvider struct {
	seamProvider
	fetch func(string) (any, error)
}

func (p *queueProvider) Fetch(_ string, period string) (any, error) { return p.fetch(period) }
func queueCache(t *testing.T, fetch func(string) (any, error)) *RankingCache {
	c := NewRankingCache(filepath.Join(t.TempDir(), "cache.json"), nil)
	c.RegisterProvider(&queueProvider{seamProvider: seamProvider{sources: []map[string]any{{"id": "fixture", "periods": []string{"one", "two"}}}}, fetch: fetch})
	return c
}
func TestQueueForcedReads(t *testing.T) {
	for _, mode := range []string{"ok", "failure", "superseded"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			c := queueCache(t, func(string) (any, error) {
				if calls.Add(1) == 1 {
					close(entered)
					<-release
					if mode == "failure" {
						return nil, errors.New("fixture failure")
					}
				}
				return []string{"TEST-001"}, nil
			})
			ticks := make(chan struct{}, 32)
			c.Clock = func() float64 { ticks <- struct{}{}; return 100 }
			results := make(chan error, 5)
			get := func() { _, err := c.Get("fixture", nil, true); results <- err }
			go get()
			<-entered
			<-ticks
			// A retry after a failed/superseded flight may finish before another
			// waiter is scheduled. Only count requests proven to overlap.
			n := 2
			if mode == "ok" {
				n = 5
			}
			for i := 1; i < n; i++ {
				go get()
				select {
				case <-ticks:
				case <-time.After(3 * time.Second):
					close(release)
					t.Fatal("waiter did not reach cache")
				}
			}
			if mode == "superseded" {
				if _, err := c.ImportItems("fixture", "one", []string{"TEST-002"}, "https://provider.example.invalid/fixture/one", "", "full", 1); err != nil {
					close(release)
					t.Fatal(err)
				}
			}
			close(release)
			failures := 0
			for i := 0; i < n; i++ {
				if <-results != nil {
					failures++
				}
			}
			want := int32(1)
			if mode != "ok" {
				want = 2
			}
			if calls.Load() != want || (failures == 1) != (mode == "failure") || failures > 1 {
				t.Fatalf("calls=%d failures=%d", calls.Load(), failures)
			}
			if _, err := c.Get("fixture", nil, true); err != nil || calls.Load() != want+1 {
				t.Fatal("sequential refresh was merged")
			}
		})
	}
}
func TestQueueDifferentPeriods(t *testing.T) {
	entered, release := make(chan struct{}, 2), make(chan struct{})
	c := queueCache(t, func(string) (any, error) { entered <- struct{}{}; <-release; return []string{"TEST-001"}, nil })
	results := make(chan error, 2)
	for _, p := range []string{"one", "two"} {
		go func(period string) { _, err := c.Get("fixture", &period, true); results <- err }(p)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("network serialized across keys")
		}
	}
	close(release)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if len(c.readStored()) != 2 {
		t.Fatal("lost concurrent board write")
	}
}
