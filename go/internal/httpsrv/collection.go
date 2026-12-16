package httpsrv

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Collection states (collection.py).
const (
	CollectionState     = "collection"
	NotCollectionState  = "not_collection"
	UnjudgedState       = "unjudged"
	DefaultDurationMin  = 300
	DefaultNumberFeat0  = "OFJE"
	DefaultNumberFeat1  = "DVAJ"
	DefaultNumberFeat2  = "CJOB"
	DefaultNumberFeat3  = "REBD"
	collectionRulesFile = "collection-rules.json"
)

// CollectionRules holds the persisted judgment rules.
type CollectionRules struct {
	DurationThresholdMinutes int
	NumberFeatures           []string
	SuffixNumberFeatures     []string
	TagNames                 []string
}

// DefaultCollectionRules mirrors collection.RULES.
func DefaultCollectionRules() CollectionRules {
	return CollectionRules{
		DurationThresholdMinutes: DefaultDurationMin,
		NumberFeatures:           []string{DefaultNumberFeat0, DefaultNumberFeat1, DefaultNumberFeat2, DefaultNumberFeat3},
		SuffixNumberFeatures:     []string{},
		TagNames:                 []string{},
	}
}

// Public returns the JSON object order used by rules_public().
func (r CollectionRules) Public() *OrderedMap {
	return NewOrderedMap().
		Set("duration_threshold_minutes", r.DurationThresholdMinutes).
		Set("number_features", r.NumberFeatures).
		Set("suffix_number_features", r.SuffixNumberFeatures).
		Set("tag_names", r.TagNames)
}

func cleanFeatureList(value any, field string) ([]string, error) {
	if value == nil {
		return []string{}, nil
	}
	var values []any
	switch t := value.(type) {
	case string:
		values = []any{t}
	case []any:
		values = t
	case []string:
		for _, item := range t {
			values = append(values, item)
		}
	default:
		return nil, errors.New(field + " 必须是字符串列表")
	}
	cleaned := []string{}
	for _, item := range values {
		text, ok := item.(string)
		if !ok {
			return nil, errors.New(field + " 必须是字符串列表")
		}
		text = strings.TrimSpace(text)
		if len([]rune(text)) > 200 {
			return nil, errors.New(field + " 单项不能超过 200 个字符")
		}
		if text != "" {
			cleaned = append(cleaned, text)
		}
	}
	if len(cleaned) > 200 {
		return nil, errors.New(field + " 最多 200 项")
	}
	return cleaned, nil
}

// ParseCollectionRules mirrors collection.parse_rules (missing keys inherit).
func ParseCollectionRules(payload *OrderedMap, base CollectionRules) (CollectionRules, error) {
	if payload == nil {
		return base, errors.New("合集规则格式无效")
	}
	threshold := any(base.DurationThresholdMinutes)
	if v, ok := payload.Get("duration_threshold_minutes"); ok && v != nil {
		threshold = v
	}
	numberFeatures := any([]any{})
	if v, ok := payload.Get("number_features"); ok && v != nil {
		numberFeatures = v
	} else if payload.Has("number_features") && v == nil {
		numberFeatures = nil
	} else {
		list := make([]any, 0, len(base.NumberFeatures))
		for _, item := range base.NumberFeatures {
			list = append(list, item)
		}
		numberFeatures = list
	}
	suffixFeatures := any([]any{})
	if v, ok := payload.Get("suffix_number_features"); ok && v != nil {
		suffixFeatures = v
	} else if payload.Has("suffix_number_features") && v == nil {
		suffixFeatures = nil
	} else {
		list := make([]any, 0, len(base.SuffixNumberFeatures))
		for _, item := range base.SuffixNumberFeatures {
			list = append(list, item)
		}
		suffixFeatures = list
	}
	tagNames := any([]any{})
	if v, ok := payload.Get("tag_names"); ok && v != nil {
		tagNames = v
	} else if payload.Has("tag_names") && v == nil {
		tagNames = nil
	} else {
		list := make([]any, 0, len(base.TagNames))
		for _, item := range base.TagNames {
			list = append(list, item)
		}
		tagNames = list
	}
	// threshold: bool or non-number rejected.
	if _, isBool := threshold.(bool); isBool {
		return base, errors.New("合集时长阈值必须是整数分钟")
	}
	minutes, ok := toFloat(threshold)
	if !ok {
		return base, errors.New("合集时长阈值必须是整数分钟")
	}
	truncated := int(minutes)
	if float64(truncated) != minutes || truncated < 1 || truncated > 10080 {
		return base, errors.New("合集时长阈值必须在 1 到 10080 分钟之间")
	}
	numbers, err := cleanFeatureList(numberFeatures, "番号前缀")
	if err != nil {
		return base, err
	}
	suffixes, err := cleanFeatureList(suffixFeatures, "番号后缀")
	if err != nil {
		return base, err
	}
	tags, err := cleanFeatureList(tagNames, "标签")
	if err != nil {
		return base, err
	}
	return CollectionRules{
		DurationThresholdMinutes: truncated,
		NumberFeatures:           numbers,
		SuffixNumberFeatures:     suffixes,
		TagNames:                 tags,
	}, nil
}

func toFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case float64:
		return t, true
	case jsonNumber:
		f, err := strconv.ParseFloat(string(t), 64)
		return f, err == nil
	}
	return 0, false
}

// normalizeFeature mirrors collection.normalize_features entry handling.
func normalizeFeature(value any) string {
	return pythonCasefold(strings.TrimSpace(pyStr(value)))
}

func collectionResult(state, rule, reason string, confidence float64) *OrderedMap {
	return NewOrderedMap().Set("state", state).Set("rule", rule).Set("reason", reason).Set("confidence", confidence)
}

var durationColonRE = regexp.MustCompile(`^(\d{1,4})\s*[:：]\s*(\d{1,2})$`)
var durationNumRE = regexp.MustCompile(`\d+(?:\.\d+)?`)

// durationMinutes mirrors collection.duration_minutes.
func durationMinutes(value any) (float64, bool) {
	if value == nil {
		return 0, false
	}
	if _, isBool := value.(bool); isBool {
		return 0, false
	}
	if f, ok := toFloat(value); ok {
		if f >= 0 {
			return f, true
		}
		return 0, false
	}
	text := strings.TrimSpace(pyStr(value))
	if text == "" {
		return 0, false
	}
	if m := durationColonRE.FindStringSubmatch(text); m != nil {
		h, _ := strconv.Atoi(m[1])
		min, _ := strconv.Atoi(m[2])
		return float64(h*60 + min), true
	}
	if m := durationNumRE.FindString(text); m != "" {
		f, err := strconv.ParseFloat(m, 64)
		if err == nil && f >= 0 {
			return f, true
		}
	}
	return 0, false
}

func collectionTagValues(metadata *OrderedMap) []string {
	values := []string{}
	for _, key := range []string{"tags", "genre"} {
		raw, ok := metadata.Get(key)
		if !ok || raw == nil {
			continue
		}
		switch t := raw.(type) {
		case []any:
			for _, item := range t {
				text := strings.TrimSpace(pyStr(item))
				if text != "" {
					values = append(values, text)
				}
			}
		case string:
			text := strings.TrimSpace(t)
			if text != "" {
				values = append(values, text)
			}
		default:
			text := strings.TrimSpace(pyStr(raw))
			if text != "" {
				values = append(values, text)
			}
		}
	}
	return values
}

func collectionNumber(metadata *OrderedMap) string {
	for _, key := range []string{"dvdid", "number", "code"} {
		if v, ok := metadata.Get(key); ok && Truthy(v) {
			return strings.TrimSpace(pyStr(v))
		}
	}
	return ""
}

