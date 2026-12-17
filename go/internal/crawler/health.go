package crawler

import (
	"strings"

	"javsp-go/internal/contracts"
	"javsp-go/internal/sidecar"
)

// CrawlerEventFromEvent converts a crawler JAVSP_PROGRESS event into the
// sidecar.CrawlerEvent consumed by sidecar.HealthService.NoteCrawlerEvent.
func CrawlerEventFromEvent(event Event) (sidecar.CrawlerEvent, bool) {
	if event.Stage != StageCrawler {
		return sidecar.CrawlerEvent{}, false
	}
	status := event.StringField(FieldStatus)
	if status == "" {
		return sidecar.CrawlerEvent{}, false
	}
	result := sidecar.CrawlerEvent{
		Name:         event.StringField(FieldName),
		Status:       status,
		Reason:       event.StringField(FieldReason),
		HealthStatus: event.StringField(FieldHealthStatus),
		StatusCode:   event.IntField("status_code"),
	}
	if elapsed, ok := event.Get("elapsed_ms"); ok && elapsed != nil {
		ms := event.IntField("elapsed_ms")
		result.ElapsedMS = &ms
	}
	if stage, ok := event.Get("stage_name"); ok && stage != nil {
		result.Stage = event.StringField("stage_name")
	}
	return result, true
}

// RecordEvent records a terminal crawler event in the shared health service
// (running/retrying are ignored by sidecar.EventStatus).
func RecordEvent(service *sidecar.HealthService, event Event) {
	if service == nil || event.Stage != StageCrawler {
		return
	}
	if converted, ok := CrawlerEventFromEvent(event); ok {
		service.NoteCrawlerEvent(converted)
	}
}

// EventFromRawMap builds an ordered Event from a decoded JAVSP_PROGRESS raw
// map (contracts.ParseIPCLine). Known keys are emitted in Python runner order.
func EventFromRawMap(raw map[string]any) Event {
	stage, _ := raw["stage"].(string)
	order := []string{
		FieldName, FieldStatus, FieldAttempt, FieldTotal, FieldDone,
		FieldReason, FieldHealthStatus, FieldDVDID, FieldTitle, FieldURL,
		"status_code", "elapsed_ms", "message", "error", "path", "kind",
		"status_code_reason", "current", "index", "total",
	}
	event := Event{Stage: stage}
	seen := map[string]bool{"stage": true}
	for _, key := range order {
		if seen[key] {
			continue
		}
		if value, ok := raw[key]; ok {
			seen[key] = true
			event.Fields = append(event.Fields, Field{Key: key, Value: value})
		}
	}
	// Preserve remaining keys deterministically (sorted).
	extras := make([]string, 0)
	for key := range raw {
		if !seen[key] {
			extras = append(extras, key)
		}
	}
	sortStrings(extras)
	for _, key := range extras {
		event.Fields = append(event.Fields, Field{Key: key, Value: raw[key]})
	}
	return event
}

// RecordLine parses one stdout line (contracts.ParseIPCLine) and records it in
// the shared health service.
func RecordLine(service *sidecar.HealthService, line string) bool {
	ipc, ok := contracts.ParseIPCLine(strings.TrimSpace(line))
	if !ok {
		return false
	}
	RecordEvent(service, EventFromRawMap(ipc.Raw))
	return true
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
