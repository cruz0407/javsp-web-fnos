package browser

import (
	"bufio"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// headOnlySkeletonHTML is the verbatim 372-byte-class f101w skeleton captured
// by the P3b-linux CI A/B (go/internal/browser/ci-evidence/final/ab-html/
// f101w-go.html, runs 50031768549/50038973383): a page_problem-clean document
// with only <head> (title/meta/favicon/CSS/jQuery loader) and NO body — the
// site JS builds the body after load. rod's fast CDP reads hit this before
// materialization and the old read loop returned it as done (Go f101w 0/3).
const headOnlySkeletonHTML = `<html lang="zh-cn" dir="ltr"><head>
<title>评价最高的影片 - JAVLibrary</title>
<meta http-equiv="Content-Type" content="text/html; charset=utf-8">
<link rel="shortcut icon" href="/favicon.ico">
<link href="../js/main.css?1796407200" type="text/css" rel="stylesheet">
<script src="../js/jquerylibrary.min.js?1796407200" type="text/javascript"></script></head></html>`

// TestPageContentReady locks the acceptance-gate-2 content boundary: a
// page_problem-clean document is only "ready" once body content (elements or
// non-whitespace text, explicit or parser-implied body) has materialized.
// Head metadata and script/style/template/noscript payloads never count.
func TestPageContentReady(t *testing.T) {
	cases := []struct {
		name string
		html string
		want bool
	}{
		{"f101w head-only skeleton (CI evidence)", headOnlySkeletonHTML, false},
		{"clean ranking page", cleanHTML, true},
		{"empty body", `<html><head><title>t</title></head><body></body></html>`, false},
		{"whitespace-only body", "<html><head><title>t</title></head><body> \n\t </body></html>", false},
		{"script-only body (JS not rendered yet)", `<html><head><title>t</title></head><body><script>buildPage();</script></body></html>`, false},
		{"noscript-only body", `<html><head><title>t</title></head><body><noscript>enable javascript</noscript></body></html>`, false},
		{"comment-only body", `<html><head><title>t</title></head><body><!-- pending --></body></html>`, false},
		{"head-only without body tag", `<html><head><meta charset="utf-8"><title>t</title><link rel="stylesheet" href="a.css"></head></html>`, false},
		{"bare text implies body", `<html><head><title>t</title></head>hello</html>`, true},
		{"small text body", `<body>OK</body>`, true},
		{"empty div still materialized body", `<html><body><div id="app"></div></body></html>`, true},
		{"image-only body", `<html><body><img src="cover.jpg"></body></html>`, true},
		{"frameset document", `<html><head><title>t</title></head><frameset><frame src="a.html"></frameset></html>`, true},
		{"uppercase tags", `<HTML><HEAD><TITLE>t</TITLE></HEAD><BODY><DIV>x</DIV></BODY></HTML>`, true},
		{"head content elements stay head", `<html><head><title>t</title><div>not body</div></head><body></body></html>`, false},
		{"empty document", ``, false},
	}
	for _, tc := range cases {
		if got := pageContentReady(tc.html); got != tc.want {
			t.Errorf("%s: pageContentReady=%v want %v", tc.name, got, tc.want)
		}
	}
}

// TestHeadOnlySkeletonNotDone is the acceptance-gate-2 regression: the fake
// driver serves the CI skeleton for the first reads (rod-fast-read timing),
// then the materialized page. The session must keep re-reading and return the
// real page — never the skeleton.
func TestHeadOnlySkeletonNotDone(t *testing.T) {
	var reads int32
	s := &fakeSession{
		defaultURL: targetURL,
		htmlFunc: func() (string, error) {
			if atomic.AddInt32(&reads, 1) <= 2 {
				return headOnlySkeletonHTML, nil
			}
			return cleanHTML, nil
		},
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := New(Config{DriverFactory: ff.factory, Lease: NewLocalLease()})
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 30, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.state != "done" {
		t.Fatalf("head-only flow = %q (%q)", out.state, out.errMsg)
	}
	response, _ := out.result["response"].(string)
	if response != cleanHTML {
		t.Fatalf("result must be the materialized page, got %d bytes (skeleton=%d bytes)", len(response), len(headOnlySkeletonHTML))
	}
	if atomic.LoadInt32(&reads) < 3 {
		t.Fatalf("expected re-reads past the skeleton, got %d reads", atomic.LoadInt32(&reads))
	}
	m.Shutdown()
}

// TestHeadOnlySkeletonUntilDeadline: a page that never materializes body
// content must end through the session deadline (timeout), never as done
// with the skeleton (zero parseable rows must not reach the importer).
func TestHeadOnlySkeletonUntilDeadline(t *testing.T) {
	clock := newTestClock()
	var reads int32
	s := &fakeSession{
		defaultURL: targetURL,
		htmlFunc: func() (string, error) {
			atomic.AddInt32(&reads, 1)
			clock.advance(20)
			return headOnlySkeletonHTML, nil
		},
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := testManager(clock, ff, nil, nil)
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 30, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.state != "error" || out.code != "timeout" {
		t.Fatalf("persistent skeleton = %q code=%q err=%q, want error/timeout", out.state, out.code, out.errMsg)
	}
	if out.result != nil {
		t.Fatalf("skeleton must never be returned as a result: %v", out.result)
	}
	if atomic.LoadInt32(&reads) < 2 {
		t.Fatalf("expected re-reads until the deadline, got %d", atomic.LoadInt32(&reads))
	}
	rows, _ := m.Status(context.Background())
	found := false
	for _, row := range rows {
		if row["scope"] == "task" {
			found = true
			if row["terminal_reason"] != "timeout" {
				t.Fatalf("terminal row = %v", row)
			}
		}
	}
	if !found {
		t.Fatal("terminal record missing")
	}
	m.Shutdown()
}

// TestHeadOnlyGateDisabledLegacySemantics: the diagnostic escape hatch
// (JAVSP_BROWSER_CONTENT_GATE=off / Config.ContentGate=false) restores the
// exact Python first-clean-page semantics — the skeleton is returned as done
// (the P3b-linux 0/3 root cause, reproducible on demand for A/B attribution).
func TestHeadOnlyGateDisabledLegacySemantics(t *testing.T) {
	off := false
	var reads int32
	s := &fakeSession{
		defaultURL: targetURL,
		htmlFunc: func() (string, error) {
			atomic.AddInt32(&reads, 1)
			return headOnlySkeletonHTML, nil
		},
	}
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := New(Config{DriverFactory: ff.factory, Lease: NewLocalLease(), ContentGate: &off})
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 30, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.state != "done" {
		t.Fatalf("legacy semantics = %q (%q), want done", out.state, out.errMsg)
	}
	if response, _ := out.result["response"].(string); response != headOnlySkeletonHTML {
		t.Fatalf("legacy semantics must return the first clean page, got %d bytes", len(response))
	}
	if atomic.LoadInt32(&reads) != 1 {
		t.Fatalf("legacy semantics must not re-read, got %d reads", atomic.LoadInt32(&reads))
	}
	m.Shutdown()
}

// TestContentGateEnvDefault mirrors stealthEnabled: on unless explicitly
// disabled; Config.ContentGate overrides the env.
func TestContentGateEnvDefault(t *testing.T) {
	t.Setenv("JAVSP_BROWSER_CONTENT_GATE", "")
	if !contentGateEnabled(Config{}) {
		t.Fatal("content gate must default on")
	}
	for _, value := range []string{"0", "false", "off", "no", " OFF "} {
		t.Setenv("JAVSP_BROWSER_CONTENT_GATE", value)
		if contentGateEnabled(Config{}) {
			t.Fatalf("gate must be off for %q", value)
		}
	}
	t.Setenv("JAVSP_BROWSER_CONTENT_GATE", "off")
	on := true
	if !contentGateEnabled(Config{ContentGate: &on}) {
		t.Fatal("Config.ContentGate must override the env")
	}
}

// TestDefaultLeaseFetchAcquiresRelease proves the wired default-lease path
// (Config.Lease nil -> DefaultDesktopLease) really speaks the supervisor
// browser-acquire/browser-release protocol end-to-end during a fetch: the
// P3b-linux supervisor commands are effective on the go engine path, not
// only in the abrun harness. Unix-socket based; skipped where AF_UNIX
// listeners are unavailable (the net.Pipe protocol tests cover those hosts).
func TestDefaultLeaseFetchAcquiresRelease(t *testing.T) {
	// Windows AF_UNIX caps the socket path (~108 bytes); keep it short.
	dir, err := os.MkdirTemp("", "jvsp-x-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("AF_UNIX listener unavailable: %v", err)
	}
	defer ln.Close()
	t.Setenv("JAVSP_XDESKTOP_CONTROL", sock)

	var acquired, released int32
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		line, err := reader.ReadString('\n')
		if err != nil || !strings.HasPrefix(line, "browser-acquire ") {
			t.Errorf("unexpected acquire command %q (err=%v)", line, err)
			return
		}
		atomic.AddInt32(&acquired, 1)
		_, _ = conn.Write([]byte("ok\n"))
		line, err = reader.ReadString('\n')
		if err != nil || strings.TrimSpace(line) != "browser-release" {
			t.Errorf("unexpected release command %q (err=%v)", line, err)
			return
		}
		atomic.AddInt32(&released, 1)
		_, _ = conn.Write([]byte("ok\n"))
	}()

	if _, ok := DefaultDesktopLease().(*XDesktopLease); !ok {
		t.Fatal("configured control socket must select the cross-process lease")
	}
	s := cleanSession()
	ff := &fakeFactory{sessions: []*fakeSession{s}}
	m := New(Config{DriverFactory: ff.factory}) // Lease nil: the wired default
	token := registerToken(t, m, "task", 180)
	jobID, err := m.Start(context.Background(), token, targetURL, 30, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	out := waitJobState(t, m, token, jobID, 15*time.Second)
	if out.state != "done" {
		t.Fatalf("default-lease flow = %q (%q)", out.state, out.errMsg)
	}
	// Success keeps the driver for idle reuse; the lease releases when the
	// driver closes (scope close here).
	if err := m.CloseScope(context.Background(), "task"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&released) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(&acquired) != 1 || atomic.LoadInt32(&released) != 1 {
		t.Fatalf("supervisor conversation acquired=%d released=%d, want 1/1", acquired, released)
	}
	m.Shutdown()
}

// TestHeadOnlySkeletonFixtureMatchesEvidence keeps the embedded fixture honest
// against the archived CI HTML (when the evidence file is present).
func TestHeadOnlySkeletonFixtureMatchesEvidence(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("ci-evidence", "final", "ab-html", "f101w-go.html"))
	if err != nil {
		t.Skipf("CI evidence not available: %v", err)
	}
	// The checkout may CRLF-normalize the archived HTML (core.autocrlf);
	// compare content, not line endings.
	normalize := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	if normalize(string(data)) != normalize(headOnlySkeletonHTML) {
		t.Fatal("embedded skeleton fixture drifted from the archived CI evidence")
	}
}
