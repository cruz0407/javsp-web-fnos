package browser

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testBoardURL = "https://www.f101w.com/cn/vl_mostwanted.php?&mode=1&page=1"

// javLibraryShellHTML is a sanitized 5666-byte navigation/login shell: it is
// page_problem-clean and has body content, but zero ranking list markers
// (no video/videos/videothumblist/id classes), matching the 195 captured shell.
func javLibraryShellHTML() string {
	head := `<!DOCTYPE html><html><head><title>JavLibrary</title>` +
		`<meta charset="utf-8"><link rel="stylesheet" href="/css/main.css">` +
		`<script>var shellPad = "`
	tail := `";</script></head><body>` +
		`<div class="nav"><a href="/cn/">Home</a><a href="/cn/login">Login</a></div>` +
		`<div class="notice">TT-013</div>` +
		`<div class="content"><p>Loading board.</p></div>` +
		`</body></html>`
	pad := 5666 - len(head) - len(tail)
	if pad < 0 {
		pad = 0
	}
	return head + strings.Repeat("x", pad) + tail
}

// javLibraryBoardHTML builds a sanitized ranking page with one parser-visible
// row. No real titles/codes are used.
func javLibraryBoardHTML() string {
	return `<html><head><title>JavLibrary</title></head><body>` +
		`<div class="nav"><a href="/cn/">Home</a></div>` +
		`<div class="videothumblist"><div class="videos">` +
		`<div class="video"><a href="./TST-001.html"><div class="id">TST-001</div>` +
		`<div class="title">Synthetic title</div>` +
		`<img src="https://pics.dmm.co.jp/TST-001.jpg"></a></div>` +
		`</div></div></body></html>`
}

func TestPageListReady(t *testing.T) {
	shell := javLibraryShellHTML()
	board := javLibraryBoardHTML()
	cases := []struct {
		name string
		html string
		want bool
	}{
		{"5666-byte nav/login shell", shell, false},
		{"full board", board, true},
		{"container only", `<html><body><div class="videothumblist"></div></body></html>`, false},
		{"video without id", `<html><body><div class="videos"><div class="video"></div></div></body></html>`, false},
		{"script payload markers do not count", `<html><body><script>var s='<div class="videos"><div class="video"><div class="id">'</script></body></html>`, false},
		{"head-only", headOnlySkeletonHTML, false},
	}
	for _, tc := range cases {
		if got := pageListReady(tc.html); got != tc.want {
			t.Errorf("%s: pageListReady=%v want %v", tc.name, got, tc.want)
		}
	}
	if len(shell) != 5666 {
		t.Fatalf("shell fixture bytes = %d, want 5666", len(shell))
	}
}

func TestJavLibraryBoardURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{testBoardURL, true},
		{"https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1", true},
		{"https://javlibrary.com/cn/vl_mostwanted.php?mode=2&page=2", true},
		{"https://www.f101w.com/cn/vl_mostwanted.php.evil", false},
		{"https://www.example.com/cn/vl_mostwanted.php", false},
		{"https://missav.live/cn/weekly-hot", false},
		{"not-a-url", false},
	}
	for _, tc := range cases {
		if got := javLibraryBoardURL(tc.url); got != tc.want {
			t.Errorf("javLibraryBoardURL(%q)=%v want %v", tc.url, got, tc.want)
		}
	}
}

// TestJavLibraryShellWaitsForList is the 195 browser regression: the first
// reads are the clean 5.6KB shell (even with readyState "complete"), the list
// appears on a later read, and the session must return the full board.
func TestJavLibraryShellWaitsForList(t *testing.T) {
	shell := javLibraryShellHTML()
	board := javLibraryBoardHTML()
	var reads int32
	s := &fakeSession{
		defaultURL: testBoardURL,
		htmlFunc: func() (string, error) {
			if atomic.AddInt32(&reads, 1) <= 2 {
				return shell, nil
			}
			return board, nil
		},
		evalFunc: func(expr string) (any, error) {
			if expr == readyStateJS {
				return "complete", nil
			}
			return nil, nil
		},
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := New(Config{DriverFactory: ff.factory, Lease: NewLocalLease()})
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, testBoardURL, 30, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.state != "done" {
		t.Fatalf("board shell flow = %q (%q)", out.state, out.errMsg)
	}
	response, _ := out.result["response"].(string)
	if response != board {
		t.Fatalf("result must be the full board, got %d bytes (shell=%d bytes)", len(response), len(shell))
	}
	if got := atomic.LoadInt32(&reads); got < 3 {
		t.Fatalf("expected re-reads past the shell, got %d reads", got)
	}
	m.Shutdown()
}

// TestJavLibraryBoardWaitsForReadyState: a board that already has list markers
// while document.readyState is still "loading" must not be returned until the
// document finishes loading.
func TestJavLibraryBoardWaitsForReadyState(t *testing.T) {
	board := javLibraryBoardHTML()
	var reads int32
	s := &fakeSession{
		defaultURL: testBoardURL,
		htmlFunc: func() (string, error) {
			atomic.AddInt32(&reads, 1)
			return board, nil
		},
		evalFunc: func(expr string) (any, error) {
			if expr == readyStateJS {
				if atomic.LoadInt32(&reads) == 1 {
					return "loading", nil
				}
				return "complete", nil
			}
			return nil, nil
		},
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := New(Config{DriverFactory: ff.factory, Lease: NewLocalLease()})
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, testBoardURL, 30, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.state != "done" {
		t.Fatalf("loading board flow = %q (%q)", out.state, out.errMsg)
	}
	if response, _ := out.result["response"].(string); response != board {
		t.Fatalf("result = %d bytes, want full board", len(response))
	}
	if got := atomic.LoadInt32(&reads); got < 2 {
		t.Fatalf("expected a re-read while readyState=loading, got %d reads", got)
	}
	m.Shutdown()
}

// TestJavLibraryBoardShellFallback: a board shell that never gains the list is
// returned as done only after the bounded fallback window, so the verification
// layer can retry once instead of waiting out the whole session budget.
func TestJavLibraryBoardShellFallback(t *testing.T) {
	clock := newTestClock()
	shell := javLibraryShellHTML()
	var reads int32
	s := &fakeSession{
		defaultURL: testBoardURL,
		htmlFunc: func() (string, error) {
			atomic.AddInt32(&reads, 1)
			clock.advance(8)
			return shell, nil
		},
		evalFunc: func(expr string) (any, error) {
			if expr == readyStateJS {
				return "complete", nil
			}
			return nil, nil
		},
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, testBoardURL, 30, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.state != "done" {
		t.Fatalf("shell fallback flow = %q (%q)", out.state, out.errMsg)
	}
	if response, _ := out.result["response"].(string); response != shell {
		t.Fatalf("fallback must return the latest clean page, got %d bytes", len(response))
	}
	if got := atomic.LoadInt32(&reads); got != 3 {
		t.Fatalf("expected bounded fallback after 3 reads, got %d", got)
	}
	m.Shutdown()
}