func formatG(f float64) string {
	if f == math.Trunc(f) {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// EvaluateCollection mirrors collection.evaluate(metadata, rules).
func EvaluateCollection(metadata *OrderedMap, rules CollectionRules) *OrderedMap {
	if metadata == nil {
		metadata = NewOrderedMap()
	}
	minutes, hasMinutes := durationMinutes(mustGet(metadata, "duration"))
	number := collectionNumber(metadata)
	numberKey := pythonCasefold(strings.TrimSpace(number))
	tags := collectionTagValues(metadata)
	tagKeys := map[string]bool{}
	for _, tag := range tags {
		tagKeys[pythonCasefold(strings.TrimSpace(tag))] = true
	}
	threshold := rules.DurationThresholdMinutes
	if hasMinutes && minutes >= float64(threshold) {
		return collectionResult(CollectionState, "duration",
			"时长 "+formatG(minutes)+" 分钟 ≥ "+strconv.Itoa(threshold)+" 分钟", 0.95)
	}
	if numberKey != "" {
		for _, feature := range rules.NumberFeatures {
			key := normalizeFeature(feature)
			if key != "" && strings.HasPrefix(numberKey, key) {
				return collectionResult(CollectionState, "number_prefix", "番号前缀命中 "+key, 0.99)
			}
		}
		for _, feature := range rules.SuffixNumberFeatures {
			key := normalizeFeature(feature)
			if key != "" && strings.HasSuffix(numberKey, key) {
				return collectionResult(CollectionState, "number_suffix", "番号后缀命中 "+key, 0.99)
			}
		}
	}
	for _, feature := range rules.TagNames {
		key := normalizeFeature(feature)
		if key != "" && tagKeys[key] {
			return collectionResult(CollectionState, "tag", "标签命中 "+key, 0.99)
		}
	}
	if hasMinutes {
		return collectionResult(NotCollectionState, "duration",
			"时长 "+formatG(minutes)+" 分钟 < "+strconv.Itoa(threshold)+" 分钟，番号与标签未命中", 0.8)
	}
	if number != "" {
		return collectionResult(NotCollectionState, "number", "番号未命中合集规则", 0.7)
	}
	if len(tags) > 0 {
		return collectionResult(NotCollectionState, "tag", "标签未命中合集规则", 0.7)
	}
	return collectionResult(UnjudgedState, "", "缺少时长、番号和标签，无法判定", 0.0)
}

func mustGet(m *OrderedMap, key string) any {
	if m == nil {
		return nil
	}
	v, _ := m.Get(key)
	return v
}

// CollectionFilmKey mirrors collection.film_key.
func CollectionFilmKey(item *OrderedMap) string {
	if item == nil {
		return "task:"
	}
	progress := item.Map("progress")
	var output, organizer *OrderedMap
	if progress != nil {
		output = progress.Map("output")
	}
	organizer = item.Map("file_organizer")
	var candidates []any
	if output != nil {
		if v, ok := output.Get("save_dir"); ok {
			candidates = append(candidates, v)
		}
	}
	if organizer != nil {
		for _, v := range organizer.List("organized_files") {
			candidates = append(candidates, v)
		}
	}
	if v, ok := item.Get("input_directory"); ok {
		candidates = append(candidates, v)
	}
	for _, value := range candidates {
		path := strings.TrimRight(strings.ReplaceAll(pyStr(value), "\\", "/"), "/")
		path = strings.TrimSpace(path)
		if path != "" {
			return "path:" + pythonCasefold(path)
		}
	}
	var metadata *OrderedMap
	if progress != nil {
		metadata = progress.Map("metadata")
	}
	number := pythonCasefold(strings.TrimSpace(collectionNumber(metadata)))
	if number != "" {
		return "number:" + number
	}
	id := ""
	if v, ok := item.Get("id"); ok && v != nil {
		id = pyStr(v)
	}
	return "task:" + id
}

// CollectionRow mirrors the film_collection table columns.
type CollectionRow struct {
	ManualState    string
	AutoState      string
	AutoRule       string
	AutoReason     string
	AutoConfidence *float64
	AutoAt         string
	ManualAt       string
	UpdatedAt      string
}

func collectionPublic(key string, row *CollectionRow, rules CollectionRules) *OrderedMap {
	var autoState, autoRule, autoReason, manual, autoAt string
	var autoConfidence float64
	if row == nil {
		result := EvaluateCollection(nil, rules)
		autoState = result.String("state")
		autoRule = result.String("rule")
		autoReason = result.String("reason")
		autoConfidence, _ = toFloat(mustGet(result, "confidence"))
	} else {
		autoState = row.AutoState
		if autoState == "" {
			autoState = UnjudgedState
		}
		autoRule = row.AutoRule
		autoReason = row.AutoReason
		if row.AutoConfidence != nil {
			autoConfidence = *row.AutoConfidence
		}
		manual = row.ManualState
		autoAt = row.AutoAt
	}
	state := autoState
	source := "unjudged"
	rule := autoRule
	reason := autoReason
	var confidence any = autoConfidence
	if autoState != UnjudgedState {
		source = "auto"
	}
	manualValue := any(nil)
	if manual != "" {
		state = manual
		source = "manual"
		rule = "manual"
		if manual == CollectionState {
			reason = "人工标记为合集"
		} else {
			reason = "人工标记为非合集"
		}
		confidence = nil
		manualValue = manual
	}
	auto := NewOrderedMap().
		Set("state", autoState).
		Set("rule", autoRule).
		Set("reason", autoReason).
		Set("confidence", autoConfidence).
		Set("updated_at", autoAt)
	updatedAt := ""
	if row != nil {
		updatedAt = row.UpdatedAt
	}
	return NewOrderedMap().
		Set("key", key).
		Set("state", state).
		Set("source", source).
		Set("manual", manualValue).
		Set("rule", rule).
		Set("reason", reason).
		Set("confidence", confidence).
		Set("auto", auto).
		Set("updated_at", updatedAt)
}

// CollectionStore is the dependency the library page uses to attach
// judgments. The default MemoryCollection mirrors collection.py; production
// wiring can back it with tasks.db's film_collection table.
type CollectionStore interface {
	Rules() CollectionRules
	PublicRules() *OrderedMap
	Enrich(items []*OrderedMap) error
	EnrichItem(item *OrderedMap) error
	SetManual(item *OrderedMap, state *string) (*OrderedMap, error)
	JudgeItem(item *OrderedMap) (*OrderedMap, error)
	RecomputeAll(items []*OrderedMap) (int, error)
	SaveRules(payload *OrderedMap) (CollectionRules, error)
	JudgmentKey() (string, bool)
}

// MemoryCollection is an in-memory film_collection store with the exact
// evaluation/public payload semantics of collection.py.
type MemoryCollection struct {
	mu         sync.Mutex
	RulesValue CollectionRules
	rows       map[string]*CollectionRow
	Clock      func() time.Time
}

// NewMemoryCollection returns default rules and no judgments.
func NewMemoryCollection() *MemoryCollection {
	return &MemoryCollection{RulesValue: DefaultCollectionRules(), rows: map[string]*CollectionRow{}, Clock: time.Now}
}

func (m *MemoryCollection) now() string {
	clock := m.Clock
	if clock == nil {
		clock = time.Now
	}
	return clock().UTC().Format("2006-01-02T15:04:05+00:00")
}

// Rules returns the current rules.
func (m *MemoryCollection) Rules() CollectionRules {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.RulesValue
}

// PublicRules returns rules_public().
func (m *MemoryCollection) PublicRules() *OrderedMap {
	return m.Rules().Public()
}

func (m *MemoryCollection) writeAutoLocked(key string, result *OrderedMap, now string) {
	row := m.rows[key]
	if row == nil {
		row = &CollectionRow{}
		m.rows[key] = row
	}
	row.AutoState = result.String("state")
	row.AutoRule = result.String("rule")
	row.AutoReason = result.String("reason")
	conf, _ := toFloat(mustGet(result, "confidence"))
	row.AutoConfidence = &conf
	row.AutoAt = now
	row.UpdatedAt = now
}

// Enrich attaches collection judgments to a page in one pass, lazily writing
// automatic rows for films without a row yet, like enrich_items.
func (m *MemoryCollection) Enrich(items []*OrderedMap) error {
	if len(items) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for _, item := range items {
		key := CollectionFilmKey(item)
		row := m.rows[key]
		if row == nil {
			result := EvaluateCollection(metadataOf(item), m.RulesValue)
			m.writeAutoLocked(key, result, now)
			row = m.rows[key]
		}
		item.Set("collection", collectionPublic(key, row, m.RulesValue))
	}
	return nil
}

func metadataOf(item *OrderedMap) *OrderedMap {
	if item == nil {
		return nil
	}
	if progress := item.Map("progress"); progress != nil {
		return progress.Map("metadata")
	}
	return nil
}

// EnrichItem is enrich_item (single item).
func (m *MemoryCollection) EnrichItem(item *OrderedMap) error {
	if item == nil {
		return nil
	}
	return m.Enrich([]*OrderedMap{item})
}

// JudgeItem mirrors collection.judge_item: evaluate and persist auto without
// touching manual state.
func (m *MemoryCollection) JudgeItem(item *OrderedMap) (*OrderedMap, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := CollectionFilmKey(item)
	result := EvaluateCollection(metadataOf(item), m.RulesValue)
	m.writeAutoLocked(key, result, m.now())
	return collectionPublic(key, m.rows[key], m.RulesValue), nil
}

// SetManual mirrors collection.set_manual.
func (m *MemoryCollection) SetManual(item *OrderedMap, state *string) (*OrderedMap, error) {
	if state != nil && *state != CollectionState && *state != NotCollectionState {
		return nil, errors.New("合集状态无效")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := CollectionFilmKey(item)
	now := m.now()
	if state == nil {
		row := m.rows[key]
		if row == nil {
			row = &CollectionRow{}
			m.rows[key] = row
		}
		row.ManualState = ""
		row.ManualAt = ""
		row.UpdatedAt = now
		result := EvaluateCollection(metadataOf(item), m.RulesValue)
		m.writeAutoLocked(key, result, now)
	} else {
		row := m.rows[key]
		if row == nil || row.AutoState == "" {
			result := EvaluateCollection(metadataOf(item), m.RulesValue)
			m.writeAutoLocked(key, result, now)
			row = m.rows[key]
		}
		row.ManualState = *state
		row.ManualAt = now
		row.UpdatedAt = now
	}
	return collectionPublic(key, m.rows[key], m.RulesValue), nil
}

// RecomputeAll refreshes automatic results for existing films; manual stays.
func (m *MemoryCollection) RecomputeAll(items []*OrderedMap) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for _, item := range items {
		key := CollectionFilmKey(item)
		result := EvaluateCollection(metadataOf(item), m.RulesValue)
		m.writeAutoLocked(key, result, now)
	}
	return len(items), nil
}

// SaveRules validates and stores rules (parse_rules + public()).
func (m *MemoryCollection) SaveRules(payload *OrderedMap) (CollectionRules, error) {
	m.mu.Lock()
	base := m.RulesValue
	m.mu.Unlock()
	rules, err := ParseCollectionRules(payload, base)
	if err != nil {
		return base, err
	}
	m.mu.Lock()
	m.RulesValue = rules
	m.mu.Unlock()
	return rules, nil
}

// JudgmentKey mirrors collection._judgment_key: (count, max(updated_at),
// sum(length(manual_state))) or ok=false when unknown.
func (m *MemoryCollection) JudgmentKey() (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	maxUpdated := ""
	manualLen := 0
	for _, row := range m.rows {
		if row.UpdatedAt > maxUpdated {
			maxUpdated = row.UpdatedAt
		}
		manualLen += len(row.ManualState)
	}
	return DumpJSONValue([]any{len(m.rows), maxUpdated, manualLen}), true
}

// DumpJSONValue is DumpJSON as a string (convenience for cache keys).
func DumpJSONValue(v any) string { return string(DumpJSON(v)) }
