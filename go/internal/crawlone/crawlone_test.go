package crawlone

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"javsp-go/internal/crawlerconfig"
	"javsp-go/internal/crawlkit"
	"javsp-go/internal/provider"
)

type fakeProvider struct {
	name  string
	err   error
	title string // optional override; defaults to 调试标题
}

func (f *fakeProvider) Name() string { return f.name }
func (f *fakeProvider) Site() string { return crawlerconfig.CrawlerSite(f.name) }
func (f *fakeProvider) Parse(ctx context.Context, m *provider.MovieInfo) error {
	if f.err != nil {
		return f.err
	}
	title := f.title
	if title == "" {
		title = "调试标题"
	}
	m.Title = provider.StrPtr(title)
	m.Cover = provider.StrPtr("https://example.test/cover.jpg")
	m.MarkDynamic("field_sources")
	m.FieldSources = map[string][]string{"title": {"fake"}}
	return nil
}

func TestCrawlOneReadOnlyDebug(t *testing.T) {
	registry := provider.NewRegistry()
	if err := registry.RegisterProvider(&fakeProvider{name: "fake"}); err != nil {
		t.Fatal(err)
	}
	factory, err := crawlkit.NewClientFactory(crawlkit.ClientConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := RunWithOptions(context.Background(), []string{"--crawler", "fake", "--dvdid", "TEST-001"},
		&stdout, &stderr, Options{Registry: registry, Deps: provider.Deps{
			HTTP:    factory,
			Cookies: crawlkit.NewCookieStore(""),
		}})
	if code != ExitOK {
		t.Fatalf("exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "") || stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %s", stderr.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("stdout json: %v\n%s", err, stdout.String())
	}
	if payload["title"] != "调试标题" || payload["dvdid"] != "TEST-001" ||
		payload["cover"] != "https://example.test/cover.jpg" {
		t.Fatalf("payload = %v", payload)
	}
	if _, ok := payload["field_sources"]; !ok {
		t.Fatalf("dynamic keys missing: %v", payload)
	}
}

func TestCrawlOneErrors(t *testing.T) {
	registry := provider.NewRegistry()
	if err := registry.RegisterProvider(&fakeProvider{name: "broken", err: provider.BlockedError("broken", "站点拒绝访问")}); err != nil {
		t.Fatal(err)
	}
	factory, _ := crawlkit.NewClientFactory(crawlkit.ClientConfig{})
	var stdout, stderr bytes.Buffer
	code := RunWithOptions(context.Background(), []string{"--crawler", "broken", "--dvdid", "TEST-001"},
		&stdout, &stderr, Options{Registry: registry, Deps: provider.Deps{HTTP: factory}})
	if code != ExitFailure || stdout.Len() != 0 {
		t.Fatalf("broken code=%d stdout=%q", code, stdout.String())
	}
	if !strings.Contains(stderr.String(), "kind=blocked") || !strings.Contains(stderr.String(), "health=blocked") {
		t.Fatalf("broken stderr = %s", stderr.String())
	}
	// Unknown provider / missing flags / invalid name.
	for _, args := range [][]string{
		{"--crawler", "missing", "--dvdid", "TEST-001"},
		{"--crawler", "fake"},
		{"--dvdid", "TEST-001"},
		{"--crawler", "javbus", "--dvdid", "TEST-001"},
	} {
		stdout.Reset()
		stderr.Reset()
		code = RunWithOptions(context.Background(), args, &stdout, &stderr,
			Options{Registry: provider.NewRegistry(), Deps: provider.Deps{HTTP: factory}})
		if code != ExitUsage && code != ExitProviderAbsent {
			t.Fatalf("args %v exit=%d stderr=%s", args, code, stderr.String())
		}
		if stderr.Len() == 0 {
			t.Fatalf("args %v produced no error message", args)
		}
	}
}
