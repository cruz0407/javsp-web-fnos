package browser

import (
	"context"
	"sync"
	"time"
)

// testClock is the injected monotonic+wall clock pair (fake time advances
// only when the test says so, keeping the PageWatch math deterministic).
type testClock struct {
	mu   sync.Mutex
	mono float64
	wall float64
}

func newTestClock() *testClock { return &testClock{mono: 1000, wall: 1_700_000_000} }

func (c *testClock) nowMono() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *testClock) nowWall() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *testClock) advance(d float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mono += d
	c.wall += d
}

// fakeSession is the zero-network Driver seam: HTML/URL/Eval answers are
// scripted per test. LiveProbe()=false keeps the conservative markup-only
// path (Python fake drivers without execute_script).
type fakeSession struct {
	mu sync.Mutex

	navigateErr     error
	navigateErrOnce bool
	refreshErr      error
	setCookiesErr   error
	liveProbe       bool
	htmlFunc        func() (string, error)
	urlFunc         func() (string, error)
	evalFunc        func(expr string) (any, error)
	defaultHTML     string
	defaultURL      string

	navigated   []string
	refreshes   int
	cookieCalls [][]CookieParam
	closed      bool
}

func (f *fakeSession) LiveProbe() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.liveProbe
}

func (f *fakeSession) SetCookies(ctx context.Context, cookies []CookieParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cookieCalls = append(f.cookieCalls, cookies)
	return f.setCookiesErr
}

func (f *fakeSession) Navigate(ctx context.Context, url string) error {
	f.mu.Lock()
	f.navigated = append(f.navigated, url)
	err := f.navigateErr
	if f.navigateErrOnce {
		f.navigateErr = nil
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return nil
}

func (f *fakeSession) Refresh(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshes++
	return f.refreshErr
}

func (f *fakeSession) HTML(ctx context.Context) (string, error) {
	f.mu.Lock()
	fn := f.htmlFunc
	html := f.defaultHTML
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return html, nil
}

func (f *fakeSession) URL(ctx context.Context) (string, error) {
	f.mu.Lock()
	fn := f.urlFunc
	u := f.defaultURL
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return u, nil
}

func (f *fakeSession) Eval(ctx context.Context, expr string) (any, error) {
	f.mu.Lock()
	fn := f.evalFunc
	f.mu.Unlock()
	if fn != nil {
		return fn(expr)
	}
	return nil, nil
}

func (f *fakeSession) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeSession) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *fakeSession) refreshCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refreshes
}

func (f *fakeSession) cookieCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.cookieCalls)
}

// fakeFactory records launches and hands out scripted sessions.
type fakeFactory struct {
	mu       sync.Mutex
	sessions []*fakeSession
	proxies  []string
	err      error
}

func (f *fakeFactory) factory(proxy string) (Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	f.proxies = append(f.proxies, proxy)
	s := f.sessions[len(f.proxies)-1]
	return s, nil
}

func (f *fakeFactory) launches() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.proxies)
}

// recordingRevoker captures DesktopHub.Revoke calls.
type recordingRevoker struct {
	mu      sync.Mutex
	revoked []string
}

func (r *recordingRevoker) Revoke(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revoked = append(r.revoked, sessionID)
}

func (r *recordingRevoker) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.revoked...)
}

// blockingLease is a DesktopLease the test opens explicitly.
type blockingLease struct {
	ch      chan struct{}
	released chan struct{}
	once    sync.Once
}

func newBlockingLease() *blockingLease {
	return &blockingLease{ch: make(chan struct{}, 1), released: make(chan struct{}, 8)}
}

func (l *blockingLease) Acquire(ctx context.Context) error {
	select {
	case l.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *blockingLease) Release() error {
	select {
	case <-l.ch:
	default:
	}
	l.once.Do(func() {})
	select {
	case l.released <- struct{}{}:
	default:
	}
	return nil
}

// waitJobState polls Result until the job leaves "pending".
func waitJobState(t testingT, m *Manager, token, jobID string, timeout time.Duration) jobOutcome {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		state, err := m.Result(context.Background(), token, jobID)
		if err == nil && state.State != "pending" && state.State != "" {
			return jobOutcome{state: state.State, result: state.Result, errMsg: state.Error, code: state.ErrorCode}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish within %s", jobID, timeout)
	return jobOutcome{}
}

type jobOutcome struct {
	state  string
	result map[string]any
	errMsg string
	code   string
}

// testingT is the subset of *testing.T used by helpers (keeps go vet happy).
type testingT interface {
	Helper()
	Fatalf(format string, args ...any)
}

// waitPhase polls Status until the session reaches one of the phases.
func waitPhase(t testingT, m *Manager, sessionID string, timeout time.Duration, phases ...string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rows, err := m.Status(context.Background())
		if err == nil {
			for _, row := range rows {
				if row["id"] == sessionID {
					phase, _ := row["phase"].(string)
					for _, want := range phases {
						if phase == want {
							return row
						}
					}
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("session %s never reached phases %v", sessionID, phases)
	return nil
}

// sessionIDFromJob finds the live/terminal session row for a scope.
func sessionIDFromJob(t testingT, m *Manager, scope string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rows, _ := m.Status(context.Background())
		for _, row := range rows {
			if row["scope"] == scope {
				if id, ok := row["id"].(string); ok && id != "" {
					return id
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no session row for scope %s", scope)
	return ""
}