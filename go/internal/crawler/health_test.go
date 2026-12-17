package crawler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/sidecar"
)

func TestRecordLineReusesSidecarHealthAndMatchesPythonStreams(t *testing.T) {
	service := sidecar.NewHealthService(t.TempDir())
	data, err := os.ReadFile(filepath.Join("testdata", "events", "blocked.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !RecordLine(service, line) {
			t.Fatalf("RecordLine rejected valid line: %s", line)
		}
	}
	rows := service.HealthOverview([]string{"demo"})
	if len(rows) != 1 {
		t.Fatalf("rows = %v", rows)
	}
	row := rows[0]
	if row.Source != "demo" || row.Status != "blocked" || row.StatusCode != 0 {
		t.Fatalf("health row = %+v", row)
	}
	if row.ScrapeSamples != 1 || row.ScrapeFailures != 1 || row.ConsecutiveFailures != 1 {
		t.Fatalf("health counters = %+v", row)
	}
	if row.Stage != "" && row.Stage != "crawler" {
		t.Fatalf("unexpected stage %q", row.Stage)
	}
	// Second failure trips the breaker (threshold 2), exactly like sidecar health.
	second := `JAVSP_PROGRESS {"stage":"crawler","name":"javsp.web.demo","status":"failed","reason":"站点拒绝访问","health_status":"blocked"}`
	if !RecordLine(service, second) {
		t.Fatal("RecordLine second failed")
	}
	row = service.HealthOverview([]string{"demo"})[0]
	if row.Breaker != sidecar.BreakerOpen || row.Trips != 1 {
		t.Fatalf("breaker after two failures = %+v", row)
	}
	if skipped := service.SkippedSources(); len(skipped) != 1 || skipped[0] != "demo" {
		t.Fatalf("skipped sources = %v", skipped)
	}
	// Skipped events only update last_skipped_at.
	skippedService := sidecar.NewHealthService(t.TempDir())
	recordLine(t, skippedService, `JAVSP_PROGRESS {"stage":"crawler","name":"javsp.web.demo","status":"skipped","reason":"x"}`)
	row = skippedService.HealthOverview([]string{"demo"})[0]
	if row.Status != "unchecked" || row.LastSkippedAt == "" || row.ScrapeSamples != 0 {
		t.Fatalf("skipped health row = %+v", row)
	}
}

func recordLine(t *testing.T, service *sidecar.HealthService, line string) {
	t.Helper()
	if !RecordLine(service, line) {
		t.Fatalf("RecordLine failed: %s", line)
	}
}

func TestRecordEventAndParseEventLinePreserveOrder(t *testing.T) {
	line := `JAVSP_PROGRESS {"stage":"crawler","name":"javsp.web.demo","status":"success","dvdid":"TEST-001","title":"示例","url":null}`
	event, ok := ParseEventLine(line)
	if !ok || event.Stage != StageCrawler {
		t.Fatalf("ParseEventLine = %+v, %v", event, ok)
	}
	if event.StringField(FieldName) != "javsp.web.demo" || event.StringField(FieldStatus) != "success" {
		t.Fatalf("event fields = %+v", event.Fields)
	}
	formatted, err := FormatLine(event)
	if err != nil {
		t.Fatal(err)
	}
	if formatted != line {
		t.Fatalf("FormatLine round-trip drifted\ngot:  %s\nwant: %s", formatted, line)
	}
	if _, ok := ParseEventLine("plain log line"); ok {
		t.Fatal("non-progress line parsed as event")
	}
	// Health recording ignores non-terminal stages and crawler running/retrying.
	service := sidecar.NewHealthService(t.TempDir())
	RecordEvent(service, event)
	RecordEvent(service, NewEvent(StageMetadata, F("dvdid", "TEST-001")))
	RecordEvent(service, NewEvent(StageCrawler, F(FieldName, "javsp.web.demo"), F(FieldStatus, StatusRetrying)))
	row := service.HealthOverview([]string{"demo"})[0]
	if row.Status != "ok" || row.ScrapeSuccess != 1 || row.ScrapeSamples != 1 {
		t.Fatalf("health after terminal event = %+v", row)
	}
}

func TestEventFromRawMapPreservesPythonRunnerFieldOrder(t *testing.T) {
	raw := map[string]any{
		"stage": "crawler", "url": nil, "title": "t", "dvdid": "D", "health_status": "blocked",
		"reason": "r", "status": "failed", "name": "n",
	}
	event := EventFromRawMap(raw)
	order := []string{}
	for _, field := range event.Fields {
		order = append(order, field.Key)
	}
	want := []string{"name", "status", "reason", "health_status", "dvdid", "title", "url"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("field order = %v, want %v", order, want)
	}
}
