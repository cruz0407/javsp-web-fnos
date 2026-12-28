package dlmgr

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type queueTransport func(*http.Request) (*http.Response, error)

func (f queueTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type waitingPoll struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (w *waitingPoll) Done() <-chan struct{} {
	w.once.Do(func() { close(w.waiting) })
	return w.Context.Done()
}

func TestQueuePollOverlap(t *testing.T) {
	for _, mode := range []string{"pages", "background", "foreground", "failure", "cancel", "generation", "client", "partial", "ledger", "replacement", "identity"} {
		t.Run(mode, func(t *testing.T) {
			env := newTestEnv(t, false, 0)
			svc := env.newService()
			n := 1
			blockAt := int32(1)
			if mode == "pages" {
				n = 10
			}
			if mode == "partial" {
				n = 2
				blockAt = 2
			}
			var id string
			for i := 1; i <= n; i++ {
				job, _ := env.submit(svc, fmt.Sprintf("magnet:?xt=urn:btih:%040x&dn=fixture", i+100))
				id = job.ID
			}
			// A queued background poll must still reconcile a different, terminal
			// job even when every active GET was shared with the page.
			if mode == "foreground" {
				job, files := env.stageLocalDone(svc, 1, "fixture", true)
				env.setScrapeState(svc, job.ID, ScrapeState{Status: scrapeSubmitting, ExternalRef: job.ID, Files: files})
			}
			before := len(env.service.getCallList())
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			var attempts atomic.Int32
			if mode == "ledger" {
				svc.deps.WriteJobsFile = func(string, []byte, os.FileMode) error { return fmt.Errorf("fixture write fault") }
			}
			svc.client.http = &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
				if attempts.Add(1) == blockAt {
					close(entered)
					<-release
					if mode == "failure" {
						return nil, fmt.Errorf("mock failure")
					}
				}
				return http.DefaultTransport.RoundTrip(r)
			})}
			run := func(ctx context.Context, background bool, done chan struct{}) {
				defer close(done)
				if background {
					svc.PollOnce(ctx)
				} else {
					svc.RefreshActiveJobs(ctx)
				}
			}
			leader, follower := make(chan struct{}), make(chan struct{})
			go run(context.Background(), mode == "background", leader)
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("no leader GET")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := &waitingPoll{Context: ctx, waiting: make(chan struct{})}
			go run(w, mode == "foreground", follower)
			select {
			case <-w.waiting:
			case <-time.After(time.Second):
				unblock()
				<-leader
				<-follower
				t.Fatal("poll wait not cancellable")
			}
			if mode == "cancel" {
				cancel()
				select {
				case <-follower:
				case <-time.After(time.Second):
					t.Fatal("waiter blocked")
				}
			}
			svc.mu.Lock()
			if mode == "replacement" {
				replacement := *svc.jobs[id]
				svc.jobs[id] = &replacement
			}
			if mode == "identity" {
				svc.cfg.ServiceIdentity = "fixture-next"
				svc.jobs[id].ServiceIdentity = "fixture-next"
			}
			if mode == "generation" {
				svc.bumpJobGenLocked(id)
			}
			if mode == "client" {
				svc.client = newServiceClient(svc.cfg, svc.deps.HTTPClient)
			}
			svc.mu.Unlock()
			unblock()
			<-leader
			<-follower
			want := n
			if mode == "generation" || mode == "client" || mode == "partial" || mode == "ledger" || mode == "replacement" || mode == "identity" {
				want++
			}
			if got := len(env.service.getCallList()) - before; got != want {
				t.Fatalf("GET count=%d want %d", got, want)
			}
			if mode == "foreground" && (env.scanCount() != 1 || env.totalTaskCount() != 1) {
				t.Fatal("queued reconciliation lost or duplicated")
			}
			if svc.Jobs()[0].PollError != "" {
				t.Fatal("failed read was reused")
			}
			svc.RefreshActiveJobs(context.Background())
			if len(env.service.getCallList())-before != want+n {
				t.Fatal("non-overlapping refresh was merged")
			}
		})
	}
}
