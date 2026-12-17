// Package crawler owns the pure-Go parallel crawler runner, the frozen
// JAVSP_PROGRESS event stream and health recording via sidecar.health.
// There is intentionally no python_bridge: P0 is pure Go.
package crawler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// JAVSP_PROGRESS constants centralized for the event contract (plan R8).
const (
	EventPrefix = "JAVSP_PROGRESS "
	EnvProgress = "JAVSP_PROGRESS"
)

// Stage names emitted by vendor/JavSP/javsp/__main__.py and progress events.
const (
	StageNotice          = "notice"
	StageScan            = "scan"
	StageCrawler         = "crawler"
	StageConcurrent      = "concurrent"
	StageMetadata        = "metadata"
	StageMovie           = "movie"
	StageImages          = "images"
	StageImageSources    = "image_sources"
	StageSummary         = "summary"
	StageCopy            = "copy"
	StageSubtitleRunning = "subtitle_running"
	StageSubtitleMedia   = "subtitle_media"
	StageFileOrganizer   = "file_organizer"
	StageOutput          = "output"
	StageTask            = "task"
)

// Status vocabulary used by crawler events and other stages.
const (
	StatusRunning     = "running"
	StatusSuccess     = "success"
	StatusNotFound    = "not_found"
	StatusDuplicate   = "duplicate"
	StatusSkipped     = "skipped"
	StatusFailed      = "failed"
	StatusRetrying    = "retrying"
	StatusTimeout     = "timeout"
	StatusCompleted   = "completed"
	StatusError       = "error"
	StatusStart       = "start"
	StatusDownloading = "downloading"
)

// CrawlerFields are the frozen crawler-event payload keys.
const (
	FieldName         = "name"
	FieldStatus       = "status"
	FieldAttempt      = "attempt"
	FieldTotal        = "total"
	FieldDone         = "done"
	FieldReason       = "reason"
	FieldHealthStatus = "health_status"
	FieldDVDID        = "dvdid"
	FieldTitle        = "title"
	FieldURL          = "url"
)

// Field is one ordered JSON object entry (Python dict insertion order).
type Field struct {
	Key   string
	Value any
}

// Event is one ordered JAVSP_PROGRESS event.
type Event struct {
	Stage  string
	Fields []Field
}

// NewEvent builds an event with ordered fields.
func NewEvent(stage string, fields ...Field) Event {
	return Event{Stage: stage, Fields: fields}
}

// F is a short Field constructor.
func F(key string, value any) Field { return Field{Key: key, Value: value} }

// Get returns a field value by key.
func (e Event) Get(key string) (any, bool) {
	if key == "stage" {
		return e.Stage, true
	}
	for _, field := range e.Fields {
		if field.Key == key {
			return field.Value, true
		}
	}
	return nil, false
}

// StringField returns a string field or "".
func (e Event) StringField(key string) string {
	value, ok := e.Get(key)
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

// IntField returns an int field or 0.
func (e Event) IntField(key string) int {
	value, ok := e.Get(key)
	if !ok || value == nil {
		return 0
	}
	switch node := value.(type) {
	case int:
		return node
	case int64:
		return int(node)
	case float64:
		return int(node)
	}
	return 0
}

// Enabled mirrors progress.enabled: JAVSP_PROGRESS in 1/true/yes/on.
func Enabled() bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(EnvProgress)))
	switch value {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func marshalJSONNoEscape(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	raw := bytes.TrimRight(buf.Bytes(), "\n")
	// Python json.dumps(ensure_ascii=False) keeps U+2028/U+2029 raw; Go escapes them.
	raw = bytes.ReplaceAll(raw, []byte(`\u2028`), []byte("\u2028"))
	raw = bytes.ReplaceAll(raw, []byte(`\u2029`), []byte("\u2029"))
	return raw, nil
}

// FormatLine renders one event exactly like progress.emit:
// "JAVSP_PROGRESS " + json.dumps({"stage": stage, **payload}, ensure_ascii=False, separators=(",",":")).
func FormatLine(event Event) (string, error) {
	var buf bytes.Buffer
	buf.WriteString(EventPrefix)
	buf.WriteByte('{')
	stageKey, err := marshalJSONNoEscape("stage")
	if err != nil {
		return "", err
	}
	stageValue, err := marshalJSONNoEscape(event.Stage)
	if err != nil {
		return "", err
	}
	buf.Write(stageKey)
	buf.WriteByte(':')
	buf.Write(stageValue)
	for _, field := range event.Fields {
		if field.Key == "stage" {
			continue
		}
		key, err := marshalJSONNoEscape(field.Key)
		if err != nil {
			return "", err
		}
		value, err := marshalJSONNoEscape(field.Value)
		if err != nil {
			return "", err
		}
		buf.WriteByte(',')
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.String(), nil
}

var globalEmitMu sync.Mutex

// EmitRaw writes one event line if JAVSP_PROGRESS is enabled. It performs no
// scope acceptance check (used by main-thread skip/timeout events, matching
// Python's unscoped main-thread progress_event calls).
func EmitRaw(w io.Writer, event Event) error {
	if !Enabled() {
		return nil
	}
	line, err := FormatLine(event)
	if err != nil {
		return err
	}
	if w == nil {
		w = os.Stdout
	}
	globalEmitMu.Lock()
	defer globalEmitMu.Unlock()
	if _, err := io.WriteString(w, line+"\n"); err != nil {
		return err
	}
	return nil
}

// EventScope mirrors progress.EventScope: stops worker events at the round
// deadline or explicit close, and serializes acceptance with publication.
type EventScope struct {
	mu       sync.Mutex
	deadline time.Time
	active   bool
	writer   io.Writer
}

// NewEventScope creates an active scope with an absolute deadline.
func NewEventScope(deadline time.Time, writer io.Writer) *EventScope {
	if writer == nil {
		writer = os.Stdout
	}
	return &EventScope{deadline: deadline, active: true, writer: writer}
}

// Accepting mirrors EventScope.accepting: active and before the deadline.
func (s *EventScope) Accepting() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active && time.Now().Before(s.deadline)
}

// Close mirrors EventScope.close: stops accepting worker events/publications.
func (s *EventScope) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.active = false
	s.mu.Unlock()
}

