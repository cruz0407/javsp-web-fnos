package crawler

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

type fakeParser struct {
	name  string
	parse func(ctx context.Context, m *provider.MovieInfo) error
}

func (f *fakeParser) Name() string { return f.name }
func (f *fakeParser) Site() string {
	if f.name == "javlibfix" {
		return "javlib"
	}
	return f.name
}
func (f *fakeParser) Parse(ctx context.Context, m *provider.MovieInfo) error {
	return f.parse(ctx, m)
}

func registryWith(t *testing.T, providers map[string]*fakeParser) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	for name, p := range providers {
		if err := reg.RegisterProvider(p); err != nil {
			t.Fatalf("RegisterProvider(%s): %v", name, err)
		}
	}
	return reg
}

func goldenEvents(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "events", name+".ndjson"))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	lines := []string{}
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func successParse(ctx context.Context, info *provider.MovieInfo) error {
	info.DVDID = provider.StrPtr("TEST-001")
	info.Title = provider.StrPtr("示例标题")
	info.URL = provider.StrPtr("https://example.test/TEST-001")
	return nil
}

func TestEventsMatchPythonRecordedStreamsLineByLine(t *testing.T) {
	t.Setenv(EnvProgress, "1")
	cases := []struct {
		name       string
		parse      func(ctx context.Context, m *provider.MovieInfo) error
		retry      int
		budget     float64
		skip       map[string]bool
		skipReason map[string]string
	}{
		{name: "success", parse: successParse, retry: 3},
		{name: "not_found", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.NotFoundError("javsp.web.demo", "TEST-001")
		}, retry: 3},
		{name: "duplicate", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.DuplicateError("javsp.web.demo", "TEST-001", 2)
		}, retry: 3},
		{name: "manual_deferred", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.ManualDeferredError("javsp.web.demo", "其他来源已成功，未创建 JavLibrary 人工验证")
		}, retry: 2},
		{name: "blocked", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.BlockedError("javsp.web.demo", "站点拒绝访问")
		}, retry: 2},
		{name: "challenge", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.ChallengeError("javsp.web.demo", "页面返回 CF 挑战")
		}, retry: 2},
		{name: "credential", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.CredentialError("javsp.web.demo", "缺少登录凭据")
		}, retry: 2},
		{name: "permission", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.PermissionError("javsp.web.demo", "仅 VIP 可见")
		}, retry: 2},
		{name: "website", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.WebsiteError("javsp.web.demo", "bad markup")
		}, retry: 2},
		{name: "invalid_response", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.InvalidResponseError("javsp.web.demo", "missing key")
		}, retry: 2},
		{name: "network_exhausted", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.NetworkError("javsp.web.demo", 0, errors.New("temporary network failure"))
		}, retry: 2},
		{name: "http_403", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return &crawlkit.HTTPStatusError{StatusCode: 403, URL: "https://example.test/TEST-001", Body: []byte("forbidden")}
		}, retry: 3},
		{name: "http_404", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return &crawlkit.HTTPStatusError{StatusCode: 404, URL: "https://example.test/TEST-001", Body: []byte("not found")}
		}, retry: 3},
		{name: "skipped", parse: successParse, retry: 2, skip: map[string]bool{"demo": true}},
		{name: "skipped_reason", parse: successParse, retry: 2, skip: map[string]bool{"demo": true},
			skipReason: map[string]string{"demo": "渠道熔断：连续失败"}},
	}
	for _, tc := range cases {
		if tc.name == "network_exhausted" {
			// separate below with attempt counter
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			reg := registryWith(t, map[string]*fakeParser{"demo": {name: "demo", parse: tc.parse}})
			runner := NewRunner(RunnerConfig{
				Retry:         tc.retry,
				Timeout:       time.Duration(10 * float64(time.Second)),
				BudgetSeconds: 5,
				Selection:     []provider.SelectionGroup{{Group: "normal", Names: []string{"demo"}}},
				SkipSources:   tc.skip, SkipReasons: tc.skipReason,
				ModuleName: func(name string) string { return "javsp.web." + name },
			}, reg)
			runner.Writer = &buf
			result, err := runner.Run(context.Background(), &Movie{DVDID: "TEST-001", DataSrc: "normal"})
			if err != nil {
				t.Fatal(err)
			}
			got := splitLines(buf.String())
			want := goldenEvents(t, tc.name)
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("event stream drifted for %s\ngot:\n%s\nwant:\n%s", tc.name, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if tc.name == "success" {
				if info, ok := result.Get("demo"); !ok || info.GetTitle() != "示例标题" {
					t.Fatalf("result missing success info: %v", result)
				}
			}
		})
	}

	t.Run("network_exhausted", func(t *testing.T) {
		var buf bytes.Buffer
		reg := registryWith(t, map[string]*fakeParser{"demo": {name: "demo", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			return provider.NetworkError("javsp.web.demo", 0, errors.New("temporary network failure"))
		}}})
		runner := NewRunner(RunnerConfig{
			Retry: 2, BudgetSeconds: 5,
			Selection: []provider.SelectionGroup{{Group: "normal", Names: []string{"demo"}}},
		}, reg)
		runner.Writer = &buf
		if _, err := runner.Run(context.Background(), &Movie{DVDID: "TEST-001", DataSrc: "normal"}); err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Join(splitLines(buf.String()), "\n"), strings.Join(goldenEvents(t, "network_exhausted"), "\n"); got != want {
			t.Fatalf("network_exhausted drifted\ngot:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("retry_then_success", func(t *testing.T) {
		var buf bytes.Buffer
		var attempts int32
		reg := registryWith(t, map[string]*fakeParser{"demo": {name: "demo", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			if atomic.AddInt32(&attempts, 1) == 1 {
				return provider.NetworkError("javsp.web.demo", 0, errors.New("temporary network failure"))
			}
			m.Title = provider.StrPtr("重试成功")
			return nil
		}}})
		runner := NewRunner(RunnerConfig{
			Retry: 2, BudgetSeconds: 5,
			Selection: []provider.SelectionGroup{{Group: "normal", Names: []string{"demo"}}},
		}, reg)
		runner.Writer = &buf
		result, err := runner.Run(context.Background(), &Movie{DVDID: "TEST-001", DataSrc: "normal"})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Join(splitLines(buf.String()), "\n"), strings.Join(goldenEvents(t, "retry_then_success"), "\n"); got != want {
			t.Fatalf("retry_then_success drifted\ngot:\n%s\nwant:\n%s", got, want)
		}
		if info, _ := result.Get("demo"); info == nil || info.GetTitle() != "重试成功" {
			t.Fatalf("result = %v", info)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		var buf bytes.Buffer
		gate := make(chan struct{})
		var lateCalls int32
		reg := registryWith(t, map[string]*fakeParser{"demo": {name: "demo", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			<-gate
			m.Title = provider.StrPtr("late result")
			_ = EmitEvent(ctx, NewEvent("parser_detail", F("status", "late")))
			atomic.AddInt32(&lateCalls, 1)
			return nil
		}}})
		runner := NewRunner(RunnerConfig{
			Retry: 1, BudgetSeconds: 0.08,
			Selection: []provider.SelectionGroup{{Group: "normal", Names: []string{"demo"}}},
		}, reg)
		runner.Writer = &buf
		started := time.Now()
		result, err := runner.Run(context.Background(), &Movie{DVDID: "TEST-001", DataSrc: "normal"})
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(started); elapsed > 600*time.Millisecond {
			t.Fatalf("round did not honor deadline: %v", elapsed)
		}
		before := buf.String()
		close(gate)
		deadline := time.Now().Add(time.Second)
		for atomic.LoadInt32(&lateCalls) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		if buf.String() != before {
			t.Fatalf("late parser emitted events after deadline:\nbefore:\n%s\nafter:\n%s", before, buf.String())
		}
		if len(result.Order) != 0 {
			t.Fatalf("late parser result published: %v", result)
		}
		if got, want := strings.Join(splitLines(before), "\n"), strings.Join(goldenEvents(t, "timeout"), "\n"); got != want {
			t.Fatalf("timeout events drifted\ngot:\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("cid_with_dvdid_semantics", func(t *testing.T) {
		var buf bytes.Buffer
		reg := registryWith(t, map[string]*fakeParser{
			"cid_site": {name: "cid_site", parse: successParse},
			"fallback": {name: "fallback", parse: func(ctx context.Context, m *provider.MovieInfo) error {
				m.Title = provider.StrPtr("fallback success")
				return nil
			}},
		})
		runner := NewRunner(RunnerConfig{
			Retry: 1, BudgetSeconds: 5,
			Selection: []provider.SelectionGroup{
				{Group: "cid", Names: []string{"cid_site"}},
				{Group: "normal", Names: []string{"fallback"}},
			},
		}, reg)
		runner.Writer = &buf
		movie := &Movie{DVDID: "TEST-001", CID: "test001", DataSrc: "cid"}
		result, err := runner.Run(context.Background(), movie)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(result.Order, ",") != "cid_site" {
			t.Fatalf("cid_with_dvdid order = %v", result.Order)
		}
		if movie.DVDID != "" {
			t.Fatalf("movie.DVDID should be cleared after source title wins: %q", movie.DVDID)
		}
		got := splitLines(buf.String())
		want := goldenEvents(t, "cid_with_dvdid")
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("cid_with_dvdid events mismatch\ngot:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

func splitLines(output string) []string {
	lines := []string{}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestRunnerProgressDisabledEmitsNothing(t *testing.T) {
	t.Setenv(EnvProgress, "0")
	var buf bytes.Buffer
	reg := registryWith(t, map[string]*fakeParser{"demo": {name: "demo", parse: successParse}})
	runner := NewRunner(RunnerConfig{Retry: 1, BudgetSeconds: 2,
		Selection: []provider.SelectionGroup{{Group: "normal", Names: []string{"demo"}}}}, reg)
	runner.Writer = &buf
	if _, err := runner.Run(context.Background(), &Movie{DVDID: "TEST-001", DataSrc: "normal"}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("progress disabled wrote %q", buf.String())
	}
}

func TestRunnerCidFallbackWhenSourceHasNoTitleOrTimesOut(t *testing.T) {
	t.Setenv(EnvProgress, "1")
	var buf bytes.Buffer
	gate := make(chan struct{})
	reg := registryWith(t, map[string]*fakeParser{
		"cid_site": {name: "cid_site", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			m.DVDID = provider.StrPtr("PARTIAL")
			m.Title = provider.StrPtr("incomplete CID title")
			<-gate
			return nil
		}},
		"fallback": {name: "fallback", parse: func(ctx context.Context, m *provider.MovieInfo) error {
			m.Title = provider.StrPtr("fallback success")
			return nil
		}},
	})
	runner := NewRunner(RunnerConfig{
		Retry: 1, BudgetSeconds: 0.08,
		Selection: []provider.SelectionGroup{
			{Group: "cid", Names: []string{"cid_site"}},
			{Group: "normal", Names: []string{"fallback"}},
		},
	}, reg)
	runner.Writer = &buf
	movie := &Movie{DVDID: "TEST-001", CID: "test001", DataSrc: "cid"}
	result, err := runner.Run(context.Background(), movie)
	close(gate)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(result.Order, ",") != "fallback" {
		t.Fatalf("fallback order = %v", result.Order)
	}
	if movie.DataSrc != "normal" || movie.CID != "" {
		t.Fatalf("movie data source after fallback = %+v", movie)
	}
	if info, _ := result.Get("fallback"); info == nil || info.GetTitle() != "fallback success" {
		t.Fatalf("fallback info = %v", info)
	}
}

func TestRunnerPanicRecoveredAsFailedEvent(t *testing.T) {
	t.Setenv(EnvProgress, "1")
	var buf bytes.Buffer
	reg := registryWith(t, map[string]*fakeParser{"demo": {name: "demo", parse: func(ctx context.Context, m *provider.MovieInfo) error {
		panic("boom")
	}}})
	runner := NewRunner(RunnerConfig{Retry: 2, BudgetSeconds: 2,
		Selection: []provider.SelectionGroup{{Group: "normal", Names: []string{"demo"}}}}, reg)
	runner.Writer = &buf
	if _, err := runner.Run(context.Background(), &Movie{DVDID: "TEST-001", DataSrc: "normal"}); err != nil {
		t.Fatal(err)
	}
	output := buf.String()
	if !strings.Contains(output, `"status":"failed"`) || !strings.Contains(output, `"reason":"boom"`) {
		t.Fatalf("panic event missing: %s", output)
	}
	if strings.Contains(output, `"retrying"`) {
		t.Fatalf("panic should not retry: %s", output)
	}
}

func TestRunnerJavlibManualGateDefersUntilOtherSourcesFinish(t *testing.T) {
	t.Setenv(EnvProgress, "1")
	cases := []struct {
		name           string
		otherFails     bool
		wantResultKeys string
		wantJavlibSkip bool
	}{
		{name: "other_succeeds_skips_manual", otherFails: false, wantResultKeys: "other", wantJavlibSkip: true},
		{name: "other_fails_allows_manual", otherFails: true, wantResultKeys: "javlibfix", wantJavlibSkip: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			var mu sync.Mutex
			javlibStarted := make(chan struct{})
			reg := registryWith(t, map[string]*fakeParser{
				"javlibfix": {name: "javlibfix", parse: func(ctx context.Context, m *provider.MovieInfo) error {
					close(javlibStarted)
					if err := AuthorizeManual(ctx); err != nil {
						return err
					}
					m.Title = provider.StrPtr("manual page")
					return nil
				}},
				"other": {name: "other", parse: func(ctx context.Context, m *provider.MovieInfo) error {
					<-javlibStarted
					time.Sleep(30 * time.Millisecond)
					if tc.otherFails {
						return provider.WebsiteError("other", "mock failure")
					}
					m.Title = provider.StrPtr("other success")
					return nil
				}},
			})
			runner := NewRunner(RunnerConfig{
				Retry: 1, BudgetSeconds: 2,
				Selection: []provider.SelectionGroup{{Group: "normal", Names: []string{"javlibfix", "other"}}},
			}, reg)
			runner.Writer = &buf
			result, err := runner.Run(context.Background(), &Movie{DVDID: "TEST-001", DataSrc: "normal"})
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			order := strings.Join(result.Order, ",")
			mu.Unlock()
			if order != tc.wantResultKeys {
				t.Fatalf("result keys = %q, want %q; events:\n%s", order, tc.wantResultKeys, buf.String())
			}
			output := buf.String()
			skipped := strings.Contains(output, `"name":"javsp.web.javlibfix","status":"skipped"`)
			if skipped != tc.wantJavlibSkip {
				t.Fatalf("javlib skipped=%v want=%v events:\n%s", skipped, tc.wantJavlibSkip, output)
			}
			if tc.wantJavlibSkip && !strings.Contains(output, "其他来源已成功，未创建 JavLibrary 人工验证") {
				t.Fatalf("missing deferral reason: %s", output)
			}
		})
	}
}

func TestRunnerSkipFileAndMissingProvider(t *testing.T) {
	t.Setenv(EnvProgress, "1")
	skipFile := filepath.Join(t.TempDir(), "skip.json")
	if err := os.WriteFile(skipFile, []byte(`["demo"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	runner := NewRunner(RunnerConfig{
		Retry: 1, BudgetSeconds: 2,
		Selection: []provider.SelectionGroup{{Group: "normal", Names: []string{"demo", "absent"}}},
		SkipFile:  skipFile,
	}, provider.NewRegistry())
	runner.Writer = &buf
	result, err := runner.Run(context.Background(), &Movie{DVDID: "TEST-001", DataSrc: "normal"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Order) != 0 {
		t.Fatalf("result = %v", result)
	}
	output := buf.String()
	if !strings.Contains(output, `"name":"javsp.web.demo","status":"skipped"`) {
		t.Fatalf("skip file not honored: %s", output)
	}
	if strings.Contains(output, `"name":"javsp.web.absent"`) {
		t.Fatalf("missing provider should stay silent like Python: %s", output)
	}
}