// Emit writes an event through the scope, suppressing output after close or
// past the deadline (and holding the scope lock across output).
func (s *EventScope) Emit(event Event) error {
	if !Enabled() {
		return nil
	}
	line, err := FormatLine(event)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active || !time.Now().Before(s.deadline) {
		return nil
	}
	globalEmitMu.Lock()
	defer globalEmitMu.Unlock()
	if _, err := io.WriteString(s.writer, line+"\n"); err != nil {
		return err
	}
	return nil
}

// Writer returns the scope's output writer.
func (s *EventScope) Writer() io.Writer {
	if s == nil || s.writer == nil {
		return os.Stdout
	}
	return s.writer
}

// Deadline returns the scope deadline.
func (s *EventScope) Deadline() time.Time {
	if s == nil {
		return time.Time{}
	}
	return s.deadline
}

type scopeContextKey struct{}

// WithEventScope binds a scope to ctx (mirrors EventScope.bind).
func WithEventScope(ctx context.Context, scope *EventScope) context.Context {
	return context.WithValue(ctx, scopeContextKey{}, scope)
}

// ScopeFromContext returns the bound scope or nil.
func ScopeFromContext(ctx context.Context) *EventScope {
	if ctx == nil {
		return nil
	}
	scope, _ := ctx.Value(scopeContextKey{}).(*EventScope)
	return scope
}

// EmitEvent emits through the context's bound scope, or unscoped when none is
// bound (parsers calling progress_event inside a worker use the bound scope).
func EmitEvent(ctx context.Context, event Event) error {
	if scope := ScopeFromContext(ctx); scope != nil {
		return scope.Emit(event)
	}
	return EmitRaw(nil, event)
}

// ParseEventLine parses a JAVSP_PROGRESS line preserving key order from raw
// JSON (contracts.ParseIPCLine only exposes a map). Returns (event, true) only
// for valid prefixed lines.
func ParseEventLine(line string) (Event, bool) {
	if !strings.HasPrefix(line, EventPrefix) {
		return Event{}, false
	}
	decoder := json.NewDecoder(strings.NewReader(strings.TrimPrefix(line, EventPrefix)))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return Event{}, false
	}
	event := Event{}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return Event{}, false
		}
		key, ok := keyToken.(string)
		if !ok {
			return Event{}, false
		}
		var value any
		if err := decoder.Decode(&value); err != nil {
			return Event{}, false
		}
		if jsonNumber, ok := value.(json.Number); ok {
			if intValue, err := jsonNumber.Int64(); err == nil {
				value = int(intValue)
			} else if floatValue, err := jsonNumber.Float64(); err == nil {
				value = floatValue
			}
		}
		if key == "stage" {
			if text, ok := value.(string); ok {
				event.Stage = text
			}
			continue
		}
		event.Fields = append(event.Fields, Field{Key: key, Value: value})
	}
	return event, true
}
